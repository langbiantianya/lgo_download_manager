// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/remoteauth"
)

// fakeService 是进程内 appservice 的桩（实现 httpx.Handler）。它记录收到的
// 方法，并用 api.Spec 约定的类型回填 out，验证内置用户请求确实直连 appservice。
type fakeService struct {
	gotMethod string
	gotListIn *api.ListParams
}

func (f *fakeService) Call(_ context.Context, method string, in, out any) error {
	f.gotMethod = method
	switch method {
	case api.MethodList:
		if p, ok := in.(*api.ListParams); ok {
			f.gotListIn = p
		}
		if r, ok := out.(*api.ListResult); ok {
			r.Tasks = []*api.Task{}
		}
	}
	return nil
}
func (f *fakeService) Events() (<-chan api.Event, func()) {
	ch := make(chan api.Event)
	close(ch)
	return ch, func() {}
}
func (f *fakeService) Controls() <-chan api.Message {
	ch := make(chan api.Message)
	close(ch)
	return ch
}

// fakePool 返回一个连到 httptest 服务器的 handle，用于验证系统用户反向代理。
type fakePool struct {
	baseURL string
	token   string
	used    bool
}

func (p *fakePool) Acquire(_ context.Context, _ WorkerIdentity) (*WorkerHandle, error) {
	p.used = true
	return &WorkerHandle{
		client:  http.DefaultClient,
		baseURL: p.baseURL,
		token:   p.token,
	}, nil
}
func (p *fakePool) Close() error { return nil }

// fakeSystemAuth 通过任意密码校验，供系统用户登录路径测试。
type fakeSystemAuth struct{}

func (fakeSystemAuth) Authenticate(_, _ string) (SystemUserInfo, error) {
	return SystemUserInfo{UID: 1000, GID: 1000, HomeDir: "/home/sysuser"}, nil
}
func (fakeSystemAuth) Lookup(_ string) (SystemUserInfo, error) {
	return SystemUserInfo{UID: 1000, GID: 1000, HomeDir: "/home/sysuser"}, nil
}

func (fakeSystemAuth) AccountUsable(_ string) (bool, error) { return true, nil }

func newTestServer(t *testing.T, svc *fakeService, sysAuth SystemAuthenticator, pool WorkerPool) (*Server, *remoteauth.DB) {
	t.Helper()
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ConfigureBuiltinUser("alice", "secret"); err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		Host: "127.0.0.1", Port: 18080, Mode: ModeAPI,
		AuthDB: db, LocalHandler: svc,
	}
	if sysAuth != nil || pool != nil {
		cfg.SystemAuth = sysAuth
		cfg.Pool = pool
		cfg.DataRoot = t.TempDir()
	}
	s, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s, db
}

func login(t *testing.T, s *Server, user, pass string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("登录失败: %d %s", rec.Code, rec.Body.String())
	}
	var out struct{ Token string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Token
}

