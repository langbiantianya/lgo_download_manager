// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 双协议（同一个地址同时服务 gRPC 与 net/http）与可切换客户端的验收。
//
// 这里跑的是真实连接：真监听、真拨号、真事件流。分流器靠 HTTP/2 前言判别
// 协议，这种「猜协议」的实现只有对着真客户端才能证明是对的。
package rpc_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc"
)

// newStubHandler 造一个业务侧桩。
func newStubHandler() *stubHandler {
	return &stubHandler{
		settings: contractSettings(),
		btDetail: contractBTDetail(),
		events:   make(chan api.Event, 16),
		controls: make(chan api.Message, 16),
	}
}

// startServerAt 在指定地址上起服务，返回停止函数（不注册 t.Cleanup，
// 因为重连用例需要中途停掉再按同一路径重启）。
func startServerAt(t *testing.T, addrStr, transport, token string, h *stubHandler) func() {
	t.Helper()
	sock := addrStr
	if len(sock) > len("unix:") && sock[:len("unix:")] == "unix:" {
		sock = sock[len("unix:"):]
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- rpc.Serve(ctx, rpc.ServerOptions{
			Transport: transport,
			Addr:      "unix:" + sock,
			Token:     token,
		}, h)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("%s 上的服务没有在超时前就绪", addrStr)
		}
		time.Sleep(5 * time.Millisecond)
	}

	stopped := false
	return func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
			t.Error("服务没有在超时前停下")
		}
	}
}

// TestDualServesBothTransports 验证同一个地址上两种协议都能完整走通一次调用。
//
// 这是「热切换」与「自动兜底」的前提：如果分流器把某一种协议的连接误投给
// 另一侧，握手会失败，切换就无从谈起。
func TestDualServesBothTransports(t *testing.T) {
	h := newStubHandler()
	endpoint, _ := startContractServer(t, rpc.TransportAuto, contractToken, h)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	for _, transport := range []string{rpc.TransportGRPC, rpc.TransportHTTP} {
		cli, err := rpc.Dial(ctx, transport, endpoint, contractToken)
		if err != nil {
			t.Fatalf("%s 传输连不上双协议服务端: %v", transport, err)
		}
		tasks, err := cli.List("", "")
		if err != nil {
			t.Fatalf("%s 传输调用 list 失败: %v", transport, err)
		}
		if len(tasks) != len(contractTasks()) {
			t.Fatalf("%s 传输拿到的任务数 = %d，期望 %d", transport, len(tasks), len(contractTasks()))
		}
		_ = cli.Close()
	}
}

// TestSwitcherFallsBackToOtherTransport 验证首选协议不可用时的自动兜底。
//
// 服务端只讲 gRPC，而首选 http：应当自动改用 gRPC 并标记为兜底。
func TestSwitcherFallsBackToOtherTransport(t *testing.T) {
	h := newStubHandler()
	endpoint, _ := startContractServer(t, rpc.TransportGRPC, contractToken, h)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sw, err := rpc.DialSwitcher(ctx, endpoint, contractToken, rpc.TransportHTTP)
	if err != nil {
		t.Fatalf("首选 http 应当兜底到 grpc，而不是直接失败: %v", err)
	}
	defer sw.Close()

	if got := sw.Transport(); got != rpc.TransportGRPC {
		t.Fatalf("实际协议 = %q，期望兜底到 %q", got, rpc.TransportGRPC)
	}
	if !sw.Fallback() {
		t.Fatal("走了兜底却没有标记 Fallback")
	}
	if _, err := sw.List("", ""); err != nil {
		t.Fatalf("兜底后的连接应当可用: %v", err)
	}
}

// TestSwitcherHotSwitch 验证运行中切换协议：不需要重启任何进程。
func TestSwitcherHotSwitch(t *testing.T) {
	h := newStubHandler()
	endpoint, stop := startContractServer(t, rpc.TransportAuto, contractToken, h)
	defer stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sw, err := rpc.DialSwitcher(ctx, endpoint, contractToken, rpc.TransportGRPC)
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer sw.Close()

	if got := sw.Transport(); got != rpc.TransportGRPC {
		t.Fatalf("初始协议 = %q，期望 grpc", got)
	}

	if err := sw.Switch(ctx, rpc.TransportHTTP); err != nil {
		t.Fatalf("切换到 http 失败: %v", err)
	}
	if got := sw.Transport(); got != rpc.TransportHTTP {
		t.Fatalf("切换后协议 = %q，期望 http", got)
	}
	if sw.Fallback() {
		t.Fatal("双协议服务端上切换不该被标记成兜底")
	}
	// 切换之后必须是一个真正可用的会话，而不是「换了标签的旧连接」。
	if _, err := sw.List("", ""); err != nil {
		t.Fatalf("切换后调用失败: %v", err)
	}

	// 再切回去，确认是双向的。
	if err := sw.Switch(ctx, rpc.TransportGRPC); err != nil {
		t.Fatalf("切回 grpc 失败: %v", err)
	}
	if got := sw.Transport(); got != rpc.TransportGRPC {
		t.Fatalf("切回后协议 = %q，期望 grpc", got)
	}
}

// TestSwitcherReconnectsAfterStreamBreak 验证事件流断开后的自动重连。
//
// 旧实现把「流断了」直接当成「业务进程没了」，界面只能等用户重启。现在
// 应当自动重连，并在重连成功后通知界面重拉状态（Resyncer）。
func TestSwitcherReconnectsAfterStreamBreak(t *testing.T) {
	h := newStubHandler()
	sock := filepath.Join(t.TempDir(), "reconnect.sock")
	stopServer := startServerAt(t, "unix:"+sock, rpc.TransportAuto, contractToken, h)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sw, err := rpc.DialSwitcher(ctx, sock, contractToken, rpc.TransportGRPC)
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer sw.Close()

	resynced := make(chan struct{}, 4)
	sw.SetOnResync(func() {
		select {
		case resynced <- struct{}{}:
		default:
		}
	})
	closed := make(chan struct{}, 4)
	sw.SetOnClose(func() {
		select {
		case closed <- struct{}{}:
		default:
		}
	})

	// 断掉服务端：事件流随之结束，客户端应当开始重连。
	stopServer()
	time.Sleep(50 * time.Millisecond)
	// 用同一路径重启：重连的退避从 150ms 起，来得及在第一次重试时就成功。
	restart := startServerAt(t, "unix:"+sock, rpc.TransportAuto, contractToken, h)
	defer restart()

	select {
	case <-resynced:
	case <-closed:
		t.Fatal("连接断开被当成了会话结束，没有尝试重连")
	case <-time.After(10 * time.Second):
		t.Fatal("事件流断开后没有重连")
	}

	if _, err := sw.List("", ""); err != nil {
		t.Fatalf("重连后的连接不可用: %v", err)
	}
}

// TestSwitcherSwitchFailsWithoutServer 验证两种协议都连不上时切换返回错误。
func TestSwitcherSwitchFailsWithoutServer(t *testing.T) {
	h := newStubHandler()
	endpoint, stop := startContractServer(t, rpc.TransportAuto, contractToken, h)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sw, err := rpc.DialSwitcher(ctx, endpoint, contractToken, rpc.TransportGRPC)
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer sw.Close()

	stop() // 服务端没了：两种协议都连不上

	err = sw.Switch(ctx, rpc.TransportHTTP)
	if err == nil {
		t.Fatal("服务端已停，切换应当返回错误")
	}
}
