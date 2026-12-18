// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

// 本文件验证任务行的状态面（taskRowSignals 的信号与纯字段），而不是控件树。
// mygo 的视图只跑一次，之后所有变化都写信号；因此「按钮是否显示」「进度多少」
// 一律断言信号值。只有真正需要证明按钮可点时，才用 ui.NewTester 无头渲染。
//
// 相对 Fyne 版删掉的断言：*widget.Label.Text、按钮 OnTapped 直接触发、
// Theme 颜色比较——新实现没有可读的控件文本，文案已由信号承载；点击入口
// 改为 ui.NewTester 的 tt.Click。

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// rowActionSvc 记录任务行上触发过的动作调用。其余 rpc.Client 方法由
// nopClient 提供。
type rowActionSvc struct {
	nopClient
	mu               sync.Mutex
	deleted          []string
	deletedWithFiles []bool
	started          []string
	paused           []string
	resetTasks       []string
	resumedSeeding   []string
	stoppedSeeding   []string
	priorities       []int
}

func (s *rowActionSvc) SetPriority(id string, priority int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.priorities = append(s.priorities, priority)
	return nil
}

func (s *rowActionSvc) Delete(id string, deleteFiles bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleted = append(s.deleted, id)
	s.deletedWithFiles = append(s.deletedWithFiles, deleteFiles)
	return nil
}

func (s *rowActionSvc) Start(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, id)
	return nil
}

func (s *rowActionSvc) Pause(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = append(s.paused, id)
	return nil
}

func (s *rowActionSvc) ResetTask(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resetTasks = append(s.resetTasks, id)
	return nil
}

func (s *rowActionSvc) resetCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.resetTasks...)
}

func (s *rowActionSvc) ResumeSeeding(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resumedSeeding = append(s.resumedSeeding, id)
	return nil
}

func (s *rowActionSvc) StopSeeding(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stoppedSeeding = append(s.stoppedSeeding, id)
	return nil
}

func (s *rowActionSvc) deleteFilesCalls() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]bool(nil), s.deletedWithFiles...)
}

func (s *rowActionSvc) deleteCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.deleted...)
}

func (s *rowActionSvc) startCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.started...)
}

func (s *rowActionSvc) pauseCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paused...)
}

func (s *rowActionSvc) resumeSeedingCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.resumedSeeding...)
}

func (s *rowActionSvc) stopSeedingCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.stoppedSeeding...)
}

// exportSvc 记录 ExportTorrent 的入参并返回预设字节或错误。
type exportSvc struct {
	nopClient
	id   string
	data []byte
	err  error
}

func (s *exportSvc) ExportTorrent(id string) ([]byte, error) {
	s.id = id
	return s.data, s.err
}

// errStartBoom 是 Start/Pause 失败路径里注入的错误，与 nopClient 的默认
// 成功行为区分开。
var errStartBoom = errors.New("start failed: boom")

// failingActionSvc 让 Start/Pause 必定失败，用来验证乐观状态会回滚。
type failingActionSvc struct{ nopClient }

// failingPrioritySvc 让 SetPriority 必定失败，用来验证优先级回滚。
type failingPrioritySvc struct{ nopClient }

func (failingPrioritySvc) SetPriority(string, int) error { return errStartBoom }

func (failingActionSvc) Start(string) error         { return errStartBoom }
func (failingActionSvc) Pause(string) error         { return errStartBoom }
func (failingActionSvc) ResumeSeeding(string) error { return errStartBoom }
func (failingActionSvc) StopSeeding(string) error   { return errStartBoom }
func (failingActionSvc) ResetTask(string) error     { return errStartBoom }

// stubConfirm 替换掉确认对话框，供仍使用 showConfirmDialog 的场景（如设置页）。
func stubConfirm(t *testing.T, confirmed bool, shown *string) {
	t.Helper()
	orig := showConfirmDialog
	showConfirmDialog = func(parent *mygo.Window, title, message, confirmText string, onConfirm func()) {
		if shown != nil {
			*shown = message
		}
		if confirmed && onConfirm != nil {
			onConfirm()
		}
	}
	t.Cleanup(func() { showConfirmDialog = orig })
}

// stubDeleteChoice 替换掉删除确认框。choice: -1 取消，0 仅删任务，1 同时删文件。
// shown（非 nil 时）收到对话框正文，便于断言文案里带上了任务名。
func stubDeleteChoice(t *testing.T, choice int, shown *string) {
	t.Helper()
	orig := showDeleteChoiceDialog
	showDeleteChoiceDialog = func(parent *mygo.Window, title, message, keepText, deleteText string, onChoice func(deleteFiles bool)) {
		if shown != nil {
			*shown = message
		}
		if choice >= 0 && onChoice != nil {
			onChoice(choice == 1)
		}
	}
	t.Cleanup(func() { showDeleteChoiceDialog = orig })
}

