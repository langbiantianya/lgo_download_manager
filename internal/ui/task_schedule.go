// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"errors"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

const taskScheduleLayout = "2006-01-02 15:04"

// formatTaskSchedule 把计划时间渲染为本地时间 YYYY-MM-DD HH:MM；零值返回空串。
func formatTaskSchedule(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format(taskScheduleLayout)
}

// parseTaskSchedule 解析界面输入的本地时间。空串返回零值；支持
// YYYY-MM-DD HH:MM（以及带秒、斜杠、T 分隔与 RFC3339 等常见写法）。
func parseTaskSchedule(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{
		taskScheduleLayout,
		"2006-01-02 15:04:05",
		"2006/01/02 15:04",
		"2006-01-02T15:04",
	} {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return t.UTC(), nil
		}
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, errors.New(locales.TaskScheduleInvalidFormat())
}

// taskScheduleInput 是定时开始/暂停的选择器状态：enabled 表示是否启用定时，
// value 保存本地时间（精确到分钟）。用勾选开关表达原输入框的「留空不启用」，
// 由 mygo 的 DateInput + TimeInput 替代手输 YYYY-MM-DD HH:MM 文本。
type taskScheduleInput struct {
	enabled  *ui.Signal[bool]
	value    *ui.Signal[time.Time]
	disabled *ui.Signal[bool]
}

// newTaskScheduleInput 构造定时选择器；t 为零值时表示未启用，显示时间取 fallback。
func newTaskScheduleInput(t, fallback time.Time) *taskScheduleInput {
	enabled := !t.IsZero()
	if t.IsZero() {
		t = fallback
	}
	return &taskScheduleInput{
		enabled:  ui.NewSignal(enabled),
		value:    ui.NewSignal(t.Local().Truncate(time.Minute)),
		disabled: ui.NewSignal(false),
	}
}

// setDisabled 控制整个定时选择器是否可交互；用于编辑任务时按任务状态
// 禁用该状态下不支持的定时项。
func (in *taskScheduleInput) setDisabled(disabled bool) {
	in.disabled.Set(disabled)
}

// raw 返回供 parseTaskScheduleFields 解析的字符串；未启用时返回空串。
func (in *taskScheduleInput) raw() string {
	if !in.enabled.Peek() {
		return ""
	}
	return formatTaskSchedule(in.value.Peek())
}

// view 渲染启用开关、日期选择器与时刻选择器；未启用或被状态禁用时置灰。
func (in *taskScheduleInput) view() {
	ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center), s.Width(s.Fill))).Children(func() {
		ui.Checkbox(in.enabled, locales.AddTaskScheduleEnable()).
			Disabled(func() bool { return in.disabled.Get() }).
			Style(s.NoShrink(true))
		ui.DateInput(in.value).
			Disabled(func() bool { return in.disabled.Get() || !in.enabled.Get() }).
			Style(s.Grow(1))
		ui.TimeInput(in.value).
			Disabled(func() bool { return in.disabled.Get() || !in.enabled.Get() }).
			Style(s.NoShrink(true))
	})
}

// parseTaskScheduleFields 解析并校验定时开始/暂停输入：非空时间必须晚于
// now，且同时设置时暂停时间必须晚于开始时间。
func parseTaskScheduleFields(startRaw, stopRaw string, now time.Time) (time.Time, time.Time, error) {
	return parseEditTaskSchedule(nil, startRaw, stopRaw, now)
}

// parseEditTaskSchedule 解析编辑任务的定时输入。未改动且与任务原有计划
// 一致的值直接沿用原时间，避免存量计划（例如窗口打开后刚好到期）导致其它
// 字段也无法保存；改动后的时间仍要求晚于 now 且暂停晚于开始。
func parseEditTaskSchedule(t *api.Task, startRaw, stopRaw string, now time.Time) (time.Time, time.Time, error) {
	startRaw = strings.TrimSpace(startRaw)
	stopRaw = strings.TrimSpace(stopRaw)
	start, err := parseTaskSchedule(startRaw)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	stop, err := parseTaskSchedule(stopRaw)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	startChanged, stopChanged := true, true
	if t != nil {
		if startRaw == formatTaskSchedule(t.ScheduledStartAt) {
			start = t.ScheduledStartAt
			startChanged = false
		}
		if stopRaw == formatTaskSchedule(t.ScheduledStopAt) {
			stop = t.ScheduledStopAt
			stopChanged = false
		}
	}
	if startChanged && !start.IsZero() && !start.After(now) {
		return time.Time{}, time.Time{}, errors.New(locales.TaskScheduleStartPast())
	}
	if stopChanged && !stop.IsZero() && !stop.After(now) {
		return time.Time{}, time.Time{}, errors.New(locales.TaskScheduleStopPast())
	}
	if !start.IsZero() && !stop.IsZero() && !stop.After(start) {
		return time.Time{}, time.Time{}, errors.New(locales.TaskScheduleStopBeforeStart())
	}
	return start, stop, nil
}
