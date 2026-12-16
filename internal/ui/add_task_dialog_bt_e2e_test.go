// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 注意：本文件是测试代码，为了构造「有任务、有设置」的初始状态而 import
// 了 internal/store（以及 internal/scheduler / internal/appservice 之一）。
// 这是**仅测试用**的例外：internal/ui 的非测试代码必须只依赖契约层
// （internal/api + internal/rpc + internal/urlkind），不得 import 业务侧包。
// 见 internal/ui/boundary_test.go 与 Task 10 的 G4/G9 说明。
//
// Fyne → mygo 迁移时本文件被重写：
//
//   - 保留：磁力链接在对话框里的目录语义——保存路径推导成
//     <默认目录>/<dn>、保存路径字段切换成「保存目录」、显示 BT 提示、
//     提交后以 BT 协议落库；以及「磁力链接没有体积预览」。
//   - 改写：原先靠 test.NewApp() + DFS 遍历 widget.Label/widget.Entry 的
//     断言，改成 mygo 无头测试器：标签用 tt.HasText 看，提交点真实按钮，
//     断言 rpc.Client 收到的 AddTaskInput（协议、URL、保存路径）。
//   - 删除：直接在 store 里查 Task 的断言。UI 侧只对契约调用负责，任务落库
//     与状态流转属于业务侧；协议标记在这里通过 AddTaskInput.Protocol 断言。

package ui

import (
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

const testMagnetURL = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Ubuntu%2024.04"

// TestAddTaskDialog_MagnetUsesDirectoryDefaults 验证磁力链接的预填：保存
// 路径是 <默认目录>/<dn>，字段切到目录语义并显示 BT 提示。
//
// 这个用例不需要网络：磁力链接的体积预览按「未知」处理（sizeText 为空）。
func TestAddTaskDialog_MagnetUsesDirectoryDefaults(t *testing.T) {
	saveDir := t.TempDir()
	// 全零设置的 BT 开关是「未配置」状态，这里给一份与首启默认一致的配置。
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		BTDHT:          true,
		BTPEX:          true,
	})

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: testMagnetURL})

	wantSave := filepath.Join(saveDir, "Ubuntu 24.04")
	if got := f.savePath.Peek(); got != wantSave {
		t.Fatalf("save path = %q, want %q", got, wantSave)
	}
	if !f.isDir.Peek() {
		t.Error("磁力链接的保存路径应为目录语义")
	}
	if !f.btHint.Peek() {
		t.Error("磁力链接应显示 BT 提示")
	}
	if got := f.sizeText.Peek(); got != "" {
		t.Errorf("磁力链接的 sizeText = %q, want 空（没有体积可预览）", got)
	}
}

// TestAddTaskDialog_BittorrentLabelsAndSubmit 验证 BT 对话框的文案与提交：
// 标签是「保存目录」+ BT 提示（没有「保存路径」，「MB/GB」字样也不出现），
// 点「开始下载」后 UI 以 BT 协议、磁力链接与目录路径发出 AddTask。
func TestAddTaskDialog_BittorrentLabelsAndSubmit(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		BTDHT:          true,
		BTPEX:          true,
	})

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: testMagnetURL})
	tt := ui.NewTester(f.view, 640, 480)

	// 用精确匹配：BT 提示里也含「保存路径」字样，HasText 是子串匹配。
	if !tt.HasExactText(locales.AddTaskSaveDirLabel()) {
		t.Errorf("保存路径标签没有切换成「保存目录」; texts = %q", tt.Texts())
	}
	if tt.HasExactText(locales.AddTaskSavePathLabel()) {
		t.Errorf("BT 任务仍显示「保存路径」标签; texts = %q", tt.Texts())
	}
	if !tt.HasText(locales.AddTaskBtHint()) {
		t.Errorf("BT 提示没有显示; texts = %q", tt.Texts())
	}
	// 磁力链接没有体积可预览：不应该出现大小文本。
	if tt.HasText("GB") || tt.HasText("MB") {
		t.Errorf("磁力链接出现了体积预览; texts = %q", tt.Texts())
	}

	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click 开始下载: %v", err)
	}

	adds, starts := svc.recorded()
	if len(adds) != 1 || len(starts) != 1 {
		t.Fatalf("AddTask/Start = %d/%d 次, want 1/1", len(adds), len(starts))
	}
	if adds[0].URL != testMagnetURL {
		t.Errorf("URL = %q, want 磁力链接", adds[0].URL)
	}
	if want := filepath.Join(saveDir, "Ubuntu 24.04"); adds[0].SavePath != want {
		t.Errorf("SavePath = %q, want %q", adds[0].SavePath, want)
	}
	if got := string(adds[0].Protocol); got != "BT" {
		t.Errorf("Protocol = %q, want BT", got)
	}
}

