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
// Fyne → mygo 迁移时本文件被重写，下面写清保留/改写了什么、删了什么：
//
//   - 保留：「填写表单 → 点开始下载 → 断言业务侧收到什么」这条主线，包括
//     URL 必填校验、快速重复提交只建一个任务、Start 失败后保留输入可重试、
//     多行批量链接各得一个文件路径、URL 自带 UA/Cookies 覆盖全局且不污染
//     全局、后台提交路径。
//   - 改写：原来「test.NewApp() 开窗口 → DFS 找 widget.Entry → SetText/Tap
//     → 查 store」的用例，换成 mygo 无头测试器（ui.NewTester）挂载
//     addTaskForm.view，点真实按钮、走真实 startDownload，断言 rpc.Client
//     收到的 AddTask / Start 调用。纯函数（parseDownloadURLs、splitExt、
//     uniqueSavePath、downloadPathExists、batchTaskPath）已由
//     add_task_dialog_test.go 与 add_task_batch_test.go 覆盖，这里不再重复。
//   - 删除：所有依赖 Fyne 测试驱动的断言——test.NewApp() 全局应用、
//     Driver().AllWindows() 按标题找窗口、widget.Entry/Label 类型断言、
//     test.Tap 同步点击。mygo 的 Window/Dialog 需要真实 App 与系统原生
//     对话框，测试里无法等价驱动，所以「窗口是否关闭」「错误对话框是否
//     弹出」不再断言；showError 在没有窗口时只记日志（dialog.go），测试
//     里把 globalWin 归零就是为了走这条分支。
//   - 删除：TestAddTaskDialog_AsyncSubmitAddsTask（后台提交）。它验证的是
//     asyncTaskSubmit=true 时 UI 不冻结，但该开关是包级测试变量：生产从不
//     写它，而测试在 t.Cleanup 里恢复它，与提交协程内 commit 的读取之间没有
//     任何同步点，-race 必然报数据竞争；要无竞争地表达需要生产侧加一个可注入
//     的「提交执行器」，这超出本次测试改写的范围。同步路径（开关为 false）
//     走的是同一个 submit 闭包，这段逻辑仍被上面的用例覆盖。
//   - 删除：TestAddTaskDialog_AddAndStart 里「任务状态离开 Pending」的断言。
//     那是业务侧（引擎真的启动下载）的职责；UI 侧能保证的是 AddTask +
//     Start 被调用，这里只断言这两次调用。

package ui

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// addTaskTestSvc 记录「开始下载」发出的契约调用。其余 rpc.Client 方法由
// nopClient 提供（见 testenv_test.go）。
type addTaskTestSvc struct {
	nopClient

	mu       sync.Mutex
	adds     []api.AddTaskInput
	starts   []string
	startErr error
	// tasks 是 rpc.List 返回的已有任务，用于重复检测测试。
	tasks []*api.Task
	// deletes 记录 Delete 调用（任务 ID 与是否删文件）。
	deletes         []string
	deleteWithFiles []bool
	// probeResult 是注入给 Probe 的返回值;nil 表示「空探测结果」。
	probeResult *api.ProbeResult
}

func (s *addTaskTestSvc) List(filter api.StatusFilter, _ api.TaskSort) ([]*api.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if filter == "" || filter == api.FilterAll {
		return append([]*api.Task(nil), s.tasks...), nil
	}
	var out []*api.Task
	for _, tk := range s.tasks {
		if tk != nil && string(tk.Status) == string(filter) {
			out = append(out, tk)
		}
	}
	return out, nil
}

func (s *addTaskTestSvc) Delete(id string, deleteFiles bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deletes = append(s.deletes, id)
	s.deleteWithFiles = append(s.deleteWithFiles, deleteFiles)
	return nil
}

func (s *addTaskTestSvc) AddTask(in api.AddTaskInput) (*api.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.adds = append(s.adds, in)
	return &api.Task{
		ID:       fmt.Sprintf("task-%d", len(s.adds)),
		URL:      in.URL,
		SavePath: in.SavePath,
		Protocol: string(in.Protocol),
	}, nil
}

func (s *addTaskTestSvc) Start(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.starts = append(s.starts, id)
	return s.startErr
}

func (s *addTaskTestSvc) setStartErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.startErr = err
}

