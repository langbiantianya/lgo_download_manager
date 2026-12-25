// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package configcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/settings"
)

// fakeTUIHandler 模拟任务管理、设置与远程服务 RPC，供 TUI 测试驱动。
type fakeTUIHandler struct {
	mu            sync.Mutex
	settings      api.Settings
	tasks         map[string]*api.Task
	nextID        int
	lastDelete    *api.DeleteParams
	lastEdit      *api.EditTaskParams
	lastAdded     []api.AddTaskInput
	remote        api.RemoteBuiltinConfig
	remotePass    string
	bindings      []api.OAuthBinding
	profilesReset int
	events        chan api.Event
	controls      chan api.Message
}

func newFakeTUIHandler() *fakeTUIHandler {
	return &fakeTUIHandler{
		settings: settings.ToAPISettings(settings.Defaults()),
		tasks:    map[string]*api.Task{},
		events:   make(chan api.Event),
		controls: make(chan api.Message),
	}
}

func (h *fakeTUIHandler) addInitialTask(t *api.Task) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tasks[t.ID] = t
}

func (h *fakeTUIHandler) task(id string) *api.Task {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.tasks[id]; t != nil {
		cp := *t
		return &cp
	}
	return nil
}

func (h *fakeTUIHandler) taskCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.tasks)
}

func (h *fakeTUIHandler) Call(_ context.Context, method string, in, out any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch method {
	case api.MethodGetSettings:
		*out.(*api.Settings) = h.settings
	case api.MethodSaveSettings:
		h.settings = *in.(*api.Settings)
	case api.MethodResetSettings:
		h.settings = settings.ToAPISettings(settings.Defaults())
		*out.(*api.Settings) = h.settings
	case api.MethodResetSourceProfiles:
		h.profilesReset++
	case api.MethodList:
		p := in.(*api.ListParams)
		res := out.(*api.ListResult)
		res.Tasks = nil
		for _, t := range h.tasks {
			if t == nil {
				continue
			}
			if p.Filter == "" || p.Filter == api.FilterAll || taskStatusMatchesFilter(t.Status, p.Filter) {
				cp := *t
				res.Tasks = append(res.Tasks, &cp)
			}
		}
		sort.Slice(res.Tasks, func(i, j int) bool {
			return res.Tasks[i].CreatedAt.After(res.Tasks[j].CreatedAt)
		})
	case api.MethodAdd:
		input := *in.(*api.AddTaskInput)
		h.lastAdded = append(h.lastAdded, input)
		h.nextID++
		id := fmt.Sprintf("t%d", h.nextID)
		proto := string(input.Protocol)
		if proto == "" {
			proto = string(api.ProtoHTTP)
		}
		tk := &api.Task{
			ID:               id,
			URL:              input.URL,
			SavePath:         input.SavePath,
			Protocol:         proto,
			TotalSize:        1024,
			Status:           api.StatusPending,
			CreatedAt:        time.Now().UTC().Add(time.Duration(h.nextID) * time.Second),
			ChunkCount:       input.ChunkCount,
			MinChunkSize:     input.MinChunkSize,
			Priority:         input.Priority,
			Group:            input.Group,
			Mirrors:          append([]string(nil), input.Mirrors...),
			BTSequential:     input.BTSequential,
			DownloadLimitKiB: input.DownloadLimitKiB,
			UploadLimitKiB:   input.UploadLimitKiB,
		}
		h.tasks[id] = tk
		*out.(*api.Task) = *tk
	case api.MethodStart:
		t := h.tasks[in.(*api.TaskRef).ID]
		if t == nil {
			return errors.New("任务不存在")
		}
		t.Status = api.StatusDownloading
	case api.MethodPause:
		t := h.tasks[in.(*api.TaskRef).ID]
		if t == nil {
			return errors.New("任务不存在")
		}
		t.Status = api.StatusPaused
	case api.MethodResumeSeeding:
		t := h.tasks[in.(*api.TaskRef).ID]
		if t == nil {
			return errors.New("任务不存在")
		}
		t.Status = api.StatusSeeding
	case api.MethodStopSeeding:
		t := h.tasks[in.(*api.TaskRef).ID]
		if t == nil {
			return errors.New("任务不存在")
		}
		t.Status = api.StatusCompleted
	case api.MethodResetTask:
		t := h.tasks[in.(*api.TaskRef).ID]
		if t == nil {
			return errors.New("任务不存在")
		}
		t.Downloaded = 0
		t.BTUploaded = 0
		t.Status = api.StatusPending
		t.ErrorMessage = ""
	case api.MethodDelete:
		p := *in.(*api.DeleteParams)
		h.lastDelete = &p
		if _, ok := h.tasks[p.ID]; !ok {
			return errors.New("任务不存在")
		}
		delete(h.tasks, p.ID)
	case api.MethodSetPriority:
		p := *in.(*api.SetPriorityParams)
		t := h.tasks[p.ID]
		if t == nil {
			return errors.New("任务不存在")
		}
		t.Priority = p.Priority
	case api.MethodEditTask:
		p := *in.(*api.EditTaskParams)
		h.lastEdit = &p
		t := h.tasks[p.ID]
		if t == nil {
			return errors.New("任务不存在")
		}
		t.SavePath = p.SavePath
		t.ChunkCount = p.ChunkCount
		t.Priority = p.Priority
		t.Group = p.Group
		t.Mirrors = append([]string(nil), p.Mirrors...)
		t.BTTrackers = append([]string(nil), p.BTTrackers...)
		t.DownloadLimitKiB = p.DownloadLimitKiB
		t.UploadLimitKiB = p.UploadLimitKiB
		blob, _ := json.Marshal(p.Auth)
		t.AuthData = string(blob)
	case api.MethodExportTorrent:
		if _, ok := h.tasks[in.(*api.ExportTorrentParams).ID]; !ok {
			return errors.New("任务不存在")
		}
		out.(*api.ExportTorrentResult).Data = []byte("torrent-bytes")
	case api.MethodRemoteBuiltinGet:
		*out.(*api.RemoteBuiltinConfig) = api.RemoteBuiltinConfig{
			Username: h.remote.Username,
			Disabled: h.remote.Disabled,
		}
	case api.MethodRemoteBuiltinConfigure:
		req := *in.(*api.RemoteBuiltinConfig)
		if strings.TrimSpace(req.Username) == "" {
			return errors.New("内置用户名不能为空")
		}
		if h.remote.Username == "" && req.Password == "" {
			return errors.New("首次配置内置用户必须设置密码")
		}
		h.remote.Username = req.Username
		if req.Password != "" {
			h.remotePass = req.Password
		}
		h.remote.Disabled = req.Disabled
	case api.MethodOAuthBindingList:
		*out.(*api.OAuthBindingList) = api.OAuthBindingList{
			Bindings: append([]api.OAuthBinding(nil), h.bindings...),
		}
	case api.MethodOAuthBindingDelete:
		req := *in.(*api.OAuthBindingDelete)
		kept := h.bindings[:0]
		for _, b := range h.bindings {
			if b.Provider != req.Provider || b.Subject != req.Subject {
				kept = append(kept, b)
			}
		}
		h.bindings = kept
	default:
		return fmt.Errorf("unexpected method %s", method)
	}
	return nil
}

