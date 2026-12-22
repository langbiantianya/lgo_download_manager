// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/remoteauth"
	"lgo_download_manager/internal/store"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestManagerHotRestartAndBusyPortKeepsOld(t *testing.T) {
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ConfigureBuiltinUser("alice", "secret"); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Config{AuthDB: db, LocalHandler: &fakeService{}})
	defer m.Close()

	port := freePort(t)
	st := store.Settings{
		RemoteEnabled: true, RemoteHost: "127.0.0.1", RemotePort: port, RemoteMode: api.RemoteModeAPI,
	}
	if err := m.Apply(st); err != nil {
		t.Fatalf("首次启动监听: %v", err)
	}
	addr := "127.0.0.1:" + itoa(port)
	if got := m.Addr(); got != addr {
		t.Fatalf("监听地址 = %q, want %q", got, addr)
	}
	if err := probeHTTP(addr); err != nil {
		t.Fatalf("新监听不可达: %v", err)
	}

	// 端口被别的进程占住：Apply 必须报错，且旧监听仍在服务。
	busyPort := freePort(t)
	busy, err := net.Listen("tcp", "127.0.0.1:"+itoa(busyPort))
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	bad := st
	bad.RemotePort = busyPort
	if err := m.Apply(bad); err == nil {
		t.Fatal("占用端口应当返回错误")
	}
	if got := m.Addr(); got != addr {
		t.Fatalf("失败后监听地址变了: %q, want %q", got, addr)
	}
	if err := probeHTTP(addr); err != nil {
		t.Fatalf("失败后旧监听掉线: %v", err)
	}

	// 关闭后地址清空，旧端口不再可达。
	off := st
	off.RemoteEnabled = false
	if err := m.Apply(off); err != nil {
		t.Fatalf("关闭监听: %v", err)
	}
	if got := m.Addr(); got != "" {
		t.Fatalf("关闭后地址 = %q, want empty", got)
	}
}

func probeHTTP(addr string) error {
	resp, err := http.Get("http://" + addr + "/auth/login")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// 认证端点只接受 POST；405 说明监听仍活着。
	if resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusOK {
		return nil
	}
	return fmt.Errorf("unexpected status %d", resp.StatusCode)
}