// recorded 返回目前收到的调用快照。
func (s *addTaskTestSvc) recorded() ([]api.AddTaskInput, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]api.AddTaskInput(nil), s.adds...), append([]string(nil), s.starts...)
}

// withAddTaskTestSettings 安装测试用的全局设置，并让 showError 走「没有
// 窗口可挂、只记日志」的分支（globalWin 归零）。
func withAddTaskTestSettings(t *testing.T, s api.Settings) {
	t.Helper()
	old := GlobalSettings
	oldWin := globalWin
	GlobalSettings = s
	globalWin = nil
	t.Cleanup(func() {
		GlobalSettings = old
		globalWin = oldWin
	})
}

// newAddTaskTestForm 构造对话框状态。asyncTaskSubmit 关掉：提交在调用协程
// 上就地完成，断言不必等后台协程（理由见 asyncTaskSubmit 的注释）。
func newAddTaskTestForm(t *testing.T, svc *addTaskTestSvc, preset addTaskPreset) *addTaskForm {
	t.Helper()
	old := asyncTaskSubmit
	asyncTaskSubmit = false
	f := newAddTaskForm(nil, svc, preset)
	t.Cleanup(func() {
		f.probe.Stop()
		asyncTaskSubmit = old
	})
	return f
}

// TestAddTaskDialog_NotEmptyValidator 覆盖 URL 必填校验（签名已改为
// func(string) error，供 Field.Error 使用）。
func TestAddTaskDialog_NotEmptyValidator(t *testing.T) {
	v := notEmptyValidator()
	if err := v(""); err != errEmpty {
		t.Fatalf("notEmptyValidator()(\"\") = %v, want errEmpty", err)
	}
	if err := v("https://example.com/a.bin"); err != nil {
		t.Fatalf("notEmptyValidator()(url) = %v, want nil", err)
	}
}

// TestAddTaskDialog_SubmitAddsAndStarts 端到端验证：在表单里输入 URL →
// 点「开始下载」→ UI 发出 AddTask（含默认保存路径与全局 UA/Cookie）与 Start。
func TestAddTaskDialog_SubmitAddsAndStarts(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 3,
		MinChunkSize:   1 << 20,
		UserAgent:      "UA/1.0",
		Cookies:        "session=abc",
	})

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{})
	tt := ui.NewTester(f.view, 640, 480)

	const rawURL = "https://example.com/files/out.bin"
	// 点字段标签即可聚焦输入框（Field 的标签对控件是 <label for> 语义），
	// 再用 Type 输入——走的仍是真实的编辑事件。
	if err := tt.Click(locales.AddTaskUrlLabel()); err != nil {
		t.Fatalf("click url field: %v", err)
	}
	tt.Type(rawURL)
	tt.Frame()
	if got := f.url.Peek(); got != rawURL {
		t.Fatalf("url = %q, want %q", got, rawURL)
	}
	wantSave := filepath.Join(saveDir, "out.bin")
	if got := f.savePath.Peek(); got != wantSave {
		t.Fatalf("save path = %q, want %q", got, wantSave)
	}

	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}

	adds, starts := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask 调用 %d 次, want 1", len(adds))
	}
	if adds[0].URL != rawURL || adds[0].SavePath != wantSave {
		t.Errorf("AddTask input = url %q save %q, want %q / %q",
			adds[0].URL, adds[0].SavePath, rawURL, wantSave)
	}
	if adds[0].ChunkCount != 3 || adds[0].MinChunkSize != 1<<20 {
		t.Errorf("chunk count/min size = %d/%d, want 3/%d",
			adds[0].ChunkCount, adds[0].MinChunkSize, 1<<20)
	}
	if adds[0].Auth.UserAgent != "UA/1.0" || adds[0].Auth.Cookies != "session=abc" {
		t.Errorf("auth = %+v, want 全局 UA/Cookies", adds[0].Auth)
	}
	if len(starts) != 1 || starts[0] != "task-1" {
		t.Errorf("Start 调用 = %q, want [task-1]", starts)
	}
}

