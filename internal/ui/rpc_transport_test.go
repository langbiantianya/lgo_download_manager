// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"context"
	"testing"

	"lgo_download_manager/internal/rpc"
)

// fakeTransportSwitcher 只实现 rpc.TransportSwitcher，用来覆盖状态文案的
// 四种组合。
type fakeTransportSwitcher struct {
	transport string
	fallback  bool
}

func (f fakeTransportSwitcher) Switch(context.Context, string) error { return nil }
func (f fakeTransportSwitcher) Transport() string                    { return f.transport }
func (f fakeTransportSwitcher) Fallback() bool                       { return f.fallback }

// TestRPCTransportStatus 覆盖「实际在用哪种协议」的四种状态。
//
// 不比对具体文案：文案随语言变化，这里关心的是四种状态必须互相区分——
// 尤其「兜底」不能被显示成普通连接，否则用户会以为设置没生效。
func TestRPCTransportStatus(t *testing.T) {
	states := map[string]string{}
	cases := []struct {
		name string
		sw   rpc.TransportSwitcher
	}{
		{"grpc", fakeTransportSwitcher{transport: rpc.TransportGRPC}},
		{"grpc-fallback", fakeTransportSwitcher{transport: rpc.TransportGRPC, fallback: true}},
		{"http", fakeTransportSwitcher{transport: rpc.TransportHTTP}},
		{"http-fallback", fakeTransportSwitcher{transport: rpc.TransportHTTP, fallback: true}},
	}
	for _, c := range cases {
		got := rpcTransportStatus(c.sw)
		if got == "" {
			t.Fatalf("%s: 状态文案为空", c.name)
		}
		if prev, dup := states[got]; dup {
			t.Fatalf("%s 与 %s 的状态文案相同（%q），四种状态必须可区分", c.name, prev, got)
		}
		states[got] = c.name
	}

	// 没有可切换能力时（例如测试桩）不该硬编一段状态。
	if got := rpcTransportStatus(nil); got != "" {
		t.Fatalf("没有 switcher 时状态文案 = %q，期望空", got)
	}
}
