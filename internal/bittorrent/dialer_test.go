// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package bittorrent

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// startEchoServer 起一个回显 TCP 服务，模拟 peer 端。
func startEchoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("echo listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(c)
		}
	}()
	return ln.Addr().String()
}

func echoRoundTrip(t *testing.T, c net.Conn) {
	t.Helper()
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "ping"); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf) != "ping" {
		t.Fatalf("echo = %q, want ping", buf)
	}
}

func TestProxyDialerDirect(t *testing.T) {
	requireLoopback(t)
	addr := startEchoServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 没有解析函数直接直连。
	d := &proxyDialer{}
	c, err := d.Dial(ctx, addr)
	if err != nil {
		t.Fatalf("direct Dial: %v", err)
	}
	echoRoundTrip(t, c)

	// 解析返回 nil 同样直连。
	d = &proxyDialer{resolve: func(string) (*url.URL, error) { return nil, nil }}
	c, err = d.Dial(ctx, addr)
	if err != nil {
		t.Fatalf("nil-proxy Dial: %v", err)
	}
	echoRoundTrip(t, c)

	// 解析失败透传错误。
	boom := errors.New("resolve failed")
	d = &proxyDialer{resolve: func(string) (*url.URL, error) { return nil, boom }}
	if _, err := d.Dial(ctx, addr); !errors.Is(err, boom) {
		t.Errorf("resolve error = %v, want %v", err, boom)
	}

	// 不支持的代理协议返回错误。
	bad, _ := url.Parse("ftp://proxy.example:21")
	d = &proxyDialer{resolve: func(string) (*url.URL, error) { return bad, nil }}
	if _, err := d.Dial(ctx, addr); err == nil || !strings.Contains(err.Error(), "unsupported proxy scheme") {
		t.Errorf("unsupported scheme err = %v", err)
	}
}

// connectCapture 记录假代理收到的 CONNECT 请求。
type connectCapture struct {
	mu  sync.Mutex
	req *http.Request
}

func (c *connectCapture) get() *http.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.req
}

// startHTTPConnectProxy 起一个假 HTTP 代理：解析 CONNECT、校验可选认证后
// 与目标建立隧道。captured 记录收到的请求头。
func startHTTPConnectProxy(t *testing.T, statusLine string, extra string) (string, *connectCapture) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("proxy listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	captured := &connectCapture{}
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		br := bufio.NewReader(c)
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		captured.mu.Lock()
		captured.req = req
		captured.mu.Unlock()
		if statusLine != "" {
			_, _ = io.WriteString(c, statusLine+extra)
			return
		}
		up, err := net.DialTimeout("tcp", req.Host, 3*time.Second)
		if err != nil {
			return
		}
		defer up.Close()
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { _, _ = io.Copy(up, br) }()
		_, _ = io.Copy(c, up)
	}()
	return ln.Addr().String(), captured
}

