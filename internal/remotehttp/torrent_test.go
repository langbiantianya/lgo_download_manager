// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// newTorrentServer 起一个带种子上传目录的监督者，返回服务与登录 token。
func newTorrentServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	torrentDir := filepath.Join(t.TempDir(), "torrents")
	s, token := newDiskServer(t, t.TempDir())
	s.cfg.TorrentDir = torrentDir
	return s, token, torrentDir
}

// uploadTorrentReq 发一次 multipart 上传，字段名与浏览器端一致（file）。
func uploadTorrentReq(s *Server, token, filename string, content []byte) *httptest.ResponseRecorder {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	fw, _ := w.CreateFormFile("file", filename)
	_, _ = fw.Write(content)
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/torrent", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

// TestTorrentUploadStoresFile 验证上传的种子落在配置目录里并回传路径。
func TestTorrentUploadStoresFile(t *testing.T) {
	s, token, dir := newTorrentServer(t)

	rec := uploadTorrentReq(s, token, "demo.torrent", []byte("d8:announce"))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		OK   bool   `json:"ok"`
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || out.Name != "demo.torrent" {
		t.Fatalf("响应不对: %s", rec.Body.String())
	}
	if filepath.Dir(out.Path) != dir {
		t.Fatalf("路径 %q 不在上传目录 %q 下", out.Path, dir)
	}
	data, err := os.ReadFile(out.Path)
	if err != nil || string(data) != "d8:announce" {
		t.Fatalf("写入内容不对: %q, err=%v", string(data), err)
	}
}

// TestTorrentUploadKeepsBothSameName 验证同名文件不互相覆盖。
func TestTorrentUploadKeepsBothSameName(t *testing.T) {
	s, token, _ := newTorrentServer(t)

	rec1 := uploadTorrentReq(s, token, "same.torrent", []byte("one"))
	rec2 := uploadTorrentReq(s, token, "same.torrent", []byte("two"))
	if rec1.Code != http.StatusOK || rec2.Code != http.StatusOK {
		t.Fatalf("状态码 = %d/%d", rec1.Code, rec2.Code)
	}
	var a, b struct {
		Path string `json:"path"`
	}
	_ = json.Unmarshal(rec1.Body.Bytes(), &a)
	_ = json.Unmarshal(rec2.Body.Bytes(), &b)
	if a.Path == b.Path {
		t.Fatalf("同名上传覆盖了原文件: %q", a.Path)
	}
}

// TestTorrentUploadRequiresAuth 验证未登录不能上传。
func TestTorrentUploadRequiresAuth(t *testing.T) {
	s, _, _ := newTorrentServer(t)

	if rec := uploadTorrentReq(s, "", "x.torrent", []byte("x")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("状态码 = %d, 期望 401", rec.Code)
	}
}

// TestSanitizeTorrentName 验证文件名清洗：去路径、去非法字符、补后缀。
func TestSanitizeTorrentName(t *testing.T) {
	cases := map[string]string{
		"demo.torrent":            "demo.torrent",
		`C:\Users\a\demo.torrent`: "demo.torrent",
		"../../etc/passwd":        "passwd.torrent",
		"  ":                      "",
		"..":                      "",
		"a:b*c?.torrent":          "abc.torrent",
	}
	for in, want := range cases {
		if got := sanitizeTorrentName(in); got != want {
			t.Errorf("sanitizeTorrentName(%q) = %q, want %q", in, got, want)
		}
	}
}
