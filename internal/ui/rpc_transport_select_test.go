// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc"

	"lgo_download_manager/locales"
)

// reporterSvc 是一个「报告当前连接协议」的客户端桩。
type reporterSvc struct {
	nopClient
	current string
}

func (s *reporterSvc) Transport() string { return s.current }

// rpcTestSettings 保存并还原 GlobalSettings。
func rpcTestSettings(t *testing.T, s api.Settings) {
	t.Helper()
	prev := GlobalSettings
	GlobalSettings = s
	t.Cleanup(func() { GlobalSettings = prev })
}

// TestBuildRPCTransportSelect_InitialState 验证下拉框按设置预选，且状态行
// 反映当前实际连接。
func TestBuildRPCTransportSelect_InitialState(t *testing.T) {
	svc := &reporterSvc{current: rpc.TransportGRPC}
	rpcTestSettings(t, api.Settings{RpcTransport: rpc.TransportGRPC})

	tt := ui.NewTester(func() { buildRPCTransportSelect(svc, func() {}) }, 420, 160)
	tt.Frame()

	// 预选项来自 GlobalSettings，而不是「当前实际连接」。
	if !tt.HasText(rpcTransportOptionLabel(rpc.TransportGRPC)) {
		t.Error("select does not preselect the transport from GlobalSettings")
	}
	if !tt.HasText(rpcTransportStatus(svc)) {
		t.Error("status line does not describe the current connection")
	}
}

// TestBuildRPCTransportSelect_MismatchShowsRestartHint 验证所选设置与当前
// 连接协议不一致时（已保存但尚未生效），状态行提示需要重新打开界面。
func TestBuildRPCTransportSelect_MismatchShowsRestartHint(t *testing.T) {
	svc := &reporterSvc{current: rpc.TransportGRPC}
	rpcTestSettings(t, api.Settings{RpcTransport: rpc.TransportHTTP})

	tt := ui.NewTester(func() { buildRPCTransportSelect(svc, func() {}) }, 420, 160)
	tt.Frame()

	if !tt.HasText(locales.SettingsRpcRestartHint()) {
		t.Errorf("mismatched setting should show restart hint %q", locales.SettingsRpcRestartHint())
	}
}

// TestBuildRPCTransportSelect_PersistSelection 验证修改选择只落盘设置，不
// 尝试在当前会话热切换协议（业务进程只启动了原协议服务）；状态行提示
// 重新打开界面后生效。
func TestBuildRPCTransportSelect_PersistSelection(t *testing.T) {
	svc := &reporterSvc{current: rpc.TransportGRPC}
	rpcTestSettings(t, api.Settings{RpcTransport: rpc.TransportGRPC})

	var persisted int
	tt := ui.NewTester(func() { buildRPCTransportSelect(svc, func() { persisted++ }) }, 420, 160)

	if err := tt.Click(rpcTransportOptionLabel(rpc.TransportGRPC)); err != nil {
		t.Fatalf("open transport select: %v", err)
	}
	if err := tt.Click(rpcTransportOptionLabel(rpc.TransportHTTP)); err != nil {
		t.Fatalf("choose http: %v", err)
	}
	tt.Frame()

	if GlobalSettings.RpcTransport != rpc.TransportHTTP {
		t.Fatalf("设置 = %q，期望 http", GlobalSettings.RpcTransport)
	}
	if persisted != 1 {
		t.Fatalf("persist 调用 %d 次，期望 1 次", persisted)
	}
	if got := svc.Transport(); got != rpc.TransportGRPC {
		t.Fatalf("当前连接被意外切换为 %q，期望保持 grpc", got)
	}
	if !tt.HasText(locales.SettingsRpcRestartHint()) {
		t.Errorf("changing transport should show restart hint %q", locales.SettingsRpcRestartHint())
	}
}

// TestBuildRPCTransportSelect_SameSelectionDoesNotPersist 验证重复选择已保存
// 的协议不会触发多余的保存。
func TestBuildRPCTransportSelect_SameSelectionDoesNotPersist(t *testing.T) {
	svc := &reporterSvc{current: rpc.TransportGRPC}
	rpcTestSettings(t, api.Settings{RpcTransport: rpc.TransportGRPC})

	var persisted int
	tt := ui.NewTester(func() { buildRPCTransportSelect(svc, func() { persisted++ }) }, 420, 160)

	if err := tt.Click(rpcTransportOptionLabel(rpc.TransportGRPC)); err != nil {
		t.Fatalf("open transport select: %v", err)
	}
	if err := tt.Click(rpcTransportOptionLabel(rpc.TransportGRPC)); err != nil {
		t.Fatalf("choose grpc: %v", err)
	}
	tt.Frame()

	if persisted != 0 {
		t.Fatalf("重复选择原协议时 persist 调用 %d 次，期望 0", persisted)
	}
}

// TestRPCTransportOptionLabel 表驱动:HTTP 与 gRPC 各自有独立文案。
func TestRPCTransportOptionLabel(t *testing.T) {
	httpLbl := rpcTransportOptionLabel(rpc.TransportHTTP)
	grpcLbl := rpcTransportOptionLabel(rpc.TransportGRPC)
	if httpLbl == "" || grpcLbl == "" {
		t.Fatal("transport option labels must not be empty")
	}
	if httpLbl == grpcLbl {
		t.Fatalf("http and grpc share the same label %q", httpLbl)
	}
	if got := rpcTransportOptionLabel("unknown"); got != grpcLbl {
		t.Errorf("unknown transport label = %q, want the grpc one", got)
	}
}