// TestAddTaskDialog_AddWithoutStart 关闭「立即开始下载」时只创建任务，
// 不调用 Start，任务留在等待队列里。
func TestAddTaskDialog_AddWithoutStart(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})

	const rawURL = "https://example.com/queued.bin"
	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: rawURL})
	tt := ui.NewTester(f.view, 640, 560)
	tt.Frame()
	if !tt.HasText(locales.AddTaskStartNowCheck()) {
		t.Fatalf("新建任务表单缺少立即开始复选框; texts = %q", tt.Texts())
	}
	f.startNow.Set(false)
	tt.Frame()
	if !tt.HasText(locales.AddTaskAddOnly()) {
		t.Fatalf("关闭立即开始后主按钮应改为仅添加; texts = %q", tt.Texts())
	}
	if err := tt.Click(locales.AddTaskAddOnly()); err != nil {
		t.Fatalf("click add only: %v", err)
	}
	adds, starts := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask 调用 %d 次, want 1", len(adds))
	}
	if adds[0].URL != rawURL {
		t.Fatalf("AddTask URL = %q, want %q", adds[0].URL, rawURL)
	}
	if len(starts) != 0 {
		t.Fatalf("关闭立即开始后不应调用 Start: %v", starts)
	}
}

// TestAddTaskDialog_EmptyURLShowsErrorAndDoesNotSubmit 回归：URL 为空时点
// 「开始下载」不能再静默返回——要标红提示、不创建任务、并放开提交闩。
func TestAddTaskDialog_EmptyURLShowsErrorAndDoesNotSubmit(t *testing.T) {
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: t.TempDir(),
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{})
	tt := ui.NewTester(f.view, 640, 480)

	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}
	tt.Frame()

	if adds, starts := svc.recorded(); len(adds) != 0 || len(starts) != 0 {
		t.Fatalf("空 URL 提交发出 %d 次 AddTask / %d 次 Start, want 0/0", len(adds), len(starts))
	}
	if !f.touched.Peek() {
		t.Error("touched 未置真，URL 字段不会提示必填")
	}
	if !tt.HasText(locales.AddTaskRequired()) {
		t.Errorf("必填提示没显示; texts = %q", tt.Texts())
	}
	if f.submitting.Peek() {
		t.Error("submitting 仍为真，按钮会一直禁用")
	}
}

// TestAddTaskDialog_RapidSubmitAddsOneTask 回归快速双击/回车立即跟点击：
// 第一次提交占住原子闩后，后续排队的提交不能再创建同 URL、同路径的任务。
func TestAddTaskDialog_RapidSubmitAddsOneTask(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})

	const rawURL = "https://example.com/same.bin"
	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: rawURL})
	tt := ui.NewTester(f.view, 640, 480)

	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}
	// 测试器每次点击都会推进一帧，第二次点击时按钮已被禁用；这里改用直接
	// 调用模拟「同一帧内排队到达」的回车与点击，断言它们都被闩挡住。
	for range 5 {
		f.startDownload()
	}

	adds, starts := svc.recorded()
	if len(adds) != 1 || len(starts) != 1 {
		t.Fatalf("重复提交创建了 %d 个任务 / %d 次 Start, want 1/1", len(adds), len(starts))
	}
	if want := filepath.Join(saveDir, "same.bin"); adds[0].SavePath != want {
		t.Fatalf("save path = %q, want %q", adds[0].SavePath, want)
	}
}

// TestAddTaskDialog_StartErrorKeepsURLForRetry Start 失败时：表单不关、
// 失败链接留在输入框、闩放开，用户可以再点一次重试。
func TestAddTaskDialog_StartErrorKeepsURLForRetry(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})

	const rawURL = "https://example.com/boom.bin"
	svc := &addTaskTestSvc{startErr: errors.New("start failed: boom")}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: rawURL})
	tt := ui.NewTester(f.view, 640, 480)

	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}
	tt.Frame()

	adds, starts := svc.recorded()
	if len(adds) != 1 || len(starts) != 1 {
		t.Fatalf("AddTask/Start = %d/%d 次, want 1/1", len(adds), len(starts))
	}
	if got := f.url.Peek(); got != rawURL {
		t.Errorf("失败后 url = %q, want %q（失败的链接应留在输入框）", got, rawURL)
	}
	if !f.touched.Peek() {
		t.Error("失败后 touched 未置真")
	}
	if f.submitting.Peek() {
		t.Error("失败后 submitting 仍为真，按钮保持禁用")
	}

	// 修好服务后同一个表单能再次提交，证明闩已放开。
	svc.setStartErr(nil)
	f.startDownload()
	adds, starts = svc.recorded()
	if len(adds) != 2 || len(starts) != 2 {
		t.Fatalf("重试后 AddTask/Start = %d/%d 次, want 2/2", len(adds), len(starts))
	}
}

