// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package store

import (
	"path/filepath"
	"testing"
)

func TestTaskLimitPersistence(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.CreateTask(&Task{
		ID: "l1", URL: "https://example.com/l", SavePath: "/tmp/l", Protocol: "HTTPS",
		Status: TaskStatus.Pending, ChunkProgress: []int64{},
		DownloadLimitKiB: 256, UploadLimitKiB: 128,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTask("l1")
	if err != nil {
		t.Fatal(err)
	}
	if got.DownloadLimitKiB != 256 || got.UploadLimitKiB != 128 {
		t.Fatalf("limits = %d/%d, want 256/128", got.DownloadLimitKiB, got.UploadLimitKiB)
	}
	list, err := s.ListTasks(FilterAll, SortCreatedAsc)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].DownloadLimitKiB != 256 || list[0].UploadLimitKiB != 128 {
		t.Fatalf("ListTasks limits = %+v", list)
	}
	pending, err := s.ListPendingTasks(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].DownloadLimitKiB != 256 || pending[0].UploadLimitKiB != 128 {
		t.Fatalf("ListPendingTasks limits = %+v", pending)
	}

	if err := s.UpdateTaskEditable("l1", TaskEditable{
		SavePath: "/tmp/l", ChunkCount: 4,
		DownloadLimitKiB: 512, UploadLimitKiB: 64,
	}); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetTask("l1")
	if err != nil {
		t.Fatal(err)
	}
	if got.DownloadLimitKiB != 512 || got.UploadLimitKiB != 64 {
		t.Fatalf("updated limits = %d/%d, want 512/64", got.DownloadLimitKiB, got.UploadLimitKiB)
	}
}
