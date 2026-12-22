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
	"time"

	"lgo_download_manager/internal/remoteauth"
)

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
)

type oauthState struct {
	provider    string
	verifier    string
	redirectURI string
	endpoints   oauthEndpoints
	expires     time.Time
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
	s.oauthMu.Lock()
	now := time.Now()
	for k, v := range s.oauthStates {
		if now.After(v.expires) {
			delete(s.oauthStates, k)
		}
	}
	s.oauthMu.Unlock()

	switch parts[1] {
	case "start":
		s.oauthStart(w, r, cfg)
	case "callback":
		s.oauthCallback(w, r, cfg)
	default:
		writeError(w, http.StatusNotFound, "未知的 OAuth 端点")
	}
}

// oauthStart 生成 state/PKCE，返回供浏览器跳转的授权 URL（JSON）。
func (s *Server) oauthStart(w http.ResponseWriter, r *http.Request, cfg *OAuthConfig) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "只接受 GET")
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

	redirectURI := oauthRedirectURI(r, cfg.Provider)
	s.oauthMu.Lock()
	s.oauthStates[state] = oauthState{
		provider: cfg.Provider, verifier: verifier, redirectURI: redirectURI,
		endpoints: endpoints, expires: time.Now().Add(oauthStateTTL),
	}
	s.oauthMu.Unlock()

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
	s.oauthMu.Lock()
	st, ok := s.oauthStates[stateValue]
	delete(s.oauthStates, stateValue) // state 一次性，先删再校验。
	s.oauthMu.Unlock()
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
	if err := s.cfg.AuthDB.BindIdentity(cfg.Provider, subject, candidate.ID); err != nil {
		return nil, err
	}
	return candidate, nil
}

// oauthResolveEndpoints 用显式端点，或通过 OIDC discovery 补齐。
func (s *Server) oauthResolveEndpoints(ctx context.Context, cfg *OAuthConfig) (oauthEndpoints, error) {
	out := oauthEndpoints{
		authorization: cfg.AuthorizationEndpoint,
		token:         cfg.TokenEndpoint,
		userinfo:      cfg.UserinfoEndpoint,
	}
	if out.authorization != "" && out.token != "" && out.userinfo != "" {
		return out, nil
	}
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

func oauthRedirectURI(r *http.Request, provider string) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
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
