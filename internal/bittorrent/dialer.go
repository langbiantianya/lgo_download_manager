// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package bittorrent

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	tordialer "github.com/anacrolix/torrent/dialer"
	"golang.org/x/net/proxy"
)

// proxyDialer 把 peer 拨号接到与 HTTP 路径相同的代理策略上。
//
// anacrolix 的 ClientConfig.HTTPProxy 只覆盖 tracker 公告 / webseed /
// HTTP 元数据抓取；peer 之间的 TCP/uTP 连接走 Client 的 dialer。这里
// 每次拨号都重新解析代理配置，因此用户在设置页切换代理或修改 bypass
// 后，长存活客户端无需重建即可对新连接生效。
type proxyDialer struct {
	resolve func(hostPort string) (*url.URL, error)
}

func (d *proxyDialer) DialerNetwork() string { return "tcp" }

func (d *proxyDialer) Dial(ctx context.Context, addr string) (net.Conn, error) {
	var (
		pu  *url.URL
		err error
	)
	if d.resolve != nil {
		pu, err = d.resolve(addr)
		if err != nil {
			return nil, err
		}
	}
	if pu == nil {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	switch strings.ToLower(pu.Scheme) {
	case "socks5", "socks5h":
		return dialSocks5(ctx, pu, addr)
	case "http", "https":
		return dialHTTPConnect(ctx, pu, addr)
	case "":
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	default:
		return nil, fmt.Errorf("bittorrent: unsupported proxy scheme %q", pu.Scheme)
	}
}

// dialSocks5 经 SOCKS5 代理拨号。代理地址本身直连，认证信息从 URL 的
// userinfo 解析（socks5://user:pass@host:port）。
func dialSocks5(ctx context.Context, pu *url.URL, addr string) (net.Conn, error) {
	var auth *proxy.Auth
	if pu.User != nil {
		auth = &proxy.Auth{User: pu.User.Username()}
		if pw, ok := pu.User.Password(); ok {
			auth.Password = pw
		}
	}
	return tordialer.NewSocks5(proxyHostPort(pu), auth).Dial(ctx, addr)
}

// dialHTTPConnect 经 HTTP(S) 代理用 CONNECT 建立到目标 peer 的隧道。
func dialHTTPConnect(ctx context.Context, pu *url.URL, addr string) (net.Conn, error) {
	nd := &net.Dialer{}
	raw, err := nd.DialContext(ctx, "tcp", proxyHostPort(pu))
	if err != nil {
		return nil, err
	}
	conn := net.Conn(raw)
	if strings.EqualFold(pu.Scheme, "https") {
		tlsConn := tls.Client(raw, &tls.Config{ServerName: pu.Hostname()})
		hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := tlsConn.HandshakeContext(hctx)
		cancel()
		if err != nil {
			_ = raw.Close()
			return nil, err
		}
		conn = tlsConn
	}
	// 握手阶段必须受截止时间约束：即使调用方 ctx 没有 deadline，也要
	// 用一个默认超时，避免代理只接受 TCP 不回 CONNECT 响应时永久阻塞。
	deadline := time.Now().Add(15 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)
	// ctx 取消（无 deadline 时也可能发生）立即关闭阻塞中的连接。
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopCancel()
	var req strings.Builder
	fmt.Fprintf(&req, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", addr, addr)
	if pu.User != nil {
		user := pu.User.Username()
		pw, _ := pu.User.Password()
		token := base64.StdEncoding.EncodeToString([]byte(user + ":" + pw))
		fmt.Fprintf(&req, "Proxy-Authorization: Basic %s\r\n", token)
	}
	req.WriteString("\r\n")
	if _, err := io.WriteString(conn, req.String()); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("bittorrent: proxy CONNECT %s failed: %s", addr, resp.Status)
	}
	// 握手成功：停止取消回调并清掉 deadline，避免影响长连接。
	if !stopCancel() {
		// ctx 在握手完成的同时被取消，连接可能已被关闭。
		_ = conn.Close()
		return nil, ctx.Err()
	}
	_ = conn.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

// bufferedConn 保留握手时 bufio.Reader 可能预读的字节，避免丢掉 peer
// 在 CONNECT 响应之后立即发来的握手数据。
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func proxyHostPort(u *url.URL) string {
	if u.Port() != "" {
		return u.Host
	}
	port := "80"
	switch strings.ToLower(u.Scheme) {
	case "https":
		port = "443"
	case "socks5", "socks5h":
		port = "1080"
	}
	return net.JoinHostPort(u.Hostname(), port)
}
