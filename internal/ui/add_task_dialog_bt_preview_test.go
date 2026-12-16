// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 新建任务弹窗的「BT 文件列表预览与按需勾选」端到端用例。
//
// 探测回调在真实窗口里走 win.Update 投递回主线程；这里用 postHook 把
// 回调排进队列、由测试协程同步 drain，既不用真开窗口，也保证探测结果
// 应用完再断言。

package ui

import (
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

const testTorrentURL = "https://example.com/multi.torrent"

// probeFiles 让 addTaskTestSvc 的 Probe 返回可配置的种子预览结果。
// nil 时保持 nopClient 的「空结果」语义。
func (s *addTaskTestSvc) probeFiles() *api.ProbeResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.probeResult == nil {
		return &api.ProbeResult{}
	}
	cp := *s.probeResult
	return &cp
}

// Probe 覆盖 nopClient 的默认实现:返回注入的种子预览。
func (s *addTaskTestSvc) Probe(string) (*api.ProbeResult, error) {
	return s.probeFiles(), nil
}

// drainProbes 等 postHook 队列里至少有一个探测回调,再在本协程上依次
// 执行。探测跑在后台 goroutine 上,不等就会和回调排队产生竞态。
func drainProbes(t *testing.T, f *addTaskForm, queue *[]func(), mu *sync.Mutex) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(*queue)
		mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("探测回调 3s 内没有回来")
		}
		time.Sleep(2 * time.Millisecond)
	}
	mu.Lock()
	fns := append([]func(){}, (*queue)...)
	*queue = nil
	mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// runProbeNow 同步执行一次探测并应用结果:绕开 400ms 防抖,把序号顶到
// 最新,让防抖定时器后到的回调因序号过期而被丢弃。
func runProbeNow(t *testing.T, f *addTaskForm, rawURL string) {
	t.Helper()
	seq := f.probe.seq.Add(1)
	f.probeMetadata(rawURL, seq)
}

// newPreviewTestForm 构造带 postHook 队列的表单、测试器与 drain 助手。
//
// 时序很重要:视图第一次 Frame 时 ui.Watch 立即跑一次 apply,
// updateFromURL 会把预览重置成 loading 并重新排一次防抖探测——这模拟
// 的正是「窗口刚打开」的真实时序。所以顺序必须是:先建表单 → 先 Frame
// (视图注册) → 再同步探测并应用 → 再 Frame(预览区按新状态重建)。
func newPreviewTestForm(t *testing.T, svc *addTaskTestSvc, url string) (*addTaskForm, *ui.Tester, func()) {
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: url})
	var mu sync.Mutex
	var queue []func()
	f.postHook = func(fn func()) {
		mu.Lock()
		queue = append(queue, fn)
		mu.Unlock()
	}
	drain := func() { drainProbes(t, f, &queue, &mu) }
	tt := ui.NewTester(f.view, 800, 700)
	tt.Frame()
	return f, tt, drain
}

// TestAddTaskDialog_BTPreviewCheckboxSelection 覆盖多文件种子的预览与
// 按需勾选:预览就绪后逐文件复选框全部勾选;提交时部分勾选只传勾中的
// 路径,全部勾选传空(下载整个种子)。
func TestAddTaskDialog_BTPreviewCheckboxSelection(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		BTDHT:          true,
		BTPEX:          true,
	})

	files := []api.BTFileEntry{
		{Path: "docs/readme.txt", Length: 100},
		{Path: "data.bin", Length: 300},
		{Path: "video/big.mp4", Length: 5000},
	}

	// —— 部分勾选:只提交勾中的文件 ——
	svc := &addTaskTestSvc{}
	svc.probeResult = &api.ProbeResult{BTName: "multi-seed", BTFiles: files}
	f, tt, drain := newPreviewTestForm(t, svc, testTorrentURL)
	runProbeNow(t, f, testTorrentURL)
	drain()
	tt.Frame()

	if got := f.btPreview.Peek(); got != btPreviewReady {
		t.Fatalf("btPreview = %q, want ready", got)
	}
	opts := f.btFileOpts.Peek()
	if len(opts) != 3 {
		t.Fatalf("预览文件数 = %d, want 3", len(opts))
	}
	for i, o := range opts {
		if !o.checked.Peek() {
			t.Errorf("文件 %d(%q) 应默认勾选", i, o.path)
		}
		if o.path != files[i].Path || o.length != files[i].Length {
			t.Errorf("文件 %d = %+v, want %+v", i, o, files[i])
		}
	}

	// 界面上确实能看到文件路径与「全不选」按钮。
	for _, bf := range files {
		if !tt.HasText(bf.Path) {
			t.Errorf("预览里看不到文件 %q; texts = %q", bf.Path, tt.Texts())
		}
	}
	if !tt.HasText(locales.AddTaskBtSelectNone()) {
		t.Errorf("预览里看不到「全不选」按钮; texts = %q", tt.Texts())
	}

	// 取消第一个文件,提交后 BTFiles 只剩后两个。
	opts[0].checked.Set(false)
	tt.Frame()
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click 开始下载: %v", err)
	}
	adds, _ := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask 次数 = %d, want 1", len(adds))
	}
	want := []string{"data.bin", "video/big.mp4"}
	if len(adds[0].BTFiles) != len(want) || adds[0].BTFiles[0] != want[0] || adds[0].BTFiles[1] != want[1] {
		t.Errorf("BTFiles = %v, want %v", adds[0].BTFiles, want)
	}

	// —— 全部勾选:传空,表示下载全部文件 ——
	svc2 := &addTaskTestSvc{}
	svc2.probeResult = &api.ProbeResult{BTName: "multi-seed", BTFiles: files}
	f2, tt2, drain2 := newPreviewTestForm(t, svc2, testTorrentURL)
	runProbeNow(t, f2, testTorrentURL)
	drain2()
	tt2.Frame()
	if err := tt2.Click(locales.AddTaskBtSelectAll()); err != nil {
		t.Fatalf("click 全选: %v", err)
	}
	tt2.Frame()
	if err := tt2.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click 开始下载: %v", err)
	}
	adds2, _ := svc2.recorded()
	if len(adds2) != 1 {
		t.Fatalf("AddTask 次数 = %d, want 1", len(adds2))
	}
	if len(adds2[0].BTFiles) != 0 {
		t.Errorf("全部勾选时 BTFiles 应为空(下载全部), got %v", adds2[0].BTFiles)
	}
}