// TestDelete_AsksBeforeRemoving 回归测试。
//
// 删除任务会连同已下载的 .part 数据一起删掉(scheduler.Delete →
// removeTaskData),之前点一下删除按钮就直接删,零确认——手滑一下,
// 几个 GB 的进度就没了。这里锁定:点删除只弹确认框,真正删除必须等
// 用户点头。
func TestDelete_AsksBeforeRemoving(t *testing.T) {
	svc := &rowActionSvc{}
	tk := &api.Task{ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin"}
	row := newTaskRowSignals(tk, svc)

	// 用户还没确认:不许删。
	var message string
	stubDeleteChoice(t, -1, &message)
	row.deleteSelf()
	if message == "" {
		t.Fatal("no confirmation dialog was shown before deleting")
	}
	if !strings.Contains(message, "a.bin") {
		t.Fatalf("确认文案没有带上任务名: %q", message)
	}
	if got := svc.deleteCalls(); len(got) != 0 {
		t.Fatalf("task deleted without confirmation: %v", got)
	}

	// 用户选「仅删除任务」:删记录但保留文件。
	stubDeleteChoice(t, 0, nil)
	row.deleteSelf()
	got := svc.deleteCalls()
	if len(got) != 1 || got[0] != "t1" {
		t.Fatalf("delete calls = %v, want [t1]", got)
	}
	if files := svc.deleteFilesCalls(); len(files) != 1 || files[0] {
		t.Fatalf("delete_files calls = %v, want [false]", files)
	}

	// 用户选「同时删除文件」:deleteFiles 必须为真。
	stubDeleteChoice(t, 1, nil)
	row.deleteSelf()
	if files := svc.deleteFilesCalls(); len(files) != 2 || !files[1] {
		t.Fatalf("delete_files calls = %v, want [false true]", files)
	}
}

// TestDelete_CancelKeepsTask 确认框点「取消」时任务必须还在。
func TestDelete_CancelKeepsTask(t *testing.T) {
	svc := &rowActionSvc{}
	tk := &api.Task{ID: "t2", URL: "https://example.com/b.bin", SavePath: "/tmp/b.bin"}
	row := newTaskRowSignals(tk, svc)

	stubDeleteChoice(t, -1, nil)

	row.deleteSelf()
	if got := svc.deleteCalls(); len(got) != 0 {
		t.Fatalf("task deleted after cancelling the dialog: %v", got)
	}
}

// TestTaskRowOnProgressAcceptsZeroSpeed 验证进度事件上报 0 速度时，
// 界面不再保留上一次的旧速度读数。
func TestTaskRowOnProgressAcceptsZeroSpeed(t *testing.T) {
	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusDownloading, TotalSize: 100, Downloaded: 10,
	}
	row := newTaskRowSignals(task, nopClient{})
	row.curSpeed = 12345
	row.refresh()
	if got := row.speed.Get(); got == locales.TaskRowSpeedNone() {
		t.Fatalf("setup: speed 应为非空读数, got %q", got)
	}

	row.onProgress(api.Event{
		Why:      "progress",
		Task:     task,
		SpeedBPS: 0,
	})
	if row.curSpeed != 0 {
		t.Fatalf("curSpeed=%v, want 0", row.curSpeed)
	}
	if got, want := row.speed.Get(), locales.TaskRowSpeedNone(); got != want {
		t.Fatalf("speed 文案 = %q, want %q（0 速度必须覆盖旧读数）", got, want)
	}
}

// TestShowConfirm_NoWindowDoesNothing 防御:没有窗口可挂时不能 panic,
// 也不能执行确认动作——「没法问」的时候直接动手比悄悄删掉任务更糟。
func TestShowConfirm_NoWindowDoesNothing(t *testing.T) {
	old := globalWin
	t.Cleanup(func() { globalWin = old })
	globalWin = nil

	called := false
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("showConfirm without any window panicked: %v", r)
		}
	}()
	showConfirm(nil, "title", "message", "ok", func() { called = true })
	if called {
		t.Error("onConfirm ran although no dialog could be shown")
	}
}

// preparingService 统计 IsPreparing 的调用次数。
type preparingService struct {
	nopClient
	mu    sync.Mutex
	calls int
}

func (s *preparingService) IsPreparing(string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return true
}

