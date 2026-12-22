// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"lgo_download_manager/internal/remoteauth"
)

// oauthStartLimiter 按 IP 限制授权入口的调用频率。
//
// /start 是未认证端点，每次调用都会外呼一次 IdP；没有限制时它既是放大器，
// 也能把监督者的内存和出网带宽打满。
type oauthStartLimiter struct {
	mu        sync.Mutex
	hits      map[string]*startWindow
	now       func() time.Time
	lastPrune time.Time
}

type startWindow struct {
	count int
	start time.Time
}

func newOAuthStartLimiter() *oauthStartLimiter {
	now := time.Now
	return &oauthStartLimiter{hits: make(map[string]*startWindow), now: now, lastPrune: now()}
}

// allow 报告该 IP 当前是否还能发起授权请求。
func (l *oauthStartLimiter) allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.lastPrune) >= time.Minute {
		l.lastPrune = now
		for k, w := range l.hits {
			if now.Sub(w.start) >= time.Minute {
				delete(l.hits, k)
			}
		}
	}
	w := l.hits[ip]
	if w == nil || now.Sub(w.start) >= time.Minute {
		l.hits[ip] = &startWindow{count: 1, start: now}
		return true
	}
	if w.count >= oauthStartLimit {
		return false
	}
	w.count++
	return true
}

// OIDC 授权码 + PKCE。此流程只绑定**已存在**的账号：
//   - (provider, subject) 已有绑定 → 直接签发会话；
//   - 否则 claim 用户名命中唯一内置用户，或（CLI 开启系统认证时）命中已存在的
//     系统账号 → 绑定 identity 后签发会话；
//   - 都不命中 → 403，绝不自动创建账号。
//
// state 只存内存、10 分钟有效、一次性使用；服务重启会作废旧 state。

const (
	oauthStateTTL    = 10 * time.Minute
	oauthHTTPTimeout = 10 * time.Second
	// oauthMaxStates 是内存里同时保留的授权 state 上限。state 是一次性的，
	// 但 /start 是未认证端点：没有上限时攻击者可以不断调用把 map 撑大。
	oauthMaxStates = 256
	// oauthEndpointCacheTTL 是 OIDC discovery 端点的缓存时长。
	oauthEndpointCacheTTL = 10 * time.Minute
	// oauthStartLimit 是单个 IP 每分钟可发起的授权请求数。
	oauthStartLimit = 20
)

type oauthState struct {
	provider    string
	verifier    string
	redirectURI string
	endpoints   oauthEndpoints
	expires     time.Time
	created     time.Time
}

type oauthEndpoints struct {
	authorization string
	token         string
	userinfo      string
}

type discoveryDoc struct {
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
}

func randomURLToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// handleOAuth 分派 /auth/oauth/<provider>/start 与 /callback。
// provider 必须匹配设置里的配置，避免把 code 发到未配置的 IdP。
func (s *Server) handleOAuth(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.OAuth
	if cfg == nil {
		writeError(w, http.StatusNotFound, "未配置 OAuth")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/auth/oauth/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] != cfg.Provider {
		writeError(w, http.StatusNotFound, "未知的 OAuth provider")
		return
	}

	switch parts[1] {
	case "start":
		s.oauthStart(w, r, cfg)
	case "callback":
		s.oauthCallback(w, r, cfg)
	default:
		writeError(w, http.StatusNotFound, "未知的 OAuth 端点")
	}
}

// storeOAuthState 记住一个待用的 state。会清理过期条目，并在超过上限时
// 淘汰最旧的一条，避免未认证的 /start 把内存撑大。
func (s *Server) storeOAuthState(state string, st oauthState) {
	s.oauthMu.Lock()
	defer s.oauthMu.Unlock()
	now := time.Now()
	for k, v := range s.oauthStates {
		if now.After(v.expires) {
			delete(s.oauthStates, k)
		}
	}
	for len(s.oauthStates) >= oauthMaxStates {
		oldestKey := ""
		var oldest time.Time
		for k, v := range s.oauthStates {
			if oldestKey == "" || v.created.Before(oldest) {
				oldestKey, oldest = k, v.created
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.oauthStates, oldestKey)
	}
	s.oauthStates[state] = st
}

// takeOAuthState 取出并删除 state（一次性使用）。
func (s *Server) takeOAuthState(state string) (oauthState, bool) {
	s.oauthMu.Lock()
	defer s.oauthMu.Unlock()
	st, ok := s.oauthStates[state]
	delete(s.oauthStates, state)
	return st, ok
}

// oauthStart 生成 state/PKCE，返回供浏览器跳转的授权 URL（JSON）。
func (s *Server) oauthStart(w http.ResponseWriter, r *http.Request, cfg *OAuthConfig) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	// /start 是未认证端点：每次调用都会外呼一次 IdP（discovery），不限制
	// 就成了放大器。按 IP 限流后再继续。
	ip := clientIP(r, s.cfg.TrustProxy)
	if !s.oauthStartLimiter.allow(ip) {
		writeError(w, http.StatusTooManyRequests, "授权请求过于频繁，请稍后再试")
		return
	}
	endpoints, err := s.oauthResolveEndpoints(r.Context(), cfg)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	state, err := randomURLToken(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "生成 state 失败")
		return
	}
	verifier, err := randomURLToken(48)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "生成 PKCE verifier 失败")
		return
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	redirectURI := oauthRedirectURI(r, cfg.Provider, s.cfg.TrustProxy)
	s.storeOAuthState(state, oauthState{
		provider: cfg.Provider, verifier: verifier, redirectURI: redirectURI,
		endpoints: endpoints, expires: time.Now().Add(oauthStateTTL), created: time.Now(),
	})

	u, err := url.Parse(endpoints.authorization)
	if err != nil {
		writeError(w, http.StatusBadGateway, "授权端点 URL 非法")
		return
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", cfg.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", strings.Join(cfg.Scopes, " "))
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	writeJSON(w, http.StatusOK, map[string]any{
		"url": u.String(), "state": state,
	})
}

