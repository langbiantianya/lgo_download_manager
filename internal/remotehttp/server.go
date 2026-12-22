// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package remotehttp 是远程 HTTP 服务的监督者：对外监听、认证、会话管理，
// 并按用户类型分流业务请求。
//
// 唯一内置用户在进程内直连主引擎 appservice（与本地桌面用户共用主
// lgdm.sqlite，数据互通）；只有开启 --remote-system-auth 时，系统用户才走
// setuid worker 子进程 + 反向代理。两条路径都复用项目现成的 HTTP 传输
// （internal/rpc/httpx）暴露的 /lgdm.v1.DownloadService/* 接口，监督者不
// 重新实现任何业务方法——api 契约新增方法时这里零改动、自动透传。
package remotehttp

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"lgo_download_manager/internal/remoteauth"
	"lgo_download_manager/internal/rpc/httpx"
)

// Mode 是远程服务对外暴露的内容。
type Mode string

const (
	// ModeAPI 只暴露 API。
	ModeAPI Mode = "api"
	// ModeAPIStatic 暴露 API 并托管前端静态资源（目录由 StaticDir 指定）。
	ModeAPIStatic Mode = "api_static"
)

// Config 是监督者的启动配置。
type Config struct {
	Host      string
	Port      int
	Mode      Mode
	StaticDir string

	AuthDB       *remoteauth.DB
	LocalHandler httpx.Handler       // 主引擎 appservice：内置用户进程内直连，数据互通
	Pool         WorkerPool          // 仅系统用户 worker 使用（--remote-system-auth 开启时）
	SystemAuth   SystemAuthenticator // nil 表示系统用户认证未启用
	DataRoot     string              // 每用户任务数据根目录（系统用户 worker 用）

	Limiter    *remoteauth.LoginLimiter
	TrustProxy bool // 信任 X-Forwarded-For（仅反代后开启，否则可伪造绕过限速）

	// TLSCertFile / TLSKeyFile 是 TLS 终止使用的 PEM 证书与私钥路径；
	// 两者都为空表示明文 HTTP。
	TLSCertFile string
	TLSKeyFile  string

	// OAuth 来自设置的 remote_oauth_config；nil 表示未启用。
	OAuth *OAuthConfig

	// SaveDir 返回当前的默认保存目录，可为空。/disk 用它定位所在文件系统，
	// 好让 Web 端的状态栏显示与桌面端一样的磁盘占用。nil 表示不提供，
	// 此时 /disk 一律回「未设置」。
	SaveDir func() string
}

// Server 是远程 HTTP 服务的监督者。
type Server struct {
	cfg       Config
	http      *http.Server
	local     http.Handler // 内置用户的进程内业务 handler
	tlsConfig *tls.Config  // nil 表示明文 HTTP
	staticFS  fs.FS        // api_static 模式的静态资源源（内嵌资源或目录覆盖）

	oauthMu     sync.Mutex
	oauthStates map[string]oauthState
	oauthEP     oauthEndpoints // 缓存的 OIDC discovery 端点
	oauthEPAt   time.Time

	oauthStartLimiter *oauthStartLimiter
	// verifySem 是密码校验的并发闸门：argon2id 每次要占 64 MiB、shadow
	// crypt 也要消耗 CPU，不限量并发等于把监督者变成 DoS 放大器。
	verifySem chan struct{}
}

