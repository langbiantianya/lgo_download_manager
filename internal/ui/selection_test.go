// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
)

// TestSelectedBatchActions 校验选中任务上的批量暂停/恢复/重试/删除只作用于
// 符合状态的任务，完成后清空选择。
func TestSelectedBatchActions(t *testing.T) {
	tasks := []*api.Task{
		{ID: "run", URL: "https://example.com/run.bin", SavePath: "/tmp/run.bin", Status: api.StatusDownloading},
		{ID: "wait", URL: "https://example.com/wait.bin", SavePath: "/tmp/wait.bin", Status: api.StatusPending},
		{ID: "paused", URL: "https://example.com/paused.bin", SavePath: "/tmp/paused.bin", Status: api.StatusPaused},
		{ID: "fail", URL: "https://example.com/fail.bin", SavePath: "/tmp/fail.bin", Status: api.StatusFailed},
	}
	svc := &bulkActionService{tasks: tasks}
	filter := ui.NewSignal("all")
	tl := newTaskList(svc, filter)
	tl.items.Set(tasks)
	m := &MainWindow{svc: svc, filter: filter, taskList: tl}

	tl.selected.Replace("run", "wait", "paused")
	m.pauseSelectedTasks()
	if got, want := strings.Join(svc.paused, ","), "run,wait"; got != want {
		t.Fatalf("批量暂停 = %q, want %q", got, want)
	}
	if tl.selected.PeekLen() != 0 {
		t.Error("批量暂停成功后未清空选择")
	}

	tl.selected.Replace("paused", "fail")
	m.resumeSelectedTasks()
	if got, want := strings.Join(svc.started, ","), "paused"; got != want {
		t.Fatalf("批量恢复 = %q, want %q（失败任务不应被恢复）", got, want)
	}
	if tl.selected.PeekLen() != 0 {
		t.Error("批量恢复成功后未清空选择")
	}

	svc.started = nil
	tl.selected.Replace("run", "fail")
	m.retrySelectedTasks()
	if got, want := strings.Join(svc.started, ","), "fail"; got != want {
		t.Fatalf("批量重试 = %q, want %q", got, want)
	}
	if tl.selected.PeekLen() != 0 {
		t.Error("批量重试成功后未清空选择")
	}

	svc.priorityIDs = nil
	svc.priorities = nil
	tl.selected.Replace("run", "paused")
	m.setSelectedPriority(2)
	if got, want := strings.Join(svc.priorityIDs, ","), "run,paused"; got != want {
		t.Fatalf("批量设置优先级任务 = %q, want %q", got, want)
	}
	for i, p := range svc.priorities {
		if p != 2 {
			t.Fatalf("第 %d 个批量优先级 = %d, want 2", i, p)
		}
	}
	if tl.selected.PeekLen() != 0 {
		t.Error("批量设置优先级成功后未清空选择")
	}

	tl.selected.Replace("run", "paused", "fail")
	m.deleteSelectedTasks(true)
	if got, want := strings.Join(svc.deleted, ","), "run,paused,fail"; got != want {
		t.Fatalf("批量删除 = %q, want %q", got, want)
	}
	for i, withFiles := range svc.deletedWithFiles {
		if !withFiles {
			t.Fatalf("第 %d 次批量删除未按要求删除文件", i)
		}
	}
	if tl.selected.PeekLen() != 0 {
		t.Error("批量删除成功后未清空选择")
	}
}

// TestToggleSelectedTasks 校验空格快捷键语义：有活动任务时暂停，否则启动
// 可启动任务。
func TestToggleSelectedTasks(t *testing.T) {
	tasks := []*api.Task{
		{ID: "run", Status: api.StatusDownloading},
		{ID: "paused", Status: api.StatusPaused},
		{ID: "fail", Status: api.StatusFailed},
	}
	svc := &bulkActionService{tasks: tasks}
	filter := ui.NewSignal("all")
	tl := newTaskList(svc, filter)
	tl.items.Set(tasks)
	m := &MainWindow{svc: svc, filter: filter, taskList: tl}

	tl.selected.Replace("run", "paused")
	m.toggleSelectedTasks()
	if got, want := strings.Join(svc.paused, ","), "run"; got != want {
		t.Fatalf("含活动任务时切换 = %q, want %q", got, want)
	}

	svc.paused = nil
	svc.started = nil
	tl.selected.Replace("paused", "fail")
	m.toggleSelectedTasks()
	if got, want := strings.Join(svc.started, ","), "paused,fail"; got != want {
		t.Fatalf("无活动任务时切换 = %q, want %q", got, want)
	}
}

// TestSelectionHelpers 校验全选、复制链接与 Esc 清理行为。
func TestSelectionHelpers(t *testing.T) {
	tasks := []*api.Task{
		{ID: "a", URL: "https://example.com/a.bin", Status: api.StatusPaused},
		{ID: "b", URL: "https://example.com/b.bin", Status: api.StatusPaused},
	}
	svc := &bulkActionService{tasks: tasks}
	filter := ui.NewSignal("all")
	tl := newTaskList(svc, filter)
	tl.items.Set(tasks)
	m := &MainWindow{
		svc:           svc,
		filter:        filter,
		taskList:      tl,
		settingsPage:  ui.NewSignal(false),
		searchDraft:   ui.NewSignal(""),
		searchApplied: ui.NewSignal(""),
	}

	tl.selectAllVisible()
	if got := tl.selected.PeekLen(); got != 2 {
		t.Fatalf("全选后选择数 = %d, want 2", got)
	}

	var copied string
	oldWrite := writeClipboardText
	writeClipboardText = func(text string) { copied = text }
	t.Cleanup(func() { writeClipboardText = oldWrite })
	m.copySelectedLinks()
	if copied != "https://example.com/a.bin\nhttps://example.com/b.bin" {
		t.Fatalf("复制链接 = %q", copied)
	}

	// Esc 先清空选择。
	m.handleEscape()
	if tl.selected.PeekLen() != 0 {
		t.Fatal("Esc 未清空选择")
	}
	// 没有选择时 Esc 清空搜索。
	m.searchDraft.Set("abc")
	m.searchApplied.Set("abc")
	tl.setSearch("abc")
	m.handleEscape()
	if m.searchDraft.Peek() != "" || m.searchApplied.Peek() != "" || tl.searchQ.Peek() != "" {
		t.Fatalf("Esc 未清空搜索: draft=%q applied=%q list=%q",
			m.searchDraft.Peek(), m.searchApplied.Peek(), tl.searchQ.Peek())
	}
	// 设置页打开时 Esc 先返回主视图。
	m.settingsPage.Set(true)
	m.handleEscape()
	if m.settingsPage.Peek() {
		t.Fatal("Esc 未退出设置页")
	}

	// 搜索词变化会清空选择。
	tl.selected.Add("a")
	tl.setSearch("new-query")
	if tl.selected.PeekLen() != 0 {
		t.Fatal("搜索变化后未清空选择")
	}
}
