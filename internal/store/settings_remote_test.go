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

// TestSettingsRemoteRoundTrip 覆盖远程 HTTP 服务的 6 个配置列：写入后
// 完整读回。SQL 列/占位符/参数三处必须一一对应，任何错位都会让某个字段
// 读到相邻字段的值——这个测试是最直接的护栏。
func TestSettingsRemoteRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 建立占位行，读到迁移缺省值。
	if _, _, err := s.LoadSettingsEx(); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.LoadSettingsEx()
	if err != nil {
		t.Fatal(err)
	}
	if got.RemoteEnabled || got.RemoteMode != "api" ||
		got.RemoteHost != DefaultRemoteHost || got.RemotePort != DefaultRemotePort ||
		got.RemoteStaticDir != "" || got.RemoteTLSCert != "" || got.RemoteTLSKey != "" ||
		got.RemoteOAuthConfig != "" {
		t.Fatalf("迁移缺省不符: %+v", got)
	}

	want := got
	want.RemoteEnabled = true
	want.RemoteMode = "api_static"
	want.RemoteHost = "0.0.0.0"
	want.RemotePort = 29091
	want.RemoteStaticDir = "/srv/lgdm-web"
	want.RemoteTLSCert = "/etc/ssl/lgdm.crt"
	want.RemoteTLSKey = "/etc/ssl/lgdm.key"
	want.RemoteOAuthConfig = `{"issuer":"https://idp.example","client_id":"c"}`
	if err := s.SaveSettings(want); err != nil {
		t.Fatal(err)
	}

	reloaded, _, err := s.LoadSettingsEx()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.RemoteEnabled != want.RemoteEnabled ||
		reloaded.RemoteMode != want.RemoteMode ||
		reloaded.RemoteHost != want.RemoteHost ||
		reloaded.RemotePort != want.RemotePort ||
		reloaded.RemoteStaticDir != want.RemoteStaticDir ||
		reloaded.RemoteTLSCert != want.RemoteTLSCert ||
		reloaded.RemoteTLSKey != want.RemoteTLSKey ||
		reloaded.RemoteOAuthConfig != want.RemoteOAuthConfig {
		t.Fatalf("远程字段读回不符:\nwant=%+v\ngot =%+v", want, reloaded)
	}
}