// NewServer 构造监督者。依赖缺失时返回错误，避免运行时才崩。
func NewServer(cfg Config) (*Server, error) {
	if cfg.AuthDB == nil {
		return nil, errors.New("remotehttp: 认证库为空")
	}
	if cfg.LocalHandler == nil {
		return nil, errors.New("remotehttp: 本地 appservice 为空")
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return nil, errors.New("remotehttp: 端口非法")
	}
	if cfg.Mode == "" {
		cfg.Mode = ModeAPI
	}
	if cfg.Mode != ModeAPI && cfg.Mode != ModeAPIStatic {
		return nil, errors.New("remotehttp: 未知服务模式 " + string(cfg.Mode))
	}
	// 静态资源源：默认内嵌前端资源，未内嵌或显式配置目录时按目录托管。
	var staticFS fs.FS
	if cfg.Mode == ModeAPIStatic {
		cfg.StaticDir = strings.TrimSpace(cfg.StaticDir)
		fsys, err := staticSource(cfg)
		if err != nil {
			return nil, err
		}
		staticFS = fsys
	}
	if cfg.Limiter == nil {
		cfg.Limiter = remoteauth.NewLoginLimiter()
	}
	// 内置用户进程内直连 appservice，不需要 worker 池与数据根目录；
	// 只有启用了系统用户认证才需要它们，缺了在启用处明确报错。
	if cfg.SystemAuth != nil {
		if cfg.Pool == nil {
			return nil, errors.New("remotehttp: 启用系统认证但 worker 池为空")
		}
		if cfg.DataRoot == "" {
			return nil, errors.New("remotehttp: 启用系统认证但用户数据根目录为空")
		}
	}
	// TLS 配置在构造期就校验：无效证书/缺私钥直接失败，不会先绑端口再报错。
	tlsConfig, err := loadServerTLS(cfg.TLSCertFile, cfg.TLSKeyFile)
	if err != nil {
		return nil, err
	}
	// 非回环绑定必须有认证来源：内置用户或系统认证至少有一个可用。
	// OAuth 只绑定已有账号、从不建号，单独配置它并不会带来任何可登录的
	// 账号，因此不能算作认证来源。否则服务会把无密码的 api 直接暴露到局域网。
	if !isLoopbackHost(cfg.Host) && cfg.SystemAuth == nil {
		builtin, err := cfg.AuthDB.GetBuiltinUser()
		if err != nil {
			return nil, errors.New("remotehttp: 校验内置用户失败")
		}
		if builtin == nil {
			return nil, errors.New("remotehttp: 非回环绑定必须先配置内置用户或启用系统认证")
		}
	}
	return &Server{
		cfg:               cfg,
		local:             httpx.NewInProcessHandler(cfg.LocalHandler),
		tlsConfig:         tlsConfig,
		staticFS:          staticFS,
		oauthStates:       make(map[string]oauthState),
		oauthStartLimiter: newOAuthStartLimiter(),
		verifySem:         make(chan struct{}, maxConcurrentVerifies),
	}, nil
}

// isLoopbackHost 报告 host 是否为回环地址（空值按回环处理，与 Serve 一致）。
func isLoopbackHost(host string) bool {
	if host == "" || host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Addr 返回对外监听地址（host:port）。
func (s *Server) Addr() string {
	return net.JoinHostPort(s.cfg.Host, itoa(s.cfg.Port))
}

// Serve 启动对外 HTTP 服务，直到 ctx 取消或服务器出错。
func (s *Server) Serve(ctx context.Context) error {
	host := s.cfg.Host
	if host == "" {
		host = "127.0.0.1"
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, itoa(s.cfg.Port)))
	if err != nil {
		return err
	}
	return s.ServeListener(ctx, ln)
}

// ServeListener 在已绑定的监听器上服务。管理器用它先占住新端口、再停旧
// 监听：端口被占用时旧服务全程不受影响，可以原地继续服务。
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	s.http = &http.Server{
		Handler:           s.routes(),
		TLSConfig:         s.tlsConfig,
		ReadHeaderTimeout: 10 * time.Second,
		// 流式端点（stream_messages）是长连接，不设 WriteTimeout。
	}
	errCh := make(chan error, 1)
	go func() {
		if s.tlsConfig != nil {
			// 证书已由 TLSConfig 提供；ServeTLS 会自动协商 h2（HTTP/2）并包装监听器。
			errCh <- s.http.ServeTLS(ln, "", "")
			return
		}
		errCh <- s.http.Serve(ln)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.http.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			return nil
		}
		return err
	}
}

// routes 组装路由。认证端点与业务端点的分界在这里一目了然。
func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	// 认证端点：不需要会话 token。
	mux.HandleFunc("/auth/login", s.handleLogin)
	mux.HandleFunc("/auth/logout", s.authed(s.handleLogout))
	mux.HandleFunc("/auth/me", s.authed(s.handleMe))
	// 登录方式探测：公开只读端点，前端靠它知道有没有 OAuth、provider 叫什么。
	mux.HandleFunc("/auth/methods", s.handleAuthMethods)
	mux.HandleFunc("/auth/oauth/", s.handleOAuth)

	// 磁盘占用：只读端点，需要会话。桌面端状态栏有这一格，Web 端靠它对齐。
	mux.HandleFunc("/disk", s.authed(s.handleDisk))

	// 业务端点：与 worker 的 httpx 路径完全一致，鉴权后原样转发。
	mux.HandleFunc(servicePrefix, s.authed(s.handleProxy))

	// 静态资源：仅 api_static 模式托管前端资源（默认内嵌，目录为显式覆盖）；
	// 业务与认证前缀由上面更具体的路由优先匹配，默认模式对未知路径返回 404。
	if s.cfg.Mode == ModeAPIStatic {
		mux.Handle("/", staticHandler(s.staticFS))
	} else {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusNotFound, "未知路径 "+r.URL.Path)
		})
	}
	return recoverMiddleware(mux)
}

