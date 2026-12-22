// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package sysauth

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lgo_download_manager/internal/remoteauth"
)

// 测试向量取自 unixcrypt / yescrypt-go 上游测试，覆盖 Alpine 默认 yescrypt
// 与常见 glibc $6$/$1$。
func TestVerifyHashVectors(t *testing.T) {
	cases := []struct {
		name string
		pass string
		hash string
	}{
		{"sha512", "secret", "$6$abc123$658Dwx.o8ZaF5yCkRyY/MrvTU271tISGpwvd6zNaAjewb8ayeuf4FxTkJ60ipw4l7UGpyAJy40AGqB3EH4P3L0"},
		{"sha256", "secret", "$5$abc123$wRJRuAN8mQOchT827qNg5d1eE/hXqPDshKnDFtr5Ny2"},
		{"md5", "secret", "$1$abc123$5IJcAgUIzNOMrV9cXyMFd1"},
		{"yescrypt", "test1", "$y$j75$z7ztFz2FayrKI79/jEwlL.$u5x/j193MQ09wbFaRGYr0AH/A/jh3kunjuhYRVRNkmC"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ok, err := verifyHash(c.pass, c.hash)
			if err != nil || !ok {
				t.Fatalf("正确密码校验失败: ok=%v err=%v", ok, err)
			}
			ok, err = verifyHash(c.pass+"x", c.hash)
			if err != nil || ok {
				t.Fatalf("错误密码被放行: ok=%v err=%v", ok, err)
			}
		})
	}
	if _, err := verifyHash("x", "$2b$10$abcdef"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("未知格式应当明确拒绝: %v", err)
	}
}

func TestAuthenticateAndLockedAccounts(t *testing.T) {
	shadow := filepath.Join(t.TempDir(), "shadow")
	content := strings.Join([]string{
		"alice:$6$abc123$658Dwx.o8ZaF5yCkRyY/MrvTU271tISGpwvd6zNaAjewb8ayeuf4FxTkJ60ipw4l7UGpyAJy40AGqB3EH4P3L0:19000:0:99999:7:::",
		"bob:!:19000:0:99999:7:::",
		"root:*:19000:0:99999:7:::",
	}, "\n") + "\n"
	if err := os.WriteFile(shadow, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := New(shadow)
	if err != nil {
		t.Fatal(err)
	}
	a.lookup = func(name string) (remoteauth.SystemUserInfo, error) {
		if name != "alice" {
			return remoteauth.SystemUserInfo{}, ErrUserNotFound
		}
		return remoteauth.SystemUserInfo{UID: 1000, GID: 1000, HomeDir: "/home/alice"}, nil
	}

	info, err := a.Authenticate("alice", "secret")
	if err != nil || info.UID != 1000 || info.HomeDir != "/home/alice" {
		t.Fatalf("登录成功路径不对: %+v %v", info, err)
	}
	if _, err := a.Authenticate("alice", "wrong"); err == nil {
		t.Fatal("错误密码应当被拒绝")
	}
	if _, err := a.Authenticate("bob", "secret"); !errors.Is(err, ErrLocked) {
		t.Fatalf("锁定账号应当拒绝: %v", err)
	}
	if _, err := a.Authenticate("nobody", "secret"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("未知用户应当拒绝: %v", err)
	}
	if _, err := a.Authenticate("../etc", "secret"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("非法用户名应当拒绝: %v", err)
	}
}

func TestValidUsername(t *testing.T) {
	for _, name := range []string{"alice", "sys_user-1", "user.name"} {
		if !validUsername(name) {
			t.Fatalf("%q 应当合法", name)
		}
	}
	for _, name := range []string{"", ".hidden", "../x", "a/b", "a:b", strings.Repeat("x", 65)} {
		if validUsername(name) {
			t.Fatalf("%q 应当非法", name)
		}
	}
}