// TestAddTaskDialog_BTPreviewSelectNoneRejected 覆盖「一个文件都不勾」:
// 提交被拦下并提示,不发起 AddTask。
func TestAddTaskDialog_BTPreviewSelectNoneRejected(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		BTDHT:          true,
		BTPEX:          true,
	})
	svc := &addTaskTestSvc{}
	svc.probeResult = &api.ProbeResult{BTName: "multi-seed", BTFiles: []api.BTFileEntry{
		{Path: "a.bin", Length: 10},
		{Path: "b.bin", Length: 20},
	}}
	f, tt, drain := newPreviewTestForm(t, svc, testTorrentURL)
	runProbeNow(t, f, testTorrentURL)
	drain()
	tt.Frame()
	if err := tt.Click(locales.AddTaskBtSelectNone()); err != nil {
		t.Fatalf("click 全不选: %v", err)
	}
	tt.Frame()
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click 开始下载: %v", err)
	}
	adds, _ := svc.recorded()
	if len(adds) != 0 {
		t.Fatalf("一个文件都没勾时不应发起 AddTask, got %d 次", len(adds))
	}
}

// TestAddTaskDialog_BTPreviewSingleFileHasNoCheckboxes 覆盖单文件种子:
// 预览只展示文件名,没有复选框;提交传空(下载整个种子)。
func TestAddTaskDialog_BTPreviewSingleFileHasNoCheckboxes(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		BTDHT:          true,
		BTPEX:          true,
	})
	svc := &addTaskTestSvc{}
	svc.probeResult = &api.ProbeResult{BTName: "single-seed", BTFiles: []api.BTFileEntry{
		{Path: "only.bin", Length: 4096},
	}}
	f, tt, drain := newPreviewTestForm(t, svc, testTorrentURL)
	runProbeNow(t, f, testTorrentURL)
	drain()
	tt.Frame()

	opts := f.btFileOpts.Peek()
	if len(opts) != 1 {
		t.Fatalf("预览文件数 = %d, want 1", len(opts))
	}
	if !tt.HasText("only.bin") {
		t.Errorf("单文件预览应显示文件名; texts = %q", tt.Texts())
	}
	if tt.HasText(locales.AddTaskBtSelectNone()) {
		t.Errorf("单文件预览不应出现全不选按钮; texts = %q", tt.Texts())
	}
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click 开始下载: %v", err)
	}
	adds, _ := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask 次数 = %d, want 1", len(adds))
	}
	if len(adds[0].BTFiles) != 0 {
		t.Errorf("单文件种子 BTFiles 应为空, got %v", adds[0].BTFiles)
	}
}

// TestAddTaskDialog_BTPreviewUnavailableFallsBackToManual 覆盖预览失败的
// 降级:探测拿不到文件列表(如磁力链接无 peer)时回到手填路径的输入框,
// 手动输入仍然生效。
func TestAddTaskDialog_BTPreviewUnavailableFallsBackToManual(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		BTDHT:          true,
		BTPEX:          true,
	})
	svc := &addTaskTestSvc{}
	// probeResult 为 nil → Probe 返回空结果 → 预览不可用。
	f, tt, drain := newPreviewTestForm(t, svc, testMagnetURL)
	runProbeNow(t, f, testMagnetURL)
	drain()
	tt.Frame()

	if got := f.btPreview.Peek(); got != btPreviewUnavailable {
		t.Fatalf("btPreview = %q, want unavailable", got)
	}
	if !tt.HasText(locales.AddTaskBtPreviewUnavailable()) {
		t.Errorf("预览失败应显示降级提示; texts = %q", tt.Texts())
	}

	f.btFiles.Set("docs/readme.txt")
	tt.Frame()
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click 开始下载: %v", err)
	}
	adds, _ := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask 次数 = %d, want 1", len(adds))
	}
	if len(adds[0].BTFiles) != 1 || adds[0].BTFiles[0] != "docs/readme.txt" {
		t.Errorf("BTFiles = %v, want [docs/readme.txt]", adds[0].BTFiles)
	}
}