// oauthCallback 用 code + verifier 换 token、拉 claims，然后只绑定已有账号。
func (s *Server) oauthCallback(w http.ResponseWriter, r *http.Request, cfg *OAuthConfig) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	stateValue := r.URL.Query().Get("state")
	code := r.URL.Query().Get("code")
	if stateValue == "" || code == "" {
		writeError(w, http.StatusBadRequest, "缺少 state 或 code")
		return
	}
	st, ok := s.takeOAuthState(stateValue) // state 一次性，取出即删除。
	if !ok || time.Now().After(st.expires) || st.provider != cfg.Provider {
		writeError(w, http.StatusBadRequest, "state 无效或已过期")
		return
	}

	claims, err := s.oauthFetchClaims(r.Context(), cfg, st, code)
	if err != nil {
		writeError(w, http.StatusBadGateway, "OAuth 换取用户信息失败: "+err.Error())
		return
	}
	subject, _ := claimString(claims, "sub")
	username, _ := claimString(claims, cfg.UsernameClaim)
	if subject == "" || username == "" {
		writeError(w, http.StatusBadGateway, "OAuth claims 缺少 sub 或用户名")
		return
	}

	u, err := s.cfg.AuthDB.FindIdentityBySubject(cfg.Provider, subject)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询绑定失败")
		return
	}
	if u == nil {
		u, err = s.oauthBindExisting(r.Context(), cfg, username, subject)
		if err != nil {
			var forbidden *bindingError
			if errors.As(err, &forbidden) {
				writeError(w, http.StatusForbidden, forbidden.Error())
			} else {
				writeError(w, http.StatusInternalServerError, "绑定失败: "+err.Error())
			}
			return
		}
	}
	// 已存在的 identity 同样要过账号状态与系统认证门控：禁用用户不能借
	// OAuth 绕回会话，系统认证关闭时绑定过的系统用户也不能再登录。
	if u.Disabled {
		writeError(w, http.StatusForbidden, "用户已禁用")
		return
	}
	if u.Kind == remoteauth.UserSystem && s.cfg.SystemAuth == nil {
		writeError(w, http.StatusForbidden, "系统用户认证未启用（需要 --remote-system-auth）")
		return
	}
	if paths := claimPaths(claims, cfg.PathsClaim); len(paths) > 0 {
		if cfg.PathsClaimMode == PathsClaimAppend {
			err = s.cfg.AuthDB.AddPaths(u.ID, paths)
		} else {
			err = s.cfg.AuthDB.SetPaths(u.ID, paths)
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "写入可访问目录失败: "+err.Error())
			return
		}
	}
	token, err := s.cfg.AuthDB.IssueSession(u.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "签发会话失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "user": publicUser(u)})
}

type bindingError struct{ msg string }

func (e *bindingError) Error() string { return e.msg }

// oauthBindExisting 只绑定已存在的账号，绝不创建系统账号或第二个内置用户。
func (s *Server) oauthBindExisting(ctx context.Context, cfg *OAuthConfig, username, subject string) (*remoteauth.User, error) {
	candidate, err := s.cfg.AuthDB.GetUserByUsername(username)
	if err != nil {
		return nil, err
	}
	if candidate == nil && s.cfg.SystemAuth != nil {
		// Lookup 只查 passwd，不创建任何 OS 账号；随后落一条 system 绑定行。
		if _, err := s.cfg.SystemAuth.Lookup(username); err == nil {
			// 账号必须当前可用：被锁定（passwd -l、无密码）或已过期的系统
			// 账号不该通过 OAuth 拿到会话——密码登录路径本来就会拒绝它们。
			usable, err := s.cfg.SystemAuth.AccountUsable(username)
			if err != nil {
				return nil, err
			}
			if !usable {
				return nil, &bindingError{"账号 " + username + " 已被锁定或过期，无法绑定"}
			}
			candidate, err = s.cfg.AuthDB.CreateSystemUser(username)
			if err != nil {
				return nil, err
			}
		}
	}
	if candidate == nil {
		return nil, &bindingError{"账号 " + username + " 不存在，请先在设置页配置内置用户或确保系统账号存在"}
	}
	if candidate.Kind == remoteauth.UserSystem && s.cfg.SystemAuth == nil {
		return nil, &bindingError{"系统用户认证未启用（需要 -remote-system-auth）"}
	}
	if candidate.Disabled {
		return nil, &bindingError{"账号已禁用"}
	}
	// 同一 provider 下，一个账号只允许绑定一个身份：否则 IdP 上任何能自选
	// 用户名的账号都能在合法用户绑定之后抢绑同一个用户名（账号接管）。
	// 换身份必须先在设置页解绑。
	existing, err := s.cfg.AuthDB.IdentityForUser(cfg.Provider, candidate.ID)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, &bindingError{"账号 " + username + " 已绑定其他 OAuth 身份，请先在设置页解绑"}
	}
	if err := s.cfg.AuthDB.BindIdentity(cfg.Provider, subject, candidate.ID); err != nil {
		return nil, err
	}
	return candidate, nil
}

