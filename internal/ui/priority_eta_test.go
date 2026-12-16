// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"testing"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

func TestAddTaskPriorityValue(t *testing.T) {
	cases := []struct {
		name  string
		label string
		want  int
	}{
		{"normal", locales.AddTaskPriorityNormal(), 0},
		{"high", locales.AddTaskPriorityHigh(), 1},
		{"urgent", locales.AddTaskPriorityUrgent(), 2},
		{"unknown", "not-a-priority", 0},
		{"empty", "", 0},
	}
	for _, tc := range cases {
		if got := addTaskPriorityValue(tc.label); got != tc.want {
			t.Errorf("%s: addTaskPriorityValue(%q) = %d, want %d", tc.name, tc.label, got, tc.want)
		}
	}
}

func TestEtaTextPrefersEngineETA(t *testing.T) {
	// 引擎给出 ETA 区间时优先展示区间，而不是用瞬时速度再估一遍。
	tk := &api.Task{TotalSize: 1000, Downloaded: 100, ETASeconds: 90, ETALow: 60, ETAHigh: 120}
	want := locales.TaskRowEtaRangeFormat(
		formatRemainingTime(90), formatRemainingTime(60), formatRemainingTime(120))
	if got := etaText(tk, 50); got != want {
		t.Errorf("带区间 ETA = %q, want %q", got, want)
	}

	// 区间退化（low == high）时只显示单值。
	tk = &api.Task{TotalSize: 1000, Downloaded: 100, ETASeconds: 30, ETALow: 30, ETAHigh: 30}
	want = locales.TaskRowEtaFormat(formatRemainingTime(30))
	if got := etaText(tk, 50); got != want {
		t.Errorf("单值 ETA = %q, want %q", got, want)
	}

	// 引擎尚未给出 ETA 时退回按瞬时速度估算剩余时间。
	tk = &api.Task{TotalSize: 1000, Downloaded: 100}
	want = locales.TaskRowEtaFormat(formatRemainingTime(9))
	if got := etaText(tk, 100); got != want {
		t.Errorf("回退速度估算 = %q, want %q", got, want)
	}
	if got := etaText(tk, 0); got != locales.TaskRowEtaUnknown() {
		t.Errorf("无速度时应显示未知, got %q", got)
	}

	// 已完成 / 未知大小。
	if got := etaText(&api.Task{TotalSize: 100, Downloaded: 100}, 100); got != locales.TaskRowEtaDone() {
		t.Errorf("已完成应显示完成, got %q", got)
	}
	if got := etaText(&api.Task{TotalSize: 0}, 100); got != locales.TaskRowEtaUnknown() {
		t.Errorf("未知大小应显示未知, got %q", got)
	}
}
