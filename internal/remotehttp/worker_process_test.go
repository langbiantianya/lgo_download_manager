// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

//go:build !windows

package remotehttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/remoteauth"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/rpc/addr"
)

// fakeWorkerEnv 让测试二进制以「假 worker」身份运行：真实 lgdm-engine 在
// worker 模式下监听 unix socket 并提供 /lgdm.v1.DownloadService/*，这里用
// 同一启动协议的最小实现，验证监督者侧的进程拉起、socket 校验、反向代理
// 与崩溃重拉，不依赖外部构建产物。
const fakeWorkerEnv = "LDM_TEST_FAKE_WORKER_PROCESS"

func TestMain(m *testing.M) {
	if os.Getenv(fakeWorkerEnv) == "1" {
		os.Exit(runFakeWorkerProcess())
	}
	os.Exit(m.Run())
}

func runFakeWorkerProcess() int {
	listen := strings.TrimSpace(os.Getenv(rpc.EnvEngineListen))
	token := strings.TrimSpace(os.Getenv(rpc.EnvEngineToken))
	if listen == "" || token == "" {
		fmt.Fprintln(os.Stderr, "fake worker: 缺少 LISTEN 或 TOKEN 环境变量")
		return 2
	}
	if os.Getenv(EnvRemoteWorker) != "1" || os.Getenv(rpc.EnvEngineTransport) != rpc.TransportHTTP {
		fmt.Fprintln(os.Stderr, "fake worker: 缺少 LDM_REMOTE_WORKER=1 或 http 传输标记")
		return 2
	}
	a, err := addr.Parse(listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fake worker: 解析监听地址: %v\n", err)
		return 2
	}
	ln, cleanup, err := addr.Listen(a)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fake worker: 监听: %v\n", err)
		return 2
	}
	defer cleanup()

	mux := http.NewServeMux()
	mux.HandleFunc(servicePrefix, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		method := strings.TrimPrefix(r.URL.Path, servicePrefix)
		body, _ := io.ReadAll(r.Body)
		if method == api.MethodGetSettings {
			// dialWorker 用 get_settings 做一次就绪握手；返回任意 200 即可。
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{}")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"method":     method,
			"body":       string(body),
			"pid":        os.Getpid(),
			"worker_env": os.Getenv(EnvRemoteWorker),
			"home":       os.Getenv("HOME"),
			"config_arg": fakeWorkerConfigArg(),
		})
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()

	// 与 lgdm-engine 一致：stdin EOF 或 SIGTERM 时优雅退出。
	wait := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(wait)
	}()
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-wait:
	case <-sigs:
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	return 0
}

func fakeWorkerConfigArg() string {
	for i := 1; i+1 < len(os.Args); i++ {
		if os.Args[i] == "--config" {
			return os.Args[i+1]
		}
	}
	return ""
}

// e2eSystemAuth 用当前进程的 uid/gid 校验名为 sysworker 的系统账号：无需
// root 即可真实走通「系统用户 → setuid worker 池」整条分支（同 uid 时
// setWorkerCredential 跳过切换，其余权限校验保持不变）。
type e2eSystemAuth struct {
	info     SystemUserInfo
	password string
}

func (a e2eSystemAuth) Authenticate(username, password string) (SystemUserInfo, error) {
	if username != "sysworker" || password != a.password {
		return SystemUserInfo{}, errors.New("bad credentials")
	}
	return a.info, nil
}

func (a e2eSystemAuth) Lookup(username string) (SystemUserInfo, error) {
	if username != "sysworker" {
		return SystemUserInfo{}, errors.New("no such user")
	}
	return a.info, nil
}

func (a e2eSystemAuth) AccountUsable(username string) (bool, error) {
	if username != "sysworker" {
		return false, errors.New("no such user")
	}
	return true, nil
}

