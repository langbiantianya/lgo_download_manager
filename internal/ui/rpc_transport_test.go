// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"testing"

	"lgo_download_manager/internal/rpc"
)

// fakeTransportReporter 只实现 rpc.TransportReporter，用来覆盖「实际在用
// 哪种协议」的状态文案。
type fakeTransportReporter struct {
	transport string
}

func (f fakeTransportReporter) Transport() string { return f.transport }

// TestRPCTransportStatus 覆盖「实际在用哪种协议」的两种状态。
//
// 不比对具体文案：文案随语言变化，这里关心的是不同协议必须互相区分——
// 否则用户无法判断当前连接到底走的是哪种协议。
func TestRPCTransportStatus(t *testing.T) {
	states := map[string]string{}
	cases := []struct {
		name string
		tr   rpc.TransportReporter
	}{
		{"grpc", fakeTransportReporter{transport: rpc.TransportGRPC}},
		{"http", fakeTransportReporter{transport: rpc.TransportHTTP}},
	}
	for _, c := range cases {
		got := rpcTransportStatus(c.tr)
		if got == "" {
			t.Fatalf("%s: 状态文案为空", c.name)
		}
		if prev, dup := states[got]; dup {
			t.Fatalf("%s 与 %s 的状态文案相同（%q），不同协议必须可区分", c.name, prev, got)
		}
		states[got] = c.name
	}

	// 没有报告能力时（例如测试桩）不该硬编一段状态。
	if got := rpcTransportStatus(nil); got != "" {
		t.Fatalf("没有 reporter 时状态文案 = %q，期望空", got)
	}
}
