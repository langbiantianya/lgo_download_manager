// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"os"
	"path/filepath"
	"testing"

	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

// TestDeleteCanKeepDownloadedFiles 验证删除任务时可以选择保留磁盘文件。
func TestDeleteCanKeepDownloadedFiles(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc := New(st)

	keepPath := filepath.Join(dir, "keep.bin")
	if err := os.WriteFile(keepPath, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	tk, err := sc.Add(AddTaskInput{
		URL: "https://example.com/keep.bin", SavePath: keepPath,
		Protocol: protocol.ProtoHTTP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Delete(tk.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keepPath); err != nil {
		t.Fatalf("仅删除任务时文件应保留: %v", err)
	}
	if _, err := st.GetTask(tk.ID); err == nil {
		t.Fatal("任务记录应已删除")
	}

	removePath := filepath.Join(dir, "remove.bin")
	if err := os.WriteFile(removePath, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	tk2, err := sc.Add(AddTaskInput{
		URL: "https://example.com/remove.bin", SavePath: removePath,
		Protocol: protocol.ProtoHTTP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Delete(tk2.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(removePath); !os.IsNotExist(err) {
		t.Fatalf("同时删除文件时文件应被删除, stat err = %v", err)
	}
}
