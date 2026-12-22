// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package settings

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/secretbox"
	"lgo_download_manager/internal/store"
)

// OAuth client_secret 的静态加密：
//   - 落库前把 remote_oauth_config JSON 里的 client_secret 替换为密文；
//   - 读取时透明解密回内存快照，UI/服务层无需感知密文；
//   - 旧库里已有的明文原样读入，下一次保存自动转为密文。
//
// 主密钥文件与 lgdm.sqlite 同目录（remote-secret.key，0600），因此备份/
// 迁移配置目录时必须连同该文件一起带走，否则已加密的 secret 无法解密。

// oauthConfigMap 把远程 OAuth 配置解析成可改写字段的 map。
// 非对象/非法 JSON 返回 nil（调用方按无需处理或原样保留处理）。
func oauthConfigMap(raw string) map[string]any {
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil || m == nil {
		return nil
	}
	return m
}

// remoteSecretDir 返回与设置库同目录的密钥目录。
func remoteSecretDir(st *store.Store) string {
	if st == nil {
		return ""
	}
	path := st.Path()
	if path == "" {
		return ""
	}
	return filepath.Dir(path)
}

// legacyPlaintextSecret 报告配置里是否存在尚未加密的 client_secret。
func legacyPlaintextSecret(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	m := oauthConfigMap(raw)
	if m == nil {
		return false
	}
	sec, ok := m["client_secret"].(string)
	return ok && sec != "" && !secretbox.IsEncrypted(sec)
}

// encryptOAuthConfigForStore 返回落库用的 OAuth 配置副本：把明文
// client_secret 加密；空串/已加密值原样返回。加密失败必须阻断保存，
// 绝不能退回明文落库。
func encryptOAuthConfigForStore(raw string, st *store.Store) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	m := oauthConfigMap(raw)
	if m == nil {
		return raw, nil
	}
	sec, ok := m["client_secret"].(string)
	if !ok || sec == "" || secretbox.IsEncrypted(sec) {
		return raw, nil
	}
	dir := remoteSecretDir(st)
	if dir == "" {
		return "", fmt.Errorf("settings: 无法确定远程密钥目录")
	}
	box, err := secretbox.OpenDir(dir)
	if err != nil {
		return "", fmt.Errorf("settings: 打开远程密钥: %w", err)
	}
	enc, err := box.Encrypt(sec)
	if err != nil {
		return "", fmt.Errorf("settings: 加密 OAuth client_secret: %w", err)
	}
	m["client_secret"] = enc
	out, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("settings: 序列化 OAuth 配置: %w", err)
	}
	return string(out), nil
}

// decryptOAuthConfigFromStore 把库里的 OAuth 配置还原为内存明文：
// 只有带加密前缀的 client_secret 才解密；历史明文原样保留。
// 密钥丢失/损坏时清空 secret 并记日志，避免整个引擎无法启动，其余配置
// 字段仍完整保留供用户重新填写 secret。
func decryptOAuthConfigFromStore(raw string, st *store.Store) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return raw
	}
	m := oauthConfigMap(raw)
	if m == nil {
		return raw
	}
	sec, ok := m["client_secret"].(string)
	if !ok || !secretbox.IsEncrypted(sec) {
		return raw
	}
	plain := ""
	box, err := secretbox.OpenDir(remoteSecretDir(st))
	if err != nil {
		logging.Printf("settings: 读取远程密钥失败，已清空 OAuth client_secret: %v", err)
	} else if got, derr := box.Decrypt(sec); derr != nil {
		logging.Printf("settings: 解密 OAuth client_secret 失败，已清空: %v", derr)
	} else {
		plain = got
	}
	m["client_secret"] = plain
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return string(out)
}
