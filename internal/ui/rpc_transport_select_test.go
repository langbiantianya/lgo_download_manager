// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件已随 internal/ui 迁移到 mygo。删掉的用例与原因:
//   - 直接断言 *fyne.Container / *widget.Select 的内部结构:mygo 没有可
//     检查的控件树。改为用 ui.NewTester 点击下拉框选项,断言切换回调与
//     状态文案这些等价行为。
//   - 「切换失败后下拉框拨回原值」只能靠读 widget 状态断言,改用
//     「设置未变 + persist 未调用 + 状态行仍描述旧连接」等价覆盖。

package ui

import (
	"context"
	"errors"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc"
)

// switcherSvc 是一个「可切换 + 可记录」的客户端桩。
type switcherSvc struct {
	nopClient

	switched []string
	failWith error
	current  string
	fallback bool
}

func (s *switcherSvc) Switch(_ context.Context, transport string) error {
	if s.failWith != nil {
		return s.failWith
	}
	s.switched = append(s.switched, transport)
	s.current = transport
	s.fallback = false
	return nil
}

func (s *switcherSvc) Transport() string { return s.current }
func (s *switcherSvc) Fallback() bool    { return s.fallback }

// rpcTestSettings 保存并还原 GlobalSettings。
func rpcTestSettings(t *testing.T, s api.Settings) {
	t.Helper()
	prev := GlobalSettings
	GlobalSettings = s
	t.Cleanup(func() { GlobalSettings = prev })
}

// TestBuildRPCTransportSelect_InitialState 验证下拉框按设置预选,且状态行
// 反映真实连接(可能已兜底)。
func TestBuildRPCTransportSelect_InitialState(t *testing.T) {
	svc := &switcherSvc{current: rpc.TransportHTTP, fallback: true}
	rpcTestSettings(t, api.Settings{RpcTransport: rpc.TransportGRPC})

	tt := ui.NewTester(func() { buildRPCTransportSelect(svc, func() {}) }, 420, 160)
	tt.Frame()

	// 预选项来自 GlobalSettings,而不是「当前实际连接」。
	if !tt.HasText(rpcTransportOptionLabel(rpc.TransportGRPC)) {
		t.Error("select does not preselect the transport from GlobalSettings")
	}
	status := rpcTransportStatus(svc)
	if status == "" {
		t.Fatal("status line is empty")
	}
	if !tt.HasText(status) {
		t.Errorf("status line %q is not shown", status)
	}
}

// TestBuildRPCTransportSelect_SwitchThenPersist 验证「先切连接、再落设置」。
func TestBuildRPCTransportSelect_SwitchThenPersist(t *testing.T) {
	svc := &switcherSvc{current: rpc.TransportGRPC}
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

	if len(svc.switched) != 1 || svc.switched[0] != rpc.TransportHTTP {
		t.Fatalf("切换调用 = %v，期望用 http 重连一次", svc.switched)
	}
	if GlobalSettings.RpcTransport != rpc.TransportHTTP {
		t.Fatalf("设置 = %q，期望 http", GlobalSettings.RpcTransport)
	}
	if persisted != 1 {
		t.Fatalf("persist 调用 %d 次，期望 1 次", persisted)
	}
	if !tt.HasText(rpcTransportStatus(svc)) {
		t.Error("status line does not describe the new connection")
	}
}

// TestBuildRPCTransportSelect_SwitchFailureKeepsOld 验证切换失败时保留原连接
// 与原设置——否则界面会显示一个根本没生效的选择。
func TestBuildRPCTransportSelect_SwitchFailureKeepsOld(t *testing.T) {
	svc := &switcherSvc{current: rpc.TransportGRPC, failWith: errors.New("both transports down")}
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

	if GlobalSettings.RpcTransport != rpc.TransportGRPC {
		t.Fatalf("切换失败后设置 = %q，期望保持 grpc", GlobalSettings.RpcTransport)
	}
	if persisted != 0 {
		t.Fatalf("切换失败时不该落盘，实际调用 %d 次", persisted)
	}
	if got := rpcTransportStatus(svc); !tt.HasText(got) {
		t.Errorf("status line should still describe the old connection %q", got)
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

// TestRPCTransportStatus 表驱动:状态行区分「首选协议」与「兜底」。
func TestRPCTransportStatusTexts(t *testing.T) {
	if got := rpcTransportStatus(nil); got != "" {
		t.Errorf("rpcTransportStatus(nil) = %q, want empty", got)
	}
	cases := []struct {
		name string
		svc  *switcherSvc
	}{
		{name: "grpc", svc: &switcherSvc{current: rpc.TransportGRPC}},
		{name: "grpc-fallback", svc: &switcherSvc{current: rpc.TransportGRPC, fallback: true}},
		{name: "http", svc: &switcherSvc{current: rpc.TransportHTTP}},
		{name: "http-fallback", svc: &switcherSvc{current: rpc.TransportHTTP, fallback: true}},
	}
	seen := map[string]string{}
	for _, c := range cases {
		got := rpcTransportStatus(c.svc)
		if got == "" {
			t.Errorf("%s: status is empty", c.name)
			continue
		}
		if prev, ok := seen[got]; ok {
			t.Errorf("%s and %s share the same status %q", c.name, prev, got)
		}
		seen[got] = c.name
	}
}