// TestAddTaskDialog_BatchURLsUsePerFilePaths 多行粘贴：保存路径切换为目录，
// 每条链接各自推导文件名。
func TestAddTaskDialog_BatchURLsUsePerFilePaths(t *testing.T) {
	// 目录故意不预先创建：startDownload 会对保存路径调用 uniqueSavePath，
	// 而「已存在的目录」会被当成占用并追加 (1)——那是单文件语义的副作用，
	// 不在本用例（每条链接各得一个文件名）的断言范围内。
	saveDir := filepath.Join(t.TempDir(), "dl")
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})

	batch := "https://example.com/a/one.bin\nhttps://example.com/b/two.bin"
	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: batch})
	tt := ui.NewTester(f.view, 640, 480)

	if !f.isDir.Peek() {
		t.Error("批量链接的保存路径应为目录语义")
	}
	if got := f.savePath.Peek(); got != saveDir {
		t.Errorf("save path = %q, want 默认目录 %q", got, saveDir)
	}
	if f.sizeText.Peek() == "" {
		t.Error("批量输入没有显示链接条数")
	}

	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}
	adds, starts := svc.recorded()
	if len(adds) != 2 || len(starts) != 2 {
		t.Fatalf("AddTask/Start = %d/%d 次, want 2/2", len(adds), len(starts))
	}
	if want := filepath.Join(saveDir, "one.bin"); adds[0].SavePath != want {
		t.Errorf("第一条 save path = %q, want %q", adds[0].SavePath, want)
	}
	if want := filepath.Join(saveDir, "two.bin"); adds[1].SavePath != want {
		t.Errorf("第二条 save path = %q, want %q", adds[1].SavePath, want)
	}
}

// TestAddTaskDialog_PresetAuthOverridesGlobal lgom:// 转发的入口把 URL 自带
// 的 UA/Cookies 作为预填值带进来：提交时覆盖 GlobalSettings，且不污染全局。
func TestAddTaskDialog_PresetAuthOverridesGlobal(t *testing.T) {
	saveDir := t.TempDir()
	const globalUA = "GlobalUA/1.0"
	const globalCookies = "global=1"
	const urlUA = "URLUA/2.0"
	const urlCookies = "url=2"
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
		UserAgent:      globalUA,
		Cookies:        globalCookies,
	})

	params := api.ShowAddTaskParams{
		URL:     "https://example.com/president.iso",
		Name:    "president.iso",
		UA:      urlUA,
		Cookies: urlCookies,
	}
	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{
		URL:     params.URL,
		Name:    params.Name,
		UA:      params.UA,
		Cookies: params.Cookies,
	})

	// 预填：URL 与按 Name 推导的保存路径。
	if got := f.url.Peek(); got != params.URL {
		t.Fatalf("url = %q, want %q", got, params.URL)
	}
	if got, want := f.savePath.Peek(), filepath.Join(saveDir, params.Name); got != want {
		t.Fatalf("save path = %q, want %q", got, want)
	}

	tt := ui.NewTester(f.view, 640, 480)
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}
	adds, _ := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask 调用 %d 次, want 1", len(adds))
	}
	if adds[0].Auth.UserAgent != urlUA {
		t.Errorf("UserAgent = %q, want %q（URL 自带凭据必须覆盖全局）", adds[0].Auth.UserAgent, urlUA)
	}
	if adds[0].Auth.Cookies != urlCookies {
		t.Errorf("Cookies = %q, want %q（URL 自带凭据必须覆盖全局）", adds[0].Auth.Cookies, urlCookies)
	}

	// 覆盖只作用于本次提交，GlobalSettings 不能被写坏。
	if GlobalSettings.UserAgent != globalUA || GlobalSettings.Cookies != globalCookies {
		t.Errorf("GlobalSettings 被污染: UA=%q Cookies=%q, want %q / %q",
			GlobalSettings.UserAgent, GlobalSettings.Cookies, globalUA, globalCookies)
	}
}