func taskStatusMatchesFilter(s api.Status, f api.StatusFilter) bool {
	switch f {
	case api.FilterPending:
		return s == api.StatusPending
	case api.FilterDownloading:
		return s == api.StatusDownloading
	case api.FilterSeeding:
		return s == api.StatusSeeding
	case api.FilterPaused:
		return s == api.StatusPaused
	case api.FilterCompleted:
		return s == api.StatusCompleted
	case api.FilterFailed:
		return s == api.StatusFailed
	case api.FilterFileLost:
		return s == api.StatusFileLost
	}
	return true
}

func (h *fakeTUIHandler) Events() (<-chan api.Event, func()) {
	return h.events, func() {}
}

func (h *fakeTUIHandler) Controls() <-chan api.Message { return h.controls }

func tuiKey(s string) tea.KeyMsg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "shift+tab":
		return tea.KeyMsg{Type: tea.KeyShiftTab}
	case "ctrl+s":
		return tea.KeyMsg{Type: tea.KeyCtrlS}
	case " ":
		return tea.KeyMsg{Type: tea.KeySpace}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func newTUIEnv(t *testing.T, dir string) *env {
	t.Helper()
	// 固定环境语言，避免开发机/CI 的 LANG 让中文界面断言漂移；
	// 设置里的显式语言仍优先于环境变量。
	t.Setenv("MYGO_LOCALE", "zh-Hans")
	e := &env{
		opts:         options{configDir: dir},
		configDir:    dir,
		stdin:        strings.NewReader(""),
		stdout:       &strings.Builder{},
		stderr:       &strings.Builder{},
		autoStartApp: true,
	}
	t.Cleanup(e.close)
	if err := e.loadSettings(); err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	return e
}

func sendKey(t *testing.T, app *tuiApp, key string) tea.Cmd {
	t.Helper()
	_, cmd := app.Update(tuiKey(key))
	return cmd
}

func selectSetting(t *testing.T, s *settingsScreen, key string) {
	t.Helper()
	s.catIdx = 0
	s.refreshItems("", true)
	for i, spec := range s.visibleSpecs() {
		if spec.Key == key {
			s.list.Select(i)
			return
		}
	}
	t.Fatalf("未找到配置项 %s", key)
}

func settingValueText(t *testing.T, s *settingsScreen, key string) string {
	t.Helper()
	for _, it := range s.buildItems() {
		item := it.(tuiFieldItem)
		if item.spec.Key == key {
			return item.value
		}
	}
	t.Fatalf("未找到配置项 %s", key)
	return ""
}

func selectTask(t *testing.T, m *tasksScreen, id string) {
	t.Helper()
	for i, visible := range m.visibleIDs {
		if visible == id {
			m.table.SetCursor(i)
			return
		}
	}
	t.Fatalf("任务 %s 不在可见列表 %v 中", id, m.visibleIDs)
}

