// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"lgo_download_manager/internal/remoteauth"
)

// newOAuthTestServer 起一个最小 OIDC IdP 和监督者，userinfo 的 claims 由
// 参数决定；返回监督者的路由与认证库供断言绑定结果。
func newOAuthTestServer(t *testing.T, claims map[string]any, sysAuth SystemAuthenticator) (http.Handler, *remoteauth.DB) {
	t.Helper()
	return newOAuthTestServerOpts(t, claims, sysAuth, false)
}

// newOAuthTestServerOpts 与 newOAuthTestServer 相同，但可以打开「信任反代」
// 开关，用来验证 X-Forwarded-* 头的处理。
func newOAuthTestServerOpts(t *testing.T, claims map[string]any, sysAuth SystemAuthenticator, trustProxy bool) (http.Handler, *remoteauth.DB) {
	t.Helper()
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code_verifier") == "" {
				http.Error(w, "bad token request", http.StatusBadRequest)
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"access_token": "idp-token"})
		case "/userinfo":
			if r.Header.Get("Authorization") != "Bearer idp-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			writeJSON(w, http.StatusOK, claims)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(idp.Close)

	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ConfigureBuiltinUser("alice", "secret"); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Host: "127.0.0.1", Port: 18081, Mode: ModeAPI,
		AuthDB: db, LocalHandler: &fakeService{},
		SystemAuth: sysAuth,
		Pool:       &fakePool{token: "worker-token"},
		DataRoot:   t.TempDir(),
		TrustProxy: trustProxy,
		OAuth: &OAuthConfig{
			Provider: "testidp", ClientID: "client", ClientSecret: "secret",
			AuthorizationEndpoint: idp.URL + "/authorize",
			TokenEndpoint:         idp.URL + "/token",
			UserinfoEndpoint:      idp.URL + "/userinfo",
			UsernameClaim:         "preferred_username",
			PathsClaim:            "allowed_paths",
		},
	}
	s, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s.routes(), db
}

func oauthStartState(t *testing.T, h http.Handler) (string, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://lgdm.local/auth/oauth/testidp/start", http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("start 失败: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		URL   string `json:"url"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(out.URL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("code_challenge_method") != "S256" || u.Query().Get("code_challenge") == "" {
		t.Fatalf("缺少 PKCE 参数: %s", out.URL)
	}
	if !strings.HasSuffix(u.Query().Get("redirect_uri"), "/auth/oauth/testidp/callback") {
		t.Fatalf("redirect_uri 不对: %s", out.URL)
	}
	return out.State, u.Query().Get("state")
}

func TestOAuthFlowBindsExistingBuiltin(t *testing.T) {
	h, db := newOAuthTestServer(t, map[string]any{
		"sub": "sub-1", "preferred_username": "alice", "allowed_paths": []any{"/data/a", "/data/b"},
	}, nil)
	state, stateInURL := oauthStartState(t, h)
	if state != stateInURL {
		t.Fatal("state 与授权 URL 不一致")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"http://lgdm.local/auth/oauth/testidp/callback?code=abc&state="+url.QueryEscape(state), http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("callback 失败: %d %s", rec.Code, rec.Body.String())
	}
	var out struct{ Token string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Token == "" {
		t.Fatalf("未签发会话: %v %s", err, rec.Body.String())
	}
	u, err := db.ResolveSession(out.Token)
	if err != nil || u == nil || u.Username != "alice" || u.Kind != remoteauth.UserBuiltin {
		t.Fatalf("会话用户不对: %+v %v", u, err)
	}
	bound, err := db.FindIdentityBySubject("testidp", "sub-1")
	if err != nil || bound == nil || bound.ID != u.ID {
		t.Fatalf("identity 未绑定: %+v %v", bound, err)
	}
	paths, err := db.GetPaths(u.ID)
	if err != nil || len(paths) != 2 || paths[0] != "/data/a" {
		t.Fatalf("路径 claim 未落地: %v %v", paths, err)
	}
	// state 一次性：重放必须失败。
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"http://lgdm.local/auth/oauth/testidp/callback?code=abc&state="+url.QueryEscape(state), http.NoBody))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("重放 state 应当失败: %d", rec.Code)
	}
}

func TestOAuthFlowRejectsUnknownUser(t *testing.T) {
	h, db := newOAuthTestServer(t, map[string]any{
		"sub": "sub-2", "preferred_username": "nobody",
	}, nil)
	state, _ := oauthStartState(t, h)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"http://lgdm.local/auth/oauth/testidp/callback?code=abc&state="+url.QueryEscape(state), http.NoBody))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("不存在账号应当拒绝: %d %s", rec.Code, rec.Body.String())
	}
	u, err := db.GetUserByUsername("nobody")
	if err != nil || u != nil {
		t.Fatalf("绝不能自动创建账号: %+v %v", u, err)
	}
}

func TestOAuthFlowBindsSystemUser(t *testing.T) {
	h, db := newOAuthTestServer(t, map[string]any{
		"sub": "sub-3", "preferred_username": "sysuser",
	}, fakeSystemAuth{})
	state, _ := oauthStartState(t, h)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"http://lgdm.local/auth/oauth/testidp/callback?code=abc&state="+url.QueryEscape(state), http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("系统用户绑定失败: %d %s", rec.Code, rec.Body.String())
	}
	u, err := db.FindIdentityBySubject("testidp", "sub-3")
	if err != nil || u == nil || u.Kind != remoteauth.UserSystem {
		t.Fatalf("未绑定系统用户: %+v %v", u, err)
	}
	if _, err := db.ResolveSession(tokenFromCallback(t, rec)); err != nil {
		t.Fatal(err)
	}
}

