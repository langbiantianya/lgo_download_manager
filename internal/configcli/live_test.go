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
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/engineinfo"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/rpc/httpx"
	"lgo_download_manager/internal/settings"
)

// fakeConfigHandler 模拟运行中引擎的设置/远程服务 RPC，行为对齐 appservice。
type fakeConfigHandler struct {
	mu            sync.Mutex
	settings      api.Settings
	remote        api.RemoteBuiltinConfig
	remotePass    string
	bindings      []api.OAuthBinding
	profilesReset int
	saveErr       error
	events        chan api.Event
	controls      chan api.Message
}

func newFakeConfigHandler() *fakeConfigHandler {
	return &fakeConfigHandler{
		settings: settings.ToAPISettings(settings.Defaults()),
		events:   make(chan api.Event),
		controls: make(chan api.Message),
	}
}

func (h *fakeConfigHandler) Call(_ context.Context, method string, in, out any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch method {
	case api.MethodGetSettings:
		*out.(*api.Settings) = h.settings
	case api.MethodSaveSettings:
		if h.saveErr != nil {
			return h.saveErr
		}
		h.settings = *in.(*api.Settings)
	case api.MethodResetSettings:
		h.settings = settings.ToAPISettings(settings.Defaults())
		*out.(*api.Settings) = h.settings
	case api.MethodResetSourceProfiles:
		h.profilesReset++
	case api.MethodRemoteBuiltinGet:
		*out.(*api.RemoteBuiltinConfig) = api.RemoteBuiltinConfig{
			Username: h.remote.Username,
			Disabled: h.remote.Disabled,
		}
	case api.MethodRemoteBuiltinConfigure:
		in := *in.(*api.RemoteBuiltinConfig)
		if strings.TrimSpace(in.Username) == "" {
			return errors.New("内置用户名不能为空")
		}
		if h.remote.Username == "" && in.Password == "" {
			return errors.New("首次配置内置用户必须设置密码")
		}
		h.remote.Username = in.Username
		if in.Password != "" {
			h.remotePass = in.Password
		}
		h.remote.Disabled = in.Disabled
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

func (h *fakeConfigHandler) Events() (<-chan api.Event, func()) {
	return h.events, func() {}
}

func (h *fakeConfigHandler) Controls() <-chan api.Message { return h.controls }

// startFakeEngine 在回环 TCP 上启动 HTTP RPC 服务，并写入发现文件。
func startFakeEngine(t *testing.T, dir string, h rpc.Handler, token string) func() {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = httpx.ServeListener(ctx, ln, token, h)
	}()
	info := engineinfo.Info{
		Version:   engineinfo.Version,
		Addr:      "tcp:" + ln.Addr().String(),
		Token:     token,
		Transport: rpc.TransportHTTP,
		PID:       os.Getpid(),
		ConfigDir: dir,
	}
	if err := engineinfo.Write(dir, info); err != nil {
		cancel()
		_ = ln.Close()
		t.Fatalf("write discovery: %v", err)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			_ = ln.Close()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Errorf("fake engine did not stop")
			}
			_ = engineinfo.RemoveIfToken(dir, token)
		})
	}
	t.Cleanup(stop)
	return stop
}

