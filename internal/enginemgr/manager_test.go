// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package enginemgr

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/engineinfo"
	"lgo_download_manager/internal/rpc"
)

const helperEnv = "LDM_TEST_ENGINE_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		runHelperEngine()
		return
	}
	os.Exit(m.Run())
}

// helperEngine 是测试用的最小引擎进程：实现 rpc.Handler，行为足以覆盖
// 调用转发、事件流、设置同步与 stdin EOF 优雅退出。
type helperEngine struct {
	mu       sync.Mutex
	settings api.Settings
	tasks    []*api.Task
	builtin  api.RemoteBuiltinConfig
	seq      int
	events   chan api.Event
	controls chan api.Message
}

func newHelperEngine() *helperEngine {
	return &helperEngine{
		settings: api.Settings{
			DefaultSaveDir: "/tmp/lgdm-test",
			Language:       "zh-Hans",
			RpcTransport:   rpc.TransportHTTP,
		},
		events:   make(chan api.Event, 16),
		controls: make(chan api.Message, 4),
	}
}

func (h *helperEngine) Events() (<-chan api.Event, func()) { return h.events, func() {} }
func (h *helperEngine) Controls() <-chan api.Message       { return h.controls }

func (h *helperEngine) Call(ctx context.Context, method string, in, out any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch method {
	case api.MethodGetSettings:
		*out.(*api.Settings) = h.settings
		return nil
	case api.MethodSaveSettings:
		p := in.(*api.Settings)
		h.settings = *p
		return nil
	case api.MethodResetSettings:
		h.settings = api.Settings{
			DefaultSaveDir: "/tmp/lgdm-test",
			Language:       "zh-Hans",
			RpcTransport:   rpc.TransportHTTP,
		}
		*out.(*api.Settings) = h.settings
		return nil
	case api.MethodList:
		p := in.(*api.ListParams)
		res := out.(*api.ListResult)
		res.Tasks = nil
		for _, t := range h.tasks {
			if filterMatch(p.Filter, t.Status) {
				res.Tasks = append(res.Tasks, t)
			}
		}
		return nil
	case api.MethodAdd:
		p := in.(*api.AddTaskInput)
		h.seq++
		t := &api.Task{
			ID:       fmt.Sprintf("t%d", h.seq),
			URL:      p.URL,
			SavePath: p.SavePath,
			Status:   api.StatusPending,
		}
		h.tasks = append(h.tasks, t)
		h.emit(api.Event{Why: "added", Task: cloneTask(t)})
		*out.(*api.Task) = *cloneTask(t)
		return nil
	case api.MethodStart:
		id := in.(*api.TaskRef).ID
		t := h.find(id)
		if t == nil {
			return fmt.Errorf("task %s not found", id)
		}
		t.Status = api.StatusDownloading
		h.emit(api.Event{Why: "started", Task: cloneTask(t)})
		return nil
	case api.MethodPause:
		id := in.(*api.TaskRef).ID
		if t := h.find(id); t != nil {
			t.Status = api.StatusPaused
		}
		return nil
	case api.MethodResetTask:
		id := in.(*api.TaskRef).ID
		if t := h.find(id); t != nil {
			t.Status = api.StatusPending
			t.Downloaded = 0
		}
		return nil
	case api.MethodSetPriority:
		return nil
	case api.MethodEditTask:
		return nil
	case api.MethodSetBTFiles:
		return nil
	case api.MethodExportTorrent:
		out.(*api.ExportTorrentResult).Data = []byte{1, 2, 3}
		return nil
	case api.MethodDelete:
		id := in.(*api.DeleteParams).ID
		for i, t := range h.tasks {
			if t.ID == id {
				h.tasks = append(h.tasks[:i], h.tasks[i+1:]...)
				break
			}
		}
		return nil
	case api.MethodIsPreparing:
		out.(*api.BoolResult).Value = false
		return nil
	case api.MethodProbe:
		pr := out.(*api.ProbeResult)
		pr.TotalSize = 123
		pr.Filename = "probe.bin"
		return nil
	case api.MethodResumeSeeding, api.MethodStopSeeding:
		return nil
	case api.MethodResetSourceProfiles:
		return nil
	case api.MethodBTInfo:
		d := out.(*api.BTDetail)
		d.Name = "helper"
		return nil
	case api.MethodRemoteBuiltinGet:
		out.(*api.RemoteBuiltinConfig).Username = "helper-user"
		return nil
	case api.MethodRemoteBuiltinConfigure:
		h.builtin = *in.(*api.RemoteBuiltinConfig)
		return nil
	case api.MethodOAuthBindingList:
		out.(*api.OAuthBindingList).Bindings = nil
		return nil
	case api.MethodOAuthBindingDelete:
		return nil
	default:
		return fmt.Errorf("unexpected method %q", method)
	}
}

