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

// TestTransportFromEnvDefaultsToSettings 验证未设置环境变量时不由环境
// 强制协议，由持久化设置决定本次 UI 会话用哪一种服务。
func TestTransportFromEnvDefaultsToSettings(t *testing.T) {
	t.Setenv(rpc.EnvUITransport, "")
	if got := transportFromEnv(); got != "" {
		t.Fatalf("默认环境覆盖 = %q，期望空（跟随设置）", got)
	}
	// 旧脚本残留的 auto 同样按跟随设置处理。
	t.Setenv(rpc.EnvUITransport, "auto")
	if got := transportFromEnv(); got != "" {
		t.Fatalf("auto 环境覆盖 = %q，期望空（跟随设置）", got)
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

// TestSessionTransport 验证每次会话只选择一个协议：环境变量覆盖优先，
// 其次跟随持久化设置，缺省落到 gRPC。
func TestSessionTransport(t *testing.T) {
	m := &Manager{transport: "", settings: store.Settings{RpcTransport: rpc.TransportHTTP}}
	if got := m.sessionTransport(); got != rpc.TransportHTTP {
		t.Fatalf("会话协议 = %q，期望跟随设置 http", got)
	}

	// 设置为空（老库/未设置）或缺省 gRPC。
	m.settings.RpcTransport = ""
	if got := m.sessionTransport(); got != rpc.TransportGRPC {
		t.Fatalf("会话协议 = %q，期望缺省 grpc", got)
	}

	// 环境变量强制单协议时优先于设置，避免服务端与子进程协商不一致。
	m.transport = rpc.TransportHTTP
	m.settings.RpcTransport = rpc.TransportGRPC
	if got := m.sessionTransport(); got != rpc.TransportHTTP {
		t.Fatalf("强制 http 时会话协议 = %q，期望 http", got)
	}
	m.transport = rpc.TransportGRPC
	m.settings.RpcTransport = rpc.TransportHTTP
	if got := m.sessionTransport(); got != rpc.TransportGRPC {
		t.Fatalf("强制 grpc 时会话协议 = %q，期望 grpc", got)
	}
}