func TestTUIAppLayoutAndNavigation(t *testing.T) {
	dir := t.TempDir()
	h := newFakeTUIHandler()
	h.addInitialTask(&api.Task{
		ID: "t1", URL: "https://example.com/a.zip", SavePath: "/tmp/a.zip",
		Protocol: string(api.ProtoHTTP), TotalSize: 2048, Downloaded: 512,
		Status: api.StatusDownloading, CreatedAt: time.Now().UTC(),
	})
	h.addInitialTask(&api.Task{
		ID: "t2", URL: "magnet:?xt=urn:btih:abc", SavePath: "/tmp/b",
		Protocol: string(api.ProtoBT), TotalSize: 4096,
		Status: api.StatusSeeding, CreatedAt: time.Now().UTC().Add(time.Second),
	})
	startFakeEngine(t, dir, h, "tui-layout")
	e := newTUIEnv(t, dir)
	app := newTUIApp(e)
	defer app.stopSubscription()

	if !app.engineUp || len(app.tasks.tasks) != 2 {
		t.Fatalf("初始连接状态不对: engineUp=%v tasks=%d", app.engineUp, len(app.tasks.tasks))
	}
	view := app.View()
	if !strings.Contains(view, "● 实时 RPC") || !strings.Contains(view, "名称") {
		t.Errorf("任务界面初始视图缺少关键元素:\n%s", view)
	}

	sendKey(t, app, "2")
	if app.screen != screenSettings {
		t.Fatal("按 2 应切到设置界面")
	}
	settingsView := app.View()
	if !strings.Contains(settingsView, "分类") || !strings.Contains(settingsView, "language") {
		t.Errorf("设置界面视图缺少关键元素:\n%s", settingsView)
	}

	sendKey(t, app, "1")
	if app.screen != screenTasks {
		t.Fatal("按 1 应切回任务界面")
	}

	_, _ = app.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	if len(app.tasks.columns) != 4 {
		t.Errorf("窄终端应压缩为 4 列，实际 %d", len(app.tasks.columns))
	}
	_, _ = app.Update(tea.WindowSizeMsg{Width: 130, Height: 40})
	if len(app.tasks.columns) != 7 {
		t.Errorf("宽终端应展示 7 列，实际 %d", len(app.tasks.columns))
	}
	if app.View() == "" || app.settings.view() == "" {
		t.Error("调整尺寸后视图不应为空")
	}

	if cmd := sendKey(t, app, "q"); cmd == nil {
		t.Fatal("按 q 应返回退出命令")
	} else if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Errorf("按 q 应产生 QuitMsg，实际 %T", cmd())
	}
	if cmd := sendKey(t, app, "2"); cmd != nil {
		t.Fatal("切换界面不应返回命令")
	}
	if cmd := sendKey(t, app, "ctrl+c"); cmd == nil {
		t.Fatal("ctrl+c 应返回退出命令")
	} else if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Errorf("ctrl+c 应产生 QuitMsg，实际 %T", cmd())
	}
}

