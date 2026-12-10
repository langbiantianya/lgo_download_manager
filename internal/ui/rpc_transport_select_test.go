// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"context"
	"errors"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"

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

// selectAndLabel 从 buildRPCTransportSelect 的返回值里取出下拉框与状态标签。
func selectAndLabel(t *testing.T, obj interface{}) (*widget.Select, *widget.Label) {
	t.Helper()
	box, ok := obj.(*fyne.Container)
	if !ok {
		t.Fatalf("返回类型 = %T，期望 *fyne.Container", obj)
	}
	if len(box.Objects) != 2 {
		t.Fatalf("控件数 = %d，期望「下拉框 + 状态标签」两个", len(box.Objects))
	}
	sel, ok := box.Objects[0].(*widget.Select)
	if !ok {
		t.Fatalf("第一个控件 = %T，期望 *widget.Select", box.Objects[0])
	}
	label, ok := box.Objects[1].(*widget.Label)
	if !ok {
		t.Fatalf("第二个控件 = %T，期望 *widget.Label", box.Objects[1])
	}
	return sel, label
}

// TestBuildRPCTransportSelect_InitialState 验证下拉框按设置预选，且状态行
// 反映真实连接。
func TestBuildRPCTransportSelect_InitialState(t *testing.T) {
	svc := &switcherSvc{current: rpc.TransportHTTP, fallback: true}
	GlobalSettings = api.Settings{RpcTransport: rpc.TransportGRPC}
	defer func() { GlobalSettings = api.Settings{} }()

	sel, label := selectAndLabel(t, buildRPCTransportSelect(svc, func() {}))

	if len(sel.Options) != 2 {
		t.Fatalf("选项数 = %d，期望 2（gRPC / HTTP）", len(sel.Options))
	}
	// 预选项来自 GlobalSettings，而不是「当前实际连接」：设置被兜底时
	// 下拉框仍应显示用户选的那个。
	if want := rpcTransportOptionLabel(rpc.TransportGRPC); sel.Selected != want {
		t.Fatalf("预选 = %q，期望 %q", sel.Selected, want)
	}
	if label.Text == "" {
		t.Fatal("状态行没有显示当前连接")
	}
}

// TestBuildRPCTransportSelect_SwitchThenPersist 验证「先切连接、再落设置」。
func TestBuildRPCTransportSelect_SwitchThenPersist(t *testing.T) {
	svc := &switcherSvc{current: rpc.TransportGRPC}
	GlobalSettings = api.Settings{RpcTransport: rpc.TransportGRPC}
	defer func() { GlobalSettings = api.Settings{} }()

	var persisted int
	sel, _ := selectAndLabel(t, buildRPCTransportSelect(svc, func() { persisted++ }))

	sel.SetSelected(rpcTransportOptionLabel(rpc.TransportHTTP))

	if len(svc.switched) != 1 || svc.switched[0] != rpc.TransportHTTP {
		t.Fatalf("切换调用 = %v，期望用 http 重连一次", svc.switched)
	}
	if GlobalSettings.RpcTransport != rpc.TransportHTTP {
		t.Fatalf("设置 = %q，期望 http", GlobalSettings.RpcTransport)
	}
	if persisted != 1 {
		t.Fatalf("persist 调用 %d 次，期望 1 次", persisted)
	}
}

// TestBuildRPCTransportSelect_SwitchFailureKeepsOld 验证切换失败时保留原连接
// 与原设置，并把下拉框拨回去——否则界面会显示一个根本没生效的选择。
func TestBuildRPCTransportSelect_SwitchFailureKeepsOld(t *testing.T) {
	svc := &switcherSvc{current: rpc.TransportGRPC, failWith: errors.New("both transports down")}
	GlobalSettings = api.Settings{RpcTransport: rpc.TransportGRPC}
	defer func() { GlobalSettings = api.Settings{} }()

	var persisted int
	sel, _ := selectAndLabel(t, buildRPCTransportSelect(svc, func() { persisted++ }))

	sel.SetSelected(rpcTransportOptionLabel(rpc.TransportHTTP))

	if GlobalSettings.RpcTransport != rpc.TransportGRPC {
		t.Fatalf("切换失败后设置 = %q，期望保持 grpc", GlobalSettings.RpcTransport)
	}
	if persisted != 0 {
		t.Fatalf("切换失败时不该落盘，实际调用 %d 次", persisted)
	}
	if want := rpcTransportOptionLabel(rpc.TransportGRPC); sel.Selected != want {
		t.Fatalf("失败后下拉框 = %q，期望拨回 %q", sel.Selected, want)
	}
}