// TestWorkerPoolRealProcessProxyAndRespawn 端到端验证 worker 池：
// 登录系统用户 → 真实子进程拉起 → unix socket 0600/目录0700/属主校验 →
// 反向代理把会话 token 换成 worker token 并透传请求体 → 杀掉 worker 后
// 下一次请求自动重拉新进程。
func TestWorkerPoolRealProcessProxyAndRespawn(t *testing.T) {
	t.Setenv(fakeWorkerEnv, "1")

	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	home := t.TempDir()
	dataRoot := t.TempDir()
	// unix socket 的 sun_path 上限约 108 字节，测试用短目录避免撞上路径长度限制。
	runtimeDir, err := os.MkdirTemp("", "lgdmrt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtimeDir) })
	sysAuth := e2eSystemAuth{
		info:     SystemUserInfo{UID: os.Getuid(), GID: os.Getgid(), HomeDir: home},
		password: "sys-pass",
	}

	pool, err := NewWorkerPool(PoolOptions{
		EnginePath: os.Args[0],
		RuntimeDir: runtimeDir,
		DataRoot:   dataRoot,
		Idle:       time.Minute,
		SystemAuth: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	s, err := NewServer(Config{
		Host: "127.0.0.1", Port: 18082, Mode: ModeAPI,
		AuthDB: db, LocalHandler: &fakeService{},
		SystemAuth: sysAuth, Pool: pool, DataRoot: dataRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	routes := s.routes()

	// 系统账号密码登录：用户初次认证时幂等落地 system 绑定行。
	loginBody, _ := json.Marshal(map[string]string{"username": "sysworker", "password": "sys-pass"})
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/auth/login", bytes.NewReader(loginBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("系统用户登录失败: %d %s", rec.Code, rec.Body.String())
	}
	var loginOut struct {
		Token string `json:"token"`
		User  struct {
			Kind string `json:"kind"`
		} `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &loginOut); err != nil || loginOut.Token == "" {
		t.Fatalf("登录响应缺少 token: %v %s", err, rec.Body.String())
	}
	if loginOut.User.Kind != string(remoteauth.UserSystem) {
		t.Fatalf("登录用户种类 = %q, want system", loginOut.User.Kind)
	}

	// 首次业务请求会真实拉起 worker 子进程并经反向代理转发。
	call := func(body string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, servicePrefix+api.MethodList, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+loginOut.Token)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	code, out := call(`{"probe":"first"}`)
	if code != http.StatusOK {
		t.Fatalf("代理请求失败: %d %v", code, out)
	}
	if out["method"] != api.MethodList || out["body"] != `{"probe":"first"}` {
		t.Fatalf("请求未原样透传到 worker: %v", out)
	}
	if out["worker_env"] != "1" || out["home"] != home {
		t.Fatalf("worker 环境标记/家目录不对: %v", out)
	}
	if got := out["config_arg"]; got != filepath.Join(dataRoot, string(remoteauth.UserSystem), "sysworker") {
		t.Fatalf("worker 配置目录 = %v，应为隔离的用户数据目录", got)
	}
	pid := int(out["pid"].(float64))
	if pid <= 0 || pid == os.Getpid() {
		t.Fatalf("worker 应是独立子进程，pid=%d", pid)
	}

	// socket 文件与所在目录权限、属主必须满足隔离约束。
	socks, err := filepath.Glob(filepath.Join(runtimeDir, "u-*", "r-*.sock"))
	if err != nil || len(socks) != 1 {
		t.Fatalf("应只有一个 worker socket，实际 %v (%v)", socks, err)
	}
	fi, err := os.Stat(socks[0])
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket 权限 = %04o，应为 0600", fi.Mode().Perm())
	}
	if di, err := os.Stat(filepath.Dir(socks[0])); err != nil || di.Mode().Perm() != 0o700 {
		t.Fatalf("socket 目录权限不对: %v %v", di, err)
	}
	if err := verifySocketPrivate(socks[0], os.Getuid(), os.Getgid()); err != nil {
		t.Fatalf("真实 worker socket 未通过隔离校验: %v", err)
	}
	if di, err := os.Stat(filepath.Join(dataRoot, string(remoteauth.UserSystem), "sysworker")); err != nil || di.Mode().Perm() != 0o700 {
		t.Fatalf("用户数据目录权限不对: %v %v", di, err)
	}

	// 杀掉 worker：下一次请求应由监督者重拉一个新进程（pid 变化）。
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill worker: %v", err)
	}
	var newPID int
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		code, out = call(`{"probe":"second"}`)
		if code == http.StatusOK {
			if p, ok := out["pid"].(float64); ok {
				newPID = int(p)
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if newPID == 0 || newPID == pid {
		t.Fatalf("worker 被杀后未自动重拉：old pid=%d new pid=%d", pid, newPID)
	}
	if out["body"] != `{"probe":"second"}` {
		t.Fatalf("重拉后的 worker 未正确处理请求: %v", out)
	}

	// 关闭池：子进程退出、socket 文件清理。
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(socks[0]); !os.IsNotExist(err) {
		t.Fatalf("Close 后 socket 应被清理: %v", err)
	}
	exited := false
	for i := 0; i < 40; i++ {
		if err := syscall.Kill(newPID, 0); errors.Is(err, syscall.ESRCH) {
			exited = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !exited {
		t.Fatalf("Close 后 worker 进程 %d 仍存活", newPID)
	}
}

// TestWorkerPoolFallsBackToShortRuntimeDir 验证运行时目录过长时改用短临时
// 目录，避免 unix socket 路径超过 sun_path 上限导致 worker 无法握手。
func TestWorkerPoolFallsBackToShortRuntimeDir(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("x", 80))
	p, err := NewWorkerPool(PoolOptions{
		EnginePath: os.Args[0],
		RuntimeDir: long,
		DataRoot:   t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	pp, ok := p.(*pool)
	if !ok {
		t.Fatalf("NewWorkerPool 返回类型 %T", p)
	}
	if pp.runtimed == long || !pp.tempRuntime {
		t.Fatalf("长路径应回退到短临时目录: %q", pp.runtimed)
	}
	sock := filepath.Join(pp.runtimed, "u-"+shortUserDir("u1"), "r-01234567.sock")
	if len(sock) > 108 {
		t.Fatalf("socket 路径仍过长(%d): %s", len(sock), sock)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pp.runtimed); !os.IsNotExist(err) {
		t.Fatalf("Close 后临时运行时目录应清理: %v", err)
	}
}
