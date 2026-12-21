// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestTaskSchedulePersistenceAndDueQuery(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	base := time.Now().UTC().Truncate(time.Second)
	startDue := base.Add(-2 * time.Minute)
	startFuture := base.Add(2 * time.Hour)
	stopDue := base.Add(-time.Minute)

	if err := s.CreateTask(&Task{
		ID: "due", URL: "https://example.com/due", SavePath: "/tmp/due", Protocol: "HTTPS",
		Status: TaskStatus.Paused, ChunkProgress: []int64{},
		ScheduledStartAt: startDue, ScheduledStopAt: stopDue,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(&Task{
		ID: "future", URL: "https://example.com/future", SavePath: "/tmp/future", Protocol: "HTTPS",
		Status: TaskStatus.Pending, ChunkProgress: []int64{},
		ScheduledStartAt: startFuture,
	}); err != nil {
		t.Fatal(err)
	}

	got, err := s.GetTask("due")
	if err != nil {
		t.Fatal(err)
	}
	if !got.ScheduledStartAt.Equal(startDue) || !got.ScheduledStopAt.Equal(stopDue) {
		t.Fatalf("schedule = %v / %v, want %v / %v", got.ScheduledStartAt, got.ScheduledStopAt, startDue, stopDue)
	}
	list, err := s.ListTasks(FilterAll, SortCreatedDesc)
	if err != nil {
		t.Fatal(err)
	}
	foundWithSchedule := false
	for _, tk := range list {
		if tk.ID == "due" {
			foundWithSchedule = tk.ScheduledStartAt.Equal(startDue) && tk.ScheduledStopAt.Equal(stopDue)
		}
	}
	if !foundWithSchedule {
		t.Fatalf("ListTasks 丢失计划字段: %+v", list)
	}

	// 定时开始未到期的 Pending 任务不能被排队提升取走。
	pending, err := s.ListPendingTasks(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("future-scheduled pending leaked into promotion candidates: %+v", pending)
	}
	byProto, err := s.ListPendingTasksByProtocolOrdered(10, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(byProto) != 0 {
		t.Fatalf("future-scheduled pending leaked into ordered candidates: %+v", byProto)
	}

	starts, stops, err := s.ListDueScheduledTasks(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(starts) != 1 || starts[0].ID != "due" {
		t.Fatalf("due starts = %+v, want due", starts)
	}
	if len(stops) != 1 || stops[0].ID != "due" {
		t.Fatalf("due stops = %+v, want due", stops)
	}

	if err := s.UpdateTaskSchedule("due", time.Time{}, startFuture); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetTask("due")
	if err != nil {
		t.Fatal(err)
	}
	if !got.ScheduledStartAt.IsZero() || !got.ScheduledStopAt.Equal(startFuture) {
		t.Fatalf("after UpdateTaskSchedule: %v / %v", got.ScheduledStartAt, got.ScheduledStopAt)
	}

	if err := s.UpdateTaskEditable("due", TaskEditable{
		SavePath: "/tmp/due2", ChunkCount: 4, ScheduledStartAt: startFuture, ScheduledStopAt: time.Time{},
	}); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetTask("due")
	if err != nil {
		t.Fatal(err)
	}
	if !got.ScheduledStartAt.Equal(startFuture) || !got.ScheduledStopAt.IsZero() {
		t.Fatalf("UpdateTaskEditable schedule = %v / %v", got.ScheduledStartAt, got.ScheduledStopAt)
	}
	if err := s.UpdateTaskSchedule("missing", time.Time{}, time.Time{}); err == nil {
		t.Fatal("UpdateTaskSchedule missing task should fail")
	}
}
