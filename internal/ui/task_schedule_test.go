// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"slices"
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
	f.scheduleStart.enabled.Set(true)
	f.scheduleStart.value.Set(start)
	f.scheduleStop.enabled.Set(true)
	f.scheduleStop.value.Set(stop)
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

func TestAddTaskDialogRejectsPastSchedule(t *testing.T) {
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: t.TempDir(),
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})
	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: "https://example.com/bad.bin"})
	tt := ui.NewTester(f.view, 640, 760)
	tt.Frame()
	// 选择器本身不会产生非法格式字符串，但用户仍可能选出已过去的时间。
	past := time.Now().Add(-2 * time.Hour).Truncate(time.Minute)
	f.scheduleStart.enabled.Set(true)
	f.scheduleStart.value.Set(past)
	tt.Frame()
	if err := tt.Click(locales.AddTaskAddOnly()); err != nil {
		t.Fatalf("click add: %v", err)
	}
	adds, starts := svc.recorded()
	if len(adds) != 0 || len(starts) != 0 {
		t.Fatalf("past schedule should not submit: adds=%d starts=%d", len(adds), len(starts))
	}
}

// TestTaskScheduleInputPickerControls 验证定时输入由 mygo DateInput + TimeInput
// 组成，勾选「启用」后才可选择日期与时刻，且选择结果进入提交字符串。
func TestTaskScheduleInputPickerControls(t *testing.T) {
	setTestLocale(t, "en")
	fallback := time.Now().Add(3 * time.Hour).Truncate(time.Minute)
	in := newTaskScheduleInput(time.Time{}, fallback)
	if in.enabled.Peek() || in.raw() != "" {
		t.Fatalf("未启用时应等价于留空: enabled=%v raw=%q", in.enabled.Peek(), in.raw())
	}

	tt := ui.NewTester(func() { in.view() }, 640, 120)
	tt.Frame()

	hourStepper := func() *ui.AccessInfo {
		var out []ui.AccessInfo
		for _, a := range tt.AccessAll() {
			// 排除 AM/PM 段（其 Value 为 AM/PM 或本地化半日标记），剩余按 X 排序首段即小时。
			if a.Role == ui.RoleStepper && a.Value != "AM" && a.Value != "PM" && a.Name != "上午/下午" {
				out = append(out, a)
			}
		}
		if len(out) == 0 {
			return nil
		}
		slices.SortFunc(out, func(a, b ui.AccessInfo) int { return int(a.Bounds.X - b.Bounds.X) })
		return &out[0]
	}
	var dateBtn *ui.AccessInfo
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RolePopUpButton {
			ac := a
			dateBtn = &ac
			break
		}
	}
	if dateBtn == nil || hourStepper() == nil {
		t.Fatalf("未渲染出 DateInput(%v) 或 TimeInput 小时段", dateBtn != nil)
	}
	if !dateBtn.Disabled {
		t.Error("未启用时 DateInput 应禁用")
	}

	if err := tt.Click(locales.AddTaskScheduleEnable()); err != nil {
		t.Fatalf("点击启用复选框: %v", err)
	}
	tt.Frame()
	if !in.enabled.Peek() || in.raw() == "" {
		t.Fatalf("勾选启用后 raw 应非空: enabled=%v raw=%q", in.enabled.Peek(), in.raw())
	}
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RolePopUpButton && a.Disabled {
			t.Error("启用后 DateInput 仍禁用")
		}
	}

	// 在小时段按 Up 步进一小时，TimeInput 的改动应写回信号。
	hs := hourStepper()
	before := in.value.Peek()
	tt.ClickAt(ui.Point{X: hs.Bounds.X + hs.Bounds.W/2, Y: hs.Bounds.Y + hs.Bounds.H/2})
	tt.Key(0, ui.KeyUp)
	got := in.value.Peek()
	if got.Hour() != (before.Hour()+1)%24 {
		t.Fatalf("小时步进后 Hour=%d, want %d", got.Hour(), (before.Hour()+1)%24)
	}
	wantRaw := got.Local().Format(taskScheduleLayout)
	if in.raw() != wantRaw {
		t.Fatalf("raw=%q, want %q", in.raw(), wantRaw)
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
