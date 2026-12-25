// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package engineinfo

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWriteReadRemoveIfToken(t *testing.T) {
	dir := t.TempDir()
	want := Info{
		Version:   Version,
		Addr:      "unix:/tmp/engine.sock",
		Token:     "secret-token",
		Transport: "http",
		PID:       1234,
		ConfigDir: dir,
	}
	if err := Write(dir, want); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(Path(dir))
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Errorf("发现文件权限 = %o, want 600", perm)
		}
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got != want {
		t.Errorf("Read = %+v, want %+v", got, want)
	}

	// 不匹配的 token 不应删除文件。
	if err := RemoveIfToken(dir, "other-token"); err != nil {
		t.Fatalf("RemoveIfToken(other): %v", err)
	}
	if _, err := os.Stat(Path(dir)); err != nil {
		t.Fatalf("发现文件被误删: %v", err)
	}

	if err := RemoveIfToken(dir, want.Token); err != nil {
		t.Fatalf("RemoveIfToken: %v", err)
	}
	if _, err := os.Stat(Path(dir)); !os.IsNotExist(err) {
		t.Errorf("发现文件应已删除: %v", err)
	}
	// 重复删除保持幂等。
	if err := RemoveIfToken(dir, want.Token); err != nil {
		t.Errorf("重复删除: %v", err)
	}
}

func TestWriteReplacesExistingFile(t *testing.T) {
	dir := t.TempDir()
	first := Info{Version: Version, Addr: "unix:/tmp/a.sock", Token: "one", Transport: "http", PID: 1}
	second := Info{Version: Version, Addr: "unix:/tmp/b.sock", Token: "two", Transport: "http", PID: 2}
	if err := Write(dir, first); err != nil {
		t.Fatal(err)
	}
	if err := Write(dir, second); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir)
	if err != nil || got != second {
		t.Fatalf("Read = %+v, %v; want %+v", got, err, second)
	}
	// 旧会话不能删除新会话的文件。
	if err := RemoveIfToken(dir, "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(Path(dir)); err != nil {
		t.Errorf("新会话发现文件不应被旧 token 删除: %v", err)
	}
}

func TestReadMissingAndEmptyDir(t *testing.T) {
	if _, err := Read(t.TempDir()); err == nil {
		t.Error("缺失的发现文件应报错")
	}
	if _, err := Read(""); err == nil {
		t.Error("空配置目录应报错")
	}
	if Path(filepath.Join("a", "b")) == "" {
		t.Error("Path 不应为空")
	}
}
