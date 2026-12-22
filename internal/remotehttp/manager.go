// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/store"
)

// Manager 持有对外监听的生命周期，让设置保存后热重启成为一次原子操作：
// 新配置先构造并绑端口，成功后才停旧监听；绑失败则旧监听原样保留，错误
// 通过 settings.Save 的返回值直达 UI。
type Manager struct {
	mu   sync.Mutex
	deps Config // 不含 host/port/mode/staticdir 的固定依赖
	cur  *running
}

type configKey struct {
	enabled   bool
	host      string
	port      int
	mode      Mode
	staticDir string
	tlsCert   string
	tlsKey    string
	// tlsStamp 感知同一路径上的证书/私钥内容更新（例如续期覆盖文件）：
	// 仅路径相同不能说明证书没变，否则保存设置会被误判为无变更而跳过热重启。
	tlsStamp string
	oauth    string
}

type running struct {
	key    configKey
	cfg    Config
	srv    *Server
	cancel context.CancelFunc
	done   chan struct{}
}

// tlsConfigStamp 生成证书/私钥文件的状态指纹（路径 + mtime + 大小）。
// 两者都为空时不启用 TLS，返回空串；文件缺失也记录在指纹里，让无效配置
// 反复 Apply 都会进入校验报错，而不是被当作与上次相同而静默跳过。
func tlsConfigStamp(certFile, keyFile string) string {
	certFile, keyFile = strings.TrimSpace(certFile), strings.TrimSpace(keyFile)
	if certFile == "" && keyFile == "" {
		return ""
	}
	var b strings.Builder
	for _, p := range []string{certFile, keyFile} {
		fi, err := os.Stat(p)
		if err != nil {
			fmt.Fprintf(&b, "missing:%s;", p)
			continue
		}
		fmt.Fprintf(&b, "%s:%d:%d;", p, fi.ModTime().UnixNano(), fi.Size())
	}
	return b.String()
}

// NewManager 用固定的依赖（认证库、本地 appservice、worker 池等）创建管理器。
// Host/Port/Mode/StaticDir 由每次 Apply 的设置快照提供。
func NewManager(deps Config) *Manager {
	return &Manager{deps: deps}
}

// Apply 按保存后的设置启动/停止/热重启对外监听。相同配置直接跳过，
// 避免设置页每次微调别的字段都把正在服务的 HTTP 口短暂掐断。
func (m *Manager) Apply(s store.Settings) error {
	key := configKey{
		enabled:   s.RemoteEnabled,
		host:      s.RemoteHost,
		port:      s.RemotePort,
		mode:      Mode(s.RemoteMode),
		staticDir: s.RemoteStaticDir,
		tlsCert:   s.RemoteTLSCert,
		tlsKey:    s.RemoteTLSKey,
		tlsStamp:  tlsConfigStamp(s.RemoteTLSCert, s.RemoteTLSKey),
		oauth:     s.RemoteOAuthConfig,
	}
	if key.mode == "" {
		key.mode = ModeAPI
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cur != nil && m.cur.key == key {
		return nil
	}
	if !key.enabled {
		m.stopLocked()
		return nil
	}

	oauthCfg, err := ParseOAuthConfig(key.oauth)
	if err != nil {
		return err
	}
	cfg := m.deps
	cfg.Host, cfg.Port = key.host, key.port
	cfg.Mode, cfg.StaticDir = key.mode, key.staticDir
	cfg.TLSCertFile, cfg.TLSKeyFile = key.tlsCert, key.tlsKey
	cfg.OAuth = oauthCfg
	srv, err := NewServer(cfg)
	if err != nil {
		return err
	}

	// 地址不变时无法先绑新端口（旧监听还占着），只能先停再起；其余情况
	// 先绑新端口，失败时旧监听完全不受影响。
	sameAddr := m.cur != nil && m.cur.cfg.Host == key.host && m.cur.cfg.Port == key.port
	old := m.cur
	if sameAddr {
		if err := m.stopRunning(old); err != nil {
			return err
		}
	}
	if err := m.startLocked(srv, cfg, key); err != nil {
		if old != nil && sameAddr {
			// 只有「先停了旧监听」才需要恢复；地址不同时旧监听全程没动，
			// 再绑一次只会撞上它自己。
			if rerr := m.startLocked(old.srv, old.cfg, old.key); rerr != nil {
				logging.Printf("remotehttp: 恢复旧监听失败: %v", rerr)
			} else {
				logging.Printf("remotehttp: 新配置失败，已恢复旧监听 %s", old.srv.Addr())
			}
		}
		return err
	}
	if old != nil && !sameAddr {
		_ = m.stopRunning(old) // 不同地址：新监听已就绪，现在可以停旧的。
	}
	return nil
}

// startLocked 绑定端口并启动服务。绑定与启动同步完成，调用方拿到 nil
// 就说明端口已实际占住（不会返回「稍后可能失败」的假成功）。
func (m *Manager) startLocked(srv *Server, cfg Config, key configKey) error {
	host := cfg.Host
	if host == "" {
		host = "127.0.0.1"
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, itoa(cfg.Port)))
	if err != nil {
		return fmt.Errorf("remotehttp: 监听 %s 失败: %w", net.JoinHostPort(host, itoa(cfg.Port)), err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{key: key, cfg: cfg, srv: srv, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		if err := srv.ServeListener(ctx, ln); err != nil {
			logging.Printf("remotehttp: 服务 %s 退出: %v", srv.Addr(), err)
		}
	}()
	m.cur = r
	scheme := "http"
	if r.cfg.TLSCertFile != "" && r.cfg.TLSKeyFile != "" {
		scheme = "https"
	}
	logging.Printf("remotehttp: 远程服务已启动 %s://%s (%s)", scheme, srv.Addr(), key.mode)
	return nil
}

// stopLocked 停掉当前监听并等待 ServeListener 收尾。
func (m *Manager) stopLocked() error {
	r := m.cur
	if r == nil {
		return nil
	}
	m.cur = nil
	return m.stopRunning(r)
}

// stopRunning 停掉一条具体的监听；m.cur 可以已经指向新监听。
func (m *Manager) stopRunning(r *running) error {
	if r == nil {
		return nil
	}
	if m.cur == r {
		m.cur = nil
	}
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(6 * time.Second):
		return errors.New("remotehttp: 停止监听超时")
	}
	logging.Printf("remotehttp: 远程服务已停止 %s", r.srv.Addr())
	return nil
}

// Close 关闭全部监听。引擎退出时调用。
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stopLocked()
}

// Addr 返回当前监听地址；未启动返回空串（设置页的服务状态行可用）。
func (m *Manager) Addr() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cur == nil {
		return ""
	}
	return m.cur.srv.Addr()
}

// ModeFromAPI 把契约层的模式字符串映射成服务模式；未知值按 api（只暴露 API）。
func ModeFromAPI(v string) Mode {
	switch v {
	case api.RemoteModeAPIStatic:
		return ModeAPIStatic
	default:
		return ModeAPI
	}
}
