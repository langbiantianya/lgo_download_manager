// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package tray

import (
	"bytes"
	"image/png"
	"testing"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// TestTrackerApplyAndSetTasks 校验事件流跟踪：状态事件更新计数与速度，
// 删除事件移除任务，全量同步覆盖旧状态。
func TestTrackerApplyAndSetTasks(t *testing.T) {
	tr := NewTracker()
	if got := tr.Snapshot(); got.Downloading != 0 || got.Failed != 0 {
		t.Fatalf("初始状态 = %+v, want empty", got)
	}

	st := tr.Apply(api.Event{Why: "started", Task: &api.Task{ID: "a", Status: api.StatusDownloading}})
	st = tr.Apply(api.Event{Why: "started", Task: &api.Task{ID: "b", Status: api.StatusPending}})
	st = tr.Apply(api.Event{Why: "failed", Task: &api.Task{ID: "c", Status: api.StatusFailed}})
	st = tr.Apply(api.Event{Why: "speed", SpeedBPS: 1536})
	if st.Downloading != 2 || st.Failed != 1 || st.SpeedBPS != 1536 {
		t.Fatalf("应用事件后状态 = %+v, want 2/1/1536", st)
	}

	// 删除带 ID 的事件移除对应任务。
	st = tr.Apply(api.Event{Why: "deleted", Task: &api.Task{ID: "c", Status: api.StatusFailed}})
	if st.Failed != 0 || st.Downloading != 2 {
		t.Fatalf("删除失败任务后 = %+v, want 0 failed / 2 downloading", st)
	}

	// 全量同步覆盖所有任务状态。
	st = tr.SetTasks([]*api.Task{
		{ID: "x", Status: api.StatusDownloading},
		{ID: "y", Status: api.StatusPaused},
		{ID: "z", Status: api.StatusFailed},
		{ID: "w", Status: api.StatusFailed},
	})
	if st.Downloading != 1 || st.Failed != 2 {
		t.Fatalf("全量同步后 = %+v, want 1/2", st)
	}

	tr.Reset()
	if got := tr.Snapshot(); got.Downloading != 0 || got.Failed != 0 || got.SpeedBPS != 0 {
		t.Fatalf("Reset 后 = %+v, want empty", got)
	}
}

// TestNeedsSync 删除事件缺任务 ID 时需要重新拉全量列表。
func TestNeedsSync(t *testing.T) {
	if !NeedsSync(api.Event{Why: "deleted"}) {
		t.Error("无任务载荷的 deleted 事件应触发同步")
	}
	if NeedsSync(api.Event{Why: "deleted", Task: &api.Task{ID: "x"}}) {
		t.Error("带任务 ID 的 deleted 事件不需要同步")
	}
	if NeedsSync(api.Event{Why: "progress", Task: &api.Task{ID: "x"}}) {
		t.Error("普通事件不需要同步")
	}
}

// TestStatusTooltipAndSpeed 校验不同状态下的工具提示文案与速度格式。
func TestStatusTooltipAndSpeed(t *testing.T) {
	if got := statusTooltip(Status{}); got != locales.MainWindowTitle() {
		t.Errorf("空闲提示 = %q, want %q", got, locales.MainWindowTitle())
	}
	wantDown := locales.TrayTooltipDownloading("2", "1.5 KB/s")
	if got := statusTooltip(Status{Downloading: 2, SpeedBPS: 1536}); got != wantDown {
		t.Errorf("下载中提示 = %q, want %q", got, wantDown)
	}
	wantFailed := locales.TrayTooltipFailed("3")
	if got := statusTooltip(Status{Failed: 3}); got != wantFailed {
		t.Errorf("失败提示 = %q, want %q", got, wantFailed)
	}
	// 下载中优先于错误态。
	if got := statusTooltip(Status{Downloading: 1, Failed: 3}); got != locales.TrayTooltipDownloading("1", "0 B/s") {
		t.Errorf("同时有下载与失败时提示 = %q", got)
	}

	cases := map[float64]string{
		0:       "0 B/s",
		512:     "512 B/s",
		1536:    "1.5 KB/s",
		2 << 20: "2.0 MB/s",
	}
	for bps, want := range cases {
		if got := formatTraySpeed(bps); got != want {
			t.Errorf("formatTraySpeed(%v) = %q, want %q", bps, got, want)
		}
	}
}

// TestTrayIconBadgeStates 校验状态图标能解码为 PNG，且下载/错误态与空闲图标不同。
func TestTrayIconBadgeStates(t *testing.T) {
	idle := trayIconWithState(stateIdle)
	down := trayIconWithState(stateDownloading)
	failed := trayIconWithState(stateError)
	if bytes.Equal(idle, down) || bytes.Equal(idle, failed) || bytes.Equal(down, failed) {
		t.Fatal("不同状态的托盘图标不应完全相同")
	}
	for name, raw := range map[string][]byte{"down": down, "failed": failed} {
		if _, err := png.Decode(bytes.NewReader(raw)); err != nil {
			t.Fatalf("%s 状态图标不是合法 PNG: %v", name, err)
		}
	}
}

// TestUpdateStatusBeforeStartIsNoop 托盘未创建时更新状态只记录，不 panic。
func TestUpdateStatusBeforeStartIsNoop(t *testing.T) {
	trayMu.Lock()
	oldStatus, oldTooltip, oldIcon := currentStatus, appliedTooltip, appliedIconState
	trayMu.Unlock()
	t.Cleanup(func() {
		trayMu.Lock()
		currentStatus, appliedTooltip, appliedIconState = oldStatus, oldTooltip, oldIcon
		trayMu.Unlock()
	})

	UpdateStatus(Status{Downloading: 1, SpeedBPS: 1024})
	trayMu.Lock()
	got := currentStatus
	trayMu.Unlock()
	if got.Downloading != 1 || got.SpeedBPS != 1024 {
		t.Fatalf("未创建托盘时的状态 = %+v", got)
	}
}