func tokenFromCallback(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var out struct{ Token string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Token
}

// TestOAuthCallbackRejectsDisabledUser 验证禁用用户不能借已绑定的 OAuth
// identity 绕过密码登录限制拿到新会话。
func TestOAuthCallbackRejectsDisabledUser(t *testing.T) {
	h, db := newOAuthTestServer(t, map[string]any{
		"sub": "sub-disabled", "preferred_username": "alice",
	}, nil)
	u, err := db.GetUserByUsername("alice")
	if err != nil || u == nil {
		t.Fatalf("读取内置用户: %v", err)
	}
	if err := db.SetDisabled(u.ID, true); err != nil {
		t.Fatal(err)
	}
	state, _ := oauthStartState(t, h)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"http://lgdm.local/auth/oauth/testidp/callback?code=abc&state="+url.QueryEscape(state), http.NoBody))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("禁用用户 OAuth 登录应拒绝: %d %s", rec.Code, rec.Body.String())
	}
}

// TestOAuthCallbackRejectsSystemUserWhenAuthDisabled 验证系统认证关闭后，
// 之前绑定过的系统用户 identity 不能再通过 OAuth 签发会话。
func TestOAuthCallbackRejectsSystemUserWhenAuthDisabled(t *testing.T) {
	h, db := newOAuthTestServer(t, map[string]any{
		"sub": "sub-sys", "preferred_username": "sysuser",
	}, nil)
	u, err := db.CreateSystemUser("sysuser")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.BindIdentity("testidp", "sub-sys", u.ID); err != nil {
		t.Fatal(err)
	}
	state, _ := oauthStartState(t, h)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"http://lgdm.local/auth/oauth/testidp/callback?code=abc&state="+url.QueryEscape(state), http.NoBody))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("系统认证关闭时系统用户 OAuth 登录应拒绝: %d %s", rec.Code, rec.Body.String())
	}
}

// TestOAuthFlowDoesNotBindDisabledUser 验证首次 OAuth 绑定遇到禁用账号时
// 直接拒绝且不留下 identity 绑定行。
func TestOAuthFlowDoesNotBindDisabledUser(t *testing.T) {
	h, db := newOAuthTestServer(t, map[string]any{
		"sub": "sub-disabled-new", "preferred_username": "alice",
	}, nil)
	u, err := db.GetUserByUsername("alice")
	if err != nil || u == nil {
		t.Fatalf("读取内置用户: %v", err)
	}
	if err := db.SetDisabled(u.ID, true); err != nil {
		t.Fatal(err)
	}
	state, _ := oauthStartState(t, h)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"http://lgdm.local/auth/oauth/testidp/callback?code=abc&state="+url.QueryEscape(state), http.NoBody))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("禁用账号不应绑定 OAuth: %d %s", rec.Code, rec.Body.String())
	}
	bound, err := db.FindIdentityBySubject("testidp", "sub-disabled-new")
	if err != nil || bound != nil {
		t.Fatalf("禁用账号不应产生绑定记录: %+v %v", bound, err)
	}
}

// TestOAuthRejectsSecondSubjectForSameUser 验证同一 provider 下账号只允许
// 绑定一个身份：已绑定后，另一个 subject 用同名 claim 再次登录必须被拒绝，
// 否则 IdP 上任何能自选用户名的账号都能抢绑。
func TestOAuthRejectsSecondSubjectForSameUser(t *testing.T) {
	h, db := newOAuthTestServer(t, map[string]any{
		"sub": "sub-attacker", "preferred_username": "alice",
	}, nil)
	u, err := db.GetUserByUsername("alice")
	if err != nil || u == nil {
		t.Fatalf("读取内置用户: %v", err)
	}
	// 合法用户已绑定 sub-legit。
	if err := db.BindIdentity("testidp", "sub-legit", u.ID); err != nil {
		t.Fatal(err)
	}
	state, _ := oauthStartState(t, h)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"http://lgdm.local/auth/oauth/testidp/callback?code=abc&state="+url.QueryEscape(state), http.NoBody))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("第二个 subject 不应绑定到同一账号: %d %s", rec.Code, rec.Body.String())
	}
	bound, err := db.FindIdentityBySubject("testidp", "sub-attacker")
	if err != nil || bound != nil {
		t.Fatalf("不应留下攻击者的绑定记录: %+v %v", bound, err)
	}
}

// TestOAuthStartRateLimited 验证未认证的授权入口按 IP 限流。
func TestOAuthStartRateLimited(t *testing.T) {
	h, _ := newOAuthTestServer(t, map[string]any{"sub": "sub-1"}, nil)
	limited := false
	for i := 0; i < oauthStartLimit+5; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://lgdm.local/auth/oauth/testidp/start", http.NoBody))
		if rec.Code == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatalf("授权入口应当在 %d 次后被限流", oauthStartLimit)
	}
}

// TestOAuthRedirectURIHonorsForwardedProto 验证信任反代时回调地址用
// X-Forwarded-Proto 的协议，否则 TLS 终止在反代上的部署拿到的回调是 http。
func TestOAuthRedirectURIHonorsForwardedProto(t *testing.T) {
	h, _ := newOAuthTestServerOpts(t, map[string]any{"sub": "sub-1"}, nil, true)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://lgdm.local/auth/oauth/testidp/start", http.NoBody)
	req.Header.Set("X-Forwarded-Proto", "https")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("start 失败: %d %s", rec.Code, rec.Body.String())
	}
	var out struct{ URL string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(out.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("redirect_uri"); !strings.HasPrefix(got, "https://") {
		t.Fatalf("回调地址应使用 https: %s", got)
	}
}