func (h *helperEngine) emit(ev api.Event) {
	select {
	case h.events <- ev:
	default:
	}
}

func (h *helperEngine) find(id string) *api.Task {
	for _, t := range h.tasks {
		if t.ID == id {
			return t
		}
	}
	return nil
}

func filterMatch(f api.StatusFilter, st api.Status) bool {
	switch f {
	case api.FilterPending:
		return st == api.StatusPending
	case api.FilterDownloading:
		return st == api.StatusDownloading
	case api.FilterSeeding:
		return st == api.StatusSeeding
	case api.FilterPaused:
		return st == api.StatusPaused
	case api.FilterAll:
		return true
	default:
		return false
	}
}

func cloneTask(t *api.Task) *api.Task {
	cp := *t
	return &cp
}

func runHelperEngine() {
	listen := os.Getenv(rpc.EnvEngineListen)
	token := os.Getenv(rpc.EnvEngineToken)
	transport := os.Getenv(rpc.EnvEngineTransport)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	if err := rpc.Serve(ctx, rpc.ServerOptions{
		Transport: transport,
		Addr:      listen,
		Token:     token,
	}, newHelperEngine()); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func newTestManager(t *testing.T, idleTimeout, idleInterval time.Duration) *Manager {
	t.Helper()
	t.Setenv(helperEnv, "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return New(Config{
		ConfigDir:    t.TempDir(),
		Executable:   exe,
		IdleTimeout:  idleTimeout,
		IdleInterval: idleInterval,
	})
}

