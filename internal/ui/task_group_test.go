// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"reflect"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

func TestGroupFilterHelpers(t *testing.T) {
	if g, ok := groupFilterName("group:Work"); !ok || g != "Work" {
		t.Fatalf("groupFilterName(group:Work) = %q/%v", g, ok)
	}
	if g, ok := groupFilterName("group:"); !ok || g != "" {
		t.Fatalf("groupFilterName(group:) = %q/%v", g, ok)
	}
	if _, ok := groupFilterName("downloading"); ok {
		t.Fatal("status filter should not be treated as group filter")
	}
	tasks := []*api.Task{
		{ID: "a", Group: " Work "},
		{ID: "b", Group: "Movies"},
		{ID: "c", Group: ""},
	}
	if got := filterByGroup(tasks, "Work"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("filterByGroup(Work) = %+v", got)
	}
	if got := filterByGroup(tasks, ""); len(got) != 1 || got[0].ID != "c" {
		t.Fatalf("filterByGroup(empty) = %+v", got)
	}
}

func TestTaskListGroupFilterAndSearch(t *testing.T) {
	setTestLocale(t, "en")
	svc := &addTaskTestSvc{tasks: []*api.Task{
		{ID: "w", URL: "https://example.com/w", SavePath: "/tmp/w", Status: api.StatusPaused, Group: "Work"},
		{ID: "m", URL: "https://example.com/m", SavePath: "/tmp/m", Status: api.StatusPaused, Group: "Movies"},
		{ID: "u", URL: "https://example.com/u", SavePath: "/tmp/u", Status: api.StatusPaused},
	}}
	filter := ui.NewSignal("group:Work")
	tl := newTaskList(svc, filter)
	tl.post = func(fn func()) { fn() }
	got := tl.filtered()
	if len(got) != 1 || got[0].ID != "w" {
		t.Fatalf("group filter result = %+v, want w", got)
	}
	if !tl.patchStatus(&api.Task{ID: "w", Status: api.StatusPaused, Group: "Movies"}) {
		t.Fatal("group change should invalidate filter cache when group filter is active")
	}

	filter.Set("all")
	all := tl.filtered()
	if len(all) != 3 {
		t.Fatalf("all filter result len = %d, want 3", len(all))
	}
	if !matchesSearch(&api.Task{Group: "Work"}, "work") {
		t.Fatal("search should match task group")
	}
	filter.Set("group:Missing")
	tl.refresh()
	if tl.emptyTextNow() != locales.TaskListEmptyFiltered() {
		t.Fatalf("group filter empty text = %q", tl.emptyTextNow())
	}
}

func TestMainWindowGroupStatsAndSidebar(t *testing.T) {
	setTestLocale(t, "en")
	m := newShellOnlyMainWindow(t)
	m.setTaskStats([]*api.Task{
		{ID: "a", Status: api.StatusPaused, Group: "Work"},
		{ID: "b", Status: api.StatusPaused, Group: "Work"},
		{ID: "c", Status: api.StatusPaused, Group: "Movies"},
		{ID: "d", Status: api.StatusPaused},
	})
	if got := m.groupList.Peek(); !reflect.DeepEqual(got, []string{"Movies", "Work"}) {
		t.Fatalf("groupList = %v, want [Movies Work]", got)
	}
	if got := m.sidebarCountSignal(groupFilterID("Work")).Peek(); got != "2" {
		t.Fatalf("Work count = %q, want 2", got)
	}
	if got := m.sidebarCountSignal(groupFilterID("Movies")).Peek(); got != "1" {
		t.Fatalf("Movies count = %q, want 1", got)
	}
	if got := m.sidebarCountSignal(groupFilterID("")).Peek(); got != "1" {
		t.Fatalf("ungrouped count = %q, want 1", got)
	}

	m.applyTaskStatsEvent(api.Event{Why: "updated", Task: &api.Task{ID: "a", Status: api.StatusPaused, Group: "Movies"}})
	if got := m.sidebarCountSignal(groupFilterID("Work")).Peek(); got != "1" {
		t.Fatalf("Work count after move = %q, want 1", got)
	}
	if got := m.sidebarCountSignal(groupFilterID("Movies")).Peek(); got != "2" {
		t.Fatalf("Movies count after move = %q, want 2", got)
	}
	m.applyTaskStatsEvent(api.Event{Why: "deleted", Task: &api.Task{ID: "a"}})
	if got := m.sidebarCountSignal(groupFilterID("Movies")).Peek(); got != "1" {
		t.Fatalf("Movies count after delete = %q, want 1", got)
	}

	tt := ui.NewTester(func() { m.view() }, 1100, 640)
	tt.Frame()
	for _, text := range []string{locales.MainSidebarGroups(), locales.MainFilterUngrouped(), "Movies", "Work"} {
		if !tt.HasText(text) {
			t.Errorf("侧边栏缺少分组文案 %q", text)
		}
	}
}

func TestAddTaskDialogGroupAndRowDisplay(t *testing.T) {
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: t.TempDir(),
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})
	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: "https://example.com/grouped.bin"})
	tt := ui.NewTester(f.view, 640, 820)
	tt.Frame()
	if !tt.HasExactText(locales.AddTaskGroupLabel()) {
		t.Fatal("新建任务表单缺少分组字段")
	}
	f.group.Set(" Work ")
	tt.Frame()
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}
	adds, _ := svc.recorded()
	if len(adds) != 1 || adds[0].Group != "Work" {
		t.Fatalf("AddTask group = %+v", adds)
	}

	row := newTaskRowSignals(&api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusPending, Group: "Work",
	}, nopClient{})
	if got := row.group.Peek(); !strings.Contains(got, "Work") {
		t.Fatalf("row group = %q, want Work", got)
	}
}

func TestBulkQueryRespectsGroupFilter(t *testing.T) {
	setTestLocale(t, "en")
	m := newShellOnlyMainWindow(t)
	m.filter.Set("group:Work")
	q := m.bulkQuery()
	if !q.grouped || q.group != "Work" || q.filter != "" {
		t.Fatalf("bulkQuery group = %+v", q)
	}
	svc := &addTaskTestSvc{tasks: []*api.Task{
		{ID: "w", Status: api.StatusPaused, Group: "Work"},
		{ID: "m", Status: api.StatusPaused, Group: "Movies"},
	}}
	m.svc = svc
	tasks, err := m.loadBulkTasks(q)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].ID != "w" {
		t.Fatalf("loadBulkTasks = %+v, want w", tasks)
	}
}
