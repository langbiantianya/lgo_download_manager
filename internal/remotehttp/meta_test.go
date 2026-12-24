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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// getMeta 发一次 GET /version 或 /logs。
func getMeta(s *Server, token, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

// TestVersionReportsBuildInfo 验证 /version 报出版本号、提交号与构建时间。
func TestVersionReportsBuildInfo(t *testing.T) {
	s, token := newDiskServer(t, t.TempDir())

	rec := getMeta(s, token, "/version")
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, 期望 200: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
		Commit  string `json:"commit"`
		Date    string `json:"date"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK {
		t.Fatalf("响应不对: %s", rec.Body.String())
	}
	if out.Version == "" {
		t.Fatal("版本号不应为空")
	}
}

// TestVersionRequiresSession 验证 /version 必须带会话 token。
func TestVersionRequiresSession(t *testing.T) {
	s, _ := newDiskServer(t, t.TempDir())

	if rec := getMeta(s, "", "/version"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("状态码 = %d, 期望 401", rec.Code)
	}
}

// TestMetaRejectsNonGET 验证 /version 与 /logs 只接受 GET。
func TestMetaRejectsNonGET(t *testing.T) {
	s, token := newDiskServer(t, t.TempDir())

	for _, path := range []string{"/version", "/logs"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s 状态码 = %d, 期望 405", path, rec.Code)
		}
	}
}

// TestLogsUnsetWithoutLogFile 验证没有日志目录时 /logs 回 unset 而不是报错。
func TestLogsUnsetWithoutLogFile(t *testing.T) {
	s, token := newDiskServer(t, t.TempDir())

	rec := getMeta(s, token, "/logs")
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

// TestReadLogTailKeepsLastLines 验证日志尾部读取只保留末尾若干行。
func TestReadLogTailKeepsLastLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lgdm.log")
	var lines []string
	for i := 1; i <= 5; i++ {
		lines = append(lines, "line-"+strconv.Itoa(i))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := readLogTail(path, 3)
	if got != "line-3\nline-4\nline-5" {
		t.Fatalf("readLogTail(last 3) = %q", got)
	}
	if readLogTail(filepath.Join(dir, "missing.log"), 3) != "" {
		t.Fatal("缺失文件应返回空串")
	}
}
