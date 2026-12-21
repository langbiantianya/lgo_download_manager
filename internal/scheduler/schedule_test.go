// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

func openScheduleTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestProcessScheduledTasksStartsDueAndSkipsFuture(t *testing.T) {
	release := make(chan struct{})
	_, url := blockingServer(t, release)
	st := openScheduleTestStore(t)
	sc := New(st)
	sc.SetMaxConcurrent(1)

	now := time.Now()
	tk, err := sc.Add(AddTaskInput{
		URL: url, SavePath: filepath.Join(t.TempDir(), "scheduled.bin"),
		Protocol: protocol.ProtoHTTP, ChunkCount: 2,
		ScheduledStartAt: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ScheduledStartAt.IsZero() {
		t.Fatal("scheduled start was not persisted")
	}

	// 未到期时既不触发，也不会被 pending 提升提前启动。
	sc.ProcessScheduledTasks(now)
	sc.promotePending()
	if sc.running(tk.ID) || sc.IsPreparing(tk.ID) {
		t.Fatal("future scheduled task started before due time")
	}
	stored, _ = st.GetTask(tk.ID)
	if stored.ScheduledStartAt.IsZero() || stored.Status != store.TaskStatus.Pending {
		t.Fatalf("future task changed unexpectedly: %+v", stored)
	}

	// 到期后启动并清空一次性计划。
	sc.ProcessScheduledTasks(now.Add(2 * time.Hour))
	waitFor(t, 2*time.Second, func() bool { return sc.running(tk.ID) })
	stored, _ = st.GetTask(tk.ID)
	if !stored.ScheduledStartAt.IsZero() {
		t.Fatalf("scheduled start not cleared after trigger: %v", stored.ScheduledStartAt)
	}
	_ = sc.PauseAll(context.Background())
	close(release)
}

func TestProcessScheduledTasksStopsDueTasks(t *testing.T) {
	st := openScheduleTestStore(t)
	sc := New(st)
	now := time.Now().UTC().Truncate(time.Second)

	mk := func(id string, status store.Status, stop time.Time) {
		tk := &store.Task{
			ID: id, URL: "https://example.com/" + id, SavePath: filepath.Join(t.TempDir(), id),
			Protocol: string(protocol.ProtoHTTPS), ChunkCount: 1, ChunkProgress: []int64{},
			Status: status, ScheduledStopAt: stop,
		}
		if err := st.CreateTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	mk("dl", store.TaskStatus.Downloading, now.Add(-time.Minute))
	mk("pending", store.TaskStatus.Pending, now.Add(-time.Minute))
	mk("future", store.TaskStatus.Downloading, now.Add(time.Hour))

	sc.ProcessScheduledTasks(now)

	for _, id := range []string{"dl", "pending"} {
		got, err := st.GetTask(id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != store.TaskStatus.Paused {
			t.Errorf("%s status = %s, want Paused", id, got.Status)
		}
		if !got.ScheduledStopAt.IsZero() {
			t.Errorf("%s stop schedule not cleared: %v", id, got.ScheduledStopAt)
		}
	}
	future, _ := st.GetTask("future")
	if future.Status != store.TaskStatus.Downloading || future.ScheduledStopAt.IsZero() {
		t.Fatalf("future stop task changed unexpectedly: %+v", future)
	}
}

func TestStartConsumesScheduledStartAndEditPersistsSchedule(t *testing.T) {
	release := make(chan struct{})
	_, url := blockingServer(t, release)
	st := openScheduleTestStore(t)
	sc := New(st)

	now := time.Now()
	tk, err := sc.Add(AddTaskInput{
		URL: url, SavePath: filepath.Join(t.TempDir(), "a.bin"),
		Protocol: protocol.ProtoHTTP, ChunkCount: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	startAt := now.Add(time.Hour).UTC().Truncate(time.Second)
	stopAt := now.Add(2 * time.Hour).UTC().Truncate(time.Second)
	if err := sc.EditTask(tk.ID, EditTaskInput{
		SavePath: tk.SavePath, ChunkCount: 2,
		ScheduledStartAt: startAt, ScheduledStopAt: stopAt,
	}); err != nil {
		t.Fatalf("EditTask schedule: %v", err)
	}
	got, _ := st.GetTask(tk.ID)
	if !got.ScheduledStartAt.Equal(startAt) || !got.ScheduledStopAt.Equal(stopAt) {
		t.Fatalf("edit schedule = %v / %v, want %v / %v", got.ScheduledStartAt, got.ScheduledStopAt, startAt, stopAt)
	}

	if err := sc.Start(tk.ID); err != nil {
		t.Fatalf("manual Start: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return sc.running(tk.ID) })
	got, _ = st.GetTask(tk.ID)
	if !got.ScheduledStartAt.IsZero() {
		t.Fatalf("manual Start did not consume scheduled start: %v", got.ScheduledStartAt)
	}
	if !got.ScheduledStopAt.Equal(stopAt) {
		t.Fatalf("manual Start unexpectedly cleared stop schedule: %v", got.ScheduledStopAt)
	}
	_ = sc.PauseAll(context.Background())
	close(release)
}

func TestStartupResumeSkipsFutureScheduledPending(t *testing.T) {
	st := openScheduleTestStore(t)
	now := time.Now()
	mk := func(id string, start time.Time) {
		if err := st.CreateTask(&store.Task{
			ID: id, URL: "https://example.com/" + id, SavePath: filepath.Join(t.TempDir(), id),
			Protocol: string(protocol.ProtoHTTPS), ChunkCount: 1, ChunkProgress: []int64{},
			Status: store.TaskStatus.Pending, ScheduledStartAt: start,
		}); err != nil {
			t.Fatal(err)
		}
	}
	mk("soon", now.Add(-time.Minute))
	mk("later", now.Add(time.Hour))
	mk("plain", time.Time{})

	sc := New(st)
	ids, err := sc.StartupResumeTaskIDs(nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	if !seen["soon"] || !seen["plain"] {
		t.Fatalf("resume ids = %v, want soon and plain", ids)
	}
	if seen["later"] {
		t.Fatalf("future scheduled pending task should not be resumed: %v", ids)
	}
}
