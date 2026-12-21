// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"strconv"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

func TestParseTaskLimitKiB(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"", 0},
		{"  ", 0},
		{"0", 0},
		{" 128 ", 128},
		{"1024", 1024},
		{strconv.Itoa(maxTaskLimitKiB), maxTaskLimitKiB},
	} {
		got, err := parseTaskLimitKiB(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("parseTaskLimitKiB(%q) = %d/%v, want %d", tc.raw, got, err, tc.want)
		}
	}
	for _, raw := range []string{"-1", "abc", "1.5", strconv.Itoa(maxTaskLimitKiB + 1)} {
		if _, err := parseTaskLimitKiB(raw); err == nil {
			t.Fatalf("parseTaskLimitKiB(%q) succeeded, want error", raw)
		}
	}
}

func TestAddTaskDialogTaskLimit(t *testing.T) {
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: t.TempDir(),
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})
	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: "https://example.com/limited.bin"})
	tt := ui.NewTester(f.view, 640, 820)
	tt.Frame()
	for _, label := range []func() string{
		locales.AddTaskDownloadLimitLabel,
		locales.AddTaskUploadLimitLabel,
	} {
		if !tt.HasExactText(label()) {
			t.Fatalf("新建任务表单缺少限速字段 %q", label())
		}
	}
	f.downloadLimit.Set("128")
	f.uploadLimit.Set(" 64 ")
	tt.Frame()
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}
	adds, _ := svc.recorded()
	if len(adds) != 1 || adds[0].DownloadLimitKiB != 128 || adds[0].UploadLimitKiB != 64 {
		t.Fatalf("AddTask limits = %+v, want 128/64", adds)
	}

	// 非法输入不提交。
	svc2 := &addTaskTestSvc{}
	f2 := newAddTaskTestForm(t, svc2, addTaskPreset{URL: "https://example.com/badlimit.bin"})
	f2.downloadLimit.Set("abc")
	tt2 := ui.NewTester(f2.view, 640, 820)
	tt2.Frame()
	if err := tt2.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start invalid: %v", err)
	}
	if adds2, starts2 := svc2.recorded(); len(adds2) != 0 || len(starts2) != 0 {
		t.Fatalf("invalid limit should not submit: adds=%d starts=%d", len(adds2), len(starts2))
	}
}

func TestEditTaskFormShowsExistingLimits(t *testing.T) {
	setTestLocale(t, "en")
	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusPaused, Protocol: "https", ChunkCount: 2,
		DownloadLimitKiB: 96, UploadLimitKiB: 12,
	}
	f := newEditTaskForm(nil, task, nopClient{})
	if f.downloadLimit.Peek() != "96" || f.uploadLimit.Peek() != "12" {
		t.Fatalf("form limits = %q/%q, want 96/12", f.downloadLimit.Peek(), f.uploadLimit.Peek())
	}
}

func TestTaskRowShowsTaskLimit(t *testing.T) {
	setTestLocale(t, "en")
	s := newTaskRowSignals(&api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusPending, DownloadLimitKiB: 128, UploadLimitKiB: 64,
	}, nopClient{})
	got := s.limit.Peek()
	if !strings.Contains(got, formatTaskLimitKiB(128)) || !strings.Contains(got, formatTaskLimitKiB(64)) {
		t.Fatalf("row limit = %q, want both limits", got)
	}
	empty := newTaskRowSignals(&api.Task{ID: "t2", Status: api.StatusPending}, nopClient{})
	if got := empty.limit.Peek(); got != "" {
		t.Fatalf("row limit without limits = %q, want empty", got)
	}
}
