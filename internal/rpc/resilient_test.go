// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 单协议服务与可重连客户端的验收。
//
// 业务进程一次只启动一种传输服务（gRPC 或 net/http），不再同时监听两种
// 协议；这里用真实连接验证「只服务选定协议」以及事件流断开后的重连。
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

// TestServeRunsOnlySelectedTransport 验证每个服务只启动选定的那一种协议：
// 匹配协议能完成握手与调用，另一种协议的连接应当失败。这样 gRPC 与
// net/http 两套服务端不会同时常驻内存。
func TestServeRunsOnlySelectedTransport(t *testing.T) {
	cases := []struct {
		serve string
		other string
	}{
		{rpc.TransportGRPC, rpc.TransportHTTP},
		{rpc.TransportHTTP, rpc.TransportGRPC},
	}
	for _, tc := range cases {
		t.Run(tc.serve, func(t *testing.T) {
			h := newStubHandler()
			endpoint, stop := startContractServer(t, tc.serve, contractToken, h)
			defer stop()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cli, err := rpc.Dial(ctx, tc.serve, endpoint, contractToken)
			if err != nil {
				t.Fatalf("%s 协议连不上只服务 %s 的服务端: %v", tc.serve, tc.serve, err)
			}
			tasks, err := cli.List("", "")
			if err != nil {
				t.Fatalf("%s 调用 list 失败: %v", tc.serve, err)
			}
			if len(tasks) != len(contractTasks()) {
				t.Fatalf("%s 拿到的任务数 = %d，期望 %d", tc.serve, len(tasks), len(contractTasks()))
			}
			_ = cli.Close()

			otherCtx, otherCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer otherCancel()
			cli, err = rpc.Dial(otherCtx, tc.other, endpoint, contractToken)
			if err == nil {
				_ = cli.Close()
				t.Fatalf("服务端只启动了 %s，%s 协议却连上了", tc.serve, tc.other)
			}
		})
	}
}

// TestResilientRejectsOtherTransport 验证仅支持一种协议时不再兜底：
// 用另一种协议建连直接报错，而不是去尝试另一个服务。
func TestResilientRejectsOtherTransport(t *testing.T) {
	h := newStubHandler()
	endpoint, stop := startContractServer(t, rpc.TransportGRPC, contractToken, h)
	defer stop()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if cli, err := rpc.DialResilient(ctx, endpoint, contractToken, rpc.TransportHTTP); err == nil {
		_ = cli.Close()
		t.Fatal("只服务 gRPC 时按 http 建连应当失败，不应回退到另一协议")
	}
}

// TestResilientTransportReportsProtocol 验证客户端能报告当前连接协议。
func TestResilientTransportReportsProtocol(t *testing.T) {
	h := newStubHandler()
	endpoint, stop := startContractServer(t, rpc.TransportHTTP, contractToken, h)
	defer stop()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cli, err := rpc.DialResilient(ctx, endpoint, contractToken, rpc.TransportHTTP)
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer cli.Close()
	if got := cli.Transport(); got != rpc.TransportHTTP {
		t.Fatalf("Transport() = %q，期望 %q", got, rpc.TransportHTTP)
	}
}

// TestResilientReconnectsAfterStreamBreak 验证事件流断开后的自动重连。
//
// 旧实现把「流断了」直接当成「业务进程没了」，界面只能等用户重启。现在
// 应当自动用同一协议重连，并在重连成功后通知界面重拉状态（Resyncer）。
func TestResilientReconnectsAfterStreamBreak(t *testing.T) {
	h := newStubHandler()
	sock := filepath.Join(t.TempDir(), "reconnect.sock")
	stopServer := startServerAt(t, "unix:"+sock, rpc.TransportGRPC, contractToken, h)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cli, err := rpc.DialResilient(ctx, sock, contractToken, rpc.TransportGRPC)
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer cli.Close()

	resynced := make(chan struct{}, 4)
	cli.SetOnResync(func() {
		select {
		case resynced <- struct{}{}:
		default:
		}
	})
	closed := make(chan struct{}, 4)
	cli.SetOnClose(func() {
		select {
		case closed <- struct{}{}:
		default:
		}
	})

	// 断掉服务端：事件流随之结束，客户端应当开始重连。
	stopServer()
	time.Sleep(50 * time.Millisecond)
	// 用同一路径重启：重连的退避从 150ms 起，来得及在第一次重试时就成功。
	restart := startServerAt(t, "unix:"+sock, rpc.TransportGRPC, contractToken, h)
	defer restart()

	select {
	case <-resynced:
	case <-closed:
		t.Fatal("连接断开被当成了会话结束，没有尝试重连")
	case <-time.After(10 * time.Second):
		t.Fatal("事件流断开后没有重连")
	}

	if _, err := cli.List("", ""); err != nil {
		t.Fatalf("重连后的连接不可用: %v", err)
	}
}
