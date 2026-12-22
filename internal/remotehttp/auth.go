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

// SystemUserInfo 是系统账号校验成功后得到的身份信息。
type SystemUserInfo = remoteauth.SystemUserInfo

// SystemAuthenticator 与 remoteauth 里的定义同源，便于 sysauth 直接实现。
type SystemAuthenticator = remoteauth.SystemAuthenticator

// dummyPasswordHash 在首次「用户不存在」登录时惰性生成，用于让未知用户名的
// 响应耗时与「密码错误」接近，避免攻击者靠计时枚举已注册用户名。
var (
	dummyHashOnce sync.Once
	dummyHash     string
)

const (
	// maxConcurrentVerifies 是同时进行的密码校验数上限。argon2id 每次要占
	// 64 MiB 内存，shadow crypt 也要烧 CPU；不限并发等于给未认证的登录端点
	// 送了一台放大器。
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

// handleLogin 校验用户名密码并签发会话。
//
// 内置用户走 argon2id（remoteauth.VerifyPassword）；系统用户走
// SystemAuthenticator（未启用时一律拒绝）。失败按 IP+用户名与 IP 双维度限速。
//
// 系统用户在 CLI 开启时可以直接用系统账号密码登录：校验成功后落地一条 system
// 绑定行（幂等，绝不创建 OS 账号），后续走该用户的 setuid worker。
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
	// 密码校验很贵（argon2id / shadow crypt），并发必须限量。
	if !s.acquireVerify(w) {
		return
	}
	defer s.releaseVerify()

	u, err := s.cfg.AuthDB.GetUserByUsername(in.Username)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询用户失败")
		return
	}

	// 未知用户名：CLI 开启系统认证时尝试系统账号密码登录。校验通过后落地
	// system 绑定行（只绑不建 OS 账号）；未开启则走假哈希后统一拒绝。
	systemVerified := false
	if u == nil {
		if s.cfg.SystemAuth == nil {
			s.cfg.Limiter.Fail(ip, in.Username)
			fakePasswordCheck(in.Password)
			writeError(w, http.StatusUnauthorized, "用户名或密码错误")
			return
		}
		if _, authErr := s.cfg.SystemAuth.Authenticate(in.Username, in.Password); authErr != nil {
			s.cfg.Limiter.Fail(ip, in.Username)
			writeError(w, http.StatusUnauthorized, "用户名或密码错误")
			return
		}
		systemVerified = true
		u, err = s.cfg.AuthDB.CreateSystemUser(in.Username)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "登记系统用户失败")
			return
		}
	}
	// 系统认证未开启时，系统账号无从校验口令（也不该能登录）。按认证失败
	// 处理而不是 403，避免用状态码泄露「这个用户名是系统用户」。
	if u.Kind == remoteauth.UserSystem && s.cfg.SystemAuth == nil {
		s.cfg.Limiter.Fail(ip, in.Username)
		fakePasswordCheck(in.Password)
		writeError(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}

	verified := systemVerified
	switch u.Kind {
	case remoteauth.UserBuiltin:
		verified = remoteauth.VerifyPassword(u.PasswordHash, in.Password)
	case remoteauth.UserSystem:
		if !verified {
			_, authErr := s.cfg.SystemAuth.Authenticate(in.Username, in.Password)
			verified = authErr == nil
		}
	default:
		verified = false
	}
	if !verified {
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
// 功能，无角色分级；系统用户标注其来源 kind。
func publicUser(u *remoteauth.User) map[string]any {
	return map[string]any{
		"id":       u.ID,
		"username": u.Username,
		"kind":     string(u.Kind),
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

// sanitizeUserID 把用户名收敛成安全的文件名片段（用于数据目录名）。
// 认证层的用户名来自系统或设置页，这里做最后一道防目录穿越的防线：
// "." / ".." 与空串一律换成安全占位符。
func sanitizeUserID(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	s := b.String()
	if s == "" || s == "." || s == ".." {
		return "unknown"
	}
	return s
}
