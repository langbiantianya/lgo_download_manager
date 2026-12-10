// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package store

import (
	"path/filepath"
	"testing"
)

// TestSettingsRPCTransportRoundTrip 覆盖 rpc_transport 列：默认值、写入、
// 读回。老库升级后该列由迁移补上，缺省必须是 grpc——与引入可选协议之前的
// 行为一致。
func TestSettingsRPCTransportRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 首次 Load 只负责建占位行并返回零值；第二次才读得到列缺省。
	if _, _, err := s.LoadSettingsEx(); err != nil {
		t.Fatalf("初始化设置行失败: %v", err)
	}
	got, _, err := s.LoadSettingsEx()
	if err != nil {
		t.Fatalf("读设置失败: %v", err)
	}
	if got.RpcTransport != "grpc" {
		t.Fatalf("未保存过时 rpc_transport = %q，期望迁移缺省值 grpc", got.RpcTransport)
	}

	got.RpcTransport = "http"
	if err := s.SaveSettings(got); err != nil {
		t.Fatalf("写设置失败: %v", err)
	}

	reloaded, _, err := s.LoadSettingsEx()
	if err != nil {
		t.Fatalf("再读设置失败: %v", err)
	}
	if reloaded.RpcTransport != "http" {
		t.Fatalf("读回 rpc_transport = %q，期望 http", reloaded.RpcTransport)
	}
}
