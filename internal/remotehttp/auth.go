// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"lgo_download_manager/internal/remoteauth"
)

// dummyPasswordHash 在首次「用户不存在」登录时惰性生成，用于让未知用户名的
// 响应耗时与「密码错误」接近，避免攻击者靠计时枚举已注册用户名。
var (
	dummyHashOnce sync.Once
	dummyHash     string
)

const (
	// maxConcurrentVerifies 是同时进行的密码校验数上限。argon2id 每次要占
	// 64 MiB 内存；不限并发等于给未认证的登录端点送了一台放大器。
	maxConcurrentVerifies = 4
)

// verifyWaitTimeout 是等待校验名额的时限，超时按服务繁忙拒绝。它是变量而非
// 常量，方便测试缩短等待。
var verifyWaitTimeout = 3 * time.Second

// acquireVerify 占用一个密码校验名额。名额耗尽时按 429 拒绝，而不是排队
// 无限等待（排队的请求会一直占着连接与内存）。
func (s *Server) acquireVerify(w http.ResponseWriter) bool {
	if s.verifySem == nil {
		return true
	}
	select {
	case s.verifySem <- struct{}{}:
		return true
	case <-time.After(verifyWaitTimeout):
		writeError(w, http.StatusTooManyRequests, "服务繁忙，请稍后再试")
		return false
	}
}

// releaseVerify 归还校验名额。
func (s *Server) releaseVerify() {
	if s.verifySem == nil {
		return
	}
	<-s.verifySem
}

func fakePasswordCheck(password string) {
	dummyHashOnce.Do(func() {
		h, err := remoteauth.HashPassword("dummy-password-for-constant-timing")
		if err == nil {
			dummyHash = h
		}
	})
	if dummyHash != "" {
		_ = remoteauth.VerifyPassword(dummyHash, password)
	}
}

// handleLogin 校验内置用户的用户名与 argon2id 密码并签发会话。未知用户名
// 与密码错误统一返回 401，并按 IP+用户名与 IP 双维度限速。
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if r.Body == nil || json.NewDecoder(r.Body).Decode(&in) != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	if in.Username == "" || in.Password == "" {
		writeError(w, http.StatusBadRequest, "用户名或密码为空")
		return
	}

	ip := clientIP(r, s.cfg.TrustProxy)
	if ok, _ := s.cfg.Limiter.Allow(ip, in.Username); !ok {
		writeError(w, http.StatusTooManyRequests, "登录失败次数过多，请稍后再试")
		return
	}
	// 密码校验很贵（argon2id），并发必须限量。
	if !s.acquireVerify(w) {
		return
	}
	defer s.releaseVerify()

	u, err := s.cfg.AuthDB.GetUserByUsername(in.Username)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询用户失败")
		return
	}
	if u == nil {
		// 未知用户名也走一次假哈希，让耗时与密码错误接近，避免计时枚举。
		s.cfg.Limiter.Fail(ip, in.Username)
		fakePasswordCheck(in.Password)
		writeError(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	if !remoteauth.VerifyPassword(u.PasswordHash, in.Password) {
		s.cfg.Limiter.Fail(ip, in.Username)
		writeError(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	// 禁用判定放在口令校验之后：否则「用户名存在但被禁用」与「用户名不存在」
	// 的状态码不同，攻击者能靠它枚举账号。
	if u.Disabled {
		writeError(w, http.StatusForbidden, "用户已禁用")
		return
	}

	s.cfg.Limiter.Clear(ip, in.Username)
	token, err := s.cfg.AuthDB.IssueSession(u.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "签发会话失败")
		return
	}
	// 响应体里有会话 token：禁止缓存。
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"token": token,
		"user":  publicUser(u),
	})
}

// handleAuthMethods 告诉前端有哪些登录方式。
//
// 存在的理由：自定义的 OAuth provider 名只有服务端知道，前端靠猜（探测
// "oidc"）找不到它——新浏览器上登录页就少了 OAuth 按钮。这里只暴露
// provider 名，issuer / client_id / client_secret 一概不给：那些是服务端与
// IdP 之间的事，登录页用不上，也不该由未认证端点泄露。
func (s *Server) handleAuthMethods(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	out := map[string]any{"password": true, "oauth": false}
	if s.cfg.OAuth != nil && s.cfg.OAuth.Provider != "" {
		out["oauth"] = true
		out["oauth_provider"] = s.cfg.OAuth.Provider
	}
	writeJSON(w, http.StatusOK, out)
}

// handleLogout 撤销当前会话。
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, u *remoteauth.User) {
	token, _ := bearer(r.Header.Get("Authorization"))
	if err := s.cfg.AuthDB.RevokeSession(token); err != nil {
		writeError(w, http.StatusInternalServerError, "登出失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleMe 返回当前登录用户信息。
func (s *Server) handleMe(w http.ResponseWriter, _ *http.Request, u *remoteauth.User) {
	writeJSON(w, http.StatusOK, publicUser(u))
}

// publicUser 去掉密码哈希后的用户信息。内置用户代表普通使用者、拥有全部
// 功能，无角色分级。
func publicUser(u *remoteauth.User) map[string]any {
	return map[string]any{
		"id":       u.ID,
		"username": u.Username,
	}
}

// clientIP 取客户端 IP（去掉端口）。trustProxy 为真时信任 X-Forwarded-For
// 的第一个地址（仅部署在可信反代之后才应开启，否则客户端可伪造绕过限速）。
func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
				return first
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
