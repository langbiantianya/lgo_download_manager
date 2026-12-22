// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lgo_download_manager/internal/secretbox"
	"lgo_download_manager/internal/store"
)

func oauthSecretFromJSON(t *testing.T, raw string) (secret, issuer string) {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("解析 OAuth 配置失败: %v (%s)", err, raw)
	}
	secret, _ = m["client_secret"].(string)
	issuer, _ = m["issuer"].(string)
	return secret, issuer
}

func TestOAuthClientSecretEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	s, err := Load(st, false)
	if err != nil {
		t.Fatal(err)
	}
	const plainSecret = "super-secret-client-value"
	s.RemoteOAuthConfig = `{"provider":"oidc","issuer":"https://idp.example","client_id":"cid","client_secret":"` + plainSecret + `","paths_claim_mode":"append"}`
	if err := Save(st, s); err != nil {
		t.Fatal(err)
	}

	// 直接读库：client_secret 必须是密文，其他字段保持明文。
	raw, _, err := st.LoadSettingsEx()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw.RemoteOAuthConfig, plainSecret) {
		t.Fatalf("库里仍存有明文 client_secret: %s", raw.RemoteOAuthConfig)
	}
	storedSecret, issuer := oauthSecretFromJSON(t, raw.RemoteOAuthConfig)
	if !secretbox.IsEncrypted(storedSecret) {
		t.Fatalf("client_secret 未加密: %q", storedSecret)
	}
	if issuer != "https://idp.example" {
		t.Fatalf("其他字段被破坏: %s", raw.RemoteOAuthConfig)
	}

	// 密钥文件与库同目录且 0600。
	keyPath := filepath.Join(dir, secretbox.KeyFileName)
	fi, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("缺少密钥文件: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("密钥文件权限 = %o, want 600", perm)
	}

	// 经 Load 读回内存快照应为明文。
	loaded, err := Load(st, false)
	if err != nil {
		t.Fatal(err)
	}
	gotSecret, gotIssuer := oauthSecretFromJSON(t, loaded.RemoteOAuthConfig)
	if gotSecret != plainSecret || gotIssuer != "https://idp.example" {
		t.Fatalf("解密读回不符: secret=%q issuer=%q", gotSecret, gotIssuer)
	}

	// 再次保存（快照已是明文）仍只加密一次且可读回。
	if err := Save(st, loaded); err != nil {
		t.Fatal(err)
	}
	loaded2, err := Load(st, false)
	if err != nil {
		t.Fatal(err)
	}
	if sec, _ := oauthSecretFromJSON(t, loaded2.RemoteOAuthConfig); sec != plainSecret {
		t.Fatalf("二次保存后解密失败: %q", sec)
	}
}

func TestOAuthLegacyPlaintextAutoMigrates(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 模拟旧版本直接落库的明文行。
	const legacy = `{"issuer":"https://idp.example","client_id":"cid","client_secret":"legacy-plain"}`
	raw := store.Settings{RemoteOAuthConfig: legacy}
	if err := st.SaveSettings(raw); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(st, false)
	if err != nil {
		t.Fatal(err)
	}
	if sec, _ := oauthSecretFromJSON(t, loaded.RemoteOAuthConfig); sec != "legacy-plain" {
		t.Fatalf("历史明文应原样可读: %q", loaded.RemoteOAuthConfig)
	}
	// Load 本身就把旧明文加密回写，不需要用户再次保存。
	after, _, err := st.LoadSettingsEx()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(after.RemoteOAuthConfig, "legacy-plain") {
		t.Fatalf("加载后旧明文未加密回写: %s", after.RemoteOAuthConfig)
	}
	storedSec, _ := oauthSecretFromJSON(t, after.RemoteOAuthConfig)
	if !secretbox.IsEncrypted(storedSec) {
		t.Fatalf("回写后的 secret 仍非密文: %q", storedSec)
	}
	// 再读一次应得到同样的明文。
	loaded2, err := Load(st, false)
	if err != nil {
		t.Fatal(err)
	}
	if sec, _ := oauthSecretFromJSON(t, loaded2.RemoteOAuthConfig); sec != "legacy-plain" {
		t.Fatalf("自动迁移后解密失败: %q", loaded2.RemoteOAuthConfig)
	}
}

func TestOAuthTamperedSecretClearedButConfigKept(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	raw := store.Settings{RemoteOAuthConfig: `{"issuer":"https://idp.example","client_secret":"enc:v1:broken-ciphertext"}`}
	if err := st.SaveSettings(raw); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(st, false)
	if err != nil {
		t.Fatalf("坏密文不应阻断引擎加载: %v", err)
	}
	sec, issuer := oauthSecretFromJSON(t, loaded.RemoteOAuthConfig)
	if sec != "" {
		t.Fatalf("无法解密的 secret 应被清空: %q", sec)
	}
	if issuer != "https://idp.example" {
		t.Fatalf("其余配置应保留: %s", loaded.RemoteOAuthConfig)
	}
}

func TestNormalizeRemoteTLS(t *testing.T) {
	got := Normalize(store.Settings{RemoteTLSCert: "  /etc/ssl/a.crt ", RemoteTLSKey: " /etc/ssl/a.key "})
	if got.RemoteTLSCert != "/etc/ssl/a.crt" || got.RemoteTLSKey != "/etc/ssl/a.key" {
		t.Fatalf("TLS 路径未 trim: %q / %q", got.RemoteTLSCert, got.RemoteTLSKey)
	}
}