func (s *preparingService) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// TestTaskRowActiveShowsFolderAndFile 校验下载中/暂停/等待任务也提供
// 打开文件夹/打开文件入口（半成品优先定位 .part），失败状态仍不显示。
func TestTaskRowActiveShowsFolderAndFile(t *testing.T) {
	dir := t.TempDir()
	finalPath := filepath.Join(dir, "a.bin")
	partPath := finalPath + ".part"
	if err := os.WriteFile(partPath, []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, status := range []api.Status{api.StatusPending, api.StatusDownloading, api.StatusPaused} {
		tk := &api.Task{ID: string(status), URL: "https://example.com/a.bin", SavePath: finalPath, Status: status}
		row := newTaskRowSignals(tk, nopClient{})
		row.refresh()
		if !row.showFolder.Get() || !row.showFile.Get() {
			t.Errorf("%s 应显示打开文件夹/打开文件: folder=%v file=%v",
				status, row.showFolder.Get(), row.showFile.Get())
		}
		if got := taskFile(tk); got != partPath {
			t.Errorf("%s 打开文件目标 = %q, want .part %q", status, got, partPath)
		}
	}
	failed := &api.Task{
		ID: "fail", URL: "https://example.com/x", SavePath: finalPath,
		Status: api.StatusFailed, ErrorKind: "disk_full",
	}
	row := newTaskRowSignals(failed, nopClient{})
	row.refresh()
	if row.showFolder.Get() || row.showFile.Get() {
		t.Fatal("失败任务不应显示打开文件夹/打开文件")
	}
}

// TestTaskRowCachesIsPreparing 回归测试。
//
// effectiveStatus 在每次 refresh 里都会问一次 IsPreparing，而它是一次
// 阻塞 RPC、refresh 又跑在渲染路径上。等待中的任务一多，界面就会为了
// 同一个判定反复往返。缓存窗口内只许问一次。
func TestTaskRowCachesIsPreparing(t *testing.T) {
	svc := &preparingService{}
	tk := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusPending,
	}
	row := newTaskRowSignals(tk, svc)
	// 先预热一次缓存（构造初值时可能已经问过一次，不依赖那个细节）。
	row.refresh()
	base := svc.callCount()
	if base == 0 {
		t.Fatal("首次刷新应询问一次 IsPreparing")
	}
	for i := 0; i < 5; i++ {
		row.refresh()
	}
	if got := svc.callCount(); got != base {
		t.Fatalf("预热后 5 次 refresh 又调用了 IsPreparing %d 次, want 0（缓存窗口内不应重复询问）", got-base)
	}
}

// preparingByID 让 IsPreparing 按任务 ID 返回不同结果。
type preparingByID struct {
	nopClient
	ids map[string]bool
}

func (s *preparingByID) IsPreparing(id string) bool { return s.ids[id] }

// TestTaskRowPreparingCacheFollowsTaskID 回归测试。
//
// 「准备中」缓存挂在行状态容器上，而 ui.List 会把滚出视口的行复用给别的
// 任务。缓存必须带上任务 ID，否则新任务会继承上一个任务的判定，最多错
// 500ms。
func TestTaskRowPreparingCacheFollowsTaskID(t *testing.T) {
	svc := &preparingByID{ids: map[string]bool{"a": true}}
	a := &api.Task{ID: "a", URL: "https://e/a", SavePath: "/tmp/a", Status: api.StatusPending}
	b := &api.Task{ID: "b", URL: "https://e/b", SavePath: "/tmp/b", Status: api.StatusPending}

	row := newTaskRowSignals(a, svc)
	row.refresh()
	if _, preparing := row.effectiveStatus(a); !preparing {
		t.Fatal("任务 a 已预留 slot，应显示「准备中」")
	}
	if got, want := row.status.Get(), locales.TaskRowStatusPreparing(); got != want {
		t.Fatalf("状态文案 = %q, want %q", got, want)
	}

	// 同一状态容器被复用给任务 b（不在准备中）：不能沿用 a 的缓存。
	row.bind(b, svc)
	if _, preparing := row.effectiveStatus(b); preparing {
		t.Fatal("行复用后仍显示上一个任务的「准备中」")
	}
	if got, want := row.status.Get(), locales.TaskRowStatusPending(); got != want {
		t.Fatalf("状态文案 = %q, want %q", got, want)
	}
	if !row.showStart.Get() || row.showPause.Get() {
		t.Fatalf("b 应显示开始按钮而不是暂停: showStart=%v showPause=%v",
			row.showStart.Get(), row.showPause.Get())
	}
}

