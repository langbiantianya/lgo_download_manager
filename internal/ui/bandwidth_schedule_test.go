// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/locales"
)

// TestBandwidthScheduleEditor_JSONRoundTrip 验证时段表在 JSON 与可编辑行
// 之间往返，新增/移除/修改都会生成合法 JSON 并持久化。
func TestBandwidthScheduleEditor_JSONRoundTrip(t *testing.T) {
	var saved []string
	e := newBandwidthScheduleEditor(`[{"start_hour":0,"end_hour":7,"limit_kib":0},{"start_hour":9,"end_hour":18,"limit_kib":64}]`,
		func(raw string) { saved = append(saved, raw) })

	rows := e.entries.Peek()
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0].start.Peek().Hour() != 0 || rows[0].end.Peek().Hour() != 7 || rows[0].limit.Peek() != "0" {
		t.Fatalf("first row = %v/%v/%s", rows[0].start.Peek(), rows[0].end.Peek(), rows[0].limit.Peek())
	}

	e.addRow()
	if len(e.entries.Peek()) != 3 {
		t.Fatalf("rows after add = %d, want 3", len(e.entries.Peek()))
	}
	if len(saved) != 1 || saved[0] != `[{"start_hour":0,"end_hour":7,"limit_kib":0},{"start_hour":9,"end_hour":18,"limit_kib":64},{"start_hour":0,"end_hour":7,"limit_kib":0}]` {
		t.Fatalf("saved after add = %v", saved)
	}

	// 修改第一条限速并移除第三条。
	e.entries.Peek()[0].limit.Set("32")
	e.onChanged()
	if len(saved) != 2 || saved[1] != `[{"start_hour":0,"end_hour":7,"limit_kib":32},{"start_hour":9,"end_hour":18,"limit_kib":64},{"start_hour":0,"end_hour":7,"limit_kib":0}]` {
		t.Fatalf("saved after edit = %v", saved)
	}
	e.removeRow(e.entries.Peek()[2])
	if len(saved) != 3 || saved[2] != `[{"start_hour":0,"end_hour":7,"limit_kib":32},{"start_hour":9,"end_hour":18,"limit_kib":64}]` {
		t.Fatalf("saved after remove = %v", saved)
	}

	// 非法限速数值不覆盖上次有效设置。
	e.entries.Peek()[0].limit.Set("-1")
	e.onChanged()
	if len(saved) != 3 {
		t.Fatalf("非法输入不应持久化: saved=%v", saved)
	}

	// 移除全部条目后持久化空串。
	e.removeRow(e.entries.Peek()[0])
	e.removeRow(e.entries.Peek()[0])
	if len(saved) != 5 || saved[4] != "" {
		t.Fatalf("清空后应保存空串: saved=%v", saved)
	}
}

// TestBandwidthScheduleEditor_RendersAndAddsByClick 验证设置页渲染出逐条
// 表单，并可通过按钮新增时段。
func TestBandwidthScheduleEditor_RendersAndAddsByClick(t *testing.T) {
	setTestLocale(t, "en")
	var saved []string
	e := newBandwidthScheduleEditor(`[{"start_hour":22,"end_hour":6,"limit_kib":128}]`,
		func(raw string) { saved = append(saved, raw) })

	tt := ui.NewTester(e.view, 800, 300)
	tt.Frame()
	for _, label := range []string{
		locales.SettingsBandwidthScheduleAdd(),
		locales.SettingsBandwidthScheduleRemove(),
		locales.SettingsBandwidthScheduleHint(),
	} {
		if !tt.HasText(label) {
			t.Fatalf("editor missing %q", label)
		}
	}
	if err := tt.Click(locales.SettingsBandwidthScheduleAdd()); err != nil {
		t.Fatalf("click add: %v", err)
	}
	tt.Frame()
	if len(e.entries.Peek()) != 2 {
		t.Fatalf("rows after click add = %d, want 2", len(e.entries.Peek()))
	}
	if len(saved) != 1 || saved[0] != `[{"start_hour":22,"end_hour":6,"limit_kib":128},{"start_hour":0,"end_hour":7,"limit_kib":0}]` {
		t.Fatalf("saved after click add = %v", saved)
	}
}

// TestBandwidthScheduleEditor_TimeInputHours 验证时段起止小时改用 mygo
// TimeInput 编辑：小时步进实时持久化，拨动分钟则归回整点。
func TestBandwidthScheduleEditor_TimeInputHours(t *testing.T) {
	setTestLocale(t, "en")
	var saved []string
	e := newBandwidthScheduleEditor(`[{"start_hour":8,"end_hour":12,"limit_kib":64}]`,
		func(raw string) { saved = append(saved, raw) })

	tt := ui.NewTester(e.view, 800, 300)
	tt.Frame()

	// 一行有两个 TimeInput；排除 AM/PM 段后，按 X 排序得到 [start时, start分, end时, end分]。
	clockSegments := func() []ui.AccessInfo {
		var out []ui.AccessInfo
		for _, a := range tt.AccessAll() {
			if a.Role == ui.RoleStepper && a.Value != "AM" && a.Value != "PM" && a.Name != "上午/下午" {
				out = append(out, a)
			}
		}
		slices.SortFunc(out, func(a, b ui.AccessInfo) int { return int(a.Bounds.X - b.Bounds.X) })
		return out
	}
	segs := clockSegments()
	if len(segs) < 4 {
		t.Fatalf("未渲染出起止 TimeInput 段: 共 %d 个", len(segs))
	}

	// 开始小时 8 拨到 9。
	tt.ClickAt(ui.Point{X: segs[0].Bounds.X + segs[0].Bounds.W/2, Y: segs[0].Bounds.Y + segs[0].Bounds.H/2})
	tt.Key(0, ui.KeyUp)
	if got := e.entries.Peek()[0].start.Peek().Hour(); got != 9 {
		t.Fatalf("开始小时步进后 = %d, want 9", got)
	}
	if len(saved) != 1 || saved[0] != `[{"start_hour":9,"end_hour":12,"limit_kib":64}]` {
		t.Fatalf("持久化 JSON = %v", saved)
	}

	// 结束 TimeInput 的分钟段按 Up 拨动后应归回整点。
	segs = clockSegments()
	tt.ClickAt(ui.Point{X: segs[3].Bounds.X + segs[3].Bounds.W/2, Y: segs[3].Bounds.Y + segs[3].Bounds.H/2})
	tt.Key(0, ui.KeyUp)
	endT := e.entries.Peek()[0].end.Peek()
	if endT.Minute() != 0 || endT.Hour() != 12 {
		t.Fatalf("分钟段拨动后应归回整点: got %v", endT)
	}
	if !endT.Equal(bandwidthHourTime(12)) && endT.Location() != time.Local {
		t.Fatalf("时区异常: %v", endT.Location())
	}
	if saved[len(saved)-1] != `[{"start_hour":9,"end_hour":12,"limit_kib":64}]` {
		t.Fatalf("归整后持久化 JSON = %v", saved[len(saved)-1])
	}
}