func TestTUISettingsLiveEditing(t *testing.T) {
	dir := t.TempDir()
	oauthRaw := `{"client_id":"cid","issuer":"https://issuer.example","client_secret":"topsecret"}`
	h := newFakeTUIHandler()
	h.settings.RemoteOAuthConfig = oauthRaw
	h.settings.MaxConcurrent = 4
	h.bindings = []api.OAuthBinding{
		{Provider: "github", Subject: "u1", Username: "alice"},
		{Provider: "linuxdo", Subject: "u2", Username: "alice"},
	}
	startFakeEngine(t, dir, h, "tui-settings")
	e := newTUIEnv(t, dir)
	app := newTUIApp(e)
	defer app.stopSubscription()
	sendKey(t, app, "2")
	s := app.settings

	// 文本编辑并实时保存。
	selectSetting(t, s, "max_concurrent")
	sendKey(t, app, "enter")
	if s.mode != settingsModeEdit || s.current == nil || s.current.Key != "max_concurrent" {
		t.Fatalf("应进入 max_concurrent 编辑模式: mode=%v", s.mode)
	}
	s.input.SetValue("6")
	sendKey(t, app, "enter")
	if s.mode != settingsModeList {
		t.Fatalf("保存成功应回到列表: mode=%v err=%s", s.mode, s.editErr)
	}
	h.mu.Lock()
	gotMax := h.settings.MaxConcurrent
	h.mu.Unlock()
	if gotMax != 6 {
		t.Errorf("引擎侧 max_concurrent = %d, want 6", gotMax)
	}

	// 非法值应留在编辑框并回滚。
	sendKey(t, app, "enter")
	if s.mode != settingsModeEdit {
		t.Fatalf("再次编辑应进入编辑模式: %v", s.mode)
	}
	s.input.SetValue("abc")
	sendKey(t, app, "enter")
	if s.mode != settingsModeEdit || s.editErr == "" {
		t.Fatalf("非法值应保持编辑并显示错误: mode=%v err=%q", s.mode, s.editErr)
	}
	h.mu.Lock()
	if h.settings.MaxConcurrent != 6 {
		t.Errorf("非法值不应修改引擎设置: %d", h.settings.MaxConcurrent)
	}
	h.mu.Unlock()
	sendKey(t, app, "esc")

	// 布尔项用空格切换。
	selectSetting(t, s, "ftp_passive")
	beforePassive := h.settings.FTPPassive
	sendKey(t, app, " ")
	h.mu.Lock()
	afterPassive := h.settings.FTPPassive
	h.mu.Unlock()
	if afterPassive == beforePassive {
		t.Errorf("空格切换 ftp_passive 未生效: %v", afterPassive)
	}

	// 枚举项走选择器。
	selectSetting(t, s, "log_level")
	sendKey(t, app, "enter")
	if s.mode != settingsModePicker || len(s.pickerChoices) < 2 {
		t.Fatalf("log_level 应打开选择器: mode=%v choices=%v", s.mode, s.pickerChoices)
	}
	startIdx := s.pickerIdx
	sendKey(t, app, "down")
	wantChoice := s.pickerChoices[s.pickerIdx]
	sendKey(t, app, "enter")
	if s.mode != settingsModeList {
		t.Fatalf("枚举选择后应回到列表: mode=%v err=%s", s.mode, s.pickerErr)
	}
	if startIdx == s.pickerIdx && len(s.pickerChoices) > 1 {
		t.Log("选择器当前位置未变化")
	}
	h.mu.Lock()
	gotLog := h.settings.LogLevel
	h.mu.Unlock()
	if gotLog != wantChoice {
		t.Errorf("log_level = %q, want %q", gotLog, wantChoice)
	}

	// OAuth 密钥默认打码，保存时恢复原值。
	selectSetting(t, s, "remote_oauth_config")
	if v := settingValueText(t, s, "remote_oauth_config"); !strings.Contains(v, "***") || strings.Contains(v, "topsecret") {
		t.Errorf("默认应打码 client_secret: %q", v)
	}
	sendKey(t, app, "enter")
	if s.mode != settingsModeEdit || !s.editMultiline {
		t.Fatalf("remote_oauth_config 应进入多行编辑: mode=%v multi=%v", s.mode, s.editMultiline)
	}
	if got := s.area.Value(); !strings.Contains(got, `"client_secret":"***"`) || strings.Contains(got, "topsecret") {
		t.Errorf("编辑框应显示打码后的 OAuth 配置: %q", got)
	}
	sendKey(t, app, "ctrl+s")
	if s.mode != settingsModeList {
		t.Fatalf("OAuth 保存失败: mode=%v err=%s", s.mode, s.editErr)
	}
	h.mu.Lock()
	savedOAuth := h.settings.RemoteOAuthConfig
	h.mu.Unlock()
	var parsed map[string]any
	if err := json.Unmarshal([]byte(savedOAuth), &parsed); err != nil {
		t.Fatalf("保存后的 OAuth 配置不是合法 JSON: %v (%q)", err, savedOAuth)
	}
	if parsed["client_secret"] != "topsecret" {
		t.Errorf("保存时应恢复 client_secret，实际 %v", parsed["client_secret"])
	}

	// S 键切换敏感字段明文显示。
	beforeShow := e.opts.showSecrets
	sendKey(t, app, "S")
	if e.opts.showSecrets == beforeShow {
		t.Error("S 键应切换 showSecrets")
	}
	if v := settingValueText(t, s, "remote_oauth_config"); !strings.Contains(v, "topsecret") {
		t.Errorf("显示明文时列表应包含原始密钥: %q", v)
	}
	sendKey(t, app, "S")

	// 重置默认设置。
	h.mu.Lock()
	h.settings.MaxConcurrent = 9
	h.mu.Unlock()
	sendKey(t, app, "R")
	if s.mode != settingsModeConfirm {
		t.Fatalf("R 应打开重置确认: %v", s.mode)
	}
	sendKey(t, app, "n")
	if s.mode != settingsModeList {
		t.Fatalf("n 应取消确认: %v", s.mode)
	}
	sendKey(t, app, "R")
	sendKey(t, app, "y")
	h.mu.Lock()
	gotMax = h.settings.MaxConcurrent
	h.mu.Unlock()
	if gotMax != settings.Defaults().MaxConcurrent {
		t.Errorf("重置后 max_concurrent = %d, want %d", gotMax, settings.Defaults().MaxConcurrent)
	}

	// 清空源画像。
	sendKey(t, app, "P")
	sendKey(t, app, "y")
	h.mu.Lock()
	resets := h.profilesReset
	h.mu.Unlock()
	if resets != 1 {
		t.Errorf("profilesReset = %d, want 1", resets)
	}

	// OAuth 绑定查看与解绑。
	sendKey(t, app, "b")
	if s.mode != settingsModeBindings || len(s.bindings) != 2 {
		t.Fatalf("应打开绑定列表并有 2 条: mode=%v len=%d", s.mode, len(s.bindings))
	}
	sendKey(t, app, "d")
	h.mu.Lock()
	remaining := append([]api.OAuthBinding(nil), h.bindings...)
	h.mu.Unlock()
	if len(remaining) != 1 || remaining[0].Provider != "linuxdo" {
		t.Errorf("解绑后剩余绑定不对: %+v", remaining)
	}
	if len(s.bindings) != 1 {
		t.Errorf("界面绑定列表应刷新为 1 条: %d", len(s.bindings))
	}
	sendKey(t, app, "esc")

	// 帮助弹窗。
	sendKey(t, app, "?")
	if s.mode != settingsModeHelp {
		t.Fatalf("? 应打开帮助: %v", s.mode)
	}
	sendKey(t, app, "esc")
	if s.mode != settingsModeList {
		t.Fatalf("esc 应关闭帮助: %v", s.mode)
	}

	if _, err := os.Stat(filepath.Join(dir, defaultDBFile)); !os.IsNotExist(err) {
		t.Errorf("实时模式不应创建离线数据库: %v", err)
	}
}