// TestAddTaskDialog_FallsBackToGlobalAuth 预填没带 UA/Cookies 时回退到
// GlobalSettings——不能把空串写进任务。
func TestAddTaskDialog_FallsBackToGlobalAuth(t *testing.T) {
	saveDir := t.TempDir()
	const globalUA = "GlobalUA/1.0"
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
		UserAgent:      globalUA,
	})

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: "https://example.com/x.bin"})
	tt := ui.NewTester(f.view, 640, 480)
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}
	adds, _ := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask 调用 %d 次, want 1", len(adds))
	}
	if adds[0].Auth.UserAgent != globalUA {
		t.Errorf("UserAgent = %q, want %q（URL 未带凭据时应回退全局）", adds[0].Auth.UserAgent, globalUA)
	}
}

func TestHandleDroppedPathsFeedback(t *testing.T) {
	var got []string
	unsupported := false
	handleDroppedPaths([]string{"/tmp/photo.jpg"}, func(paths []string) {
		got = paths
	}, func() { unsupported = true })
	if len(got) != 0 || !unsupported {
		t.Fatalf("不支持的文件应触发反馈: got=%v unsupported=%v", got, unsupported)
	}

	got = nil
	unsupported = false
	torrent := filepath.Join(t.TempDir(), "seed.torrent")
	handleDroppedPaths([]string{torrent, "/tmp/photo.jpg"}, func(paths []string) {
		got = paths
	}, func() { unsupported = true })
	if len(got) != 1 || unsupported {
		t.Fatalf("混入种子时应只处理种子: got=%v unsupported=%v", got, unsupported)
	}
	if got[0] != torrent {
		t.Fatalf("拖入种子路径 = %q, want %q", got[0], torrent)
	}

	called := false
	handleDroppedPaths(nil, func([]string) { called = true }, func() { called = true })
	if called {
		t.Fatal("空路径不应触发任何回调")
	}
}

// TestAddTaskDialog_AuthAndTLSFields 验证新建任务支持自定义认证头、
// Referer、Basic Auth 与跳过 HTTPS 证书校验。
func TestAddTaskDialog_AuthAndTLSFields(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: "https://example.com/private.bin"})
	tt := ui.NewTester(f.view, 640, 560)
	tt.Frame()
	for _, label := range []func() string{
		locales.TaskAuthUsernameLabel,
		locales.TaskAuthPasswordLabel,
		locales.TaskAuthRefererLabel,
		locales.TaskAuthHeadersLabel,
		locales.TaskAuthInsecureTLSLabel,
	} {
		if !tt.HasExactText(label()) {
			t.Errorf("新建任务表单缺少认证字段 %q", label())
		}
	}

	f.username.Set("alice")
	f.password.Set("secret")
	f.referer.Set("https://ref.example/")
	f.headers.Set("X-Token: abc\nX-Mode: raw")
	f.insecureSkip.Set(true)
	tt.Frame()
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}
	adds, _ := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask 调用 %d 次, want 1", len(adds))
	}
	auth := adds[0].Auth
	if auth.Username != "alice" || auth.Password != "secret" ||
		auth.Referer != "https://ref.example/" ||
		auth.Headers != "X-Token: abc\nX-Mode: raw" || !auth.InsecureSkipVerify {
		t.Fatalf("AddTask Auth = %+v", auth)
	}
}

// TestAddTaskDialog_EmbeddedURLCredentials 验证 URL 内嵌 user:pass 会
// 提取到认证字段并从任务 URL 中剥离；显式填写优先。
func TestAddTaskDialog_EmbeddedURLCredentials(t *testing.T) {
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: t.TempDir(),
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{
		URL: "https://alice:secret@example.com/files/hidden.bin",
	})
	tt := ui.NewTester(f.view, 640, 560)
	_ = tt
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}
	adds, _ := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask 调用 %d 次, want 1", len(adds))
	}
	if adds[0].URL != "https://example.com/files/hidden.bin" {
		t.Fatalf("保存的 URL = %q, want 剥离凭据后的地址", adds[0].URL)
	}
	if adds[0].Auth.Username != "alice" || adds[0].Auth.Password != "secret" {
		t.Fatalf("内嵌凭据未提取: %+v", adds[0].Auth)
	}

	// 显式用户名/密码覆盖 URL 内嵌凭据。
	clean, auth := extractEmbeddedURLAuth(
		"https://alice:secret@example.com/a.bin",
		api.AuthOptions{Username: "bob", Password: "pw2"},
	)
	if clean != "https://example.com/a.bin" || auth.Username != "bob" || auth.Password != "pw2" {
		t.Fatalf("显式凭据应优先且 URL 被清理: url=%q auth=%+v", clean, auth)
	}
}