// authed 校验会话 token，并把解析出的用户放进 context。
func (s *Server) authed(next func(http.ResponseWriter, *http.Request, *remoteauth.User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearer(r.Header.Get("Authorization"))
		if !ok {
			writeError(w, http.StatusUnauthorized, "缺少会话 token")
			return
		}
		// ResolveSession 对未知/过期 token 返回 (nil, nil)，必须显式判空，
		// 否则 u.Disabled 会 panic 被 recover 成 500（客户端拿到错误的状态码）。
		u, err := s.cfg.AuthDB.ResolveSession(token)
		if err != nil || u == nil {
			writeError(w, http.StatusUnauthorized, "会话无效或已过期")
			return
		}
		if u.Disabled {
			writeError(w, http.StatusForbidden, "用户已禁用")
			return
		}
		next(w, r, u)
	}
}

// handleProxy 处理业务请求，按用户类型走两条完全不同的数据路径：
//
//   - 唯一内置用户：进程内直接交给主引擎 appservice，与本地桌面用户共用
//     同一份 lgdm.sqlite（数据互通）。没有 worker 子进程、没有数据目录隔离。
//   - 系统用户（仅 --remote-system-auth 开启）：反向代理到该用户的 setuid
//     worker，数据落在独立目录，系统用户之间互不可见。
//
// 两条路径都复用同一套 api 契约（httpx 的 serveCall/serveStream），业务方法
// 零重写。系统用户分支的请求体、方法、路径、查询串原样透传，只把 Authorization
// 换成 worker 的 Bearer token；响应（含 NDJSON 事件流）逐字节回写并及时 flush。
func (s *Server) handleProxy(w http.ResponseWriter, r *http.Request, u *remoteauth.User) {
	method := strings.TrimPrefix(r.URL.Path, servicePrefix)
	if method == "" {
		writeError(w, http.StatusNotFound, "未知方法")
		return
	}

	// 内置用户：进程内直连主引擎 appservice，零转发、零 worker。
	if u.Kind == remoteauth.UserBuiltin {
		s.local.ServeHTTP(w, r)
		return
	}

	// 系统用户：必须启用 CLI 门控的系统认证，否则一律拒绝。
	if s.cfg.SystemAuth == nil || s.cfg.Pool == nil {
		writeError(w, http.StatusForbidden, "系统用户认证未启用（需要 --remote-system-auth）")
		return
	}
	id := s.identityFor(u)
	h, err := s.cfg.Pool.Acquire(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusBadGateway, "worker 不可用: "+err.Error())
		return
	}
	defer h.Release()

	target := h.baseURL + method
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, target, r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "构造上游请求: "+err.Error())
		return
	}
	// 透传业务相关头，去掉 hop-by-hop 与长度头；token 换成 worker 的。
	for k, vs := range r.Header {
		if isHopByHop(k) {
			continue
		}
		for _, v := range vs {
			out.Header.Add(k, v)
		}
	}
	out.Header.Set("Authorization", "Bearer "+h.token)
	out.Host = ""
	out.ContentLength = -1

	resp, err := h.client.Do(out)
	if err != nil {
		writeError(w, http.StatusBadGateway, "转发失败: "+err.Error())
		return
	}
	defer resp.Body.Close()

	for k, vs := range resp.Header {
		if isHopByHop(k) {
			continue
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	fw := &flushWriter{w: w}
	if f, ok := w.(http.Flusher); ok {
		fw.flusher = f
	}
	_, _ = io.Copy(fw, resp.Body)
}

// identityFor 把认证用户映射到其 worker 身份（数据目录 + 降权参数）。
func (s *Server) identityFor(u *remoteauth.User) WorkerIdentity {
	name := sanitizeUserID(u.Username)
	id := WorkerIdentity{
		UserID:   u.ID,
		Username: u.Username,
		Kind:     u.Kind,
		DataDir:  s.cfg.DataRoot + string(os.PathSeparator) + string(u.Kind) + string(os.PathSeparator) + name,
	}
	if u.Kind == remoteauth.UserSystem && s.cfg.SystemAuth != nil {
		if info, err := s.cfg.SystemAuth.Lookup(u.Username); err == nil {
			id.UID, id.GID = info.UID, info.GID
			id.HomeDir = info.HomeDir
		}
	}
	return id
}

// flushWriter 每次 Write 后 flush，保证 NDJSON 事件流实时到达客户端。
type flushWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

func (fw *flushWriter) Write(p []byte) (int, error) {
	n, err := fw.w.Write(p)
	if fw.flusher != nil {
		fw.flusher.Flush()
	}
	return n, err
}

// bearer 解析 Authorization: Bearer <token>。
func bearer(header string) (string, bool) {
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.HasPrefix(header, prefix) {
		return "", false
	}
	return strings.TrimSpace(header[len(prefix):]), true
}

func isHopByHop(k string) bool {
	switch strings.ToLower(k) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailer", "transfer-encoding", "upgrade", "content-length":
		return true
	}
	return false
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