// TestTaskRowStatusShapesSignals 锁定每种状态对应的外部表现：文案、按钮
// 可见性与「开始」按钮的图标形态。Fyne 版逐个检查控件，这里检查信号。
func TestTaskRowStatusShapesSignals(t *testing.T) {
	cases := []struct {
		name       string
		task       *api.Task
		status     string
		showStart  bool
		showPause  bool
		showFolder bool
		showFile   bool
		kind       startKind
	}{
		{
			name:      "pending",
			task:      &api.Task{ID: "p", Status: api.StatusPending},
			status:    locales.TaskRowStatusPending(),
			showStart: true,
			kind:      startPlay,
		},
		{
			name:      "downloading",
			task:      &api.Task{ID: "d", Status: api.StatusDownloading},
			status:    locales.TaskRowStatusDownloading(),
			showPause: true,
			kind:      startPlay,
		},
		{
			name:      "paused",
			task:      &api.Task{ID: "s", Status: api.StatusPaused},
			status:    locales.TaskRowStatusPaused(),
			showStart: true,
			kind:      startPlay,
		},
		{
			name:       "seeding",
			task:       &api.Task{ID: "seed", Status: api.StatusSeeding},
			status:     locales.TaskRowStatusSeeding(),
			showFolder: true,
			showFile:   true,
			kind:       startPlay,
		},
		{
			name:       "completed",
			task:       &api.Task{ID: "c", Status: api.StatusCompleted},
			status:     locales.TaskRowStatusCompleted(),
			showFolder: true,
			showFile:   true,
			kind:       startPlay,
		},
		{
			name:      "filelost",
			task:      &api.Task{ID: "f", Status: api.StatusFileLost},
			status:    locales.TaskRowStatusFilelost(),
			showStart: true,
			kind:      startDownload,
		},
		{
			name: "failed",
			task: &api.Task{ID: "e", Status: api.StatusFailed, ErrorKind: "disk_full"},
			// 失败文案由 failedWith 模板拼出原因,这里取同一模板的结果作期望值。
			status:    locales.TaskRowStatusFailedWith(locales.TaskRowErrorDiskFull()),
			showStart: true,
			kind:      startReplay,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			row := newTaskRowSignals(c.task, nopClient{})
			row.refresh()
			if c.name == "failed" {
				// 失败状态带原因代码时文案应由 failedWith 模板渲染出来。
				if got := row.status.Get(); !strings.Contains(got, locales.TaskRowErrorDiskFull()) {
					t.Fatalf("失败文案 = %q, 未包含原因", got)
				}
			} else if got := row.status.Get(); got != c.status {
				t.Fatalf("状态文案 = %q, want %q", got, c.status)
			}
			if got := row.showStart.Get(); got != c.showStart {
				t.Errorf("showStart = %v, want %v", got, c.showStart)
			}
			if got := row.showPause.Get(); got != c.showPause {
				t.Errorf("showPause = %v, want %v", got, c.showPause)
			}
			if got := row.showFolder.Get(); got != c.showFolder {
				t.Errorf("showFolder = %v, want %v", got, c.showFolder)
			}
			if got := row.showFile.Get(); got != c.showFile {
				t.Errorf("showFile = %v, want %v", got, c.showFile)
			}
			if got := row.startKindSig.Get(); got != c.kind {
				t.Errorf("startKind = %v, want %v", got, c.kind)
			}
			// 完成/失败之外不应残留打开文件的入口。
			if c.task.Status == api.StatusFailed && c.showFile {
				t.Error("失败任务不应保留打开文件按钮")
			}
		})
	}
}

// TestTaskRowProgressSignal 验证进度与速度只按比例写入信号。
func TestTaskRowProgressSignal(t *testing.T) {
	task := &api.Task{
		ID: "t1", Status: api.StatusDownloading, TotalSize: 100, Downloaded: 50,
	}
	row := newTaskRowSignals(task, nopClient{})
	row.refresh()
	if got := row.pct.Get(); got < 0.49 || got > 0.51 {
		t.Fatalf("pct = %v, want ≈0.5", got)
	}
	if !row.showSpeed.Get() {
		t.Fatal("下载中的任务应显示速度")
	}

	row.onProgress(api.Event{Why: "progress", Task: task, SpeedBPS: 2048})
	if got, want := row.speed.Get(), formatBPS(2048); got != want {
		t.Fatalf("速度文案 = %q, want %q", got, want)
	}
	if got := row.eta.Get(); got == "" || got == locales.TaskRowEtaUnknown() {
		t.Fatalf("有速度时应给出剩余时间, got %q", got)
	}

	// 非下载态不应显示速度读数。
	paused := *task
	paused.Status = api.StatusPaused
	row.bind(&paused, nopClient{})
	if row.showSpeed.Get() {
		t.Fatal("已暂停的任务不应显示速度")
	}
}

