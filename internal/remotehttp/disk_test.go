// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"lgo_download_manager/internal/remoteauth"
)

// newDiskServer 起一个带内置用户的监督者，SaveDir 返回给定的目录。
func newDiskServer(t *testing.T, saveDir string) (*Server, string) {
	t.Helper()
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ConfigureBuiltinUser("alice", "secret"); err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(Config{
		Host: "127.0.0.1", Port: 18080, Mode: ModeAPI,
		AuthDB: db, LocalHandler: &fakeService{},
		SaveDir: func() string { return saveDir },
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, login(t, s, "alice", "secret")
}

// getDisk 发一次 GET /disk。
func getDisk(s *Server, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/disk", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

// TestDiskReportsFreeAndTotal 验证 /disk 报出默认保存目录所在卷的可用与总容量。
func TestDiskReportsFreeAndTotal(t *testing.T) {
	dir := t.TempDir()
	s, token := newDiskServer(t, filepath.Join(dir, "movie.mkv"))

	rec := getDisk(s, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, 期望 200: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		OK    bool  `json:"ok"`
		Unset bool  `json:"unset"`
		Free  int64 `json:"free"`
		Total int64 `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || out.Unset {
		t.Fatalf("响应不对: %s", rec.Body.String())
	}
	if out.Total <= 0 {
		t.Fatalf("总容量 = %d, 期望大于 0", out.Total)
	}
	if out.Free < 0 || out.Free > out.Total {
		t.Fatalf("可用容量 = %d 不在 [0, %d] 内", out.Free, out.Total)
	}
}

// TestDiskUnsetWhenSaveDirEmpty 验证没设默认保存目录时回 unset，不报错。
func TestDiskUnsetWhenSaveDirEmpty(t *testing.T) {
	s, token := newDiskServer(t, "")

	rec := getDisk(s, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, 期望 200: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Unset bool `json:"unset"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Unset {
		t.Fatalf("响应不对: %s", rec.Body.String())
	}
}

// TestDiskRequiresSession 验证 /disk 必须带会话 token：磁盘容量是本机状态，
// 不该让未登录的人读到。
func TestDiskRequiresSession(t *testing.T) {
	s, _ := newDiskServer(t, t.TempDir())

	rec := getDisk(s, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("状态码 = %d, 期望 401: %s", rec.Code, rec.Body.String())
	}
}

// TestDiskRejectsNonGET 验证 /disk 只接受 GET。
func TestDiskRejectsNonGET(t *testing.T) {
	s, token := newDiskServer(t, t.TempDir())

	req := httptest.NewRequest(http.MethodPost, "/disk", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("状态码 = %d, 期望 405: %s", rec.Code, rec.Body.String())
	}
}
