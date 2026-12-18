// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

func TestMatchesSearchCoversMoreFields(t *testing.T) {
	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/downloads/a.bin",
		FinalURL:     "https://cdn.example.com/final-name.bin",
		ErrorMessage: "disk full while writing", Digest: "sha256:abcdef123456",
	}
	cases := []string{"a.bin", "/tmp/downloads", "final-name", "DISK FULL", "ABCDEF"}
	for _, needle := range cases {
		if !matchesSearch(task, strings.ToLower(needle)) {
			t.Errorf("搜索 %q 应命中任务", needle)
		}
	}
	for _, needle := range []string{"no-such", "other.example"} {
		if matchesSearch(task, strings.ToLower(needle)) {
			t.Errorf("搜索 %q 不应命中任务", needle)
		}
	}
	if matchesSearch(nil, "x") {
		t.Fatal("nil 任务不应命中")
	}
	if !matchesSearch(task, "  ") {
		t.Fatal("空白搜索词应视为不过滤")
	}
}

func TestHighlightSpans(t *testing.T) {
	spans := highlightSpans("Report-FINAL.pdf", "final")
	var parts []string
	for _, sp := range spans {
		parts = append(parts, sp.Text)
	}
	if len(spans) != 3 || strings.Join(parts, "") != "Report-FINAL.pdf" ||
		parts[0] != "Report-" || parts[1] != "FINAL" || parts[2] != ".pdf" {
		t.Fatalf("highlightSpans = %+v", spans)
	}
	if single := highlightSpans("demo.bin", ""); len(single) != 1 || single[0].Text != "demo.bin" {
		t.Fatalf("空搜索词应返回单段: %+v", single)
	}
	if none := highlightSpans("demo.bin", "zzz"); len(none) != 1 || none[0].Text != "demo.bin" {
		t.Fatalf("未命中应返回单段: %+v", none)
	}
	multi := highlightSpans("ab-##-##", "##")
	if len(multi) != 4 {
		t.Fatalf("多处命中应拆成 4 段: %+v", multi)
	}
}

func TestTaskListSearchCountAndClear(t *testing.T) {
	setTestLocale(t, "zh-Hans")
	tasks := []*api.Task{
		{ID: "t1", URL: "https://example.com/needle.zip", SavePath: "/tmp/needle.zip", Status: api.StatusPaused},
		{ID: "t2", URL: "https://example.com/other.zip", SavePath: "/tmp/other.zip", Status: api.StatusPaused,
			ErrorMessage: "needle failed"},
		{ID: "t3", URL: "https://example.com/third.zip", SavePath: "/tmp/third.zip", Status: api.StatusPaused},
	}
	svc := &countingService{tasks: tasks}
	filter := ui.NewSignal("all")
	tl := newTaskList(svc, filter)
	tl.refresh()
	if tl.showSearchCount.Peek() {
		t.Fatal("无搜索词时不应显示结果计数")
	}

	tl.setSearch("needle")
	if !tl.showSearchCount.Peek() {
		t.Fatal("搜索后应显示结果计数")
	}
	if got, want := tl.searchCount.Peek(), locales.MainToolbarSearchResults("2"); got != want {
		t.Fatalf("结果计数 = %q, want %q", got, want)
	}
	if got := len(tl.items.Peek()); got != 2 {
		t.Fatalf("命中条目数 = %d, want 2（路径与错误信息都应命中）", got)
	}

	// 语言切换后计数文案按当前语言重写。
	setTestLocale(t, "en")
	tl.applyLanguage()
	if got, want := tl.searchCount.Peek(), locales.MainToolbarSearchResults("2"); got != want {
		t.Fatalf("切语言后的结果计数 = %q, want %q", got, want)
	}

	tl.setSearch("")
	if tl.showSearchCount.Peek() {
		t.Fatal("清空搜索后应隐藏结果计数")
	}
	if got := len(tl.items.Peek()); got != 3 {
		t.Fatalf("清空搜索后条目数 = %d, want 3", got)
	}
}