// TestTaskRowStartButtonClick 用 mygo 无头测试器证明「开始」按钮真的可点，
// 并触发乐观状态：点击后立刻变成下载中，不必等后端事件。
func TestTaskRowStartButtonClick(t *testing.T) {
	svc := &rowActionSvc{}
	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusPaused, TotalSize: 100, Downloaded: 10,
	}
	row := newTaskRowSignals(task, svc)
	row.refresh()

	tt := ui.NewTester(func() { buildTaskRow(row) }, 900, 200)
	if err := tt.Click(locales.TaskRowActionStart()); err != nil {
		t.Fatalf("点击开始按钮失败: %v", err)
	}
	if got := svc.startCalls(); len(got) != 1 || got[0] != "t1" {
		t.Fatalf("Start 调用 = %v, want [t1]", got)
	}
	if got, want := row.status.Get(), locales.TaskRowStatusDownloading(); got != want {
		t.Fatalf("点击后状态 = %q, want %q（乐观覆盖）", got, want)
	}
	if !row.showPause.Get() || row.showStart.Get() {
		t.Fatalf("点击后应显示暂停按钮: showPause=%v showStart=%v",
			row.showPause.Get(), row.showStart.Get())
	}
}

// TestTaskRowPauseButtonClick 与开始按钮对称：点击暂停后立刻显示已暂停。
func TestTaskRowPauseButtonClick(t *testing.T) {
	svc := &rowActionSvc{}
	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusDownloading, TotalSize: 100, Downloaded: 10,
	}
	row := newTaskRowSignals(task, svc)
	row.refresh()

	tt := ui.NewTester(func() { buildTaskRow(row) }, 900, 200)
	if err := tt.Click(locales.TaskRowActionPause()); err != nil {
		t.Fatalf("点击暂停按钮失败: %v", err)
	}
	if got := svc.pauseCalls(); len(got) != 1 || got[0] != "t1" {
		t.Fatalf("Pause 调用 = %v, want [t1]", got)
	}
	if got, want := row.status.Get(), locales.TaskRowStatusPaused(); got != want {
		t.Fatalf("点击后状态 = %q, want %q", got, want)
	}
	if !row.showStart.Get() || row.showPause.Get() {
		t.Fatal("点击暂停后应回到开始按钮")
	}
}

// TestTaskRowStartFailureRevertsOptimistic 验证 RPC 失败时乐观状态必须收回，
// 否则界面会一直停在「下载中」。
func TestTaskRowStartFailureRevertsOptimistic(t *testing.T) {
	old := globalWin
	t.Cleanup(func() { globalWin = old })
	globalWin = nil // 没有窗口时 showError 只记日志，不阻塞

	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusPaused,
	}
	row := newTaskRowSignals(task, failingActionSvc{})
	row.refresh()

	row.start()
	if row.optimisticStatus != nil {
		t.Fatalf("启动失败后仍保留乐观状态: %v", *row.optimisticStatus)
	}
	if got, want := row.status.Get(), locales.TaskRowStatusPaused(); got != want {
		t.Fatalf("回滚后状态 = %q, want %q", got, want)
	}
	if !row.showStart.Get() || row.showPause.Get() {
		t.Fatal("回滚后应重新显示开始按钮")
	}
}