func TestProxyDialerHTTPConnect(t *testing.T) {
	requireLoopback(t)
	echoAddr := startEchoServer(t)
	proxyAddr, captured := startHTTPConnectProxy(t, "", "")

	pu, _ := url.Parse("http://alice:s3cret@" + proxyAddr)
	d := &proxyDialer{resolve: func(string) (*url.URL, error) { return pu, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := d.Dial(ctx, echoAddr)
	if err != nil {
		t.Fatalf("HTTP CONNECT Dial: %v", err)
	}
	echoRoundTrip(t, c)

	req := captured.get()
	if req == nil {
		t.Fatal("proxy did not capture CONNECT request")
	}
	if req.Method != http.MethodConnect || req.Host != echoAddr {
		t.Errorf("CONNECT = %s %s, want CONNECT %s", req.Method, req.Host, echoAddr)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:s3cret"))
	if got := req.Header.Get("Proxy-Authorization"); got != wantAuth {
		t.Errorf("Proxy-Authorization = %q, want %q", got, wantAuth)
	}
}

func TestProxyDialerHTTPConnectFailure(t *testing.T) {
	requireLoopback(t)
	echoAddr := startEchoServer(t)
	proxyAddr, _ := startHTTPConnectProxy(t, "HTTP/1.1 407 Proxy Authentication Required\r\n\r\n", "")
	pu, _ := url.Parse("http://" + proxyAddr)
	d := &proxyDialer{resolve: func(string) (*url.URL, error) { return pu, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := d.Dial(ctx, echoAddr); err == nil || !strings.Contains(err.Error(), "407") {
		t.Fatalf("CONNECT 407 err = %v, want status error", err)
	}
}

func TestProxyDialerHTTPConnectBufferedTail(t *testing.T) {
	requireLoopback(t)
	// 用一个直接写「响应 + 尾随数据」的代理验证 bufio 预读的字节不丢。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		br := bufio.NewReader(c)
		if _, err := http.ReadRequest(br); err != nil {
			return
		}
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\nHELLO")
	}()
	pu, _ := url.Parse("http://" + ln.Addr().String())
	d := &proxyDialer{resolve: func(string) (*url.URL, error) { return pu, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := d.Dial(ctx, "127.0.0.1:1")
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 5)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read buffered tail: %v", err)
	}
	if string(buf) != "HELLO" {
		t.Errorf("tail = %q, want HELLO", buf)
	}
}

// startSOCKS5Proxy 起一个最小 SOCKS5 代理（支持用户名密码认证与 CONNECT）。
func startSOCKS5Proxy(t *testing.T, wantUser, wantPass string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("socks listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handleSOCKS5Conn(c, wantUser, wantPass)
		}
	}()
	return ln.Addr().String()
}

func handleSOCKS5Conn(c net.Conn, wantUser, wantPass string) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	head := make([]byte, 2)
	if _, err := io.ReadFull(c, head); err != nil || head[0] != 5 {
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	if wantUser != "" {
		if _, err := c.Write([]byte{5, 2}); err != nil {
			return
		}
		ah := make([]byte, 2)
		if _, err := io.ReadFull(c, ah); err != nil {
			return
		}
		user := make([]byte, int(ah[1]))
		if _, err := io.ReadFull(c, user); err != nil {
			return
		}
		pl := make([]byte, 1)
		if _, err := io.ReadFull(c, pl); err != nil {
			return
		}
		pass := make([]byte, int(pl[0]))
		if _, err := io.ReadFull(c, pass); err != nil {
			return
		}
		if string(user) != wantUser || string(pass) != wantPass {
			_, _ = c.Write([]byte{1, 1})
			return
		}
		if _, err := c.Write([]byte{1, 0}); err != nil {
			return
		}
	} else if _, err := c.Write([]byte{5, 0}); err != nil {
		return
	}
	req := make([]byte, 4)
	if _, err := io.ReadFull(c, req); err != nil || req[0] != 5 || req[1] != 1 {
		return
	}
	var host string
	switch req[3] {
	case 1:
		ip := make([]byte, 4)
		if _, err := io.ReadFull(c, ip); err != nil {
			return
		}
		host = net.IP(ip).String()
	case 3:
		l := make([]byte, 1)
		if _, err := io.ReadFull(c, l); err != nil {
			return
		}
		name := make([]byte, int(l[0]))
		if _, err := io.ReadFull(c, name); err != nil {
			return
		}
		host = string(name)
	default:
		return
	}
	pb := make([]byte, 2)
	if _, err := io.ReadFull(c, pb); err != nil {
		return
	}
	target := net.JoinHostPort(host, strconv.Itoa(int(pb[0])<<8|int(pb[1])))
	up, err := net.DialTimeout("tcp", target, 3*time.Second)
	if err != nil {
		_, _ = c.Write([]byte{5, 4, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer up.Close()
	if _, err := c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	go func() { _, _ = io.Copy(up, c) }()
	_, _ = io.Copy(c, up)
}

func TestProxyDialerSOCKS5(t *testing.T) {
	requireLoopback(t)
	echoAddr := startEchoServer(t)
	proxyAddr := startSOCKS5Proxy(t, "bob", "pw")

	pu, _ := url.Parse("socks5://bob:pw@" + proxyAddr)
	d := &proxyDialer{resolve: func(string) (*url.URL, error) { return pu, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := d.Dial(ctx, echoAddr)
	if err != nil {
		t.Fatalf("SOCKS5 Dial: %v", err)
	}
	echoRoundTrip(t, c)
}

func TestProxyDialerSOCKS5BadAuth(t *testing.T) {
	requireLoopback(t)
	echoAddr := startEchoServer(t)
	proxyAddr := startSOCKS5Proxy(t, "bob", "pw")
	pu, _ := url.Parse("socks5://bob:wrong@" + proxyAddr)
	d := &proxyDialer{resolve: func(string) (*url.URL, error) { return pu, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := d.Dial(ctx, echoAddr); err == nil {
		t.Fatal("SOCKS5 with wrong password should fail")
	}
}

func TestProxyHostPort(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"http://proxy.example:8080", "proxy.example:8080"},
		{"http://proxy.example/path", "proxy.example:80"},
		{"https://proxy.example/path", "proxy.example:443"},
		{"socks5://proxy.example", "proxy.example:1080"},
		{"socks5h://proxy.example", "proxy.example:1080"},
	}
	for _, tc := range cases {
		u, err := url.Parse(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := proxyHostPort(u); got != tc.want {
			t.Errorf("proxyHostPort(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

// 确保代理地址错误时 Dial 返回错误而不是 panic。
func TestProxyDialerConnectRefused(t *testing.T) {
	requireLoopback(t)
	// 找一个已关闭的端口。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	pu, _ := url.Parse("http://" + addr)
	d := &proxyDialer{resolve: func(string) (*url.URL, error) { return pu, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := d.Dial(ctx, "127.0.0.1:9"); err == nil {
		t.Fatal("expected connect error to closed proxy")
	}
}

func TestProxyDialerHTTPConnectHonorsContextTimeout(t *testing.T) {
	requireLoopback(t)
	// 假代理只接受 TCP 连接、永不返回 CONNECT 响应；即使 ctx 没有
	// deadline，拨号也必须在默认超时/取消耗时内返回错误而不是永久阻塞。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	pu, _ := url.Parse("http://" + ln.Addr().String())
	d := &proxyDialer{resolve: func(string) (*url.URL, error) { return pu, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := d.Dial(ctx, "127.0.0.1:9"); err == nil {
		t.Fatal("expected timeout error from hanging proxy")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("dial took %v, context timeout not honored", elapsed)
	}
}
