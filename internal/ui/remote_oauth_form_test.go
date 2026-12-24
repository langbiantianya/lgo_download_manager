// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"errors"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/remotehttp"
	"lgo_download_manager/locales"
)

func TestOAuthFormRoundTrip(t *testing.T) {
	// 未启用 → 空串，remotehttp 解析为 nil（OAuth 关闭）。
	v := oauthFormValues{}
	raw, err := buildOAuthConfigJSON(v)
	if err != nil || raw != "" {
		t.Fatalf("disabled OAuth = %q, %v, want empty", raw, err)
	}
	if cfg, err := remotehttp.ParseOAuthConfig(raw); err != nil || cfg != nil {
		t.Fatalf("ParseOAuthConfig(empty) = %+v, %v", cfg, err)
	}

	// 表单默认值与 scopes 分隔（支持逗号和空格），生成 JSON 必须被后端接受。
	v = oauthFormValues{
		Enabled: true, Issuer: " https://idp.example ", ClientID: "cid",
		ClientSecret: "s3cr3t", Scopes: "openid, email  groups",
	}
	raw, err = buildOAuthConfigJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := remotehttp.ParseOAuthConfig(raw)
	if err != nil || cfg == nil {
		t.Fatalf("ParseOAuthConfig failed: %+v %v", cfg, err)
	}
	if cfg.Provider != "oidc" || cfg.Issuer != "https://idp.example" ||
		cfg.ClientID != "cid" || cfg.ClientSecret != "s3cr3t" ||
		cfg.UsernameClaim != "preferred_username" ||
		strings.Join(cfg.Scopes, " ") != "openid email groups" {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}

	// 往返解析再序列化：字段不丢、文本稳定（避免监听端口无故热重启）。
	back := parseOAuthForm(raw)
	if !back.Enabled || back.Issuer != "https://idp.example" || back.ClientSecret != "s3cr3t" {
		t.Fatalf("parseOAuthForm mismatch: %+v", back)
	}
	raw2, err := buildOAuthConfigJSON(back)
	if err != nil || raw2 != raw {
		t.Fatalf("round-trip JSON changed:\n%s\n%s", raw, raw2)
	}
}

func TestOAuthFormLegacyPathsDroppedAndValidation(t *testing.T) {
	legacy := `{"provider":"myidp","client_id":"c","authorization_endpoint":"https://a","token_endpoint":"https://t","userinfo_endpoint":"https://u","paths_claim":"paths","paths_claim_mode":"append"}`
	v := parseOAuthForm(legacy)
	if !v.Enabled || v.Provider != "myidp" {
		t.Fatalf("legacy parse: %+v", v)
	}
	raw, err := buildOAuthConfigJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "paths_claim") {
		t.Fatalf("legacy paths_claim must be dropped: %s", raw)
	}
	if cfg, err := remotehttp.ParseOAuthConfig(raw); err != nil || cfg == nil {
		t.Fatalf("endpoints-only config should be valid: %+v %v", cfg, err)
	}

	// 校验：缺 client_id 优先报 client_id；无 issuer 且端点不全报 issuer。
	if _, err := buildOAuthConfigJSON(oauthFormValues{Enabled: true}); !errors.Is(err, errOAuthClientIDRequired) {
		t.Fatalf("missing client_id err = %v", err)
	}
	if _, err := buildOAuthConfigJSON(oauthFormValues{Enabled: true, ClientID: "c"}); !errors.Is(err, errOAuthIssuerRequired) {
		t.Fatalf("missing issuer/endpoints err = %v", err)
	}
}

func TestBuildSettingsContent_RemoteOAuthExpanded(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{
		DefaultSaveDir: "/tmp", RemoteHost: api.DefaultRemoteHost, RemotePort: api.DefaultRemotePort,
		RemoteOAuthConfig: `{"issuer":"https://idp.example","client_id":"cid"}`,
	})
	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil, nil) }, 1000, 1400)
	if err := tt.Click(locales.SettingsTabRemote()); err != nil {
		t.Fatalf("click remote tab: %v", err)
	}
	tt.Frame()

	for _, label := range []func() string{
		locales.SettingsRemoteOAuthIssuerLabel,
		locales.SettingsRemoteOAuthClientIDLabel,
		locales.SettingsRemoteOAuthClientSecretLabel,
		locales.SettingsRemoteOAuthScopesLabel,
		locales.SettingsRemoteOAuthUsernameClaimLabel,
		locales.SettingsRemoteOAuthAuthEndpointLabel,
		locales.SettingsRemoteOAuthTokenEndpointLabel,
		locales.SettingsRemoteOAuthUserinfoEndpointLabel,
	} {
		if !tt.HasExactText(label()) {
			t.Errorf("expanded oauth pane is missing %q", label())
		}
	}
}
