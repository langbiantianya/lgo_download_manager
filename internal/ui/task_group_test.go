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
	groupFilter := ui.NewSignal(groupFilterID("Work"))
	tl := newTaskList(svc, ui.NewSignal("all"), groupFilter)
	tl.post = func(fn func()) { fn() }
	got := tl.filtered()
	if len(got) != 1 || got[0].ID != "w" {
		t.Fatalf("group filter result = %+v, want w", got)
	}
	if !tl.patchStatus(&api.Task{ID: "w", Status: api.StatusPaused, Group: "Movies"}) {
		t.Fatal("group change should invalidate filter cache when group filter is active")
	}

	groupFilter.Set(filterAll)
	all := tl.filtered()
	if len(all) != 3 {
		t.Fatalf("all filter result len = %d, want 3", len(all))
	}
	if !matchesSearch(&api.Task{Group: "Work"}, "work") {
		t.Fatal("search should match task group")
	}
	groupFilter.Set(groupFilterID("Missing"))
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
	t.Cleanup(tt.Close)
	tt.Frame()
	for _, text := range []string{locales.MainSidebarGroups(), locales.MainFilterUngrouped(), "Movies", "Work"} {
		if !tt.HasText(text) {
			t.Errorf("侧边栏缺少分组文案 %q", text)
		}
	}
}

// TestSidebarGroupAndStatusCombineIndependently 校验状态与分组各自独立选择、
// 同时高亮并叠加过滤：点分组不重置状态，点状态不重置分组；分组区「全部」
// 只取消分组过滤而保留状态筛选。
func TestSidebarGroupAndStatusCombineIndependently(t *testing.T) {
	setTestLocale(t, "en")
	svc := &bulkActionService{tasks: []*api.Task{
		{ID: "w-paused", URL: "https://example.com/wp", Status: api.StatusPaused, Group: "Work"},
		{ID: "w-dl", URL: "https://example.com/wd", Status: api.StatusDownloading, Group: "Work"},
		{ID: "m-paused", URL: "https://example.com/mp", Status: api.StatusPaused, Group: "Movies"},
		{ID: "u-paused", URL: "https://example.com/up", Status: api.StatusPaused},
	}}
	m := newShellOnlyMainWindow(t)
	m.svc = svc
	m.taskList = newTaskList(svc, m.filter, m.groupFilter)
	m.setTaskStats(svc.tasks)

	oldSync := syncListFetch
	syncListFetch = true
	t.Cleanup(func() { syncListFetch = oldSync })

	tt := ui.NewTester(func() { m.view() }, 1100, 640)
	t.Cleanup(tt.Close)
	tt.Frame()

	// 侧边栏条目的可访问名称带数量徽标（如 "All 4"），按名称或前缀匹配。
	findItem := func(label string) *ui.AccessInfo {
		for _, a := range tt.AccessAll() {
			if a.Role != ui.RoleTreeItem || !a.Selectable {
				continue
			}
			if a.Name == label || strings.HasPrefix(a.Name, label+" ") {
				return &a
			}
		}
		return nil
	}
	clickItem := func(label string, occurrence int) {
		var matches []ui.AccessInfo
		for _, a := range tt.AccessAll() {
			if a.Role == ui.RoleTreeItem && a.Selectable &&
				(a.Name == label || strings.HasPrefix(a.Name, label+" ")) {
				matches = append(matches, a)
			}
		}
		if len(matches) <= occurrence {
			t.Fatalf("侧边栏找不到第 %d 个 %q 条目（共 %d 个）", occurrence, label, len(matches))
		}
		b := matches[occurrence].Bounds
		tt.ClickAt(ui.Point{X: b.X + b.W/2, Y: b.Y + b.H/2})
		tt.Frame()
	}

	// 默认状态区与分组区各有一个选中的「全部」。
	allCount := 0
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleTreeItem && (a.Name == locales.MainFilterAll() || strings.HasPrefix(a.Name, locales.MainFilterAll()+" ")) && a.Selected {
			allCount++
		}
	}
	if allCount != 2 {
		t.Fatalf("默认选中的「全部」条目数 = %d, want 2", allCount)
	}

	// 1. 点分组「Work」：只改分组，不动状态。
	clickItem("Work", 0)
	if got := m.groupFilter.Peek(); got != groupFilterID("Work") {
		t.Fatalf("点 Work 后 groupFilter = %q", got)
	}
	if got := m.filter.Peek(); got != filterAll {
		t.Fatalf("点 Work 后状态筛选被改动: filter = %q", got)
	}
	if len(m.taskList.filtered()) != 2 {
		t.Fatalf("group=Work 应命中 2 条任务，got %d", len(m.taskList.filtered()))
	}

	// 2. 点状态「Paused」：只改状态，不动分组，且两个条目同时高亮。
	clickItem(locales.MainFilterPaused(), 0)
	if got := m.filter.Peek(); got != "paused" {
		t.Fatalf("点 Paused 后 filter = %q, want paused", got)
	}
	if got := m.groupFilter.Peek(); got != groupFilterID("Work") {
		t.Fatalf("点 Paused 后分组筛选被重置: groupFilter = %q", got)
	}
	pausedItem := findItem(locales.MainFilterPaused())
	workItem := findItem("Work")
	if pausedItem == nil || !pausedItem.Selected || workItem == nil || !workItem.Selected {
		t.Fatalf("Paused 与 Work 应同时处于选中高亮: paused=%+v work=%+v", pausedItem != nil, workItem != nil)
	}
	got := m.taskList.filtered()
	if len(got) != 1 || got[0].ID != "w-paused" {
		t.Fatalf("状态 paused + 分组 Work 组合结果 = %+v, want [w-paused]", got)
	}
	if svc.lastFilter != api.FilterPaused {
		t.Fatalf("状态筛选应交给后端 List(%q)，实际传 %q", api.FilterPaused, svc.lastFilter)
	}

	// 3. 点分组区「全部」：只清分组过滤，状态仍为 paused（应命中 3 条暂停任务）。
	clickItem(locales.MainFilterAll(), 1)
	if got := m.groupFilter.Peek(); got != filterAll {
		t.Fatalf("点分组区全部后 groupFilter = %q, want %q", got, filterAll)
	}
	if got := m.filter.Peek(); got != "paused" {
		t.Fatalf("点分组区全部后状态筛选被重置: filter = %q, want paused", got)
	}
	if got := m.taskList.filtered(); len(got) != 3 {
		t.Fatalf("status=paused + group=all 应命中 3 条任务，got %d", len(got))
	}

	// 4. 未分组 + 状态叠加：paused + 未分组只命中 u-paused。
	m.filter.Set("paused")
	m.groupFilter.Set(groupFilterID(""))
	if got := m.taskList.filtered(); len(got) != 1 || got[0].ID != "u-paused" {
		t.Fatalf("paused + 未分组 组合结果 = %+v, want [u-paused]", got)
	}

	// 5. 批量操作范围同时携带状态与分组。
	m.groupFilter.Set(groupFilterID("Work"))
	q := m.bulkQuery()
	if q.filter != api.FilterPaused || !q.grouped || q.group != "Work" {
		t.Fatalf("bulkQuery 组合快照 = %+v", q)
	}
	bulkTasks, err := m.loadBulkTasks(q)
	if err != nil {
		t.Fatal(err)
	}
	if len(bulkTasks) != 1 || bulkTasks[0].ID != "w-paused" {
		t.Fatalf("批量操作组合范围结果 = %+v, want [w-paused]", bulkTasks)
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
	m.groupFilter.Set("group:Work")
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
