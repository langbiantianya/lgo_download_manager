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

func TestTaskGroupPersistence(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.CreateTask(&Task{
		ID: "g1", URL: "https://example.com/a", SavePath: "/tmp/a", Protocol: "HTTPS",
		Status: TaskStatus.Pending, ChunkProgress: []int64{}, Group: "Work",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTask("g1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Group != "Work" {
		t.Fatalf("group = %q, want Work", got.Group)
	}
	if err := s.UpdateTaskEditable("g1", TaskEditable{
		SavePath: "/tmp/a", ChunkCount: 4, Group: "Movies",
	}); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetTask("g1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Group != "Movies" {
		t.Fatalf("updated group = %q, want Movies", got.Group)
	}
	list, err := s.ListTasks(FilterAll, SortCreatedAsc)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Group != "Movies" {
		t.Fatalf("ListTasks group = %+v", list)
	}
}
