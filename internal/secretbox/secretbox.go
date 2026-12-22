// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package secretbox 提供本机配置密钥的对称加密：AES-256-GCM。
//
// 主密钥保存在配置目录的 0600 文件（remote-secret.key）里，不依赖系统
// 密钥环或 DBus —— 无桌面会话的服务器/容器同样可用。KDF 不参与：密钥是
// 随机 32 字节，直接做 AES-256 密钥。密文格式带版本前缀：
//
//	enc:v1:<base64(nonce || ciphertext+tag)>
//
// 只用于静态落盘的敏感字段（例如 OAuth client_secret），不用于跨机传输。
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	// KeyFileName 是配置目录下保存主密钥的文件名。
	KeyFileName = "remote-secret.key"
	// Prefix 标记由本包产生的密文，便于与历史明文区分并支持迁移。
	Prefix    = "enc:v1:"
	keySize   = 32
	nonceSize = 12
	// aad 把密文绑定到本用途，避免同一主密钥加密的其他字段被替换进来。
	aad = "lgo_download_manager/remote_oauth_client_secret/v1"
)

// Box 持有一个 AES-256-GCM 密钥与初始化好的 AEAD。
type Box struct {
	aead cipher.AEAD
}

// OpenDir 从 dir 加载主密钥；不存在时生成一个 0600 的密钥文件。
// 并发首次创建通过 O_EXCL 竞争，拿到 EEXIST 的一方回退读取已有密钥。
func OpenDir(dir string) (*Box, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("secretbox: 密钥目录为空")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("secretbox: 创建密钥目录: %w", err)
	}
	path := filepath.Join(dir, KeyFileName)
	key, err := readKey(path)
	if errors.Is(err, os.ErrNotExist) {
		key, err = createKey(path)
		if errors.Is(err, os.ErrExist) {
			key, err = readKey(path)
		}
	}
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secretbox: 初始化 AES: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secretbox: 初始化 GCM: %w", err)
	}
	return &Box{aead: aead}, nil
}

// readKey 读取并校验密钥文件，权限过宽时收紧到 0600。
func readKey(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, fmt.Errorf("secretbox: 收紧密钥文件权限: %w", err)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(decoded) != keySize {
		return nil, fmt.Errorf("secretbox: 密钥文件格式无效: %s", path)
	}
	return decoded, nil
}

// createKey 以 O_EXCL 原子创建密钥文件，避免两个进程同时生成不同密钥。
func createKey(path string) ([]byte, error) {
	key := make([]byte, keySize)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("secretbox: 生成主密钥: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	_, werr := f.WriteString(base64.StdEncoding.EncodeToString(key) + "\n")
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("secretbox: 写入主密钥: %w", werr)
	}
	if cerr != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("secretbox: 关闭主密钥文件: %w", cerr)
	}
	return key, nil
}

// IsEncrypted 报告 value 是否为本包产生的密文。
func IsEncrypted(value string) bool {
	return strings.HasPrefix(value, Prefix)
}

// Encrypt 加密明文并返回带版本前缀的密文；空串原样返回。
func (b *Box) Encrypt(plaintext string) (string, error) {
	if b == nil || b.aead == nil {
		return "", errors.New("secretbox: 加密器未初始化")
	}
	if plaintext == "" {
		return "", nil
	}
	nonce := make([]byte, nonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("secretbox: 生成随机数: %w", err)
	}
	out := b.aead.Seal(nonce, nonce, []byte(plaintext), []byte(aad))
	return Prefix + base64.RawStdEncoding.EncodeToString(out), nil
}

// Decrypt 解开带前缀的密文；不带前缀的值视为历史明文，原样返回。
func (b *Box) Decrypt(value string) (string, error) {
	if !IsEncrypted(value) {
		return value, nil
	}
	if b == nil || b.aead == nil {
		return "", errors.New("secretbox: 解密器未初始化")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(value, Prefix))
	if err != nil || len(raw) < nonceSize {
		return "", errors.New("secretbox: 密文格式无效")
	}
	nonce, ciphertext := raw[:nonceSize], raw[nonceSize:]
	plain, err := b.aead.Open(nil, nonce, ciphertext, []byte(aad))
	if err != nil {
		return "", errors.New("secretbox: 解密失败（密钥不匹配或数据损坏）")
	}
	return string(plain), nil
}