func TestEnsureCallsEventsSettingsAndStop(t *testing.T) {
	m := newTestManager(t, 10*time.Second, time.Second)
	defer m.Stop(context.Background())

	updates := make(chan api.Settings, 4)
	m.SetOnSettings(func(s api.Settings) { updates <- s })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.Ensure(ctx); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !m.Running() {
		t.Fatal("Ensure 后引擎应当存活")
	}
	if got := m.Settings(); got.Language != "zh-Hans" || got.RpcTransport != rpc.TransportHTTP {
		t.Fatalf("握手设置 = %+v", got)
	}
	select {
	case got := <-updates:
		if got.Language != "zh-Hans" {
			t.Fatalf("OnSettings 初始快照 = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("Ensure 没有触发 OnSettings")
	}
	// 重复 Ensure 不应重启会话。
	if err := m.Ensure(ctx); err != nil {
		t.Fatalf("重复 Ensure: %v", err)
	}

	// get_settings 代理直接返回缓存。
	var settings api.Settings
	if err := m.Call(ctx, api.MethodGetSettings, &api.Empty{}, &settings); err != nil {
		t.Fatalf("get_settings: %v", err)
	}
	if settings.Language != "zh-Hans" {
		t.Fatalf("get_settings = %+v", settings)
	}

	// 事件订阅应收到引擎事件。
	events, unsub := m.Events()
	defer unsub()
	task, err := m.AddTask(ctx, api.AddTaskInput{URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin"})
	if err != nil {
		t.Fatalf("AddTask: %v", err)
	}
	select {
	case ev := <-events:
		if ev.Why != "added" || ev.Task == nil || ev.Task.ID != task.ID {
			t.Fatalf("事件不对: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("没有收到引擎事件")
	}

	// List / Start / 活跃任务判定。
	if err := m.StartTask(ctx, task.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	active, err := m.HasActiveWork(ctx)
	if err != nil || !active {
		t.Fatalf("HasActiveWork = %v, %v；期望 true", active, err)
	}
	var list api.ListResult
	if err := m.Call(ctx, api.MethodList, &api.ListParams{Filter: api.FilterDownloading}, &list); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list.Tasks) != 1 || list.Tasks[0].Status != api.StatusDownloading {
		t.Fatalf("list = %+v", list.Tasks)
	}

	// save_settings 更新缓存并触发回调。
	saved := settings
	saved.Language = "ja"
	saved.RpcTransport = rpc.TransportGRPC
	if err := m.Call(ctx, api.MethodSaveSettings, &saved, &api.Empty{}); err != nil {
		t.Fatalf("save_settings: %v", err)
	}
	if got := m.Settings(); got.Language != "ja" || got.RpcTransport != rpc.TransportGRPC {
		t.Fatalf("保存后设置 = %+v", got)
	}
	select {
	case got := <-updates:
		if got.Language != "ja" {
			t.Fatalf("保存后回调 = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("save_settings 没有触发 OnSettings")
	}

	// Stop 通过 stdin EOF 让 helper 优雅退出。
	if err := m.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if m.Running() {
		t.Fatal("Stop 后引擎仍被视为存活")
	}
}

func TestWatchIdleReleasesWhenNoUIAndNoActiveWork(t *testing.T) {
	m := newTestManager(t, 200*time.Millisecond, 30*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := m.Ensure(ctx); err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	uiActive := true
	var mu sync.Mutex
	setUI := func(v bool) {
		mu.Lock()
		uiActive = v
		mu.Unlock()
	}
	isUI := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return uiActive
	}
	go m.WatchIdle(ctx, isUI)

	// UI 活跃期间不会被回收。
	time.Sleep(350 * time.Millisecond)
	if !m.Running() {
		t.Fatal("UI 会话存活时引擎被过早释放")
	}

	// 有活动任务时也不会被回收。
	setUI(false)
	time.Sleep(50 * time.Millisecond)
	task, err := m.AddTask(ctx, api.AddTaskInput{URL: "https://example.com/b.bin", SavePath: "/tmp/b.bin"})
	if err != nil {
		t.Fatalf("AddTask: %v", err)
	}
	time.Sleep(350 * time.Millisecond)
	if !m.Running() {
		t.Fatal("有 Pending 任务时引擎被过早释放")
	}

	// 删掉任务后，空闲期过去应释放。
	if err := m.Call(ctx, api.MethodDelete, &api.DeleteParams{ID: task.ID, DeleteFiles: true}, &api.Empty{}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for m.Running() && time.Now().Before(deadline) {
		time.Sleep(30 * time.Millisecond)
	}
	if m.Running() {
		t.Fatal("没有 UI 且没有活动任务时引擎没有被释放")
	}

	// 释放后按需再拉起。
	if err := m.Ensure(ctx); err != nil {
		t.Fatalf("空闲释放后重新 Ensure: %v", err)
	}
	if !m.Running() {
		t.Fatal("重新 Ensure 后引擎应存活")
	}
	if err := m.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestEngineExitMarksNotRunningAndRestartsOnEnsure(t *testing.T) {
	m := newTestManager(t, 10*time.Second, time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.Ensure(ctx); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	exited := make(chan struct{}, 1)
	m.SetOnExit(func() { exited <- struct{}{} })

	// 直接关闭子进程 stdin 模拟异常退出后的回收路径。
	m.mu.Lock()
	s := m.session
	m.mu.Unlock()
	s.closeStdin()

	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("引擎退出后没有触发 OnExit")
	}
	if m.Running() {
		t.Fatal("引擎退出后 Running 仍为 true")
	}
	if err := m.Ensure(ctx); err != nil {
		t.Fatalf("退出后重新 Ensure: %v", err)
	}
	if !m.Running() {
		t.Fatal("重新 Ensure 后引擎应存活")
	}
	if err := m.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestResolveEngineExecutableAndEnvContract(t *testing.T) {
	dir := t.TempDir()
	name := "lgdm-engine"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	exe := filepath.Join(dir, name)
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := resolveEngineExecutableIn(dir)
	if err != nil || got != exe {
		t.Fatalf("resolveEngineExecutableIn = %q, %v; want %q", got, err, exe)
	}
	if _, err := resolveEngineExecutableIn(t.TempDir()); err == nil || !strings.Contains(err.Error(), "lgdm-engine") {
		t.Fatalf("缺失 lgdm-engine 时应点名报错, got %v", err)
	}
	cases := []struct{ got, want string }{
		{rpc.EnvEngineChild, "LDM_ENGINE_CHILD"},
		{rpc.EnvEngineListen, "LDM_ENGINE_LISTEN"},
		{rpc.EnvEngineToken, "LDM_ENGINE_TOKEN"},
		{rpc.EnvEngineTransport, "LDM_ENGINE_TRANSPORT"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("env constant = %q, want %q", c.got, c.want)
		}
	}
}

// TestRemoteManagementMethodsForwardToEngine 验证远程服务的管理方法能经托盘
// 转发到引擎子进程。
//
// 这四个方法（remote_builtin_get/configure、oauth_binding_list/delete）原先
// 只在 appservice 里实现了：引擎跑在子进程模式时托盘这层没转发，设置页保存
// 内置用户配置就会回一句「未知方法 remote_builtin_configure」。
func TestRemoteManagementMethodsForwardToEngine(t *testing.T) {
	m := newTestManager(t, 10*time.Second, time.Second)
	defer m.Stop(context.Background())

	ctx := context.Background()
	out := &api.RemoteBuiltinConfig{}
	if err := m.Call(ctx, api.MethodRemoteBuiltinGet, &api.Empty{}, out); err != nil {
		t.Fatalf("remote_builtin_get 应能转发到引擎: %v", err)
	}
	if out.Username != "helper-user" {
		t.Fatalf("remote_builtin_get 结果不对: %+v", out)
	}

	in := api.RemoteBuiltinConfig{Username: "alice", Password: "secret"}
	if err := m.Call(ctx, api.MethodRemoteBuiltinConfigure, &in, &api.Empty{}); err != nil {
		t.Fatalf("remote_builtin_configure 应能转发到引擎: %v", err)
	}

	list := &api.OAuthBindingList{}
	if err := m.Call(ctx, api.MethodOAuthBindingList, &api.Empty{}, list); err != nil {
		t.Fatalf("oauth_binding_list 应能转发到引擎: %v", err)
	}
	if err := m.Call(ctx, api.MethodOAuthBindingDelete,
		&api.OAuthBindingDelete{Provider: "oidc", Subject: "sub-1"}, &api.Empty{}); err != nil {
		t.Fatalf("oauth_binding_delete 应能转发到引擎: %v", err)
	}
}

// TestDispatcherCoversEveryContractMethod 断言托盘这层认识契约里的每个方法。
//
// 契约加了新方法而托盘没跟上时，UI 那边报出来的是「未知方法 xxx」——用户
// 只看到一句没头没尾的错，还以为是配置写错了。这里把契约方法逐个调一遍，
// 缺哪个都会当场暴露。
func TestDispatcherCoversEveryContractMethod(t *testing.T) {
	m := newTestManager(t, 10*time.Second, time.Second)
	defer m.Stop(context.Background())

	for _, method := range api.CallMethods {
		spec := api.Spec(method)
		if spec == nil {
			t.Fatalf("%s 在契约里没有规格", method)
		}
		err := m.Call(context.Background(), method, spec.NewIn(), spec.NewOut())
		if err != nil && strings.Contains(err.Error(), "未知方法") {
			t.Errorf("托盘分派不认识契约方法 %s: %v", method, err)
		}
	}
}

// TestDiscoveryFileLifecycle 验证运行期间写入通道发现文件、退出后清理，
// 这是 `lgdm config` 实时连引擎的基础。
func TestDiscoveryFileLifecycle(t *testing.T) {
	t.Setenv(helperEnv, "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	m := New(Config{
		ConfigDir:   dir,
		Executable:  exe,
		IdleTimeout: 10 * time.Second,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.Ensure(ctx); err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	info, err := engineinfo.Read(dir)
	if err != nil {
		t.Fatalf("读取发现文件: %v", err)
	}
	if info.Version != engineinfo.Version || info.Addr == "" || info.Token == "" ||
		info.Transport == "" || info.PID <= 0 || info.ConfigDir != dir {
		t.Fatalf("发现文件内容异常: %+v", info)
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopCancel()
	if err := m.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := engineinfo.Read(dir); !os.IsNotExist(err) {
		t.Fatalf("引擎退出后应删除发现文件: %v", err)
	}
}
