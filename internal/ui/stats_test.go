// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

func TestTaskStatsAndQueueSummary(t *testing.T) {
	setTestLocale(t, "en")
	old := GlobalSettings
	t.Cleanup(func() { GlobalSettings = old })
	GlobalSettings = api.Settings{MaxConcurrent: 3}

	m := &MainWindow{
		settingsPage: ui.NewSignal(false),
		diskLabel:    ui.NewSignal(""),
		diskPct:      ui.NewSignal(0.0),
		speedDown:    ui.NewSignal(""),
		speedUp:      ui.NewSignal(""),
		totalDown:    ui.NewSignal(""),
		totalUp:      ui.NewSignal(""),
		taskStats:    ui.NewSignal(""),
		taskStatuses: map[string]api.Status{},
		taskList:     newTaskList(nopClient{}, ui.NewSignal("all")),
	}

	m.setTaskStats([]*api.Task{
		{ID: "d1", Status: api.StatusDownloading},
		{ID: "d2", Status: api.StatusDownloading},
		{ID: "p1", Status: api.StatusPending},
		{ID: "c1", Status: api.StatusCompleted},
		{ID: "c2", Status: api.StatusCompleted},
		{ID: "f1", Status: api.StatusFailed},
	})
	if got, want := m.taskStats.Peek(), locales.MainStatusTaskStats("6", "2", "2"); got != want {
		t.Fatalf("taskStats = %q, want %q", got, want)
	}
	for fv, want := range map[string]string{
		"all": "6", "downloading": "2", "pending": "1", "completed": "2", "failed": "1",
		"seeding": "", "paused": "", "filelost": "",
	} {
		if got := m.sidebarCountSignal(fv).Peek(); got != want {
			t.Fatalf("侧边栏 %s 徽标 = %q, want %q", fv, got, want)
		}
	}

	// 事件更新：d2 完成、f1 删除、新增排队任务。
	m.applyTaskStatsEvent(api.Event{Why: "completed", Task: &api.Task{ID: "d2", Status: api.StatusCompleted}})
	m.applyTaskStatsEvent(api.Event{Why: "deleted", Task: &api.Task{ID: "f1"}})
	m.applyTaskStatsEvent(api.Event{Why: "pending", Task: &api.Task{ID: "p2", Status: api.StatusPending}})
	if got, want := m.taskStats.Peek(), locales.MainStatusTaskStats("6", "1", "3"); got != want {
		t.Fatalf("事件后 taskStats = %q, want %q", got, want)
	}
	for fv, want := range map[string]string{
		"all": "6", "downloading": "1", "pending": "2", "completed": "3", "failed": "",
	} {
		if got := m.sidebarCountSignal(fv).Peek(); got != want {
			t.Fatalf("事件后侧边栏 %s 徽标 = %q, want %q", fv, got, want)
		}
	}

	// 语言切换后按当前统计重写文案。
	setTestLocale(t, "zh-Hans")
	m.refreshStatsLabels()
	if got, want := m.taskStats.Peek(), locales.MainStatusTaskStats("6", "1", "3"); got != want {
		t.Fatalf("中文 taskStats = %q, want %q", got, want)
	}
}

func TestMainWindowRendersTaskStatsWithoutQueueBar(t *testing.T) {
	setTestLocale(t, "en")
	old := GlobalSettings
	t.Cleanup(func() { GlobalSettings = old })
	GlobalSettings = api.Settings{MaxConcurrent: 4}

	m := newShellOnlyMainWindow(t)
	m.taskStats = ui.NewSignal(locales.MainStatusTaskStats("7", "1", "3"))
	m.setTaskStats([]*api.Task{
		{ID: "d1", Status: api.StatusDownloading},
		{ID: "p1", Status: api.StatusPending},
		{ID: "p2", Status: api.StatusPending},
		{ID: "p3", Status: api.StatusPending},
		{ID: "c1", Status: api.StatusCompleted},
		{ID: "c2", Status: api.StatusCompleted},
		{ID: "c3", Status: api.StatusCompleted},
	})
	queueSummary := locales.MainToolbarQueueStats("3", "3", "4")
	tt := ui.NewTester(func() { m.view() }, 1200, 640)
	tt.Frame()
	if !tt.HasText(m.taskStats.Peek()) {
		t.Errorf("状态栏缺少统计文案 %q; texts = %q", m.taskStats.Peek(), tt.Texts())
	}
	if tt.HasText(queueSummary) {
		t.Errorf("任务列表上方仍显示队列统计文案 %q", queueSummary)
	}
	if m.sortLabelSig == nil {
		t.Fatalf("工具栏排序控件未初始化")
	}
	for _, badge := range []string{"7", "3", "1"} {
		if !tt.HasExactText(badge) {
			t.Errorf("侧边栏缺少数量徽标 %q", badge)
		}
	}
}

func TestToolbarSortSelectReplacesSettingsOption(t *testing.T) {
	setTestLocale(t, "zh-Hans")
	old := GlobalSettings
	t.Cleanup(func() { GlobalSettings = old })
	GlobalSettings = api.Settings{DefaultSaveDir: t.TempDir(), TaskSort: api.SortCreatedDesc}

	settingsTT := ui.NewTester(func() { buildSettingsContent(nil, nil, nil, nil) }, 1000, 1600)
	settingsTT.Frame()
	if settingsTT.HasText(locales.SettingsLabelSort()) {
		t.Errorf("设置页仍显示任务列表排序字段 %q", locales.SettingsLabelSort())
	}

	m := newShellOnlyMainWindow(t)
	persisted := ""
	m.taskList.onSortChange = func(sort api.TaskSort) {
		if m.sortLabelSig != nil {
			m.sortLabelSig.Set(sortLabel(sort))
		}
		persisted = string(sort)
	}
	tt := ui.NewTester(func() { m.viewToolbar() }, 1200, 200)
	tt.Frame()
	if m.sortLabelSig == nil {
		t.Fatal("sortLabelSig 未初始化")
	}

	m.sortLabelSig.Set(sortLabel(api.SortNameAsc))
	tt.Frame()
	tt.Frame()
	if GlobalSettings.TaskSort != api.SortNameAsc || persisted != string(api.SortNameAsc) {
		t.Fatalf("下拉切换排序未生效/持久化: settings=%q persisted=%q", GlobalSettings.TaskSort, persisted)
	}

	// 表头点击切换排序时，工具栏下拉标签同步更新。
	m.taskList.toggleSort(api.SortNameDesc)
	if got, want := m.sortLabelSig.Peek(), sortLabel(api.SortNameDesc); got != want {
		t.Fatalf("表头排序后下拉标签 = %q, want %q", got, want)
	}
}
