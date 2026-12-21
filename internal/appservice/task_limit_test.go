// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package appservice

import (
	"context"
	"path/filepath"
	"testing"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/scheduler"
	"lgo_download_manager/internal/store"
)

func TestAddAndEditTaskCarryLimits(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc := scheduler.New(st)
	svc := New(st, sc)

	addIn := &api.AddTaskInput{
		URL: "https://example.com/limit.bin", SavePath: filepath.Join(t.TempDir(), "limit.bin"),
		Protocol: api.ProtoHTTPS, ChunkCount: 2, MinChunkSize: 1 << 20,
		DownloadLimitKiB: 128, UploadLimitKiB: 64,
	}
	addOut := &api.Task{}
	if err := svc.Call(context.Background(), api.MethodAdd, addIn, addOut); err != nil {
		t.Fatalf("add: %v", err)
	}
	if addOut.DownloadLimitKiB != 128 || addOut.UploadLimitKiB != 64 {
		t.Fatalf("add returned limits = %d/%d, want 128/64", addOut.DownloadLimitKiB, addOut.UploadLimitKiB)
	}
	got, err := st.GetTask(addOut.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DownloadLimitKiB != 128 || got.UploadLimitKiB != 64 {
		t.Fatalf("stored limits = %d/%d, want 128/64", got.DownloadLimitKiB, got.UploadLimitKiB)
	}

	editIn := &api.EditTaskParams{
		ID: got.ID, SavePath: got.SavePath, ChunkCount: 2,
		DownloadLimitKiB: 256, UploadLimitKiB: 32,
	}
	if err := svc.Call(context.Background(), api.MethodEditTask, editIn, &api.Empty{}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	got, err = st.GetTask(got.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DownloadLimitKiB != 256 || got.UploadLimitKiB != 32 {
		t.Fatalf("edited limits = %d/%d, want 256/32", got.DownloadLimitKiB, got.UploadLimitKiB)
	}
}
