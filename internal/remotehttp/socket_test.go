// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeSocket 建一个私有目录 + unix socket 文件（0600/0700），返回路径。
func makeSocket(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "u-private")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "rpc.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}
	return sock
}

func TestVerifySocketPrivateOK(t *testing.T) {
	sock := makeSocket(t)
	// wantUID=-1 跳过属主校验（内置用户场景）。
	if err := verifySocketPrivate(sock, -1, -1); err != nil {
		t.Fatalf("合法 socket 应通过: %v", err)
	}
}

func TestVerifySocketPrivateRejectsLooseFilePerm(t *testing.T) {
	sock := makeSocket(t)
	if err := os.Chmod(sock, 0o666); err != nil {
		t.Fatal(err)
	}
	err := verifySocketPrivate(sock, -1, -1)
	if err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("权限过宽应被拒且提示 0600，实际 %v", err)
	}
}

func TestVerifySocketPrivateRejectsLooseDirPerm(t *testing.T) {
	sock := makeSocket(t)
	if err := os.Chmod(filepath.Dir(sock), 0o755); err != nil {
		t.Fatal(err)
	}
	err := verifySocketPrivate(sock, -1, -1)
	if err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatalf("目录权限过宽应被拒且提示 0700，实际 %v", err)
	}
}

func TestVerifySocketPrivateRejectsWrongOwner(t *testing.T) {
	sock := makeSocket(t)
	// 用一个不可能匹配的 uid 校验属主不符。
	err := verifySocketPrivate(sock, 60001, -1)
	if err == nil || !strings.Contains(err.Error(), "uid") {
		t.Fatalf("属主不符应被拒，实际 %v", err)
	}
}

func TestVerifySocketPrivateRejectsNonSocket(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "u-private")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "rpc.sock")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := verifySocketPrivate(f, -1, -1)
	if err == nil || !strings.Contains(err.Error(), "不是 socket") {
		t.Fatalf("普通文件应被拒，实际 %v", err)
	}
}
