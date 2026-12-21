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

// parseTaskScheduleFields 解析并校验定时开始/暂停输入：非空时间必须晚于
// now，且同时设置时暂停时间必须晚于开始时间。
func parseTaskScheduleFields(startRaw, stopRaw string, now time.Time) (time.Time, time.Time, error) {
	start, err := parseTaskSchedule(startRaw)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	stop, err := parseTaskSchedule(stopRaw)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if !start.IsZero() && !start.After(now) {
		return time.Time{}, time.Time{}, errors.New(locales.TaskScheduleStartPast())
	}
	if !stop.IsZero() && !stop.After(now) {
		return time.Time{}, time.Time{}, errors.New(locales.TaskScheduleStopPast())
	}
	if !start.IsZero() && !stop.IsZero() && !stop.After(start) {
		return time.Time{}, time.Time{}, errors.New(locales.TaskScheduleStopBeforeStart())
	}
	return start, stop, nil
}