// oauthResolveEndpoints 用显式端点，或通过 OIDC discovery 补齐。
//
// discovery 是一次外呼，/start 是未认证端点：端点解析结果缓存一段时间，
// 避免每次授权请求都打一次 IdP。
func (s *Server) oauthResolveEndpoints(ctx context.Context, cfg *OAuthConfig) (oauthEndpoints, error) {
	out := oauthEndpoints{
		authorization: cfg.AuthorizationEndpoint,
		token:         cfg.TokenEndpoint,
		userinfo:      cfg.UserinfoEndpoint,
	}
	if out.authorization != "" && out.token != "" && out.userinfo != "" {
		return out, nil
	}
	s.oauthMu.Lock()
	if s.oauthEP.authorization != "" && time.Since(s.oauthEPAt) < oauthEndpointCacheTTL {
		cached := s.oauthEP
		s.oauthMu.Unlock()
		return cached, nil
	}
	s.oauthMu.Unlock()

	docURL := strings.TrimSuffix(cfg.Issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, docURL, http.NoBody)
	if err != nil {
		return out, err
	}
	resp, err := httpClient().Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("OIDC discovery 返回 HTTP %d", resp.StatusCode)
	}
	var doc discoveryDoc
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return out, err
	}
	if out.authorization == "" {
		out.authorization = doc.AuthorizationEndpoint
	}
	if out.token == "" {
		out.token = doc.TokenEndpoint
	}
	if out.userinfo == "" {
		out.userinfo = doc.UserinfoEndpoint
	}
	if out.authorization == "" || out.token == "" || out.userinfo == "" {
		return out, errors.New("OIDC discovery 缺少必需端点")
	}
	s.oauthMu.Lock()
	s.oauthEP, s.oauthEPAt = out, time.Now()
	s.oauthMu.Unlock()
	return out, nil
}

// oauthFetchClaims 完成授权码兑换与 userinfo 拉取。
func (s *Server) oauthFetchClaims(ctx context.Context, cfg *OAuthConfig, st oauthState, code string) (map[string]any, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {st.redirectURI},
		"client_id":     {cfg.ClientID},
		"client_secret": {cfg.ClientSecret},
		"code_verifier": {st.verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, st.endpoints.token,
		strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("token 端点 HTTP %d", resp.StatusCode)
	}
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &token); err != nil || token.AccessToken == "" {
		return nil, errors.New("token 响应缺少 access_token")
	}

	req, err = http.NewRequestWithContext(ctx, http.MethodGet, st.endpoints.userinfo, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	resp, err = httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("userinfo 端点 HTTP %d", resp.StatusCode)
	}
	var claims map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&claims); err != nil {
		return nil, err
	}
	return claims, nil
}

func httpClient() *http.Client {
	return &http.Client{Timeout: oauthHTTPTimeout}
}

// oauthRedirectURI 生成回调地址。部署在 TLS 终止的反代之后时，请求本身是
// 明文到达的（r.TLS == nil），真实协议要看 X-Forwarded-Proto——
// trustProxy 为真时才采信它，否则客户端可以伪造头把回调指到 http。
func oauthRedirectURI(r *http.Request, provider string, trustProxy bool) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if trustProxy {
		if proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); proto == "http" || proto == "https" {
			scheme = proto
		}
	}
	return scheme + "://" + r.Host + "/auth/oauth/" + provider + "/callback"
}

// claimString 支持点号分隔的嵌套 claim（如 "user.name"）。
func claimString(claims map[string]any, key string) (string, bool) {
	var cur any = claims
	for _, part := range strings.Split(key, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return "", false
		}
		cur, ok = m[part]
		if !ok {
			return "", false
		}
	}
	s, ok := cur.(string)
	return s, ok
}

// claimPaths 支持字符串数组或以空格分隔的单个字符串。
func claimPaths(claims map[string]any, key string) []string {
	if key == "" {
		return nil
	}
	v, ok := claims[key]
	if !ok {
		return nil
	}
	switch x := v.(type) {
	case string:
		return strings.Fields(x)
	case []any:
		var out []string
		for _, item := range x {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
