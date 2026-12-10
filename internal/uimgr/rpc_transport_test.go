// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package uimgr

import (
	"testing"

	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/store"
)

// TestTransportFromEnvDefaultsToAuto 验证默认服务模式是双协议。
//
// 单协议默认会让 UI 的「连接协议」开关与自动兜底都无从谈起。
func TestTransportFromEnvDefaultsToAuto(t *testing.T) {
	t.Setenv(rpc.EnvUITransport, "")
	if got := transportFromEnv(); got != rpc.TransportAuto {
		t.Fatalf("默认服务模式 = %q，期望 %q", got, rpc.TransportAuto)
	}
}

// TestTransportFromEnvHonoursOverride 验证环境变量仍可强制单协议。
func TestTransportFromEnvHonoursOverride(t *testing.T) {
	for _, want := range []string{rpc.TransportGRPC, rpc.TransportHTTP} {
		t.Setenv(rpc.EnvUITransport, want)
		if got := transportFromEnv(); got != want {
			t.Fatalf("强制 %q 时服务模式 = %q", want, got)
		}
	}
}

// TestPreferredTransport 验证下发给 UI 子进程的首选协议。
func TestPreferredTransport(t *testing.T) {
	t.Setenv(rpc.EnvUITransport, "")

	m := &Manager{transport: rpc.TransportAuto, settings: store.Settings{RpcTransport: rpc.TransportHTTP}}
	if got := m.preferredTransport(); got != rpc.TransportHTTP {
		t.Fatalf("首选 = %q，期望跟随设置 http", got)
	}

	// 设置为空（老库/未设置）时落到 grpc。
	m.settings.RpcTransport = ""
	if got := m.preferredTransport(); got != rpc.TransportGRPC {
		t.Fatalf("首选 = %q，期望缺省 grpc", got)
	}

	// 环境变量强制单协议时，子进程没有选择余地，首选必须与之一致，
	// 否则它会先试一种根本没在讲的服务。
	m.transport = rpc.TransportHTTP
	m.settings.RpcTransport = rpc.TransportGRPC
	if got := m.preferredTransport(); got != rpc.TransportHTTP {
		t.Fatalf("强制 http 时首选 = %q，期望 http", got)
	}
}