func TestTaskRowBTSeedingButtons(t *testing.T) {
	t.Run("completed_bt_shows_resume", func(t *testing.T) {
		svc := &rowActionSvc{}
		task := &api.Task{
			ID: "bt1", URL: "magnet:?xt=urn:btih:0000000000000000000000000000000000000000",
			Protocol: string(api.ProtoBT), SavePath: "/tmp/bt1", Status: api.StatusCompleted,
			TotalSize: 100, Downloaded: 100,
		}
		row := newTaskRowSignals(task, svc)
		row.refresh()
		if !row.showResumeSeeding.Get() || row.showStopSeeding.Get() {
			t.Fatalf("completed BT row should show resume seeding only: resume=%v stop=%v",
				row.showResumeSeeding.Get(), row.showStopSeeding.Get())
		}
		tt := ui.NewTester(func() { buildTaskRow(row) }, 900, 200)
		if err := tt.Click(locales.TaskRowActionResumeSeeding()); err != nil {
			t.Fatalf("点击恢复做种失败: %v", err)
		}
		if got := svc.resumeSeedingCalls(); len(got) != 1 || got[0] != "bt1" {
			t.Fatalf("ResumeSeeding 调用 = %v, want [bt1]", got)
		}
		if got, want := row.status.Get(), locales.TaskRowStatusSeeding(); got != want {
			t.Fatalf("点击后状态 = %q, want %q", got, want)
		}
		if !row.showStopSeeding.Get() || row.showResumeSeeding.Get() {
			t.Fatal("点击恢复做种后应显示停止做种按钮")
		}
	})

	t.Run("seeding_bt_shows_stop", func(t *testing.T) {
		svc := &rowActionSvc{}
		task := &api.Task{
			ID: "bt2", URL: "magnet:?xt=urn:btih:1111111111111111111111111111111111111111",
			Protocol: string(api.ProtoBT), SavePath: "/tmp/bt2", Status: api.StatusSeeding,
			TotalSize: 100, Downloaded: 100,
		}
		row := newTaskRowSignals(task, svc)
		row.refresh()
		if !row.showStopSeeding.Get() || row.showResumeSeeding.Get() {
			t.Fatalf("seeding BT row should show stop seeding only: resume=%v stop=%v",
				row.showResumeSeeding.Get(), row.showStopSeeding.Get())
		}
		tt := ui.NewTester(func() { buildTaskRow(row) }, 900, 200)
		if err := tt.Click(locales.TaskRowActionStopSeeding()); err != nil {
			t.Fatalf("点击停止做种失败: %v", err)
		}
		if got := svc.stopSeedingCalls(); len(got) != 1 || got[0] != "bt2" {
			t.Fatalf("StopSeeding 调用 = %v, want [bt2]", got)
		}
		if got, want := row.status.Get(), locales.TaskRowStatusCompleted(); got != want {
			t.Fatalf("点击后状态 = %q, want %q", got, want)
		}
		if !row.showResumeSeeding.Get() || row.showStopSeeding.Get() {
			t.Fatal("点击停止做种后应显示恢复做种按钮")
		}
	})
}

func TestTaskRowBTSeedingActionFailureRevertsOptimistic(t *testing.T) {
	old := globalWin
	t.Cleanup(func() { globalWin = old })
	globalWin = nil

	task := &api.Task{
		ID: "bt3", URL: "magnet:?xt=urn:btih:2222222222222222222222222222222222222222",
		Protocol: string(api.ProtoBT), SavePath: "/tmp/bt3", Status: api.StatusCompleted,
		TotalSize: 100, Downloaded: 100,
	}
	row := newTaskRowSignals(task, failingActionSvc{})
	row.refresh()
	row.resumeSeeding()
	if row.optimisticStatus != nil {
		t.Fatalf("恢复做种失败后仍保留乐观状态: %v", *row.optimisticStatus)
	}
	if got, want := row.status.Get(), locales.TaskRowStatusCompleted(); got != want {
		t.Fatalf("回滚后状态 = %q, want %q", got, want)
	}
	if !row.showResumeSeeding.Get() || row.showStopSeeding.Get() {
		t.Fatal("回滚后应重新显示恢复做种按钮")
	}
}

// TestTaskRowContextMenu_CopyLinkAndInfoHash 验证右键菜单提供复制链接与
// 复制 infohash，并且点击后写入剪贴板。
func TestTaskRowContextMenu_CopyLinkAndInfoHash(t *testing.T) {
	setTestLocale(t, "en")
	oldWrite := writeClipboardText
	var copied []string
	writeClipboardText = func(text string) { copied = append(copied, text) }
	t.Cleanup(func() { writeClipboardText = oldWrite })

	const magnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=demo"
	task := &api.Task{
		ID: "t1", URL: magnet, SavePath: "/tmp/demo",
		Status: api.StatusPaused, Protocol: "BT",
	}
	row := newTaskRowSignals(task, nopClient{})

	tt := ui.NewTester(func() { buildTaskRow(row) }, 900, 220)
	tt.Frame()
	if err := tt.RightClick("demo"); err != nil {
		t.Fatalf("right click row: %v", err)
	}
	labels := tt.Menu()
	hasLink, hasHash, hasExport, hasEdit := false, false, false, false
	for _, l := range labels {
		if l == locales.TaskRowActionCopyLink() {
			hasLink = true
		}
		if l == locales.TaskRowActionCopyInfoHash() {
			hasHash = true
		}
		if l == locales.TaskRowActionExportTorrent() {
			hasExport = true
		}
		if l == locales.TaskRowActionEdit() {
			hasEdit = true
		}
	}
	if !hasLink || !hasHash || !hasExport || !hasEdit {
		t.Fatalf("右键菜单缺少复制/导出/编辑项: %v", labels)
	}
	if err := tt.ChooseMenuItem(locales.TaskRowActionCopyLink()); err != nil {
		t.Fatalf("choose copy link: %v", err)
	}
	if len(copied) != 1 || copied[0] != magnet {
		t.Fatalf("copy link clipboard = %v, want [%s]", copied, magnet)
	}

	tt.Frame()
	if err := tt.RightClick("demo"); err != nil {
		t.Fatalf("right click row: %v", err)
	}
	if err := tt.ChooseMenuItem(locales.TaskRowActionCopyInfoHash()); err != nil {
		t.Fatalf("choose copy infohash: %v", err)
	}
	if len(copied) != 2 || copied[1] != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("copy infohash clipboard = %v", copied)
	}
}

