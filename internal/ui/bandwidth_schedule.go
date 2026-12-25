// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/locales"
)

// bandwidthScheduleEntry 是时段限速 JSON 的条目结构。
type bandwidthScheduleEntry struct {
	StartHour int `json:"start_hour"`
	EndHour   int `json:"end_hour"`
	LimitKiB  int `json:"limit_kib"`
}

// bandwidthScheduleRow 是设置页里的一条可编辑时段。开始/结束用 mygo
// TimeInput 编辑整点小时（limit 仍是 KiB/s 数值文本）。
type bandwidthScheduleRow struct {
	start *ui.Signal[time.Time]
	end   *ui.Signal[time.Time]
	limit *ui.Signal[string]
}

func bandwidthHourTime(h int) time.Time {
	now := time.Now()
	return time.Date(now.Year(), now.Month(), now.Day(), h, 0, 0, 0, time.Local)
}

func newBandwidthScheduleRow(start, end, limit int) *bandwidthScheduleRow {
	return &bandwidthScheduleRow{
		start: ui.NewSignal(bandwidthHourTime(start)),
		end:   ui.NewSignal(bandwidthHourTime(end)),
		limit: ui.NewSignal(strconv.Itoa(limit)),
	}
}

// parseBandwidthScheduleRows 把设置里的 JSON 解析成可编辑行；空串或坏数据
// 都退回空列表（不阻塞设置页打开）。
func parseBandwidthScheduleRows(raw string) []*bandwidthScheduleRow {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var entries []bandwidthScheduleEntry
	if err := json.Unmarshal([]byte(trimmed), &entries); err != nil {
		return nil
	}
	rows := make([]*bandwidthScheduleRow, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, newBandwidthScheduleRow(e.StartHour, e.EndHour, e.LimitKiB))
	}
	return rows
}

// bandwidthScheduleEditor 管理时段限速表的逐条编辑与持久化。
type bandwidthScheduleEditor struct {
	entries *ui.Signal[[]*bandwidthScheduleRow]
	persist func(raw string)
}

func newBandwidthScheduleEditor(raw string, persist func(raw string)) *bandwidthScheduleEditor {
	return &bandwidthScheduleEditor{
		entries: ui.NewSignalFunc(parseBandwidthScheduleRows(raw), func(a, b []*bandwidthScheduleRow) bool {
			if len(a) != len(b) {
				return false
			}
			for i := range a {
				if a[i] != b[i] {
					return false
				}
			}
			return true
		}),
		persist: persist,
	}
}

// currentJSON 校验所有行并生成 JSON；任一行非法时返回 ok=false，
// 调用方保留上一次有效设置。
func (e *bandwidthScheduleEditor) currentJSON() (string, bool) {
	rows := e.entries.Peek()
	entries := make([]bandwidthScheduleEntry, 0, len(rows))
	for _, r := range rows {
		// 后端按整点小时匹配 [start_hour, end_hour)；TimeInput 只产生 0~23 的小时，
		// 其中 end 的 0 与原 24（午夜）在匹配语义上完全等价。
		start := r.start.Peek().Hour()
		end := r.end.Peek().Hour()
		limit, err := strconv.Atoi(strings.TrimSpace(r.limit.Peek()))
		if err != nil || limit < 0 {
			return "", false
		}
		entries = append(entries, bandwidthScheduleEntry{StartHour: start, EndHour: end, LimitKiB: limit})
	}
	if len(entries) == 0 {
		return "", true
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return "", false
	}
	return string(raw), true
}

func (e *bandwidthScheduleEditor) onChanged() {
	raw, ok := e.currentJSON()
	if !ok {
		return
	}
	if e.persist != nil {
		e.persist(raw)
	}
}

func (e *bandwidthScheduleEditor) addRow() {
	rows := append(append([]*bandwidthScheduleRow(nil), e.entries.Peek()...), newBandwidthScheduleRow(0, 7, 0))
	e.entries.Set(rows)
	e.onChanged()
}

func (e *bandwidthScheduleEditor) removeRow(target *bandwidthScheduleRow) {
	rows := e.entries.Peek()
	out := make([]*bandwidthScheduleRow, 0, len(rows))
	for _, r := range rows {
		if r != target {
			out = append(out, r)
		}
	}
	e.entries.Set(out)
	e.onChanged()
}

// view 渲染逐条编辑表：每条含开始/结束小时、限速与移除按钮，下方可添加。
func (e *bandwidthScheduleEditor) view() {
	ui.Column().Style(s.Of(s.Gap(6), s.Width(s.Fill))).Children(func() {
		ui.Show(func() bool { return len(e.entries.Get()) == 0 }, func() {
			ui.Text(locales.SettingsBandwidthScheduleEmpty()).
				Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted)))
		})
		ui.List(e.entries, func(r *bandwidthScheduleRow) *bandwidthScheduleRow { return r },
			func(r *bandwidthScheduleRow, _ ui.ListRow) {
				e.rowView(r)
			}).Style(s.Dynamic(func() s.Attr {
			n := len(e.entries.Get())
			height := float32(n * 42)
			if height < 1 {
				height = 1
			}
			return s.Of(s.Height(height), s.Width(s.Fill))
		}))
		ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
			ui.Button(locales.SettingsBandwidthScheduleAdd()).OnClick(func() { e.addRow() })
		})
		ui.Text(locales.SettingsBandwidthScheduleHint()).
			Style(s.Of(s.FontSize(11), s.Italic(true), s.TextColor(s.Palette.TextMuted)))
	})
}

func (e *bandwidthScheduleEditor) rowView(r *bandwidthScheduleRow) {
	hourInput := func(sig *ui.Signal[time.Time], tip string) ui.Element {
		return ui.TimeInput(sig).
			Tooltip(tip).
			Label(tip).
			Style(s.Width(96), s.NoShrink(true)).
			OnChange(func() {
				// 时段限速按整点小时生效：用户若拨动分钟段则归回整点，所见即所得。
				v := sig.Peek()
				sig.Set(time.Date(v.Year(), v.Month(), v.Day(), v.Hour(), 0, 0, 0, v.Location()))
				e.onChanged()
			})
	}
	ui.Row().Style(s.Of(s.Gap(6), s.Align(s.Center), s.Padding(s.Pad(2, 0)))).Children(func() {
		hourInput(r.start, locales.SettingsBandwidthScheduleStart())
		ui.Text("~").Style(s.Of(s.TextColor(s.Palette.TextMuted), s.NoShrink(true)))
		hourInput(r.end, locales.SettingsBandwidthScheduleEnd())
		ui.TextInput(r.limit).
			Placeholder(locales.SettingsBandwidthScheduleLimit()).
			Style(s.Grow(1)).
			OnChange(func() { e.onChanged() })
		ui.Button(locales.SettingsBandwidthScheduleRemove()).OnClick(func() { e.removeRow(r) })
	})
}
