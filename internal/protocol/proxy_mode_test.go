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

// TestPeerProxyFuncOnlyUsesManualProxy 验证系统/环境 HTTP 代理不会作用于
// BT peer 连接，只有手动代理模式才会返回代理地址并遵守 bypass。
func TestPeerProxyFuncOnlyUsesManualProxy(t *testing.T) {
	old := GetProxyConfig()
	t.Cleanup(func() { SetProxyConfig(old) })
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:7890")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:7891")
	t.Setenv("ALL_PROXY", "socks5://127.0.0.1:1080")

	// 系统模式（即使探测到系统/环境代理）peer 连接必须直连。
	SetProxyConfig(ProxyConfig{Mode: ProxyModeSystem})
	if u, err := PeerProxyFunc()("203.0.113.10:6881"); err != nil || u != nil {
		t.Fatalf("system mode peer proxy = %v err=%v, want nil", u, err)
	}
	// 系统模式下残留的旧手动地址也不能作用于 peer。
	SetProxyConfig(ProxyConfig{Mode: ProxyModeSystem, ProxyURL: "http://127.0.0.1:7890"})
	if u, err := PeerProxyFunc()("203.0.113.10:6881"); err != nil || u != nil {
		t.Fatalf("system mode with stale URL peer proxy = %v err=%v, want nil", u, err)
	}
	// 禁用代理模式直连。
	SetProxyConfig(ProxyConfig{Mode: ProxyModeDisabled, ProxyURL: "http://127.0.0.1:7890"})
	if u, err := PeerProxyFunc()("203.0.113.10:6881"); err != nil || u != nil {
		t.Fatalf("disabled mode peer proxy = %v err=%v, want nil", u, err)
	}

	SetProxyConfig(ProxyConfig{
		Mode:        ProxyModeManual,
		ProxyURL:    "http://127.0.0.1:7892",
		ProxyBypass: "*.lan,192.168.*",
	})
	u, err := PeerProxyFunc()("203.0.113.10:6881")
	if err != nil || u == nil || u.String() != "http://127.0.0.1:7892" {
		t.Fatalf("manual mode peer proxy = %v err=%v, want http://127.0.0.1:7892", u, err)
	}
	for _, host := range []string{"192.168.2.10:6881", "peer.lan:6881"} {
		if u, err := PeerProxyFunc()(host); err != nil || u != nil {
			t.Fatalf("manual bypass peer %s = %v err=%v, want nil", host, u, err)
		}
	}
}
