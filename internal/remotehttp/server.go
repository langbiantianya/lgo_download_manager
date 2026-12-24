// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package remotehttp 是远程 HTTP 服务的监督者：对外监听、认证、会话管理，
// 并把业务请求交给主引擎 appservice。
//
// 服务只有一个内置用户；鉴权通过后请求在进程内直连主引擎 appservice
// （与本地桌面用户共用主 lgdm.sqlite，数据互通），没有多用户、worker 子进程
// 或反向代理。业务接口复用项目现成的 HTTP 传输（internal/rpc/httpx）暴露的
// /lgdm.v1.DownloadService/*，监督者不重新实现任何业务方法——api 契约新增
// 方法时这里零改动、自动透传。
package remotehttp

import (
	"context"
	"crypto/tls"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"lgo_download_manager/internal/remoteauth"
	"lgo_download_manager/internal/rpc/httpx"
)

// servicePrefix 与 httpx 保持一致：业务方法挂在 /lgdm.v1.DownloadService/<方法>。
const servicePrefix = "/lgdm.v1.DownloadService/"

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
	LocalHandler httpx.Handler // 主引擎 appservice：内置用户进程内直连，数据互通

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

	// TorrentDir 是上传的 .torrent 文件存放目录。Web 端的工具栏「添加
	// 种子」按钮需要把浏览器里的种子文件传到服务端，引擎才能按本地路径
	// 读取它。空字符串表示不提供上传能力。
	TorrentDir string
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
	// verifySem 是密码校验的并发闸门：argon2id 每次要占 64 MiB，不限量
	// 并发等于把监督者变成 DoS 放大器。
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
	// TLS 配置在构造期就校验：无效证书/缺私钥直接失败，不会先绑端口再报错。
	tlsConfig, err := loadServerTLS(cfg.TLSCertFile, cfg.TLSKeyFile)
	if err != nil {
		return nil, err
	}
	// 非回环绑定必须有认证来源：内置用户必须已配置。OAuth 只绑定已有账号、
	// 从不建号，单独配置它并不会带来任何可登录的账号，因此不能算作认证来源。
	// 否则服务会把无密码的 api 直接暴露到局域网。
	if !isLoopbackHost(cfg.Host) {
		builtin, err := cfg.AuthDB.GetBuiltinUser()
		if err != nil {
			return nil, errors.New("remotehttp: 校验内置用户失败")
		}
		if builtin == nil {
			return nil, errors.New("remotehttp: 非回环绑定必须先配置内置用户")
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

	// 构建版本与最近日志：只读端点，需要会话。桌面端设置页的「关于」直接
	// 读本进程变量与日志文件，Web 前端拿不到，这里补两个端点让两端对齐。
	mux.HandleFunc("/version", s.authed(s.handleVersion))
	mux.HandleFunc("/logs", s.authed(s.handleLogs))

	// 种子文件上传：Web 端工具栏的「添加种子」按钮需要把浏览器里的
	// .torrent 传到服务端，引擎才能像桌面端那样按本地路径读取它。
	mux.HandleFunc("/torrent", s.authed(s.handleTorrentUpload))

	// 业务端点：与 httpx 的路径完全一致，鉴权后交给进程内 appservice。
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

// handleProxy 把业务请求直接交给进程内 appservice：唯一内置用户与本地
// 桌面用户共用同一份 lgdm.sqlite（数据互通），没有反向代理或独立数据目录。
// 业务方法复用 httpx 的 serveCall/serveStream，契约新增方法自动生效。
func (s *Server) handleProxy(w http.ResponseWriter, r *http.Request, _ *remoteauth.User) {
	s.local.ServeHTTP(w, r)
}

// bearer 解析 Authorization: Bearer <token>。
func bearer(header string) (string, bool) {
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.HasPrefix(header, prefix) {
		return "", false
	}
	return strings.TrimSpace(header[len(prefix):]), true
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