func callMethod(s *Server, token, method, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, servicePrefix+method, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

// TestBuiltinUsesInProcessAppservice 验证唯一内置用户的业务请求直接在进程内
// 交给 appservice：请求体被解码为契约类型、响应回写，且不触达 worker 池。
func TestBuiltinUsesInProcessAppservice(t *testing.T) {
	svc := &fakeService{}
	pool := &fakePool{baseURL: "http://127.0.0.1:1" + servicePrefix, token: "x"}
	s, _ := newTestServer(t, svc, nil, pool)
	token := login(t, s, "alice", "secret")

	rec := callMethod(s, token, api.MethodList, `{"filter":"all","sort":"name"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("进程内调用返回 %d: %s", rec.Code, rec.Body.String())
	}
	if svc.gotMethod != api.MethodList {
		t.Fatalf("appservice 收到方法 = %q, want %q", svc.gotMethod, api.MethodList)
	}
	if svc.gotListIn == nil || string(svc.gotListIn.Filter) != "all" {
		t.Fatalf("请求体未按契约解码: %+v", svc.gotListIn)
	}
	if !strings.Contains(rec.Body.String(), `"tasks":[]`) {
		t.Fatalf("响应体未回写: %s", rec.Body.String())
	}
	if pool.used {
		t.Fatal("内置用户不应触达 worker 池（数据应与主引擎互通）")
	}
}

// TestSystemUserProxiesToWorker 验证系统用户请求被反向代理到该用户的 worker：
// 会话 token 被换成 worker token，请求体透传，响应原样回写。
func TestSystemUserProxiesToWorker(t *testing.T) {
	seenAuth, seenBody := "", ""
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		seenBody = string(b)
		w.Header().Set("X-Worker", "yes")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[],"from":"worker"}`))
	}))
	defer worker.Close()

	svc := &fakeService{}
	pool := &fakePool{baseURL: worker.URL + servicePrefix, token: "worker-secret-token"}
	s, db := newTestServer(t, svc, fakeSystemAuth{}, pool)
	if _, err := db.CreateSystemUser("sysuser"); err != nil {
		t.Fatal(err)
	}
	token := login(t, s, "sysuser", "anypass")

	rec := callMethod(s, token, api.MethodList, `{"filter":"downloading"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("代理返回 %d: %s", rec.Code, rec.Body.String())
	}
	if !pool.used {
		t.Fatal("系统用户请求未走 worker 池")
	}
	if seenAuth != "Bearer worker-secret-token" {
		t.Fatalf("worker 收到的 Authorization = %q", seenAuth)
	}
	if seenAuth == "Bearer "+token {
		t.Fatal("会话 token 泄漏到了 worker")
	}
	if !strings.Contains(seenBody, `"filter":"downloading"`) {
		t.Fatalf("请求体未透传给 worker: %s", seenBody)
	}
	if got := rec.Header().Get("X-Worker"); got != "yes" {
		t.Fatalf("上游响应头未透传: %q", got)
	}
	if svc.gotMethod != "" {
		t.Fatalf("系统用户请求不应落到本地 appservice: %q", svc.gotMethod)
	}
}

// TestAuthRequired 验证业务端点无会话 token 时被拒。
func TestAuthRequired(t *testing.T) {
	s, _ := newTestServer(t, &fakeService{}, nil, nil)
	rec := callMethod(s, "", api.MethodList, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("无 token 应返回 401，实际 %d", rec.Code)
	}
}

// TestLoginBadPassword 验证错误密码被拒且会话不签发。
func TestLoginBadPassword(t *testing.T) {
	s, _ := newTestServer(t, &fakeService{}, nil, nil)
	body, _ := json.Marshal(map[string]string{"username": "alice", "password": "wrong"})
	req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("错误密码应返回 401，实际 %d", rec.Code)
	}
}

// TestInvalidSessionTokenReturns401 验证未知/伪造 token 返回 401 而不是
// 因 ResolveSession 返回 (nil,nil) 触发 nil 解引用变成 500。
func TestInvalidSessionTokenReturns401(t *testing.T) {
	s, _ := newTestServer(t, &fakeService{}, nil, nil)
	rec := callMethod(s, "not-a-valid-token", api.MethodList, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("无效 token 应返回 401，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

// TestUnknownUsernameReturns401 验证不存在的用户名返回 401 而不是 panic。
func TestUnknownUsernameReturns401(t *testing.T) {
	s, _ := newTestServer(t, &fakeService{}, nil, nil)
	body, _ := json.Marshal(map[string]string{"username": "nobody", "password": "x"})
	req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未知用户名应返回 401，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

func TestDisabledUserForbidden(t *testing.T) {
	s, db := newTestServer(t, &fakeService{}, nil, nil)
	u, err := db.GetBuiltinUser()
	if err != nil || u == nil {
		t.Fatalf("读取内置用户失败: %v %+v", err, u)
	}
	if err := db.SetDisabled(u.ID, true); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"username": "alice", "password": "secret"})
	req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("禁用用户应返回 403，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

// TestSystemUserLoginRejectedWhenAuthDisabled 验证系统认证未开启时，系统账号
// 登录按认证失败处理（401），不用 403 泄露「这个用户名是系统用户」。
func TestSystemUserLoginRejectedWhenAuthDisabled(t *testing.T) {
	s, db := newTestServer(t, &fakeService{}, nil, nil)
	if _, err := db.CreateSystemUser("sysuser"); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"username": "sysuser", "password": "secret"})
	req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("系统认证未开启时系统用户登录应返回 401，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

// TestBusinessEndpointRejectsGET 验证业务端点只接受 POST：进程内通道与
// worker 通道的方法语义保持一致，写操作不会被 GET 触发。
func TestBusinessEndpointRejectsGET(t *testing.T) {
	s, _ := newTestServer(t, &fakeService{}, nil, nil)
	token := login(t, s, "alice", "secret")
	req := httptest.NewRequest(http.MethodGet, servicePrefix+api.MethodList, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET 业务端点应返回 405，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

// TestLoginRejectsWhenVerifiesSaturated 验证密码校验并发有上限：闸门占满时
// 登录请求按 429 拒绝，不排队无限堆积。
func TestLoginRejectsWhenVerifiesSaturated(t *testing.T) {
	s, _ := newTestServer(t, &fakeService{}, nil, nil)
	// 占满校验名额。
	for i := 0; i < maxConcurrentVerifies; i++ {
		s.verifySem <- struct{}{}
	}
	prev := verifyWaitTimeout
	verifyWaitTimeout = 200 * time.Millisecond
	defer func() { verifyWaitTimeout = prev }()
	body, _ := json.Marshal(map[string]string{"username": "alice", "password": "secret"})
	req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		s.routes().ServeHTTP(rec, req)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(verifyWaitTimeout + 2*time.Second):
		t.Fatal("登录请求没有在超时后返回")
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("校验名额耗尽时应返回 429，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

func TestLogoutRevokesSession(t *testing.T) {
	s, _ := newTestServer(t, &fakeService{}, nil, nil)
	token := login(t, s, "alice", "secret")
	req := httptest.NewRequest(http.MethodPost, "/auth/logout", http.NoBody)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("登出返回 %d: %s", rec.Code, rec.Body.String())
	}
	if rec2 := callMethod(s, token, api.MethodList, ""); rec2.Code != http.StatusUnauthorized {
		t.Fatalf("登出后旧 token 应失效，实际 %d", rec2.Code)
	}
}

// newStaticServer 构造 api_static 模式的监督者，静态目录由调用方准备。
func newStaticServer(t *testing.T, dir string) *Server {
	t.Helper()
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ConfigureBuiltinUser("alice", "secret"); err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(Config{
		Host: "127.0.0.1", Port: 18080, Mode: ModeAPIStatic, StaticDir: dir,
		AuthDB: db, LocalHandler: &fakeService{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStaticModeServesFilesAndSPAFallback(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>home</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "app.js"), []byte("console.log(1)"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := newStaticServer(t, dir).routes()

	do := func(method, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 根路径返回 index.html，无需登录。
	rec := do(http.MethodGet, "/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "home") {
		t.Fatalf("GET / = %d %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("index Content-Type = %q", ct)
	}
	// 真实静态文件按扩展名返回。
	rec = do(http.MethodGet, "/assets/app.js")
	if rec.Code != http.StatusOK || rec.Body.String() != "console.log(1)" {
		t.Fatalf("GET /assets/app.js = %d %q", rec.Code, rec.Body.String())
	}
	// 静态资源必须要求回源校验：前端随二进制分发，浏览器按启发式缓存
	// 直接用旧副本会让升级后的界面停留在上一版。
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-cache") {
		t.Fatalf("静态资源 Cache-Control = %q，期望包含 no-cache", cc)
	}
	// SPA 前端路由（无扩展名且未命中文件）回退 index.html。
	rec = do(http.MethodGet, "/tasks/123")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "home") {
		t.Fatalf("SPA 回退 = %d %q", rec.Code, rec.Body.String())
	}
	// 缺失的带扩展名资源必须 404，不能伪装成 HTML。
	rec = do(http.MethodGet, "/assets/missing.js")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("缺失静态资源应 404，实际 %d", rec.Code)
	}
	// 只接受 GET/HEAD。
	rec = do(http.MethodPost, "/")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST / 应 405，实际 %d", rec.Code)
	}
	// 认证端点与业务前缀不被静态托管接管。
	rec = do(http.MethodGet, "/auth/login")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("/auth/login 应仍由认证处理器接管(405)，实际 %d", rec.Code)
	}
	rec = do(http.MethodPost, servicePrefix+api.MethodList)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("业务端点应仍要求登录(401)，实际 %d", rec.Code)
	}
}

func TestStaticModeRejectsTraversalOutsideRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "web")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "secret.txt"), []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	fsys, err := staticSource(Config{StaticDir: root})
	if err != nil {
		t.Fatal(err)
	}
	h := staticHandler(fsys)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.URL.Path = "/../secret.txt"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "TOP-SECRET") {
		t.Fatalf("路径穿越泄露了根目录外的文件: %d %q", rec.Code, rec.Body.String())
	}
}

// TestStaticModeRejectsSymlinkOutsideRoot 验证软链接不能把读取带出根目录：
// 目录里指向外部文件的软链必须 404。
func TestStaticModeRejectsSymlinkOutsideRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "web")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "secret.txt")
	if err := os.WriteFile(outside, []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link.txt")); err != nil {
		t.Skipf("当前环境不支持软链接: %v", err)
	}
	fsys, err := staticSource(Config{StaticDir: root})
	if err != nil {
		t.Fatal(err)
	}
	h := staticHandler(fsys)
	req := httptest.NewRequest(http.MethodGet, "/link.txt", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "TOP-SECRET") {
		t.Fatalf("软链接泄露了根目录外的文件: %d %q", rec.Code, rec.Body.String())
	}
}

// TestStaticModeServesEmbeddedAssets 验证未配置目录时托管内嵌的前端资源，
// 不读文件系统。
func TestStaticModeServesEmbeddedAssets(t *testing.T) {
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := NewServer(Config{
		Host: "127.0.0.1", Port: 18080, Mode: ModeAPIStatic,
		AuthDB: db, LocalHandler: &fakeService{},
	})
	if err != nil {
		t.Fatalf("内嵌资源应可直接托管: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "LGDM Remote") {
		t.Fatalf("内嵌首页 = %d %q", rec.Code, rec.Body.String())
	}
}

// TestStaticModeRejectsSensitiveDir 验证系统目录不能被当作静态资源根目录。
func TestStaticModeRejectsSensitiveDir(t *testing.T) {
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, dir := range []string{"/etc", "/etc/lgdm", "/", "/proc"} {
		if _, err := NewServer(Config{
			Host: "127.0.0.1", Port: 18080, Mode: ModeAPIStatic, StaticDir: dir,
			AuthDB: db, LocalHandler: &fakeService{},
		}); err == nil {
			t.Fatalf("静态目录 %s 应被拒绝", dir)
		}
	}
}

func TestStaticModeRequiresValidDir(t *testing.T) {
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{
		"不存在":  filepath.Join(t.TempDir(), "missing"),
		"不是目录": file,
		"相对路径": "relative/dir",
	} {
		if _, err := NewServer(Config{
			Host: "127.0.0.1", Port: 18080, Mode: ModeAPIStatic, StaticDir: dir,
			AuthDB: db, LocalHandler: &fakeService{},
		}); err == nil {
			t.Fatalf("%s 时 NewServer 应报错", name)
		}
	}
	if _, err := NewServer(Config{
		Host: "127.0.0.1", Port: 18080, Mode: ModeAPIStatic, StaticDir: t.TempDir(),
		AuthDB: db, LocalHandler: &fakeService{},
	}); err != nil {
		t.Fatalf("合法静态目录应通过: %v", err)
	}
}

func TestNonLoopbackRequiresAuth(t *testing.T) {
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// 未配置内置用户、也未启用系统认证：非回环绑定必须拒绝。
	if _, err := NewServer(Config{
		Host: "0.0.0.0", Port: 18080, AuthDB: db, LocalHandler: &fakeService{},
	}); err == nil {
		t.Fatal("非回环绑定无认证来源时应报错")
	}
}

// TestPoolConcurrentBorrowRelease 验证并发请求借出的句柄各自 Release 后
// active 归零——否则长连接会被空闲回收误杀，或计数泄漏导致永不释放。
func TestPoolConcurrentBorrowRelease(t *testing.T) {
	p := &pool{
		workers:  make(map[string]*workerEntry),
		starting: make(map[string]*startState),
		idle:     time.Minute,
	}
	e := &workerEntry{
		id:     WorkerIdentity{UserID: "u1"},
		handle: &WorkerHandle{baseURL: "http://worker"},
		last:   time.Now(),
	}
	p.workers["u1"] = e

	const n = 8
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h, err := p.Acquire(context.Background(), WorkerIdentity{UserID: "u1"})
			if err != nil {
				t.Errorf("Acquire: %v", err)
				return
			}
			h.Release()
		}()
	}
	wg.Wait()

	p.mu.Lock()
	defer p.mu.Unlock()
	if e.active != 0 {
		t.Fatalf("active = %d, want 0（所有句柄都已归还）", e.active)
	}
}

// TestPoolAcquireWaitsForInFlightStart 验证同用户并发首请求只等待同一个
// 启动流程，不会各自拉起一个 worker 去抢 socket 路径。
func TestPoolAcquireWaitsForInFlightStart(t *testing.T) {
	p := &pool{
		workers:  make(map[string]*workerEntry),
		starting: make(map[string]*startState),
		idle:     time.Minute,
	}
	st := &startState{done: make(chan struct{})}
	p.starting["u1"] = st

	type result struct {
		h   *WorkerHandle
		err error
	}
	done := make(chan result, 1)
	go func() {
		h, err := p.Acquire(context.Background(), WorkerIdentity{UserID: "u1"})
		done <- result{h, err}
	}()

	p.mu.Lock()
	p.workers["u1"] = &workerEntry{
		id:     WorkerIdentity{UserID: "u1"},
		handle: &WorkerHandle{baseURL: "http://worker"},
		last:   time.Now(),
	}
	delete(p.starting, "u1")
	p.mu.Unlock()
	close(st.done)

	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.h == nil {
		t.Fatal("等待启动的调用者应拿到句柄")
	}
	r.h.Release()
}

func TestSanitizeUserIDRejectsDotPaths(t *testing.T) {
	for _, in := range []string{".", "..", ""} {
		if got := sanitizeUserID(in); got == "." || got == ".." || got == "" {
			t.Fatalf("sanitizeUserID(%q) = %q，不应保留路径片段", in, got)
		}
	}
}

// TestGuardWriterPreservesFlusher 验证 recoverMiddleware 的包装层不吞掉
// http.Flusher：系统用户反向代理转发的 NDJSON 事件流依赖它实时 flush。
func TestGuardWriterPreservesFlusher(t *testing.T) {
	rec := httptest.NewRecorder()
	seen := false
	h := recoverMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := w.(http.Flusher)
		if !ok {
			t.Error("guardWriter 未实现 http.Flusher")
			return
		}
		seen = true
		f.Flush()
	}))
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !seen || !rec.Flushed {
		t.Fatalf("Flush 未透传: seen=%v flushed=%v", seen, rec.Flushed)
	}
}

// TestAuthMethodsReportsLoginMethods 验证登录方式探测端点。
//
// 端点存在的意义是让前端知道「有没有 OAuth、provider 叫什么」：自定义
// provider 名只有服务端知道，前端猜不出来。同时它不能泄露 issuer /
// client_id / client_secret——那是未认证端点，不该往外送。
func TestAuthMethodsReportsLoginMethods(t *testing.T) {
	s, _ := newTestServer(t, &fakeService{}, nil, nil)

	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/methods", http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /auth/methods 应回 200，实际 %d", rec.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不是合法 JSON: %v (%s)", err, rec.Body.String())
	}
	if got["password"] != true {
		t.Fatalf("密码登录应始终可用，实际 %v", got["password"])
	}
	if got["oauth"] != false {
		t.Fatalf("未配置 OAuth 时 oauth 应为 false，实际 %v", got["oauth"])
	}
	if _, ok := got["oauth_provider"]; ok {
		t.Fatalf("未配置 OAuth 时不该有 oauth_provider: %v", got)
	}

	// 配置了 OAuth：只报 provider 名，其余配置一概不给。
	s.cfg.OAuth = &OAuthConfig{
		Provider:     "myidp",
		Issuer:       "https://idp.example.com",
		ClientID:     "demo-client",
		ClientSecret: "super-secret",
	}
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/methods", http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /auth/methods 应回 200，实际 %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "myidp") {
		t.Fatalf("响应应含 provider 名: %s", body)
	}
	for _, leak := range []string{"super-secret", "idp.example.com", "demo-client"} {
		if strings.Contains(body, leak) {
			t.Fatalf("响应泄露了 %q: %s", leak, body)
		}
	}

	// 只接受 GET。
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/auth/methods", http.NoBody))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /auth/methods 应回 405，实际 %d", rec.Code)
	}
}