// TestAddTaskDialog_SwitchesBetweenFileAndDirectorySemantics 验证 URL 形态
// 变化时保存路径语义跟着切换：普通链接→文件（「保存路径」），磁力→目录
// （「保存目录」+ BT 提示），且保存路径按新 URL 重新推导。
func TestAddTaskDialog_SwitchesBetweenFileAndDirectorySemantics(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
	})

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{})
	tt := ui.NewTester(f.view, 640, 480)

	// 先输入普通链接：文件语义。
	f.url.Set("https://example.com/files/plain.bin")
	tt.Frame()
	tt.Frame()

	if f.isDir.Peek() || f.btHint.Peek() {
		t.Errorf("普通链接 isDir=%v btHint=%v, want false/false", f.isDir.Peek(), f.btHint.Peek())
	}
	if got, want := f.savePath.Peek(), filepath.Join(saveDir, "plain.bin"); got != want {
		t.Fatalf("save path = %q, want %q", got, want)
	}
	if !tt.HasExactText(locales.AddTaskSavePathLabel()) {
		t.Errorf("普通链接应显示「保存路径」; texts = %q", tt.Texts())
	}

	// 再换成磁力链接：目录语义 + BT 提示。
	f.url.Set(testMagnetURL)
	tt.Frame()
	tt.Frame()

	if !f.isDir.Peek() || !f.btHint.Peek() {
		t.Errorf("磁力链接 isDir=%v btHint=%v, want true/true", f.isDir.Peek(), f.btHint.Peek())
	}
	if got, want := f.savePath.Peek(), filepath.Join(saveDir, "Ubuntu 24.04"); got != want {
		t.Fatalf("save path = %q, want %q", got, want)
	}
	if !tt.HasExactText(locales.AddTaskSaveDirLabel()) || !tt.HasText(locales.AddTaskBtHint()) {
		t.Errorf("磁力链接应显示「保存目录」与 BT 提示; texts = %q", tt.Texts())
	}
}

// TestAddTaskDialog_BTAdvancedOptions 验证 BT 的顺序下载与选择性下载字段：
// 显示在对话框里，提交时透传给 AddTask；非 BT 链接即使字段有残留也不会提交。
func TestAddTaskDialog_BTAdvancedOptions(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		BTDHT:          true,
		BTPEX:          true,
	})

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: testMagnetURL})
	tt := ui.NewTester(f.view, 800, 700)
	tt.Frame()

	if !tt.HasText(locales.AddTaskBtSequentialCheck()) {
		t.Errorf("顺序下载复选框未显示; texts = %q", tt.Texts())
	}
	if !tt.HasText(locales.AddTaskBtFilesLabel()) {
		t.Errorf("选择性下载字段未显示; texts = %q", tt.Texts())
	}

	f.btSequential.Set(true)
	// 支持换行/逗号/分号分隔，并去重去空。
	f.btFiles.Set("docs/a.bin, docs/b.bin\ndocs/a.bin;")
	tt.Frame()
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click 开始下载: %v", err)
	}
	adds, _ := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask 次数 = %d, want 1", len(adds))
	}
	if !adds[0].BTSequential {
		t.Error("BTSequential 未透传给 AddTask")
	}
	want := []string{"docs/a.bin", "docs/b.bin"}
	if len(adds[0].BTFiles) != len(want) || adds[0].BTFiles[0] != want[0] || adds[0].BTFiles[1] != want[1] {
		t.Errorf("BTFiles = %v, want %v", adds[0].BTFiles, want)
	}

	// 换成普通链接：BT 字段隐藏，残留值不得提交。
	svc2 := &addTaskTestSvc{}
	f2 := newAddTaskTestForm(t, svc2, addTaskPreset{})
	tt2 := ui.NewTester(f2.view, 800, 700)
	f2.url.Set("https://example.com/plain.bin")
	tt2.Frame()
	tt2.Frame()
	f2.btSequential.Set(true)
	f2.btFiles.Set("docs/a.bin")
	tt2.Frame()
	if tt2.HasText(locales.AddTaskBtSequentialCheck()) {
		t.Errorf("普通链接不应显示 BT 顺序下载选项; texts = %q", tt2.Texts())
	}
	if err := tt2.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click 开始下载: %v", err)
	}
	adds2, _ := svc2.recorded()
	if len(adds2) != 1 {
		t.Fatalf("AddTask 次数 = %d, want 1", len(adds2))
	}
	if adds2[0].BTSequential || len(adds2[0].BTFiles) != 0 {
		t.Errorf("普通链接提交了 BT 选项: seq=%v files=%v", adds2[0].BTSequential, adds2[0].BTFiles)
	}
}

func TestParseBTFiles(t *testing.T) {
	raw := " docs/a.bin\n\ndocs/b.bin, docs/a.bin;docs\\c.bin\t"
	got := parseBTFiles(raw)
	want := []string{"docs/a.bin", "docs/b.bin", "docs\\c.bin"}
	if len(got) != len(want) {
		t.Fatalf("parseBTFiles = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("parseBTFiles[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if len(parseBTFiles("  \n ;, ")) != 0 {
		t.Error("blank input should parse to empty")
	}
}
