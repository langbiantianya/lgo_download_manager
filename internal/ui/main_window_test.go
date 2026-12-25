// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件已从 Fyne 迁移到 mygo。
//
// 删除的部分：
//   - TestDiskBar_RefreshUpdatesFillWidth / TestDiskBar_FillNeverExceedsBar：
//     diskBar 控件（及其 fill、Layout、setProgress）在新实现里已整体删除，
//     磁盘占用改由原生 ui.ProgressBar 按 diskPct 信号绘制。填充长度、
//     进度夹取都属于框架内部布局，没有等价的对外行为可断言。
//   - 所有 Fyne 的 test.NewApp()/窗口构造：纯状态测试不需要窗口，
//     NewMainWindow 也不再创建任何元素。
//
// 保留的行为意图：暂停/恢复全部只挑该挑的任务、侧边栏筛选值到文案的
// 映射与语言切换、状态栏磁盘文案、搜索输入的合并去抖。
//
// 搜索去抖：视图里的 OnChange 只是把 searchDraft 交给 searchDebounce，
// 定时器到点后写 searchApplied 并触发查询；这里直接驱动同一个
// debouncer 实例，断言「输入期间不查询、停下来只查询一次、用最后一次
// 的草稿」。

package ui

import (
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// bulkActionService 记录「暂停全部 / 恢复全部」实际下发的任务 ID。
type bulkActionService struct {
	nopClient
	tasks            []*api.Task
	paused           []string
	started          []string
	deleted          []string
	deletedWithFiles []bool
	lastFilter       api.StatusFilter
}

func (s *bulkActionService) Delete(id string, deleteFiles bool) error {
	s.deleted = append(s.deleted, id)
	s.deletedWithFiles = append(s.deletedWithFiles, deleteFiles)
	return nil
}

func (s *bulkActionService) List(filter api.StatusFilter, _ api.TaskSort) ([]*api.Task, error) {
	s.lastFilter = filter
	if filter == "" || filter == api.FilterAll {
		return s.tasks, nil
	}
	want := map[api.StatusFilter]api.Status{
		api.FilterPending:     api.StatusPending,
		api.FilterDownloading: api.StatusDownloading,
		api.FilterSeeding:     api.StatusSeeding,
		api.FilterPaused:      api.StatusPaused,
		api.FilterCompleted:   api.StatusCompleted,
		api.FilterFailed:      api.StatusFailed,
		api.FilterFileLost:    api.StatusFileLost,
	}[filter]
	var out []*api.Task
	for _, t := range s.tasks {
		if t.Status == want {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *bulkActionService) Pause(id string) error {
	s.paused = append(s.paused, id)
	return nil
}

func (s *bulkActionService) Start(id string) error {
	s.started = append(s.started, id)
	return nil
}

// TestPauseAllTasksOnlyTargetsRunning 回归测试。
//
// 旧实现把「暂停全部」下发给列表里的每一个任务，包括已完成、失败、
// 甚至本来就暂停着的任务——它们只会返回「不在运行」的错误，既浪费
// 一串往返，也把真正的意图（别下新任务）埋在噪声里。现在只针对
// 下载中与等待中的任务。
func TestPauseAllTasksOnlyTargetsRunning(t *testing.T) {
	svc := &bulkActionService{tasks: []*api.Task{
		{ID: "run", Status: api.StatusDownloading},
		{ID: "wait", Status: api.StatusPending},
		{ID: "paused", Status: api.StatusPaused},
		{ID: "done", Status: api.StatusCompleted},
		{ID: "fail", Status: api.StatusFailed},
	}}
	m := &MainWindow{svc: svc, taskList: &taskList{rowMap: map[string]*taskRowSignals{}}}
	// 行在视图里由 ui.List 建立；这里手工放两行，顺带断言乐观状态。
	for _, id := range []string{"run", "wait"} {
		m.taskList.rowMap[id] = newTaskRowSignals(&api.Task{ID: id, Status: api.StatusDownloading}, svc)
	}
	for _, id := range []string{"paused", "fail"} {
		tk := &api.Task{ID: id, Status: api.StatusPaused}
		m.taskList.rowMap[id] = newTaskRowSignals(tk, svc)
	}

	m.pauseAllTasks(api.SortCreatedDesc)
	if got, want := strings.Join(svc.paused, ","), "run,wait"; got != want {
		t.Fatalf("暂停全部下发的任务 = %q, want %q", got, want)
	}
	for _, id := range []string{"run", "wait"} {
		row := m.taskList.rowMap[id]
		if row.optimisticStatus == nil || *row.optimisticStatus != api.StatusPaused {
			t.Errorf("%s 的行没有切到乐观的「已暂停」状态: %v", id, row.optimisticStatus)
		}
	}

	m.resumeAllTasks(api.SortCreatedDesc)
	if got, want := strings.Join(svc.started, ","), "paused"; got != want {
		t.Fatalf("恢复全部下发的任务 = %q, want %q（失败任务不应被重试）", got, want)
	}
	row := m.taskList.rowMap["paused"]
	if row.optimisticStatus == nil || *row.optimisticStatus != api.StatusDownloading {
		t.Errorf("paused 的行没有切到乐观的「下载中」状态: %v", row.optimisticStatus)
	}
	if row := m.taskList.rowMap["fail"]; row.optimisticStatus != nil {
		t.Errorf("failed 的行不应被恢复全部改动: %v", *row.optimisticStatus)
	}

	// 失败任务由独立的「重试失败」入口处理。
	svc.started = nil
	m.retryFailedTasks(api.SortCreatedDesc)
	if got, want := strings.Join(svc.started, ","), "fail"; got != want {
		t.Fatalf("重试失败下发的任务 = %q, want %q", got, want)
	}
	row = m.taskList.rowMap["fail"]
	if row.optimisticStatus == nil || *row.optimisticStatus != api.StatusDownloading {
		t.Errorf("fail 的行没有切到乐观的「下载中」状态: %v", row.optimisticStatus)
	}
}

// TestBulkActionsRespectFilterAndSearch 批量操作只作用于当前筛选与搜索命中的任务。
func TestBulkActionsRespectFilterAndSearch(t *testing.T) {
	tasks := []*api.Task{
		{ID: "run-a", URL: "https://example.com/match-a.bin", SavePath: "/tmp/match-a.bin", Status: api.StatusDownloading},
		{ID: "run-b", URL: "https://example.com/other-b.bin", SavePath: "/tmp/other-b.bin", Status: api.StatusDownloading},
		{ID: "paused-a", URL: "https://example.com/match-p.bin", SavePath: "/tmp/match-p.bin", Status: api.StatusPaused},
		{ID: "paused-b", URL: "https://example.com/other-p.bin", SavePath: "/tmp/other-p.bin", Status: api.StatusPaused},
		{ID: "fail-a", URL: "https://example.com/match-f.bin", SavePath: "/tmp/match-f.bin", Status: api.StatusFailed},
		{ID: "fail-b", URL: "https://example.com/other-f.bin", SavePath: "/tmp/other-f.bin", Status: api.StatusFailed},
	}
	svc := &bulkActionService{tasks: tasks}
	filter := ui.NewSignal(string(api.FilterDownloading))
	tl := newTaskList(svc, filter)
	tl.setSearch("match")
	m := &MainWindow{svc: svc, filter: filter, taskList: tl}

	m.pauseAllTasks(api.SortCreatedDesc)
	if got, want := strings.Join(svc.paused, ","), "run-a"; got != want {
		t.Fatalf("下载中筛选+搜索下暂停全部 = %q, want %q", got, want)
	}
	if got, want := svc.lastFilter, api.FilterDownloading; got != want {
		t.Fatalf("暂停全部传给 List 的筛选 = %q, want %q", got, want)
	}

	// 失败筛选下「恢复全部」不应重试失败任务。
	filter.Set(string(api.FilterFailed))
	svc.started = nil
	m.resumeAllTasks(api.SortCreatedDesc)
	if len(svc.started) != 0 {
		t.Fatalf("失败筛选下恢复全部不应启动任何任务: %v", svc.started)
	}

	// 失败筛选 + 搜索只重试命中的失败任务。
	m.retryFailedTasks(api.SortCreatedDesc)
	if got, want := strings.Join(svc.started, ","), "fail-a"; got != want {
		t.Fatalf("失败筛选+搜索下重试失败 = %q, want %q", got, want)
	}
}

// TestClearTasksPreservesFiles 清除已完成/失败任务只删记录、保留文件。
func TestClearTasksPreservesFiles(t *testing.T) {
	svc := &bulkActionService{tasks: []*api.Task{
		{ID: "done-1", Status: api.StatusCompleted},
		{ID: "done-2", Status: api.StatusCompleted},
		{ID: "fail-1", Status: api.StatusFailed},
		{ID: "run-1", Status: api.StatusDownloading},
	}}
	m := &MainWindow{svc: svc, taskList: &taskList{rowMap: map[string]*taskRowSignals{}}}

	m.clearTasksWithStatus(api.FilterCompleted, api.SortCreatedDesc)
	if got, want := strings.Join(svc.deleted, ","), "done-1,done-2"; got != want {
		t.Fatalf("清除已完成删除的任务 = %q, want %q", got, want)
	}
	for i, withFiles := range svc.deletedWithFiles {
		if withFiles {
			t.Fatalf("第 %d 次清除误删了磁盘文件", i)
		}
	}

	svc.deleted = nil
	svc.deletedWithFiles = nil
	m.clearTasksWithStatus(api.FilterFailed, api.SortCreatedDesc)
	if got, want := strings.Join(svc.deleted, ","), "fail-1"; got != want {
		t.Fatalf("清除失败删除的任务 = %q, want %q", got, want)
	}
	if len(svc.deletedWithFiles) != 1 || svc.deletedWithFiles[0] {
		t.Fatalf("清除失败应保留文件: %v", svc.deletedWithFiles)
	}
}

// TestSidebarFiltersAndLabels 校验侧边栏的固定顺序，以及每个筛选值都能
// 翻成当前语言的文案——切语言后标签跟着变，未知值原样返回。
func TestSidebarFiltersAndLabels(t *testing.T) {
	want := []string{"all", "pending", "downloading", "seeding", "paused", "completed", "failed", "filelost"}
	if got := strings.Join(sidebarFilters, ","); got != strings.Join(want, ",") {
		t.Fatalf("sidebarFilters = %v, want %v", sidebarFilters, want)
	}

	m := &MainWindow{}

	setTestLocale(t, "zh-Hans")
	if got := m.sidebarLabel("all"); got != "全部" {
		t.Errorf("zh-Hans 的 all 标签 = %q, want 全部", got)
	}
	if got := m.sidebarLabel("seeding"); got != "做种中" {
		t.Errorf("zh-Hans 的 seeding 标签 = %q, want 做种中", got)
	}
	if got := m.sidebarLabel("filelost"); got != "文件丢失" {
		t.Errorf("zh-Hans 的 filelost 标签 = %q, want 文件丢失", got)
	}
	for _, f := range sidebarFilters {
		if got := m.sidebarLabel(f); got == f {
			t.Errorf("筛选值 %q 没有翻译文案（返回了原始值 %q）", f, got)
		}
	}

	// 切语言后同一筛选值给出新文案（视图只跑一次，文案由 locales 现取）。
	setTestLocale(t, "en")
	if got := m.sidebarLabel("all"); got != "All" {
		t.Errorf("en 的 all 标签 = %q, want All", got)
	}
	if got := m.sidebarLabel("downloading"); got != "Downloading" {
		t.Errorf("en 的 downloading 标签 = %q, want Downloading", got)
	}
	if got := m.sidebarLabel("seeding"); got != "Seeding" {
		t.Errorf("en 的 seeding 标签 = %q, want Seeding", got)
	}

	if got := m.sidebarLabel("unknown-filter"); got != "unknown-filter" {
		t.Errorf("未知筛选值 = %q, want 原样返回", got)
	}
}

// TestApplyLanguageUpdatesDiskText 校验语言切换会重写状态栏的磁盘文案
// 信号（视图只跑一次，所以切语言靠重写信号而不是重建界面）。
// 默认保存目录为空时走同步分支，可以直接断言，不必等后台探测。
func TestApplyLanguageUpdatesDiskText(t *testing.T) {
	oldSettings := GlobalSettings
	t.Cleanup(func() { GlobalSettings = oldSettings })
	GlobalSettings = api.Settings{DefaultSaveDir: ""}

	m := &MainWindow{
		settingsPage: ui.NewSignal(false),
		diskLabel:    ui.NewSignal("stale"),
		diskPct:      ui.NewSignal(0.5),
		taskList:     newTaskList(nopClient{}, ui.NewSignal("all")),
	}

	setTestLocale(t, "zh-Hans")
	m.applyLanguage()
	if got := m.diskLabel.Peek(); got != "未设置" {
		t.Errorf("zh-Hans 的磁盘文案 = %q, want 未设置", got)
	}
	if got := m.diskPct.Peek(); got != 0 {
		t.Errorf("未配置目录时磁盘占比 = %v, want 0", got)
	}

	setTestLocale(t, "en")
	m.applyLanguage()
	if got := m.diskLabel.Peek(); got != "Not configured" {
		t.Errorf("en 的磁盘文案 = %q, want Not configured", got)
	}
}

// TestSpeedEventUpdatesStatusBar 校验全局速度事件写入状态栏信号，
// 单位自适应显示，切语言后按最新速度值重写文案。
func TestSpeedEventUpdatesStatusBar(t *testing.T) {
	oldSettings := GlobalSettings
	t.Cleanup(func() { GlobalSettings = oldSettings })
	GlobalSettings = api.Settings{DefaultSaveDir: ""}

	m := &MainWindow{
		settingsPage: ui.NewSignal(false),
		diskLabel:    ui.NewSignal(""),
		diskPct:      ui.NewSignal(0.0),
		speedDown:    ui.NewSignal(""),
		speedUp:      ui.NewSignal(""),
		taskList:     newTaskList(nopClient{}, ui.NewSignal("all")),
	}

	setTestLocale(t, "zh-Hans")
	m.applyLanguage()
	m.handleEvent(api.Event{Why: "speed", SpeedBPS: 1536, UploadBPS: 2 << 20})

	if got := m.speedDown.Peek(); got != "下行 1.5 KB/s" {
		t.Errorf("zh-Hans 下行速度 = %q, want 下行 1.5 KB/s", got)
	}
	if got := m.speedUp.Peek(); got != "上行 2.0 MB/s" {
		t.Errorf("zh-Hans 上行速度 = %q, want 上行 2.0 MB/s", got)
	}

	setTestLocale(t, "en")
	m.applyLanguage()
	if got := m.speedDown.Peek(); got != "Down 1.5 KB/s" {
		t.Errorf("en 下行速度 = %q, want Down 1.5 KB/s", got)
	}
	if got := m.speedUp.Peek(); got != "Up 2.0 MB/s" {
		t.Errorf("en 上行速度 = %q, want Up 2.0 MB/s", got)
	}

	// 速度归零时要刷新为 0 B/s，不能滞留旧值。
	m.handleEvent(api.Event{Why: "speed"})
	if got := m.speedDown.Peek(); got != "Down 0 B/s" {
		t.Errorf("零速度下行 = %q, want Down 0 B/s", got)
	}
	if got := m.speedUp.Peek(); got != "Up 0 B/s" {
		t.Errorf("零速度上行 = %q, want Up 0 B/s", got)
	}
}

// TestTrafficTotalsUpdateStatusBar 校验状态栏最左侧的「下载总量/上传
// 总量」：speed 事件带来的累计字节数要写进信号，切语言后按最新值重写。
func TestTrafficTotalsUpdateStatusBar(t *testing.T) {
	oldSettings := GlobalSettings
	t.Cleanup(func() { GlobalSettings = oldSettings })
	GlobalSettings = api.Settings{DefaultSaveDir: ""}

	m := &MainWindow{
		settingsPage: ui.NewSignal(false),
		diskLabel:    ui.NewSignal(""),
		diskPct:      ui.NewSignal(0.0),
		speedDown:    ui.NewSignal(""),
		speedUp:      ui.NewSignal(""),
		totalDown:    ui.NewSignal(""),
		totalUp:      ui.NewSignal(""),
		taskList:     newTaskList(nopClient{}, ui.NewSignal("all")),
	}

	setTestLocale(t, "zh-Hans")
	m.applyLanguage()
	m.handleEvent(api.Event{
		Why:             "speed",
		TotalDownloaded: 1536,
		TotalUploaded:   2 << 20,
	})
	if got := m.totalDown.Peek(); got != "下载总量 1.5 KB" {
		t.Errorf("zh-Hans 下载总量 = %q, want 下载总量 1.5 KB", got)
	}
	if got := m.totalUp.Peek(); got != "上传总量 2.0 MB" {
		t.Errorf("zh-Hans 上传总量 = %q, want 上传总量 2.0 MB", got)
	}

	setTestLocale(t, "en")
	m.applyLanguage()
	if got := m.totalDown.Peek(); got != "Downloaded 1.5 KB" {
		t.Errorf("en 下载总量 = %q, want Downloaded 1.5 KB", got)
	}
	if got := m.totalUp.Peek(); got != "Uploaded 2.0 MB" {
		t.Errorf("en 上传总量 = %q, want Uploaded 2.0 MB", got)
	}

	// 归零时不能滞留旧值。
	m.handleEvent(api.Event{Why: "speed"})
	if got := m.totalDown.Peek(); got != "Downloaded 0 B" {
		t.Errorf("零总量下载 = %q, want Downloaded 0 B", got)
	}
	if got := m.totalUp.Peek(); got != "Uploaded 0 B" {
		t.Errorf("零总量上传 = %q, want Uploaded 0 B", got)
	}
}

// TestStatusBarTotalsAreLeftmost 锁定状态栏的排布：最左边是「下载总量/
// 上传总量」，之后才是上下行速度，磁盘信息仍在最右侧。
func TestStatusBarTotalsAreLeftmost(t *testing.T) {
	oldSettings := GlobalSettings
	t.Cleanup(func() { GlobalSettings = oldSettings })
	GlobalSettings = api.Settings{DefaultSaveDir: ""}

	m := newShellOnlyMainWindow(t)
	m.totalDown.Set("TOTAL-DOWN")
	m.totalUp.Set("TOTAL-UP")
	m.speedDown.Set("DOWN-SPEED")
	m.speedUp.Set("UP-SPEED")
	m.diskLabel.Set("DISK")
	tt := ui.NewTester(func() { m.view() }, 1000, 640)

	type item struct {
		name string
		x    float32
	}
	// 状态栏是最下面一行：取纵向位置最低的那批元素。
	maxY := float32(-1)
	for _, a := range tt.AccessAll() {
		if a.Name == "" || a.Bounds.H <= 0 {
			continue
		}
		if a.Bounds.Y > maxY {
			maxY = a.Bounds.Y
		}
	}
	var row []item
	for _, a := range tt.AccessAll() {
		if a.Name == "" || a.Bounds.H <= 0 || a.Bounds.Y != maxY {
			continue
		}
		row = append(row, item{name: a.Name, x: a.Bounds.X})
	}
	sort.Slice(row, func(i, j int) bool { return row[i].x < row[j].x })
	got := make([]string, 0, len(row))
	for _, it := range row {
		got = append(got, it.name)
	}
	want := []string{"TOTAL-DOWN", "TOTAL-UP", "DOWN-SPEED", "UP-SPEED", "DISK"}
	if len(got) != len(want) {
		t.Fatalf("状态栏文本 = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("状态栏第 %d 项 = %q, want %q（整行 %v）", i, got[i], want[i], got)
		}
	}
}

// TestSearchDebounceCoalescesTyping 锁定搜索框的输入合并：连续输入期间
// 不查询，用户停下来之后只用最后一次的草稿查询一次。
func TestSearchDebounceCoalescesTyping(t *testing.T) {
	m := &MainWindow{
		searchDraft:    ui.NewSignal(""),
		searchApplied:  ui.NewSignal(""),
		searchDebounce: &debouncer{delay: searchDebounceDelay},
	}
	t.Cleanup(m.searchDebounce.Stop)

	var runs atomic.Int32
	// done 把「回调已执行完」这件事带回来。防抖回调跑在 time.AfterFunc 的
	// goroutine 上，而 searchApplied 是 mygo 信号——它内部没有同步，测试线程
	// 一边 Peek 一边让定时器 goroutine Set 就是数据竞争（-race 会报）。
	// 收到 done 之后才有 happens-before，那时读信号才是安全的。
	done := make(chan struct{}, 1)
	apply := func(uint64) {
		runs.Add(1)
		m.searchApplied.Set(m.searchDraft.Peek())
		done <- struct{}{}
	}

	for _, s := range []string{"a", "ab", "abc"} {
		m.searchDraft.Set(s)
		m.searchDebounce.Trigger(apply)
	}
	// 去抖窗口内不许查询。这里只看原子计数，不去 Peek 信号。
	if got := runs.Load(); got != 0 {
		t.Fatalf("输入过程中就执行了 %d 次查询，去抖没有生效", got)
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("停下来之后没有执行查询（去抖没有收尾）")
	}
	if got := m.searchApplied.Peek(); got != "abc" {
		t.Fatalf("停下来之后生效的搜索词 = %q, want abc", got)
	}
	if got := runs.Load(); got != 1 {
		t.Errorf("去抖后执行了 %d 次查询, want 1（连续输入应合并）", got)
	}
}

// TestHandleEscapeClosesSettingsAndClearsSearch 校验去掉多选后 Esc 仍负责
// 退出设置页与清空搜索词。
func TestHandleEscapeClosesSettingsAndClearsSearch(t *testing.T) {
	svc := &bulkActionService{}
	filter := ui.NewSignal("all")
	tl := newTaskList(svc, filter)
	m := &MainWindow{
		svc:           svc,
		filter:        filter,
		taskList:      tl,
		settingsPage:  ui.NewSignal(false),
		searchDraft:   ui.NewSignal(""),
		searchApplied: ui.NewSignal(""),
	}

	m.settingsPage.Set(true)
	m.searchDraft.Set("abc")
	m.searchApplied.Set("abc")
	tl.setSearch("abc")

	m.handleEscape()
	if m.settingsPage.Peek() {
		t.Fatal("设置页打开时 Esc 应先退出设置页")
	}
	if m.searchDraft.Peek() != "abc" {
		t.Fatal("退出设置页的同一次 Esc 不应连带清空搜索")
	}

	m.handleEscape()
	if m.searchDraft.Peek() != "" || m.searchApplied.Peek() != "" || tl.searchQ.Peek() != "" {
		t.Fatalf("Esc 未清空搜索: draft=%q applied=%q list=%q",
			m.searchDraft.Peek(), m.searchApplied.Peek(), tl.searchQ.Peek())
	}
}

// TestSortSelectLabelsFitWidth 校验各语言下排序下拉框的文案都能完整显示：
// 用 mygo 的字形测量算出最长选项宽度，加上按钮固定占用不应超过控件宽度。
func TestSortSelectLabelsFitWidth(t *testing.T) {
	for _, lang := range locales.Catalog.Languages() {
		t.Run(lang, func(t *testing.T) {
			i18n.SetLocaleFunc(func() string { return lang })
			t.Cleanup(func() { i18n.SetLocaleFunc(nil) })

			opts, byLabel := taskSortLabels()
			if want := len(api.AllTaskSorts()); len(opts) != want || len(byLabel) != want {
				t.Fatalf("排序选项数 %d/%d, want %d", len(opts), len(byLabel), want)
			}
			widest := float32(0)
			for _, opt := range opts {
				var w float32
				for _, g := range ui.Shape(opt, ui.Font{Size: sortSelectMeasureSize, Lang: lang}) {
					w = max(w, g.X+g.Advance)
				}
				if w <= 0 {
					t.Fatalf("无法测量排序文案 %q 的宽度", opt)
				}
				widest = max(widest, w)
			}
			width := sortSelectWidth()
			if got := widest + sortSelectChromeWidth + sortSelectSlack; got > width {
				t.Errorf("最长文案 %.1f + 控件占用 %d + 余量 %d = %.1f > 下拉框宽度 %.1f",
					widest, sortSelectChromeWidth, sortSelectSlack, got, width)
			}
			if width < sortSelectMinWidth || width > sortSelectMaxWidth {
				t.Errorf("下拉框宽度 %.1f 超出 [%d, %d]", width, sortSelectMinWidth, sortSelectMaxWidth)
			}
		})
	}
}

// TestToolbarSortSelectWidthByLocale 校验工具栏实际渲染的排序下拉框按当前
// 语言取到自适应宽度，并显示完整排序文案。
func TestToolbarSortSelectWidthByLocale(t *testing.T) {
	for _, lang := range locales.Catalog.Languages() {
		t.Run(lang, func(t *testing.T) {
			i18n.SetLocaleFunc(func() string { return lang })
			t.Cleanup(func() { i18n.SetLocaleFunc(nil) })

			m := newShellOnlyMainWindow(t)
			tt := ui.NewTester(func() { m.viewToolbar() }, 1200, 200)
			t.Cleanup(tt.Close)
			tt.Frame()

			want := sortSelectWidth()
			rect, ok := tt.Find(locales.SettingsLabelSort())
			if !ok {
				t.Fatal("工具栏缺少排序下拉框")
			}
			if rect.W != want {
				t.Errorf("排序下拉框渲染宽度 = %.1f, want %.1f", rect.W, want)
			}
			if !tt.HasExactText(sortLabel(api.SortCreatedDesc)) {
				t.Errorf("工具栏未显示完整排序文案 %q: texts = %q",
					sortLabel(api.SortCreatedDesc), tt.Texts())
			}
		})
	}
}