func TestMainWindowSearchImmediateApplyAndClear(t *testing.T) {
	setTestLocale(t, "en")
	oldWin := globalWin
	t.Cleanup(func() { globalWin = oldWin })
	globalWin = nil

	tasks := []*api.Task{
		{ID: "t1", URL: "https://example.com/needle.zip", SavePath: "/tmp/needle.zip", Status: api.StatusPaused},
		{ID: "t2", URL: "https://example.com/other.zip", SavePath: "/tmp/other.zip", Status: api.StatusPaused},
	}
	svc := &countingService{tasks: tasks}
	filter := ui.NewSignal("all")
	tl := newTaskList(svc, filter)
	tl.refresh()
	m := &MainWindow{
		svc:            svc,
		filter:         filter,
		taskList:       tl,
		searchDraft:    ui.NewSignal(""),
		searchApplied:  ui.NewSignal(""),
		settingsPage:   ui.NewSignal(false),
		searchDebounce: &debouncer{delay: 20 * time.Millisecond},
	}
	t.Cleanup(m.searchDebounce.Stop)

	m.searchDraft.Set("needle")
	m.searchDebounce.Cancel()
	m.applySearchNow()
	if got := m.searchApplied.Peek(); got != "needle" {
		t.Fatalf("立即应用后 searchApplied = %q, want needle", got)
	}
	if got := tl.searchQ.Peek(); got != "needle" {
		t.Fatalf("立即应用后列表搜索词 = %q, want needle", got)
	}
	if !tl.showSearchCount.Peek() || tl.searchCount.Peek() != locales.MainToolbarSearchResults("1") {
		t.Fatalf("立即应用后计数 = %q (shown=%v)", tl.searchCount.Peek(), tl.showSearchCount.Peek())
	}

	m.clearSearch()
	if m.searchDraft.Peek() != "" || m.searchApplied.Peek() != "" || tl.searchQ.Peek() != "" {
		t.Fatalf("清除搜索后仍有残留: draft=%q applied=%q list=%q",
			m.searchDraft.Peek(), m.searchApplied.Peek(), tl.searchQ.Peek())
	}
	if tl.showSearchCount.Peek() {
		t.Fatal("清除搜索后应隐藏结果计数")
	}
	if got := len(tl.items.Peek()); got != 2 {
		t.Fatalf("清除搜索后条目数 = %d, want 2", got)
	}

	// 去抖等待期间清除搜索时，过期回调不应再把旧草稿应用到列表。
	m.searchDraft.Set("late")
	m.scheduleSearchApply()
	m.clearSearch()
	time.Sleep(80 * time.Millisecond)
	if m.searchApplied.Peek() != "" || tl.searchQ.Peek() != "" {
		t.Fatalf("清除后被取消的搜索仍生效: applied=%q list=%q",
			m.searchApplied.Peek(), tl.searchQ.Peek())
	}
}

func TestTaskRowHighlightsSearchMatch(t *testing.T) {
	setTestLocale(t, "en")
	task := &api.Task{
		ID: "t1", URL: "https://example.com/Report-FINAL.pdf",
		SavePath: "/tmp/Report-FINAL.pdf", Status: api.StatusPaused,
	}
	row := newTaskRowSignals(task, nopClient{})
	row.search = ui.NewSignal("final")
	tt := ui.NewTester(func() { buildTaskRow(row) }, 900, 220)
	tt.Frame()
	if _, ok := tt.Find("Report-FINAL.pdf"); !ok {
		t.Fatal("高亮后的任务名仍应完整可读")
	}
}

func TestToolbarSearchClearButtonAndCount(t *testing.T) {
	setTestLocale(t, "en")
	m := newShellOnlyMainWindow(t)
	svc := &countingService{tasks: []*api.Task{
		{ID: "t1", URL: "https://example.com/needle.zip", SavePath: "/tmp/needle.zip", Status: api.StatusPaused},
		{ID: "t2", URL: "https://example.com/other.zip", SavePath: "/tmp/other.zip", Status: api.StatusPaused},
	}}
	m.svc = svc
	m.taskList.svc = svc
	m.searchDraft.Set("needle")
	m.searchApplied.Set("needle")
	m.taskList.setSearch("needle")

	tt := ui.NewTester(func() { m.view() }, 1100, 640)
	tt.Frame()
	if _, ok := tt.Find(locales.MainToolbarSearchResults("1")); !ok {
		t.Fatal("搜索时工具栏应显示结果计数")
	}
	if _, ok := tt.Find("other.zip"); ok {
		t.Fatal("未命中的任务不应显示在列表里")
	}
	if _, ok := tt.Find(locales.MainToolbarClearSearch()); !ok {
		t.Fatal("搜索输入非空时应显示清除搜索按钮")
	}
	if err := tt.Click(locales.MainToolbarClearSearch()); err != nil {
		t.Fatalf("点击清除搜索: %v", err)
	}
	if m.searchDraft.Peek() != "" || m.searchApplied.Peek() != "" || m.taskList.searchQ.Peek() != "" {
		t.Fatalf("点击清除后仍有残留: draft=%q applied=%q list=%q",
			m.searchDraft.Peek(), m.searchApplied.Peek(), m.taskList.searchQ.Peek())
	}
	tt.Frame()
	if _, ok := tt.Find(locales.MainToolbarClearSearch()); ok {
		t.Fatal("清空后清除搜索按钮应隐藏")
	}
}