// TestTaskRowContextMenu_SetPriority 验证右键菜单的「设置优先级」子菜单能切换
// 优先级并通知服务端，行的优先级标记随之刷新。
func TestTaskRowContextMenu_SetPriority(t *testing.T) {
	setTestLocale(t, "en")
	svc := &rowActionSvc{}
	task := &api.Task{
		ID: "t1", URL: "https://example.com/demo.bin", SavePath: "/tmp/demo",
		Status: api.StatusPaused, Priority: 0,
	}
	row := newTaskRowSignals(task, svc)

	tt := ui.NewTester(func() { buildTaskRow(row) }, 900, 220)
	tt.Frame()
	if err := tt.RightClick("demo"); err != nil {
		t.Fatalf("right click row: %v", err)
	}
	labels := tt.Menu()
	hasMenu := false
	for _, l := range labels {
		if l == locales.TaskRowActionSetPriority() {
			hasMenu = true
		}
	}
	if !hasMenu {
		t.Fatalf("右键菜单缺少设置优先级入口: %v", labels)
	}
	if err := tt.ChooseMenuItem(locales.TaskRowActionSetPriority(), locales.AddTaskPriorityUrgent()); err != nil {
		t.Fatalf("choose urgent priority: %v", err)
	}
	svc.mu.Lock()
	got := append([]int(nil), svc.priorities...)
	svc.mu.Unlock()
	if len(got) != 1 || got[0] != 2 {
		t.Fatalf("SetPriority 调用 = %v, want [2]", got)
	}
	if row.task.Priority != 2 {
		t.Fatalf("本地任务优先级 = %d, want 2", row.task.Priority)
	}
	if got := row.priority.Get(); got != locales.AddTaskPriorityUrgent() {
		t.Fatalf("行优先级标记 = %q, want %q", got, locales.AddTaskPriorityUrgent())
	}
}

// TestTaskRowSetPriorityRollsBackOnFailure 验证设置优先级失败时本地快照与
// 标记回滚到原值。
func TestTaskRowSetPriorityRollsBackOnFailure(t *testing.T) {
	setTestLocale(t, "en")
	task := &api.Task{
		ID: "t1", URL: "https://example.com/demo.bin", SavePath: "/tmp/demo",
		Status: api.StatusPaused, Priority: 0,
	}
	row := newTaskRowSignals(task, failingPrioritySvc{})
	row.setPriority(2)
	if row.task.Priority != 0 {
		t.Fatalf("失败后本地优先级 = %d, want 0", row.task.Priority)
	}
	if got := row.priority.Get(); got != "" {
		t.Fatalf("失败后优先级标记 = %q, want 空", got)
	}
}

// TestTaskRowContextMenu_ExportTorrentOnlyForBT 验证只有 BT 任务右键菜单
// 提供导出 .torrent。
func TestTaskRowContextMenu_ExportTorrentOnlyForBT(t *testing.T) {
	setTestLocale(t, "en")
	task := &api.Task{
		ID: "http1", URL: "https://example.com/demo.bin", SavePath: "/tmp/demo",
		Status: api.StatusPaused, Protocol: "https",
	}
	row := newTaskRowSignals(task, nopClient{})
	tt := ui.NewTester(func() { buildTaskRow(row) }, 900, 220)
	tt.Frame()
	if err := tt.RightClick("demo"); err != nil {
		t.Fatalf("right click row: %v", err)
	}
	for _, l := range tt.Menu() {
		if l == locales.TaskRowActionExportTorrent() {
			t.Fatalf("HTTP 任务菜单不应出现导出 .torrent: %v", tt.Menu())
		}
	}
}

