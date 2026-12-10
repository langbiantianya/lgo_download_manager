// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package mux

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

// h2Preface 是 RFC 9113 的连接前言，测试里独立写一份：如果 prefaceToken
// 被改坏了（比如误写成转义失败的字符串），这里能立刻发现。
const h2Preface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"

func TestPrefaceTokenMatchesHTTP2Preface(t *testing.T) {
	if !bytes.HasPrefix([]byte(h2Preface), prefaceToken) {
		t.Fatalf("prefaceToken = %q，不是 HTTP/2 前言 %q 的前缀", prefaceToken, h2Preface)
	}
}

func TestSniffClassifiesHTTP2(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	go func() { _, _ = io.WriteString(client, h2Preface) }()

	head, isH2, err := sniff(server)
	if err != nil {
		t.Fatalf("sniff: %v", err)
	}
	if !isH2 {
		t.Fatalf("HTTP/2 前言被判成 HTTP/1.1，head=%q", head)
	}
	// 前缀必须完整交回，服务端才能看到原始字节流。
	rest := make([]byte, len(h2Preface)-len(head))
	if _, err := io.ReadFull(server, rest); err != nil {
		t.Fatalf("读回剩余前言: %v", err)
	}
	if got := string(head) + string(rest); got != h2Preface {
		t.Fatalf("交回的字节 = %q，期望 %q", got, h2Preface)
	}
}

func TestSniffClassifiesHTTP1(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	req := "POST /lgdm.v1.DownloadService/list HTTP/1.1\r\nHost: lgdm\r\n\r\n"
	go func() { _, _ = io.WriteString(client, req) }()

	head, isH2, err := sniff(server)
	if err != nil {
		t.Fatalf("sniff: %v", err)
	}
	if isH2 {
		t.Fatalf("HTTP/1.1 请求被判成 gRPC，head=%q", head)
	}
	if string(head) != "POST" {
		t.Fatalf("head = %q，期望 %q", head, "POST")
	}
}

func TestSniffReportsEOFWhenNothingSent(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()

	go func() { _ = client.Close() }()

	if _, _, err := sniff(server); err == nil {
		t.Fatal("客户端未发字节就断开时应返回错误")
	}
}

func TestSplitRoutesBothProtocolsAndReplaysPrefix(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	grpcLn, httpLn, stop := Split(ln)
	defer stop()

	// gRPC 一侧：客户端发前言，服务端要能原样读回整段。
	go func() {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			return
		}
		_, _ = io.WriteString(c, h2Preface)
	}()

	got := acceptWithTimeout(t, grpcLn)
	defer got.Close()
	buf := make([]byte, len(h2Preface))
	if _, err := io.ReadFull(got, buf); err != nil {
		t.Fatalf("gRPC 一侧读回前言: %v", err)
	}
	if string(buf) != h2Preface {
		t.Fatalf("gRPC 一侧收到 %q，期望 %q", buf, h2Preface)
	}

	// net/http 一侧：客户端发请求行，服务端要能读回同样的字节。
	go func() {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			return
		}
		_, _ = io.WriteString(c, "POST /x HTTP/1.1\r\n")
	}()

	gotHTTP := acceptWithTimeout(t, httpLn)
	defer gotHTTP.Close()
	head := make([]byte, 4)
	if _, err := io.ReadFull(gotHTTP, head); err != nil {
		t.Fatalf("net/http 一侧读回前缀: %v", err)
	}
	if string(head) != "POST" {
		t.Fatalf("net/http 一侧收到 %q，期望 POST", head)
	}
}

func TestSplitDropsConnectionThatSendsNothing(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	grpcLn, httpLn, stop := Split(ln)
	defer stop()

	// uimgr 的就绪探测就是这样：连上、不发数据、立刻断开。
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_ = c.Close()

	// 两侧都不该收到这条没有语义的连接。
	assertNoAccept(t, grpcLn)
	assertNoAccept(t, httpLn)
}

func TestStopClosesBothSides(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	grpcLn, httpLn, stop := Split(ln)
	stop()
	stop() // 幂等

	for name, l := range map[string]net.Listener{"grpc": grpcLn, "http": httpLn} {
		if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("%s 侧 Accept = %v，期望 net.ErrClosed", name, err)
		}
	}
}

func acceptWithTimeout(t *testing.T, ln net.Listener) net.Conn {
	t.Helper()
	type result struct {
		c   net.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := ln.Accept()
		ch <- result{c, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("Accept: %v", r.err)
		}
		return r.c
	case <-time.After(3 * time.Second):
		t.Fatal("Accept 超时：连接没有分流到该侧")
		return nil
	}
}

func assertNoAccept(t *testing.T, ln net.Listener) {
	t.Helper()
	type result struct {
		c   net.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := ln.Accept()
		ch <- result{c, err}
	}()
	select {
	case r := <-ch:
		if r.c != nil {
			_ = r.c.Close()
		}
		t.Fatal("没有数据的连接不该被投递给任何一侧")
	case <-time.After(300 * time.Millisecond):
	}
}
