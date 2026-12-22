// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package secretbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	dir := t.TempDir()
	box, err := OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	secret := "very-secret-client-value"
	enc, err := box.Encrypt(secret)
	if err != nil {
		t.Fatal(err)
	}
	if !IsEncrypted(enc) || strings.Contains(enc, secret) {
		t.Fatalf("密文格式不对或泄漏明文: %q", enc)
	}
	got, err := box.Decrypt(enc)
	if err != nil || got != secret {
		t.Fatalf("解密结果 = %q, %v", got, err)
	}
	// 同一明文两次加密应因随机 nonce 得到不同密文。
	enc2, err := box.Encrypt(secret)
	if err != nil {
		t.Fatal(err)
	}
	if enc == enc2 {
		t.Fatal("两次加密密文相同，nonce 未随机化")
	}
}

func TestKeyFilePermissionsAndReuse(t *testing.T) {
	dir := t.TempDir()
	box1, err := OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, KeyFileName)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("密钥文件权限 = %o, want 600", perm)
	}
	enc, err := box1.Encrypt("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	// 重新打开同一目录必须读到同一密钥，才能解开已有密文。
	box2, err := OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := box2.Decrypt(enc)
	if err != nil || got != "s3cret" {
		t.Fatalf("重开后解密失败: %q %v", got, err)
	}
	// 权限被放宽后重新打开应收紧回 0600。
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenDir(dir); err != nil {
		t.Fatal(err)
	}
	fi, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("重开后密钥文件权限 = %o, want 600", perm)
	}
}

func TestDecryptRejectsTamperingAndWrongKey(t *testing.T) {
	box1, err := OpenDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	enc, err := box1.Encrypt("secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := box1.Decrypt(enc + "x"); err == nil {
		t.Fatal("篡改密文应解密失败")
	}
	box2, err := OpenDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := box2.Decrypt(enc); err == nil {
		t.Fatal("换密钥应解密失败")
	}
	if _, err := box1.Decrypt("enc:v1:not-base64!!"); err == nil {
		t.Fatal("坏密文应报错")
	}
	// 历史明文（无前缀）原样返回，便于从旧库迁移。
	if got, err := box1.Decrypt("legacy-plain"); err != nil || got != "legacy-plain" {
		t.Fatalf("明文透传失败: %q %v", got, err)
	}
}

func TestInvalidKeyFileRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, KeyFileName)
	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenDir(dir); err == nil {
		t.Fatal("损坏的密钥文件应报错")
	}
}
