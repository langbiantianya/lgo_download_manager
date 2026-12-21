// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"path/filepath"
	"testing"

	"lgo_download_manager/internal/protocol"
)

func TestSchedulerGroupTrimAndEdit(t *testing.T) {
	st := openScheduleTestStore(t)
	sc := New(st)
	tk, err := sc.Add(AddTaskInput{
		URL: "https://example.com/g.bin", SavePath: filepath.Join(t.TempDir(), "g.bin"),
		Protocol: protocol.ProtoHTTPS, ChunkCount: 2, Group: "  Work  ",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Group != "Work" {
		t.Fatalf("group after Add = %q, want Work", got.Group)
	}
	if err := sc.EditTask(tk.ID, EditTaskInput{
		SavePath: tk.SavePath, ChunkCount: 2, Group: " Movies ",
	}); err != nil {
		t.Fatalf("EditTask group: %v", err)
	}
	got, _ = st.GetTask(tk.ID)
	if got.Group != "Movies" {
		t.Fatalf("group after EditTask = %q, want Movies", got.Group)
	}
}