// TestExportTorrentWritesFile 验证导出会取回种子字节、按默认路径弹出保存
// 对话框、自动补 .torrent 后缀并写入内容。
func TestExportTorrentWritesFile(t *testing.T) {
	setTestLocale(t, "en")
	dir := t.TempDir()
	seedDir := filepath.Join(dir, "seed-dir")
	if err := os.MkdirAll(seedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "exported")
	var gotOpts mygo.SaveDialogOptions
	oldSave := saveFileDialog
	saveFileDialog = func(opts mygo.SaveDialogOptions) (string, error) {
		gotOpts = opts
		return target, nil
	}
	t.Cleanup(func() { saveFileDialog = oldSave })

	want := []byte{0x00, 0x01, 0xfe, 0xff, 't', 'o', 'r'}
	svc := &exportSvc{data: want}
	task := &api.Task{
		ID: "bt1", URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		SavePath: seedDir, Status: api.StatusCompleted, Protocol: "bt",
	}
	if err := exportTorrent(task, svc, nil); err != nil {
		t.Fatalf("exportTorrent: %v", err)
	}
	if svc.id != "bt1" {
		t.Fatalf("ExportTorrent 任务 id = %q, want bt1", svc.id)
	}
	if gotOpts.DefaultPath != filepath.Join(seedDir, "seed-dir.torrent") {
		t.Fatalf("保存对话框默认路径 = %q, want %q", gotOpts.DefaultPath, filepath.Join(seedDir, "seed-dir.torrent"))
	}
	if gotOpts.Title != locales.TaskRowActionExportTorrent() || len(gotOpts.Filters) == 0 {
		t.Fatalf("保存对话框选项不对: %+v", gotOpts)
	}
	got, err := os.ReadFile(target + ".torrent")
	if err != nil {
		t.Fatalf("读取导出的 .torrent: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("导出内容 = %v, want %v", got, want)
	}
}

// TestExportTorrentCancelAndErrors 验证取消保存不写文件，RPC 错误原样返回。
func TestExportTorrentCancelAndErrors(t *testing.T) {
	oldSave := saveFileDialog
	t.Cleanup(func() { saveFileDialog = oldSave })
	saved := false
	saveFileDialog = func(mygo.SaveDialogOptions) (string, error) {
		saved = true
		return "", nil
	}
	task := &api.Task{ID: "bt1", SavePath: "/tmp/seed", Protocol: "bt"}
	if err := exportTorrent(task, &exportSvc{data: []byte("x")}, nil); err != nil {
		t.Fatalf("取消保存不应报错: %v", err)
	}
	if !saved {
		t.Fatal("取消保存前应先弹出保存对话框")
	}

	saveFileDialog = func(mygo.SaveDialogOptions) (string, error) {
		t.Fatal("RPC 失败时不应弹出保存对话框")
		return "", nil
	}
	boom := errors.New("export failed: boom")
	if err := exportTorrent(task, &exportSvc{err: boom}, nil); !errors.Is(err, boom) {
		t.Fatalf("exportTorrent error = %v, want %v", err, boom)
	}
}

func TestTaskRowRedownloadCompleted(t *testing.T) {
	setTestLocale(t, "en")
	oldWin := globalWin
	t.Cleanup(func() { globalWin = oldWin })
	globalWin = nil

	svc := &rowActionSvc{}
	task := &api.Task{
		ID: "done1", URL: "https://example.com/done.bin", SavePath: "/tmp/done.bin",
		Status: api.StatusCompleted, TotalSize: 100, Downloaded: 100,
	}
	row := newTaskRowSignals(task, svc)
	row.refresh()
	if !row.showRedownload.Get() {
		t.Fatal("已完成任务应显示重新下载按钮")
	}
	if row.showStart.Get() {
		t.Fatal("重新下载不应复用普通开始按钮")
	}

	tt := ui.NewTester(func() { buildTaskRow(row) }, 900, 200)
	if err := tt.Click(locales.TaskRowActionRedownload()); err != nil {
		t.Fatalf("点击重新下载失败: %v", err)
	}
	if got := svc.resetCalls(); len(got) != 1 || got[0] != "done1" {
		t.Fatalf("ResetTask 调用 = %v, want [done1]", got)
	}
	if got := svc.startCalls(); len(got) != 1 || got[0] != "done1" {
		t.Fatalf("Start 调用 = %v, want [done1]", got)
	}
	if row.optimisticStatus == nil || *row.optimisticStatus != api.StatusPending {
		t.Fatalf("重新下载后应切到等待中: %v", row.optimisticStatus)
	}

	failRow := newTaskRowSignals(task, failingActionSvc{})
	failRow.refresh()
	failRow.redownload()
	if failRow.optimisticStatus != nil {
		t.Fatalf("重新下载失败后仍保留乐观状态: %v", failRow.optimisticStatus)
	}
	if got, want := failRow.status.Get(), locales.TaskRowStatusCompleted(); got != want {
		t.Fatalf("失败后状态 = %q, want %q", got, want)
	}
}