func TestTUITasksLiveManagement(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().UTC()
	h := newFakeTUIHandler()
	h.addInitialTask(&api.Task{
		ID: "http1", URL: "https://example.com/a.zip", SavePath: "/tmp/a.zip",
		Protocol: string(api.ProtoHTTP), TotalSize: 4096, Downloaded: 1024,
		Status: api.StatusDownloading, CreatedAt: base, ChunkCount: 4, Group: "g1",
	})
	h.addInitialTask(&api.Task{
		ID: "bt1", URL: "magnet:?xt=urn:btih:abc", SavePath: "/tmp/b-dir",
		Protocol: string(api.ProtoBT), TotalSize: 8192, Downloaded: 8192,
		Status: api.StatusPaused, CreatedAt: base.Add(time.Second), ChunkCount: 4, Priority: 1,
	})
	h.addInitialTask(&api.Task{
		ID: "done1", URL: "https://example.com/done.zip", SavePath: "/tmp/done.zip",
		Protocol: string(api.ProtoHTTP), TotalSize: 2048, Downloaded: 2048,
		Status: api.StatusCompleted, CreatedAt: base.Add(-time.Hour), ChunkCount: 4,
	})
	startFakeEngine(t, dir, h, "tui-tasks")
	e := newTUIEnv(t, dir)
	app := newTUIApp(e)
	defer app.stopSubscription()
	m := app.tasks
	if len(m.visibleIDs) != 3 {
		t.Fatalf("初始任务数不对: %v", m.visibleIDs)
	}

	// 筛选循环与排序切换。
	sendKey(t, app, "f")
	if len(m.visibleIDs) != 1 || m.visibleIDs[0] != "http1" {
		t.Errorf("下载中筛选结果不对: %v", m.visibleIDs)
	}
	for i := 0; i < len(m.filters)-1; i++ {
		sendKey(t, app, "f")
	}
	if len(m.visibleIDs) != 3 {
		t.Errorf("筛选回到全部失败: %v", m.visibleIDs)
	}
	beforeSort := m.sortIdx
	sendKey(t, app, "o")
	if m.sortIdx == beforeSort || !strings.Contains(m.status, "排序") {
		t.Errorf("排序切换未生效: idx=%d status=%q", m.sortIdx, m.status)
	}
	for i := 0; i < len(m.sorts)-1; i++ {
		sendKey(t, app, "o")
	}

	// 搜索过滤与 Esc 清除。
	sendKey(t, app, "/")
	if m.mode != tasksModeSearch {
		t.Fatalf("/ 应进入搜索模式: %v", m.mode)
	}
	for _, r := range "bt1" {
		_, _ = app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	sendKey(t, app, "esc")
	if m.searchQuery != "" || len(m.visibleIDs) != 3 {
		t.Errorf("Esc 应清除搜索: query=%q visible=%v", m.searchQuery, m.visibleIDs)
	}
	sendKey(t, app, "/")
	for _, r := range "done" {
		_, _ = app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	sendKey(t, app, "enter")
	if len(m.visibleIDs) != 1 || m.visibleIDs[0] != "done1" {
		t.Errorf("搜索 done 应只匹配 done1: %v", m.visibleIDs)
	}
	sendKey(t, app, "esc")
	if m.searchQuery != "" || len(m.visibleIDs) != 3 {
		t.Errorf("Esc 应清除搜索: %q %v", m.searchQuery, m.visibleIDs)
	}

	// 智能动作：下载中 -> 暂停。
	selectTask(t, m, "http1")
	sendKey(t, app, " ")
	if got := h.task("http1"); got == nil || got.Status != api.StatusPaused {
		t.Errorf("空格应暂停下载中任务: %+v", got)
	}

	// 智能动作：暂停的 BT 任务 -> 开始。
	selectTask(t, m, "bt1")
	sendKey(t, app, "enter")
	if got := h.task("bt1"); got == nil || got.Status != api.StatusDownloading {
		t.Errorf("Enter 应启动暂停任务: %+v", got)
	}

	// 优先级循环。
	selectTask(t, m, "http1")
	sendKey(t, app, "P")
	if got := h.task("http1"); got == nil || got.Priority != 1 {
		t.Errorf("优先级应循环到 1: %+v", got)
	}
	sendKey(t, app, "P")
	sendKey(t, app, "P")
	if got := h.task("http1"); got == nil || got.Priority != 0 {
		t.Errorf("优先级应循环回 0: %+v", got)
	}

	// 删除确认框应阻止全局切屏；y 保留文件。
	selectTask(t, m, "http1")
	sendKey(t, app, "d")
	if m.mode != tasksModeConfirmDelete {
		t.Fatalf("d 应打开删除确认: %v", m.mode)
	}
	sendKey(t, app, "2")
	if app.screen != screenTasks || m.mode != tasksModeConfirmDelete {
		t.Errorf("确认框打开时不应响应全局切屏: screen=%v mode=%v", app.screen, m.mode)
	}
	sendKey(t, app, "y")
	if m.mode != tasksModeList {
		t.Fatalf("删除后应回到列表: %v (%s)", m.mode, m.confirmErr)
	}
	h.mu.Lock()
	lastDel := h.lastDelete
	h.mu.Unlock()
	if lastDel == nil || lastDel.ID != "http1" || lastDel.DeleteFiles {
		t.Errorf("删除应使用 DeleteFiles=false: %+v", lastDel)
	}
	if h.task("http1") != nil {
		t.Error("删除后任务仍存在")
	}

	// 删除并同时删除文件。
	selectTask(t, m, "done1")
	sendKey(t, app, "d")
	sendKey(t, app, "f")
	h.mu.Lock()
	lastDel = h.lastDelete
	h.mu.Unlock()
	if lastDel == nil || lastDel.ID != "done1" || !lastDel.DeleteFiles {
		t.Errorf("f 应使用 DeleteFiles=true: %+v", lastDel)
	}

	// 重新下载：重置并启动。
	selectTask(t, m, "bt1")
	sendKey(t, app, "R")
	if m.mode != tasksModeConfirmRedownload {
		t.Fatalf("R 应打开重新下载确认: %v", m.mode)
	}
	sendKey(t, app, "y")
	if got := h.task("bt1"); got == nil || got.Status != api.StatusDownloading || got.Downloaded != 0 {
		t.Errorf("重新下载后任务状态不对: %+v", got)
	}

	// 添加批量任务。
	sendKey(t, app, "a")
	if m.mode != tasksModeAdd || m.form == nil {
		t.Fatalf("a 应打开添加表单: mode=%v", m.mode)
	}
	batchDir := filepath.Join(dir, "batch")
	if err := os.MkdirAll(batchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	m.form.setValue("urls", "https://example.com/new.zip\nhttps://example.com/second.zip")
	m.form.setValue("save_path", batchDir)
	m.form.setValue("group", "batch-group")
	sendKey(t, app, "ctrl+s")
	if m.mode != tasksModeList {
		t.Fatalf("添加任务失败，表单错误: %s", m.form.err)
	}
	if h.taskCount() != 3 {
		t.Errorf("批量添加后任务数 = %d, want 3", h.taskCount())
	}
	if !strings.Contains(m.status, "已添加 2 个任务") {
		t.Errorf("添加成功提示不对: %q", m.status)
	}
	var addedHTTP *api.Task
	for _, t := range m.tasks {
		if t.URL == "https://example.com/new.zip" {
			addedHTTP = t
		}
	}
	if addedHTTP == nil {
		t.Fatal("未找到新添加的任务")
	}
	if gotWant := filepath.Join(batchDir, "new.zip"); addedHTTP.SavePath != gotWant {
		t.Errorf("批量任务保存路径 = %q, want %q", addedHTTP.SavePath, gotWant)
	}
	if addedHTTP.Group != "batch-group" {
		t.Errorf("批量任务分组 = %q", addedHTTP.Group)
	}
	if got := h.task(addedHTTP.ID); got == nil || got.Status != api.StatusDownloading {
		t.Errorf("立即开始应启动新任务: %+v", got)
	}

	// 重复任务应留在表单并提示错误。
	sendKey(t, app, "a")
	m.form.setValue("urls", "https://example.com/new.zip")
	sendKey(t, app, "ctrl+s")
	if m.mode != tasksModeAdd || !strings.Contains(m.form.err, "任务已存在") {
		t.Errorf("重复任务应提示已存在: mode=%v err=%q", m.mode, m.form.err)
	}
	sendKey(t, app, "esc")
	if m.mode != tasksModeList {
		t.Errorf("Esc 应关闭添加表单: %v", m.mode)
	}

	// 编辑任务。
	selectTask(t, m, addedHTTP.ID)
	sendKey(t, app, "e")
	if m.mode != tasksModeEdit || m.form == nil {
		t.Fatalf("e 应打开编辑表单: %v", m.mode)
	}
	newPath := filepath.Join(dir, "edited.zip")
	m.form.setValue("save_path", newPath)
	m.form.field("group").input.SetValue("edited-group")
	m.form.field("priority").choiceIdx = 2
	sendKey(t, app, "ctrl+s")
	if m.mode != tasksModeList {
		t.Fatalf("编辑保存失败: mode=%v err=%s", m.mode, m.form.err)
	}
	h.mu.Lock()
	lastEdit := h.lastEdit
	h.mu.Unlock()
	if lastEdit == nil || lastEdit.ID != addedHTTP.ID || lastEdit.SavePath != newPath ||
		lastEdit.Group != "edited-group" || lastEdit.Priority != 2 {
		t.Errorf("编辑参数不对: %+v", lastEdit)
	}

	// 导出 BT 种子文件。
	selectTask(t, m, "bt1")
	sendKey(t, app, "x")
	if m.mode != tasksModeExport || m.form == nil {
		t.Fatalf("x 应打开导出表单: %v", m.mode)
	}
	exportPath := filepath.Join(dir, "exported")
	m.form.setValue("path", exportPath)
	sendKey(t, app, "ctrl+s")
	if m.mode != tasksModeList {
		t.Fatalf("导出失败: mode=%v err=%s", m.mode, m.form.err)
	}
	data, err := os.ReadFile(exportPath + ".torrent")
	if err != nil {
		t.Fatalf("读取导出文件: %v", err)
	}
	if string(data) != "torrent-bytes" {
		t.Errorf("导出内容不对: %q", data)
	}

	// 帮助弹窗。
	sendKey(t, app, "?")
	if m.mode != tasksModeHelp {
		t.Fatalf("? 应打开任务帮助: %v", m.mode)
	}
	sendKey(t, app, "esc")
	if m.mode != tasksModeList {
		t.Fatalf("esc 应关闭任务帮助: %v", m.mode)
	}
}

func TestTUIEventSubscription(t *testing.T) {
	dir := t.TempDir()
	h := newFakeTUIHandler()
	startFakeEngine(t, dir, h, "tui-events")
	e := newTUIEnv(t, dir)
	app := newTUIApp(e)
	defer app.stopSubscription()

	cmd := app.waitEventsCmd()
	if cmd == nil {
		t.Fatal("已连接引擎时应返回事件等待命令")
	}
	got := make(chan tea.Msg, 1)
	go func() { got <- cmd() }()

	evTask := &api.Task{
		ID: "t9", URL: "https://example.com/event.zip", SavePath: "/tmp/event.zip",
		Protocol: string(api.ProtoHTTP), TotalSize: 1000, Downloaded: 250,
		Status: api.StatusDownloading, CreatedAt: time.Now().UTC(),
	}
	select {
	case h.events <- api.Event{Why: "updated", Task: evTask, SpeedBPS: 2048}:
	case <-time.After(3 * time.Second):
		t.Fatal("事件通道未就绪")
	}
	var msg tea.Msg
	select {
	case msg = <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("等待事件超时")
	}
	app.Update(msg)
	if task := app.tasks.tasks["t9"]; task == nil || task.Status != api.StatusDownloading {
		t.Fatalf("事件未合并进任务列表: %+v", app.tasks.tasks)
	}
	if app.tasks.speeds["t9"] != 0 {
		// 事件为何为 updated 而非 progress，不记录单任务速度。
		t.Errorf("updated 事件不应记录单任务速度: %v", app.tasks.speeds["t9"])
	}

	// 推送 progress 事件并合并速度。
	progress := *evTask
	progress.Downloaded = 500
	cmd = app.waitEventsCmd()
	go func() { got <- cmd() }()
	select {
	case h.events <- api.Event{Why: "progress", Task: &progress, SpeedBPS: 3072}:
	case <-time.After(3 * time.Second):
		t.Fatal("事件通道未就绪")
	}
	select {
	case msg = <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("等待 progress 事件超时")
	}
	app.Update(msg)
	if app.tasks.tasks["t9"].Downloaded != 500 || app.tasks.speeds["t9"] != 3072 {
		t.Errorf("progress 事件合并不对: task=%+v speed=%v", app.tasks.tasks["t9"], app.tasks.speeds["t9"])
	}

	// 全局速度事件更新 header。
	cmd = app.waitEventsCmd()
	go func() { got <- cmd() }()
	select {
	case h.events <- api.Event{Why: "speed", SpeedBPS: 1024, UploadBPS: 2048, TotalDownloaded: 500, TotalUploaded: 100}:
	case <-time.After(3 * time.Second):
		t.Fatal("事件通道未就绪")
	}
	select {
	case msg = <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("等待 speed 事件超时")
	}
	app.Update(msg)
	if app.downBPS != 1024 || app.upBPS != 2048 || app.totalDown != 500 || app.totalUp != 100 {
		t.Errorf("全局速度事件未更新: down=%v up=%v total=%d/%d",
			app.downBPS, app.upBPS, app.totalDown, app.totalUp)
	}
	if header := app.headerView(); !strings.Contains(header, "↓ 1.0 KB/s") || !strings.Contains(header, "↑ 2.0 KB/s") {
		t.Errorf("header 未显示实时速度: %q", header)
	}
}

func TestTUIOfflineModeAndReconnect(t *testing.T) {
	dir := t.TempDir()
	e := newTUIEnv(t, dir)
	app := newTUIApp(e)
	defer app.stopSubscription()
	if app.env.liveCli != nil || app.engineUp {
		t.Fatalf("无引擎时不应进入实时模式: live=%v up=%v", app.env.liveCli != nil, app.engineUp)
	}
	if header := app.headerView(); !strings.Contains(header, "○ 离线 SQLite") {
		t.Errorf("离线 header 不对: %q", header)
	}
	if !strings.Contains(app.tasks.status, "未连接引擎") || !app.tasks.statusErr {
		t.Errorf("离线任务状态提示不对: %q err=%v", app.tasks.status, app.tasks.statusErr)
	}
	sendKey(t, app, "1")
	sendKey(t, app, "a")
	if app.tasks.mode != tasksModeList {
		t.Error("离线时不应打开添加任务表单")
	}
	if !strings.Contains(app.tasks.status, "未连接引擎") {
		t.Errorf("离线添加任务应提示未连接: %q", app.tasks.status)
	}

	// 离线设置编辑写入 SQLite。
	sendKey(t, app, "2")
	s := app.settings
	if view := s.view(); !strings.Contains(view, "离线模式") {
		t.Errorf("设置界面应提示离线模式:\n%s", view)
	}
	selectSetting(t, s, "max_concurrent")
	sendKey(t, app, "enter")
	if s.mode != settingsModeEdit {
		t.Fatalf("离线编辑未进入编辑模式: %v", s.mode)
	}
	s.input.SetValue("7")
	sendKey(t, app, "enter")
	if s.mode != settingsModeList {
		t.Fatalf("离线保存失败: mode=%v err=%s", s.mode, s.editErr)
	}
	if !strings.Contains(s.status, "下次启动") {
		t.Errorf("离线保存状态应提示下次启动生效: %q", s.status)
	}
	code, out, errOut := runCLIIn(t, dir, "get", "max_concurrent")
	if code != 0 || !strings.Contains(out, "max_concurrent = 7") {
		t.Errorf("离线设置未持久化: code=%d out=%s stderr=%s", code, out, errOut)
	}

	// 离线按 r 仍保持离线并给出提示。
	sendKey(t, app, "r")
	if app.env.liveCli != nil || !strings.Contains(s.status, "离线模式") {
		t.Errorf("离线重连状态不对: live=%v status=%q", app.env.liveCli != nil, s.status)
	}

	// 引擎启动后按 r 切到实时模式并加载任务。
	h := newFakeTUIHandler()
	eventAt := time.Now().UTC()
	h.addInitialTask(&api.Task{
		ID: "live1", URL: "https://example.com/live.zip", SavePath: "/tmp/live.zip",
		Protocol: string(api.ProtoHTTP), Status: api.StatusPending, CreatedAt: eventAt,
	})
	stop := startFakeEngine(t, dir, h, "tui-reconnect-1")
	if cmd := sendKey(t, app, "r"); cmd == nil {
		t.Error("重连到实时引擎应返回事件等待命令")
	}
	if app.env.liveCli == nil || !app.engineUp {
		t.Fatalf("按 r 应连上引擎: live=%v up=%v status=%q", app.env.liveCli != nil, app.engineUp, app.tasks.status)
	}
	if header := app.headerView(); !strings.Contains(header, "● 实时 RPC") {
		t.Errorf("重连后 header 不对: %q", header)
	}
	if app.tasks.tasks["live1"] == nil {
		t.Errorf("重连后应加载任务: %v", app.tasks.visibleIDs)
	}

	// 事件流断开标记为连接中断，随后按 r 回退离线。
	stop()
	_, _ = app.Update(engineClosedMsg{gen: app.subGen})
	if app.engineUp {
		t.Error("事件流断开后 engineUp 应为 false")
	}
	if header := app.headerView(); !strings.Contains(header, "× 连接中断") {
		t.Errorf("断连 header 不对: %q", header)
	}
	sendKey(t, app, "r")
	if app.env.liveCli != nil || app.engineUp {
		t.Errorf("引擎停止后 r 应回退离线: live=%v up=%v", app.env.liveCli != nil, app.engineUp)
	}
	if header := app.headerView(); !strings.Contains(header, "○ 离线 SQLite") {
		t.Errorf("回退离线 header 不对: %q", header)
	}

	// 引擎重新启动后可再次重连。
	h2 := newFakeTUIHandler()
	h2.addInitialTask(&api.Task{
		ID: "live2", URL: "https://example.com/live2.zip", SavePath: "/tmp/live2.zip",
		Protocol: string(api.ProtoHTTP), Status: api.StatusPending, CreatedAt: time.Now().UTC(),
	})
	startFakeEngine(t, dir, h2, "tui-reconnect-2")
	sendKey(t, app, "r")
	if app.env.liveCli == nil || !app.engineUp {
		t.Fatalf("引擎恢复后应重连: live=%v up=%v status=%q", app.env.liveCli != nil, app.engineUp, app.tasks.status)
	}
	if app.tasks.tasks["live2"] == nil {
		t.Error("再次重连后应加载新任务列表")
	}
}

func TestTUICLIArgValidation(t *testing.T) {
	dir := t.TempDir()
	code, out, errOut := runCLIIn(t, dir, "tui", "extra")
	if code != 2 {
		t.Errorf("tui 带参数应返回退出码 2: code=%d out=%s err=%s", code, out, errOut)
	}
	if !strings.Contains(errOut, "tui 不接受参数") {
		t.Errorf("错误信息不对: %q", errOut)
	}
}

func TestTUIStandaloneEntryArgs(t *testing.T) {
	var out, errOut strings.Builder
	code := RunTUI([]string{"--help"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "lgdm-tui") || !strings.Contains(out.String(), "-config") {
		t.Errorf("lgdm-tui --help 输出不对: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}

	errOut.Reset()
	code = RunTUI([]string{"tui", "extra"}, strings.NewReader(""), &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "tui 不接受参数") {
		t.Errorf("lgdm-tui tui extra 应报参数错误: code=%d err=%q", code, errOut.String())
	}

	errOut.Reset()
	code = RunTUI([]string{"bogus"}, strings.NewReader(""), &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "未知命令") {
		t.Errorf("lgdm-tui bogus 应报未知命令: code=%d err=%q", code, errOut.String())
	}

	errOut.Reset()
	code = RunTUI([]string{"-config"}, strings.NewReader(""), &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "需要一个目录参数") {
		t.Errorf("lgdm-tui -config 缺值应报错: code=%d err=%q", code, errOut.String())
	}
}
