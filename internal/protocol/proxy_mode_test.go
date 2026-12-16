// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package protocol

import (
	"net/http"
	"testing"
)

func TestEffectiveAuthClearsStaleManualURLInSystemMode(t *testing.T) {
	old := GetProxyConfig()
	t.Cleanup(func() { SetProxyConfig(old) })

	// 用户从手动代理切回系统代理后，旧的 ProxyURL 可能残留。
	SetProxyConfig(ProxyConfig{
		Mode:     ProxyModeSystem,
		ProxyURL: "http://127.0.0.1:7890",
	})
	auth := effectiveAuth(AuthOptions{})
	if auth.ProxyMode != ProxyModeSystem {
		t.Fatalf("mode = %v, want System", auth.ProxyMode)
	}
	if auth.ProxyURL != "" {
		t.Fatalf("System 模式下不应保留旧手动代理地址: %q", auth.ProxyURL)
	}

	// 显式传入 ProxyURL 的兼容路径仍按手动代理处理。
	auth = effectiveAuth(AuthOptions{ProxyURL: "http://127.0.0.1:7891"})
	if auth.ProxyMode != ProxyModeSystem || auth.ProxyURL != "http://127.0.0.1:7891" {
		t.Fatalf("显式 URL 应保留: %+v", auth)
	}
	fn := proxyFunc(auth)
	u, err := fn(mustProxyRequest(t))
	if err != nil || u == nil || u.String() != "http://127.0.0.1:7891" {
		t.Fatalf("显式 URL 应走手动代理: u=%v err=%v", u, err)
	}

	// 全局手动模式仍正常工作。
	SetProxyConfig(ProxyConfig{Mode: ProxyModeManual, ProxyURL: "http://127.0.0.1:7892"})
	auth = effectiveAuth(AuthOptions{})
	if auth.ProxyURL != "http://127.0.0.1:7892" {
		t.Fatalf("Manual 模式 ProxyURL = %q", auth.ProxyURL)
	}
}

func mustProxyRequest(t *testing.T) *http.Request {
	t.Helper()
	req, err := http.NewRequest("GET", "https://example.com/file", nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}