func runCLIWithInput(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut strings.Builder
	code := Run(args, strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestLiveSettingsViaRPC(t *testing.T) {
	dir := t.TempDir()
	h := newFakeConfigHandler()
	startFakeEngine(t, dir, h, "live-token")

	code, out, errOut := runCLIIn(t, dir, "set",
		"default_save_dir=/live/downloads",
		"max_concurrent=6",
		"min_chunk_size=8MiB")
	if code != 0 {
		t.Fatalf("live set exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if strings.Contains(errOut, "下次启动") || strings.Contains(errOut, "重启") {
		t.Errorf("实时模式不应打印重启提示: %q", errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, defaultDBFile)); !os.IsNotExist(err) {
		t.Errorf("实时模式不应创建或写入离线数据库: %v", err)
	}
	h.mu.Lock()
	got := h.settings
	h.mu.Unlock()
	if got.DefaultSaveDir != "/live/downloads" || got.MaxConcurrent != 6 || got.MinChunkSize != 8*1024*1024 {
		t.Errorf("引擎侧设置未实时更新: %+v", got)
	}

	code, out, errOut = runCLIIn(t, dir, "get", "--json", "default_save_dir", "max_concurrent")
	if code != 0 {
		t.Fatalf("live get exit=%d stderr=%s", code, errOut)
	}
	values := decodeJSONMap(t, out)
	if values["default_save_dir"] != "/live/downloads" || values["max_concurrent"].(float64) != 6 {
		t.Errorf("live get 结果不对: %v", values)
	}

	// import 走 RPC SaveSettings，不落离线库。
	payload := `{"version":1,"exported_at":"2026-01-01T00:00:00Z","settings":{"default_save_dir":"/imported","max_concurrent":9}}`
	code, out, errOut = runCLIWithInput(t, payload, "--config", dir, "import", "-")
	if code != 0 {
		t.Fatalf("live import exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if strings.Contains(errOut, "下次启动") || strings.Contains(errOut, "重启") {
		t.Errorf("live import 不应打印重启提示: %q", errOut)
	}
	h.mu.Lock()
	if h.settings.DefaultSaveDir != "/imported" || h.settings.MaxConcurrent != 9 {
		t.Errorf("live import 未更新引擎设置: %+v", h.settings)
	}
	h.mu.Unlock()

	// reset 走 RPC ResetSettings。
	code, out, errOut = runCLIIn(t, dir, "reset", "-y")
	if code != 0 {
		t.Fatalf("live reset exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if strings.Contains(errOut, "下次启动") || strings.Contains(errOut, "重启") {
		t.Errorf("live reset 不应打印重启提示: %q", errOut)
	}
	h.mu.Lock()
	if h.settings.MaxConcurrent != 3 {
		t.Errorf("live reset 后 max_concurrent = %d, want 3", h.settings.MaxConcurrent)
	}
	h.mu.Unlock()

	// reset-source-profiles 走 RPC。
	code, out, errOut = runCLIIn(t, dir, "reset-source-profiles")
	if code != 0 {
		t.Fatalf("live reset-source-profiles exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if strings.Contains(errOut, "下次启动") || strings.Contains(errOut, "重启") {
		t.Errorf("live reset-source-profiles 不应打印重启提示: %q", errOut)
	}
	h.mu.Lock()
	resets := h.profilesReset
	h.mu.Unlock()
	if resets != 1 {
		t.Errorf("profilesReset = %d, want 1", resets)
	}
	if _, err := os.Stat(filepath.Join(dir, defaultDBFile)); !os.IsNotExist(err) {
		t.Errorf("实时模式全程不应创建离线数据库: %v", err)
	}
}

func TestLiveRemoteUserAndBindingsViaRPC(t *testing.T) {
	dir := t.TempDir()
	h := newFakeConfigHandler()
	h.bindings = []api.OAuthBinding{
		{Provider: "github", Subject: "u1", Username: "alice"},
		{Provider: "linuxdo", Subject: "u2", Username: "alice"},
	}
	startFakeEngine(t, dir, h, "remote-token")

	// 首次配置同时设置用户名、密码与禁用状态。
	code, out, errOut := runCLIIn(t, dir, "set",
		"remote_username=alice",
		"remote_password=s3cret",
		"remote_user_disabled=true")
	if code != 0 {
		t.Fatalf("live remote configure exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	h.mu.Lock()
	if h.remote.Username != "alice" || h.remotePass != "s3cret" || !h.remote.Disabled {
		t.Errorf("引擎侧内置用户不对: remote=%+v pass=%q", h.remote, h.remotePass)
	}
	h.mu.Unlock()

	code, out, errOut = runCLIIn(t, dir, "get", "--json",
		"remote_username", "remote_password", "remote_user_disabled")
	if code != 0 {
		t.Fatalf("live remote get exit=%d stderr=%s", code, errOut)
	}
	values := decodeJSONMap(t, out)
	if values["remote_username"] != "alice" || values["remote_password"] != "***" || values["remote_user_disabled"] != true {
		t.Errorf("live remote get 结果不对: %v", values)
	}

	// 只改用户名时保留密码，不能把密码清空。
	code, out, errOut = runCLIIn(t, dir, "set", "remote_username=alice2")
	if code != 0 {
		t.Fatalf("live rename exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	h.mu.Lock()
	if h.remote.Username != "alice2" || h.remotePass != "s3cret" || !h.remote.Disabled {
		t.Errorf("live rename 后不对: remote=%+v pass=%q", h.remote, h.remotePass)
	}
	h.mu.Unlock()

	// 只取消禁用时同样保留用户名与密码。
	code, out, errOut = runCLIIn(t, dir, "set", "remote_user_disabled=false")
	if code != 0 {
		t.Fatalf("live enable exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	h.mu.Lock()
	if h.remote.Username != "alice2" || h.remotePass != "s3cret" || h.remote.Disabled {
		t.Errorf("live enable 后不对: remote=%+v pass=%q", h.remote, h.remotePass)
	}
	h.mu.Unlock()

	// OAuth 绑定查询与解绑走 RPC。
	code, out, errOut = runCLIIn(t, dir, "oauth-bindings", "--json")
	if code != 0 {
		t.Fatalf("live oauth-bindings exit=%d stderr=%s", code, errOut)
	}
	var listing struct {
		Bindings []oauthBindingView `json:"bindings"`
	}
	if err := json.Unmarshal([]byte(out), &listing); err != nil {
		t.Fatalf("解析绑定列表失败: %v\n%s", err, out)
	}
	if len(listing.Bindings) != 2 || listing.Bindings[0].Provider != "github" {
		t.Errorf("live oauth-bindings 结果不对: %+v", listing.Bindings)
	}

	code, out, errOut = runCLIIn(t, dir, "unbind-oauth", "github", "u1")
	if code != 0 {
		t.Fatalf("live unbind exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	h.mu.Lock()
	bindings := append([]api.OAuthBinding(nil), h.bindings...)
	h.mu.Unlock()
	if len(bindings) != 1 || bindings[0].Provider != "linuxdo" {
		t.Errorf("live unbind 后绑定列表不对: %+v", bindings)
	}
	if _, err := os.Stat(filepath.Join(dir, defaultAuthDBFile)); !os.IsNotExist(err) {
		t.Errorf("实时模式不应创建离线认证库: %v", err)
	}
}

func TestLiveRPCErrorDoesNotFallbackOffline(t *testing.T) {
	dir := t.TempDir()
	h := newFakeConfigHandler()
	h.saveErr = errors.New("模拟业务拒绝保存")
	startFakeEngine(t, dir, h, "err-token")

	code, _, errOut := runCLIIn(t, dir, "set", "max_concurrent=5")
	if code == 0 {
		t.Fatal("RPC 保存失败时应返回非零退出码")
	}
	if !strings.Contains(errOut, "模拟业务拒绝保存") {
		t.Errorf("应透传 RPC 错误，stderr=%s", errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, defaultDBFile)); !os.IsNotExist(err) {
		t.Errorf("RPC 业务错误不应静默回退并创建离线数据库: %v", err)
	}
	h.mu.Lock()
	if h.settings.MaxConcurrent == 5 {
		t.Error("保存失败后引擎设置不应变化")
	}
	h.mu.Unlock()
}

func TestStaleOrCorruptDiscoveryFallsBackOffline(t *testing.T) {
	t.Run("stale-endpoint", func(t *testing.T) {
		dir := t.TempDir()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		if err := engineinfo.Write(dir, engineinfo.Info{
			Version:   engineinfo.Version,
			Addr:      "tcp:" + addr,
			Token:     "stale",
			Transport: rpc.TransportHTTP,
			PID:       999999,
			ConfigDir: dir,
		}); err != nil {
			t.Fatalf("write discovery: %v", err)
		}
		code, out, errOut := runCLIIn(t, dir, "set", "max_concurrent=7")
		if code != 0 {
			t.Fatalf("回退离线 set exit=%d stdout=%s stderr=%s", code, out, errOut)
		}
		if !strings.Contains(errOut, restartHint) {
			t.Errorf("离线回退应打印重启提示: %q", errOut)
		}
		if _, err := os.Stat(filepath.Join(dir, defaultDBFile)); err != nil {
			t.Errorf("离线回退应写入配置数据库: %v", err)
		}
		code, out, _ = runCLIIn(t, dir, "get", "max_concurrent")
		if code != 0 || !strings.Contains(out, "max_concurrent = 7") {
			t.Errorf("离线回退设置未持久化: code=%d out=%s", code, out)
		}
	})

	t.Run("corrupt-file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(engineinfo.Path(dir), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runCLIIn(t, dir, "set", "max_concurrent=8")
		if code != 0 {
			t.Fatalf("损坏发现文件回退 exit=%d stdout=%s stderr=%s", code, out, errOut)
		}
		if !strings.Contains(errOut, restartHint) {
			t.Errorf("离线回退应打印重启提示: %q", errOut)
		}
		if _, err := os.Stat(filepath.Join(dir, defaultDBFile)); err != nil {
			t.Errorf("损坏发现文件时应回退离线写入: %v", err)
		}
	})
}
