// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

func TestParseTaskScheduleFields(t *testing.T) {
	now := time.Now()
	start, stop, err := parseTaskScheduleFields("", "", now)
	if err != nil || !start.IsZero() || !stop.IsZero() {
		t.Fatalf("empty schedule = %v/%v err=%v", start, stop, err)
	}

	startText := now.Add(2 * time.Hour).Format(taskScheduleLayout)
	stopText := now.Add(3 * time.Hour).Format(taskScheduleLayout)
	start, stop, err = parseTaskScheduleFields(startText, stopText, now)
	if err != nil {
		t.Fatalf("valid schedule rejected: %v", err)
	}
	if formatTaskSchedule(start) != startText || formatTaskSchedule(stop) != stopText {
		t.Fatalf("schedule roundtrip = %q/%q, want %q/%q",
			formatTaskSchedule(start), formatTaskSchedule(stop), startText, stopText)
	}

	cases := []struct {
		name        string
		start, stop string
	}{
		{"invalid-start", "not-a-time", ""},
		{"invalid-stop", "", "2026/13/40 99:99"},
		{"start-past", now.Add(-time.Hour).Format(taskScheduleLayout), ""},
		{"stop-past", "", now.Add(-time.Hour).Format(taskScheduleLayout)},
		{"stop-before-start", stopText, startText},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := parseTaskScheduleFields(tc.start, tc.stop, now); err == nil {
				t.Fatalf("parseTaskScheduleFields(%q, %q) succeeded, want error", tc.start, tc.stop)
			}
		})
	}
}

func TestAddTaskDialogScheduledStartDoesNotStartImmediately(t *testing.T) {
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: t.TempDir(),
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})
	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: "https://example.com/scheduled.bin"})
	tt := ui.NewTester(f.view, 640, 760)
	tt.Frame()
	for _, label := range []func() string{
		locales.AddTaskScheduleStartLabel,
		locales.AddTaskScheduleStopLabel,
	} {
		if !tt.HasExactText(label()) {
			t.Errorf("新建任务表单缺少定时字段 %q", label())
		}
	}

	start := time.Now().Add(2 * time.Hour).Truncate(time.Minute)
	stop := start.Add(time.Hour)
	f.scheduleStart.Set(start.Format(taskScheduleLayout))
	f.scheduleStop.Set(stop.Format(taskScheduleLayout))
	tt.Frame()
	if !tt.HasText(locales.AddTaskAddOnly()) {
		t.Fatal("设置定时开始后主按钮应显示仅添加")
	}
	if err := tt.Click(locales.AddTaskAddOnly()); err != nil {
		t.Fatalf("click add scheduled: %v", err)
	}
	adds, starts := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask calls = %d, want 1", len(adds))
	}
	if len(starts) != 0 {
		t.Fatalf("scheduled task should not Start immediately: %v", starts)
	}
	if formatTaskSchedule(adds[0].ScheduledStartAt) != formatTaskSchedule(start) ||
		formatTaskSchedule(adds[0].ScheduledStopAt) != formatTaskSchedule(stop) {
		t.Fatalf("AddTask schedule = %v / %v", adds[0].ScheduledStartAt, adds[0].ScheduledStopAt)
	}
}

func TestAddTaskDialogRejectsInvalidSchedule(t *testing.T) {
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: t.TempDir(),
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})
	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: "https://example.com/bad.bin"})
	tt := ui.NewTester(f.view, 640, 760)
	tt.Frame()
	f.scheduleStop.Set("bad-time")
	tt.Frame()
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}
	adds, starts := svc.recorded()
	if len(adds) != 0 || len(starts) != 0 {
		t.Fatalf("invalid schedule should not submit: adds=%d starts=%d", len(adds), len(starts))
	}
}

func TestBuildEditTaskParamsSchedule(t *testing.T) {
	setTestLocale(t, "en")
	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusPaused, Protocol: "https", ChunkCount: 2,
	}
	start := time.Now().Add(time.Hour).Truncate(time.Minute)
	stop := start.Add(time.Hour)
	params, err := buildEditTaskParams(task, "/tmp/a.bin", "2", locales.AddTaskPriorityNormal(),
		"", "", "", "", "", "", "", "", start.Format(taskScheduleLayout), stop.Format(taskScheduleLayout), "", "", "", false)
	if err != nil {
		t.Fatalf("buildEditTaskParams schedule: %v", err)
	}
	if formatTaskSchedule(params.ScheduledStartAt) != formatTaskSchedule(start) ||
		formatTaskSchedule(params.ScheduledStopAt) != formatTaskSchedule(stop) {
		t.Fatalf("params schedule = %v / %v", params.ScheduledStartAt, params.ScheduledStopAt)
	}
	if _, err := buildEditTaskParams(task, "/tmp/a.bin", "2", locales.AddTaskPriorityNormal(),
		"", "", "", "", "", "", "", "", "bad", "", "", "", "", false); err == nil {
		t.Fatal("invalid schedule input should fail")
	}
}

func TestTaskRowShowsSchedule(t *testing.T) {
	setTestLocale(t, "en")
	start := time.Now().Add(time.Hour).Truncate(time.Minute)
	stop := start.Add(time.Hour)
	s := newTaskRowSignals(&api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusPending, ScheduledStartAt: start, ScheduledStopAt: stop,
	}, nopClient{})
	got := s.schedule.Peek()
	if !strings.Contains(got, formatTaskSchedule(start)) || !strings.Contains(got, formatTaskSchedule(stop)) {
		t.Fatalf("row schedule = %q, want both times", got)
	}
}
