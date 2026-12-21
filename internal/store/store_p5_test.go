// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// TestTaskP5FieldsRoundtrip 验证 P5 新增的 BT 选项与最终 URL 能随任务
// 落库并原样读回，Clone 深拷贝 BT 文件列表，UpdateTaskFinalURL 能持久化。
func TestTaskP5FieldsRoundtrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	files := []string{"docs/a.bin", "docs/b.bin"}
	tk := &Task{
		ID:           "task-p5",
		URL:          "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		SavePath:     filepath.Join(dir, "bt"),
		Protocol:     "BT",
		ChunkCount:   1,
		Status:       TaskStatus.Pending,
		AuthData:     `{}`,
		BTSequential: true,
		BTFiles:      files,
		BTTrackers:   []string{"udp://task.example:6969/announce"},
		FinalURL:     "https://cdn.example.com/final.bin",
	}
	if err := s.CreateTask(tk); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	got, err := s.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.BTSequential {
		t.Error("BTSequential 未持久化")
	}
	if len(got.BTFiles) != len(files) || got.BTFiles[0] != files[0] || got.BTFiles[1] != files[1] {
		t.Fatalf("BTFiles = %v, want %v", got.BTFiles, files)
	}
	if len(got.BTTrackers) != 1 || got.BTTrackers[0] != "udp://task.example:6969/announce" {
		t.Fatalf("BTTrackers = %v", got.BTTrackers)
	}
	if got.FinalURL != tk.FinalURL {
		t.Errorf("FinalURL = %q, want %q", got.FinalURL, tk.FinalURL)
	}

	// Clone 必须深拷贝 BTFiles。
	clone := got.Clone()
	clone.BTFiles[0] = "changed"
	if got.BTFiles[0] != files[0] {
		t.Errorf("Clone 未深拷贝 BTFiles: %v", got.BTFiles)
	}
	clone.BTTrackers[0] = "udp://changed.example:6969/announce"
	if got.BTTrackers[0] != "udp://task.example:6969/announce" {
		t.Errorf("Clone 未深拷贝 BTTrackers: %v", got.BTTrackers)
	}

	// 更新最终 URL。
	if err := s.UpdateTaskFinalURL(tk.ID, "https://cdn2.example.com/final.bin"); err != nil {
		t.Fatalf("UpdateTaskFinalURL: %v", err)
	}
	got, err = s.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FinalURL != "https://cdn2.example.com/final.bin" {
		t.Errorf("FinalURL after update = %q", got.FinalURL)
	}

	// UpdateTaskBTFiles 能更新并清空选择性下载文件列表。
	if err := s.UpdateTaskBTFiles(tk.ID, []string{"docs/a.bin"}); err != nil {
		t.Fatalf("UpdateTaskBTFiles: %v", err)
	}
	got, err = s.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.BTFiles) != 1 || got.BTFiles[0] != "docs/a.bin" {
		t.Fatalf("BTFiles after update = %v, want [docs/a.bin]", got.BTFiles)
	}
	if err := s.UpdateTaskBTFiles(tk.ID, nil); err != nil {
		t.Fatalf("UpdateTaskBTFiles(nil): %v", err)
	}
	got, _ = s.GetTask(tk.ID)
	if len(got.BTFiles) != 0 {
		t.Fatalf("BTFiles after clear = %v, want empty", got.BTFiles)
	}
	if err := s.UpdateTaskBTFiles("missing", []string{"a.bin"}); err != sql.ErrNoRows {
		t.Fatalf("UpdateTaskBTFiles(missing) = %v, want sql.ErrNoRows", err)
	}

	// 未设置 BT 选项的任务读回为默认值。
	plain := &Task{
		ID: "plain-p5", URL: "https://example.com/b", SavePath: filepath.Join(dir, "b"),
		Protocol: "HTTPS", ChunkCount: 1, Status: TaskStatus.Pending, AuthData: `{}`,
	}
	if err := s.CreateTask(plain); err != nil {
		t.Fatal(err)
	}
	gotPlain, err := s.GetTask("plain-p5")
	if err != nil {
		t.Fatal(err)
	}
	if gotPlain.BTSequential || len(gotPlain.BTFiles) != 0 || gotPlain.FinalURL != "" {
		t.Errorf("plain p5 fields = %v/%v/%q, want defaults", gotPlain.BTSequential, gotPlain.BTFiles, gotPlain.FinalURL)
	}
}

// TestMigrateAddsP5Columns 验证旧库缺少 bt_sequential / bt_files / final_url
// 时打开会自动补列，旧任务读回默认值且可更新。
func TestMigrateAddsP5Columns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`CREATE TABLE tasks (
		id TEXT PRIMARY KEY,
		url TEXT NOT NULL,
		save_path TEXT NOT NULL,
		protocol TEXT NOT NULL,
		total_size INTEGER NOT NULL DEFAULT -1,
		downloaded INTEGER NOT NULL DEFAULT 0,
		support_range INTEGER NOT NULL DEFAULT 0,
		is_allocated INTEGER NOT NULL DEFAULT 0,
		chunk_count INTEGER NOT NULL DEFAULT 4,
		chunk_progress TEXT NOT NULL DEFAULT '[]',
		status TEXT NOT NULL DEFAULT 'Pending',
		auth_data TEXT NOT NULL DEFAULT '{}',
		error_message TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL
	);
	INSERT INTO tasks (id,url,save_path,protocol,created_at,updated_at)
	VALUES ('legacy','https://example/file','/tmp/file','HTTP',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP);`)
	if err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tk, err := s.GetTask("legacy")
	if err != nil {
		t.Fatal(err)
	}
	if tk.BTSequential || len(tk.BTFiles) != 0 || tk.FinalURL != "" {
		t.Fatalf("legacy p5 fields = %v/%v/%q, want defaults", tk.BTSequential, tk.BTFiles, tk.FinalURL)
	}
	if err := s.UpdateTaskFinalURL("legacy", "https://example/final"); err != nil {
		t.Fatalf("UpdateTaskFinalURL after migration: %v", err)
	}
	got, err := s.GetTask("legacy")
	if err != nil {
		t.Fatal(err)
	}
	if got.FinalURL != "https://example/final" {
		t.Errorf("FinalURL = %q", got.FinalURL)
	}
}
