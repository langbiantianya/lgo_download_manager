// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package mux 让 gRPC 与 net/http 两种传输共用一个监听地址。
//
// 为什么需要它：UI 侧的「热切换连接协议」与「首选协议失败自动兜底」都要求
// 业务进程在同一时刻对两种协议都能应答。分别监听两个端口也能做到，但那会
// 把「一个地址下发一个 token」的会话参数变成两个地址，UI 子进程、等待监听
// 就绪的逻辑、以及 --rpc-listen 的语义都要跟着分叉。共用一个端口更简单：
// 会话参数完全不变，只是同一条 socket 上接受两种协议。
//
// 分流依据是客户端发来的第一段字节：gRPC 走明文 HTTP/2，连接一开始就是
// RFC 9113 规定的 24 字节连接前言（以 "PRI * HTTP/2.0" 开头）；
// net/http 传输发的是 HTTP/1.1 请求行（"POST /lgdm.v1... HTTP/1.1"）。两者
// 首字节即不同，嗅探一段前缀就够，不需要引入 cmux 之类的依赖。
package mux

import (
	"bytes"
	"io"
	"net"
	"sync"
	"time"
)

// prefaceToken 是判定 gRPC 侧用的最短前缀。
//
// 只比 "PRI " 而不是整个 24 字节前言：客户端把前言拆成多个 TCP 段送达是
// 合法的，要求一次读满 24 字节会让分流多等一个 RTT。HTTP/1.1 的请求行
// 不可能以 "PRI " 开头（它必须是方法名，PRI 不是已注册方法），所以 4 字节
// 足以区分。
var prefaceToken = []byte("PRI ")

// sniffTimeout 是等首段字节的超时。
//
// 有超时是必要的：uimgr 会先拨一次地址确认「监听已就绪」再拉子进程，那次
// 连接不会发任何字节；不设超时它就会永久占着一个分流 goroutine。
const sniffTimeout = 5 * time.Second

// Split 把 ln 拆成两个子监听器，分别交给 gRPC 与 net/http 服务端。
//
// 调用方负责关闭 ln（或调用返回的 stop）。两个子监听器的 Addr 与 ln 一致。
// 每次 Accept 到的连接会先被嗅探，然后只投递给其中一侧。
func Split(ln net.Listener) (grpcLn, httpLn net.Listener, stop func()) {
	g := newChanListener(ln.Addr())
	h := newChanListener(ln.Addr())

	var once sync.Once
	stopFn := func() {
		once.Do(func() {
			_ = ln.Close()
			_ = g.Close()
			_ = h.Close()
		})
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				stopFn()
				return
			}
			go route(conn, g, h)
		}
	}()
	return g, h, stopFn
}

// route 嗅探一条连接并投递给对应的一侧。
func route(conn net.Conn, g, h *chanListener) {
	head, isH2, err := sniff(conn)
	if err != nil {
		// 只连不发（就绪探测）、或首段就断：这条连接没有语义，直接关掉。
		_ = conn.Close()
		return
	}
	target := h
	if isH2 {
		target = g
	}
	// 把已经读出来的前缀接回连接，服务端看到的字节流与客户端发出的完全一致。
	if !target.deliver(&prefixConn{Conn: conn, head: head}) {
		_ = conn.Close()
	}
}

// sniff 读连接开头的若干字节，判断是不是 HTTP/2。
//
// 最多读 len(prefaceToken) 字节：判定只需要 4 字节。返回的 head 是已经从
// conn 读走的字节，调用方必须原样接回去。
func sniff(conn net.Conn) (head []byte, isH2 bool, err error) {
	if err := conn.SetReadDeadline(time.Now().Add(sniffTimeout)); err != nil {
		return nil, false, err
	}
	buf := make([]byte, len(prefaceToken))
	got := 0
	for got < len(buf) {
		n, readErr := conn.Read(buf[got:])
		got += n
		if readErr != nil {
			break
		}
	}
	// 嗅探结束就撤掉 deadline：服务端的读写不该继承这个 5 秒上限。
	_ = conn.SetReadDeadline(time.Time{})
	if got == 0 {
		return nil, false, io.EOF
	}
	return buf[:got], bytes.Equal(buf[:got], prefaceToken), nil
}

// prefixConn 把嗅探时读走的前缀放回读路径。
type prefixConn struct {
	net.Conn
	head []byte
}

func (c *prefixConn) Read(p []byte) (int, error) {
	if len(c.head) > 0 {
		n := copy(p, c.head)
		c.head = c.head[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

// chanListener 是一个由分流器投喂连接的 net.Listener。
type chanListener struct {
	addr   net.Addr
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener(addr net.Addr) *chanListener {
	return &chanListener{
		addr:   addr,
		conns:  make(chan net.Conn),
		closed: make(chan struct{}),
	}
}

// deliver 把连接交给对应的一侧。监听器已关闭时返回 false。
func (l *chanListener) deliver(c net.Conn) bool {
	select {
	case l.conns <- c:
		return true
	case <-l.closed:
		return false
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return l.addr }

// 编译期断言：两个子监听器都满足 net.Listener。
var _ net.Listener = (*chanListener)(nil)
