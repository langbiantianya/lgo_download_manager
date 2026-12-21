// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

// 本文件验证任务列表的状态面：items / showEmpty / emptyText / 表头信号、
// 缓存与单飞取数、事件派发。mygo 版没有可探查的 widget.List，所以原先
// 针对 Length/UpdateItem 的断言改为断言 items 信号与 List 调用次数。
//
// 相对 Fyne 版删除的断言：
//   - bindRow/rowTask 的「行复用后清掉旧 ID 映射」：新实现没有可复用绑定的
//     控件，行状态容器按任务 ID 缓存在 rowMap 里，改为验证 rowFor/rowOf 的
//     复用语义（见 TestTaskListRowMapKeyedByTaskID）。
//   - emptyLabel.Visible() /*widget.Label.Text：改为断言 showEmpty /
//     emptyText 信号。

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// 测试默认走同步取数，理由见 syncListFetch 的注释。需要验证异步行为
// 的用例用 enableAsyncFetch 显式打开。
func init() { syncListFetch = true }

// enableAsyncFetch 打开后台取数，并在用例结束时恢复测试默认值。
func enableAsyncFetch(t *testing.T) {
	t.Helper()
	old := syncListFetch
	syncListFetch = false
	t.Cleanup(func() { syncListFetch = old })
}

// waitFor 轮询 cond 直到成立或超时。取数已改为后台协程，涉及列表内容的
// 断言必须等异步结果落地，不能假设 refresh() 返回时就已完成。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

// waitIdle 等后台取数这一轮彻底结束。
func waitIdle(t *testing.T, tl *taskList) {
	t.Helper()
	waitFor(t, "后台取数完成", func() bool {
		tl.cacheMu.Lock()
		defer tl.cacheMu.Unlock()
		return !tl.fetching
	})
}

// countingService 记录 List 调用次数——列表的过滤结果必须有缓存，
// 否则每个事件、每个可见行都会产生一次阻塞的 List 往返。
// 其余 rpc.Client 方法由 nopClient 提供。
type countingService struct {
	nopClient
	mu       sync.Mutex
	calls    int
	lastSort api.TaskSort
	tasks    []*api.Task
}

func (c *countingService) List(_ api.StatusFilter, sort api.TaskSort) ([]*api.Task, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	c.lastSort = sort
	return append([]*api.Task(nil), c.tasks...), nil
}

func (c *countingService) sortUsed() api.TaskSort {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSort
}

func (c *countingService) listCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (c *countingService) setTasks(tasks ...*api.Task) {
	c.mu.Lock()
	c.tasks = tasks
	c.mu.Unlock()
}

// TestTaskListEventsDoNotRelist 验证事件派发不会为每个事件重新调用
// svc.List：事件自带任务快照，就地打补丁即可；只有过滤条件变化或
// 集合变化（added/deleted）才重新取数。
func TestTaskListEventsDoNotRelist(t *testing.T) {
	dl := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusDownloading, TotalSize: 100, Downloaded: 10,
	}
	other := &api.Task{
		ID: "t2", URL: "https://example.com/b.bin", SavePath: "/tmp/b.bin",
		Status: api.StatusPaused,
	}

	svc := &countingService{tasks: []*api.Task{dl, other}}
	tl := newTaskList(svc, ui.NewSignal(""))

	// 首次刷新：建立过滤结果缓存。
	tl.refresh()
	if base := svc.listCalls(); base != 1 {
		t.Fatalf("首次取数 = %d 次, want 1", base)
	}
	if got := len(tl.items.Peek()); got != 2 {
		t.Fatalf("首次发布的条目数 = %d, want 2", got)
	}
	base := svc.listCalls()

	// 进度事件：只就地更新对应行。
	tl.onEvent(api.Event{Why: "progress", Task: dl, SpeedBPS: 1024})
	// 状态事件（「全部」筛选下集合不变）：同样只打补丁。
	paused := *dl
	paused.Status = api.StatusPaused
	tl.onEvent(api.Event{Why: "paused", Task: &paused})
	// 给可能的多余取数留出观察窗口。
	time.Sleep(50 * time.Millisecond)
	if got := svc.listCalls(); got != base {
		t.Fatalf("progress/状态事件产生了 %d 次额外的 List,期望 0 次", got-base)
	}

	// 搜索条件变化：必须重新取数一次，并只发布匹配的条目。
	tl.setSearch("a.bin")
	if got := svc.listCalls(); got != base+1 {
		t.Fatalf("搜索后 List 调用 = %d 次, want %d", got, base+1)
	}
	if got := len(tl.items.Peek()); got != 1 {
		t.Fatalf("搜索后条目数 = %d, want 1", got)
	}
	afterSearch := svc.listCalls()

	// 不匹配搜索条件的进度事件：就地丢弃,不重新取数。
	tl.onEvent(api.Event{Why: "progress", Task: other})
	time.Sleep(50 * time.Millisecond)
	if got := svc.listCalls(); got != afterSearch {
		t.Fatalf("不匹配搜索的进度事件产生了 %d 次额外的 List,期望 0 次", got-afterSearch)
	}

	// 集合变化：added / deleted 必须重新取数。
	tl.onEvent(api.Event{Why: "added", Task: other})
	if got := svc.listCalls(); got != afterSearch+1 {
		t.Fatalf("added 后 List 调用 = %d 次, want %d", got, afterSearch+1)
	}
	afterAdded := svc.listCalls()
	tl.onEvent(api.Event{Why: "deleted"})
	if got := svc.listCalls(); got != afterAdded+1 {
		t.Fatalf("deleted 后 List 调用 = %d 次, want %d", got, afterAdded+1)
	}
}

// TestTaskListStatusChangeUnderFilterRefetches 状态筛选下，任务状态变化可能
// 让它进出集合，且排序位置由后端决定：必须重新取数，UI 不自己复制那份映射。
func TestTaskListStatusChangeUnderFilterRefetches(t *testing.T) {
	dl := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusDownloading,
	}
	svc := &countingService{tasks: []*api.Task{dl}}
	filter := ui.NewSignal(string(api.FilterDownloading))
	tl := newTaskList(svc, filter)

	tl.refresh()
	base := svc.listCalls()
	if base != 1 {
		t.Fatalf("首次取数 = %d 次, want 1", base)
	}

	failed := *dl
	failed.Status = api.StatusFailed
	svc.setTasks(&failed)
	tl.onEvent(api.Event{Why: "failed", Task: &failed})

	if got := svc.listCalls(); got != base+1 {
		t.Fatalf("状态筛选下状态变化后 List 调用 = %d 次, want %d（应重新确认集合）", got, base+1)
	}
	if got := len(tl.items.Peek()); got != 1 {
		t.Fatalf("重新取数后条目数 = %d, want 1", got)
	}
	if got := tl.items.Peek()[0].Status; got != api.StatusFailed {
		t.Fatalf("条目状态 = %v, want %v", got, api.StatusFailed)
	}
}

// TestTaskListSeedingEventRefetches 校验做种集合变化事件（任务开始做种
// 或分享率达标停止做种）会让按「做种中」等状态筛选的列表重新取数，使
// 任务进入/退出对应集合。
func TestTaskListSeedingEventRefetches(t *testing.T) {
	seed := &api.Task{
		ID: "seed-1", URL: "https://example.com/seed.iso", SavePath: "/tmp/seed.iso",
		Status: api.StatusSeeding,
	}
	svc := &countingService{tasks: []*api.Task{seed}}
	tl := newTaskList(svc, ui.NewSignal(string(api.FilterSeeding)))

	tl.refresh()
	base := svc.listCalls()
	if base != 1 {
		t.Fatalf("首次取数 = %d 次, want 1", base)
	}
	if got := len(tl.items.Peek()); got != 1 {
		t.Fatalf("做种中列表条目数 = %d, want 1", got)
	}

	// 分享率达标：任务退出做种集合。
	svc.setTasks()
	tl.onEvent(api.Event{Why: "seeding"})
	if got := svc.listCalls(); got != base+1 {
		t.Fatalf("seeding 事件后 List 调用 = %d 次, want %d", got, base+1)
	}
	if got := len(tl.items.Peek()); got != 0 {
		t.Fatalf("退出做种后条目数 = %d, want 0", got)
	}
}

// TestTaskListRowMapKeyedByTaskID 验证行状态容器按任务 ID 复用，且不会
// 被复用给别的任务（Fyne 版的 bindRow 反向映射在这里没有对应物）。
func TestTaskListRowMapKeyedByTaskID(t *testing.T) {
	tl := newTaskList(nopClient{}, ui.NewSignal(""))
	a := &api.Task{ID: "a", URL: "https://e/a", SavePath: "/tmp/a"}
	b := &api.Task{ID: "b", URL: "https://e/b", SavePath: "/tmp/b"}

	ra := tl.rowFor(a)
	rb := tl.rowFor(b)
	if ra == rb {
		t.Fatal("不同任务复用了同一个行状态容器")
	}
	if got := tl.rowFor(a); got != ra {
		t.Fatal("同一任务没有复用已建立的行状态容器")
	}
	if got, ok := tl.rowOf("a"); !ok || got != ra {
		t.Fatalf("rowOf(a) = %v, %v; want %v, true", got, ok, ra)
	}
	if got, ok := tl.rowOf("missing"); ok || got != nil {
		t.Fatalf("rowOf(missing) = %v, %v; want nil, false", got, ok)
	}
	// 每个 ID 仍然只映射到自己那一行。
	if tl.rowMap["a"] != ra || tl.rowMap["b"] != rb {
		t.Fatal("rowMap 的 ID 映射被改写")
	}
}

// gatedListService 让第一次 List 阻塞到 first 被关闭，并在调用开始时
// 快照当时的任务列表——用来模拟「取数在飞，后端数据已经变了」。
type gatedListService struct {
	nopClient
	first chan struct{}
	mu    sync.Mutex
	calls int
	tasks []*api.Task
}

func (s *gatedListService) List(api.StatusFilter, api.TaskSort) ([]*api.Task, error) {
	s.mu.Lock()
	s.calls++
	first := s.calls == 1
	tasks := append([]*api.Task(nil), s.tasks...)
	s.mu.Unlock()
	if first {
		<-s.first
	}
	return tasks, nil
}

func (s *gatedListService) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// setTasks 更新后端数据（模拟业务进程里的真实状态）。
func (s *gatedListService) setTasks(tasks ...*api.Task) {
	s.mu.Lock()
	s.tasks = tasks
	s.mu.Unlock()
}

// TestTaskListKeepsStatusEventDuringRefresh 回归测试。
//
// 后台取数开始后、结果返回前，任务状态可能已经变了（事件先到）。若把
// 飞行中的旧快照直接写回缓存，界面就会把「已完成」倒退回「下载中」，
// 直到下一个事件才修正。这里锁定：旧结果必须作废并重取。
func TestTaskListKeepsStatusEventDuringRefresh(t *testing.T) {
	enableAsyncFetch(t)

	dl := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusDownloading, TotalSize: 100, Downloaded: 10,
	}
	svc := &gatedListService{first: make(chan struct{})}
	svc.setTasks(dl)
	tl := newTaskList(svc, ui.NewSignal(""))

	tl.refresh() // 第一次取数被挡住
	waitFor(t, "开始取数", func() bool { return svc.callCount() >= 1 })

	// 取数还没回来时状态变成「已完成」，后端数据也同步更新。
	finished := *dl
	finished.Status = api.StatusCompleted
	finished.Downloaded = 100
	svc.setTasks(&finished)
	tl.onEvent(api.Event{Why: "completed", Task: &finished})

	close(svc.first)

	waitFor(t, "缓存保留最新状态", func() bool {
		tl.cacheMu.Lock()
		defer tl.cacheMu.Unlock()
		return len(tl.cache) == 1 && tl.cache[0].Status == api.StatusCompleted
	})
	waitIdle(t, tl)
	if got := svc.callCount(); got < 2 {
		t.Fatalf("过期结果作废后应重取一次，实际 List 调用 = %d 次", got)
	}
}

// blockingListService 的 List 会一直阻塞到 release 被关闭，用来证明
// filtered() 不在调用线程上等待 RPC 往返。
type blockingListService struct {
	nopClient
	release chan struct{}
	calls   atomic.Int32
}

func (s *blockingListService) List(api.StatusFilter, api.TaskSort) ([]*api.Task, error) {
	s.calls.Add(1)
	<-s.release
	return nil, nil
}

// TestTaskListFilteredDoesNotBlockOnRPC 回归测试。
//
// filtered() 会在 UI 的渲染路径上被调用，而 svc.List 是一次最长 30s 的
// 阻塞往返。旧实现在过滤条件变化时直接在调用线程上取数：搜索框每敲一个
// 字、每次切换筛选，界面就会卡到数据回来为止。这里用永不返回的 List
// 锁住「必须立刻返回」。
func TestTaskListFilteredDoesNotBlockOnRPC(t *testing.T) {
	enableAsyncFetch(t)

	svc := &blockingListService{release: make(chan struct{})}
	tl := newTaskList(svc, ui.NewSignal(""))

	done := make(chan struct{})
	go func() {
		// 连续两次调用模拟同一个过滤键被读多次：都必须立即返回。
		tl.filtered()
		tl.filtered()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		close(svc.release)
		t.Fatal("filtered() 阻塞在 RPC 上，UI 线程会被卡住")
	}

	waitFor(t, "后台开始取数", func() bool { return svc.calls.Load() >= 1 })
	if got := svc.calls.Load(); got != 1 {
		t.Errorf("后台取数次数 = %d, want 1（重复调用应合并）", got)
	}
	close(svc.release)
	waitIdle(t, tl)
}

// TestTaskListLoadingStateWhileFetching 校验切换筛选/搜索后取数未返回时
// 显示加载态（而不是空白或误显示空状态），结果回来/失败后隐藏。
func TestTaskListLoadingStateWhileFetching(t *testing.T) {
	enableAsyncFetch(t)
	setTestLocale(t, "en")

	svc := &blockingListService{release: make(chan struct{})}
	tl := newTaskList(svc, ui.NewSignal(""))
	tl.refresh()
	if !tl.showLoading.Peek() {
		t.Fatal("取数未返回时应显示加载态")
	}
	if tl.showEmpty.Peek() {
		t.Fatal("取数未返回时不应显示空状态")
	}
	tt := ui.NewTester(func() { tl.view() }, 800, 500)
	tt.Frame()
	if !tt.HasText(locales.TaskListLoading()) {
		t.Fatalf("加载态没有渲染加载文案; texts = %q", tt.Texts())
	}

	close(svc.release)
	waitIdle(t, tl)
	waitFor(t, "加载态隐藏", func() bool { return !tl.showLoading.Peek() })
}

// TestTaskListEmptyStateReflectsFilter 回归测试：搜索/筛选无结果时，
// 空状态必须说明「没有匹配的任务」，而不是「暂无任务」。
func TestTaskListEmptyStateReflectsFilter(t *testing.T) {
	svc := &countingService{tasks: []*api.Task{{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusDownloading,
	}}}
	tl := newTaskList(svc, ui.NewSignal(""))

	tl.refresh()
	if tl.showEmpty.Peek() {
		t.Fatal("有任务时不应显示空状态")
	}

	tl.setSearch("no-such-file")
	if !tl.showEmpty.Peek() {
		t.Fatal("搜索无结果时应显示空状态")
	}
	if got, want := tl.emptyText.Peek(), locales.TaskListEmptyFiltered(); got != want {
		t.Fatalf("空状态文案 = %q, want %q", got, want)
	}

	// 状态筛选下无结果：同样是「没有匹配的任务」。
	filtered := newTaskList(&countingService{}, ui.NewSignal(string(api.FilterPaused)))
	filtered.refresh()
	if !filtered.showEmpty.Peek() {
		t.Fatal("筛选无结果时应显示空状态")
	}
	if got, want := filtered.emptyText.Peek(), locales.TaskListEmptyFiltered(); got != want {
		t.Fatalf("筛选空状态文案 = %q, want %q", got, want)
	}

	// 「全部」筛选下无结果：才是真正的「暂无任务」。
	all := newTaskList(&countingService{}, ui.NewSignal(string(api.FilterAll)))
	all.refresh()
	if got, want := all.emptyText.Peek(), locales.TaskListEmpty(); got != want {
		t.Fatalf("全部筛选空状态文案 = %q, want %q", got, want)
	}
}

// TestTaskListApplyLanguageUpdatesSignals 语言切换后表头与空状态文案跟着变，
// 不需要重建视图。
func TestTaskListApplyLanguageUpdatesSignals(t *testing.T) {
	tl := newTaskList(&countingService{}, ui.NewSignal(""))
	setTestLocale(t, "en")
	tl.applyLanguage()
	if got, want := tl.headerName.Peek(), locales.TaskListHeaderName(); got != want {
		t.Fatalf("表头文案 = %q, want %q", got, want)
	}
	if got := tl.headerName.Peek(); got != "Task" {
		t.Fatalf("英文表头文案 = %q, want %q", got, "Task")
	}
	if got := tl.headerPriority.Peek(); got != "Priority" {
		t.Fatalf("英文优先级表头文案 = %q, want %q", got, "Priority")
	}
	if got, want := tl.emptyText.Peek(), locales.TaskListEmpty(); got != want {
		t.Fatalf("空状态文案 = %q, want %q", got, want)
	}

	setTestLocale(t, "zh-Hans")
	tl.applyLanguage()
	if got := tl.headerName.Peek(); got != "任务" {
		t.Fatalf("切换回中文后表头文案 = %q, want %q", got, "任务")
	}
	if got := tl.headerPriority.Peek(); got != "优先级" {
		t.Fatalf("切换回中文后优先级表头文案 = %q, want %q", got, "优先级")
	}
}

// TestTaskListOptimisticStatusClearedByEvent 验证列表层的乐观状态生命周期：
// setOptimistic 立即改渲染，匹配的真实状态事件到达后清掉覆盖，不影响后续。
func TestTaskListOptimisticStatusClearedByEvent(t *testing.T) {
	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusPaused,
	}
	tl := newTaskList(&countingService{tasks: []*api.Task{task}}, ui.NewSignal(""))
	row := tl.rowFor(task)

	tl.setOptimistic("t1", api.StatusDownloading)
	if got, want := row.status.Peek(), locales.TaskRowStatusDownloading(); got != want {
		t.Fatalf("乐观状态文案 = %q, want %q", got, want)
	}
	if !row.showPause.Peek() {
		t.Fatal("乐观的下载中应显示暂停按钮")
	}

	// 真实事件与乐观值一致：覆盖必须清掉，避免永远停留在乐观态。
	running := *task
	running.Status = api.StatusDownloading
	tl.onEvent(api.Event{Why: "status", Task: &running})
	if row.optimisticStatus != nil {
		t.Fatalf("匹配事件到达后仍保留乐观覆盖: %v", *row.optimisticStatus)
	}
	if got, want := row.status.Peek(), locales.TaskRowStatusDownloading(); got != want {
		t.Fatalf("清掉覆盖后状态 = %q, want %q", got, want)
	}
}

// failingListService 的 List 按 err 返回失败或成功结果。
type failingListService struct {
	nopClient
	mu    sync.Mutex
	err   error
	tasks []*api.Task
}

func (s *failingListService) List(api.StatusFilter, api.TaskSort) ([]*api.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	return append([]*api.Task(nil), s.tasks...), nil
}

func (s *failingListService) setErr(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

// TestTaskListLoadErrorIsNotShownAsEmpty 取数失败必须显示错误条与重试入口，
// 不能伪装成「暂无任务」；重试成功后恢复正常。
func TestTaskListLoadErrorIsNotShownAsEmpty(t *testing.T) {
	svc := &failingListService{err: errors.New("engine unavailable")}
	tl := newTaskList(svc, ui.NewSignal(""))

	tl.refresh()
	if !tl.showLoadError.Peek() {
		t.Fatal("取数失败时应显示错误条")
	}
	if tl.showEmpty.Peek() {
		t.Fatal("取数失败时不应显示空状态")
	}
	if got, want := tl.loadErrorText.Peek(), locales.TaskListLoadError("engine unavailable"); got != want {
		t.Fatalf("错误条文案 = %q, want %q", got, want)
	}

	// 引擎恢复后点重试：错误条消失，正常显示空状态。
	svc.setErr(nil)
	tl.retry()
	if tl.showLoadError.Peek() {
		t.Fatal("重试成功后错误条应消失")
	}
	if !tl.showEmpty.Peek() {
		t.Fatal("重试成功且无任务时应显示空状态")
	}
}

// TestTaskListHeaderSortToggles 校验点击名称表头在正倒序间切换排序：
// 排序写入设置、触发持久化回调并重新取数。
func TestTaskListHeaderSortToggles(t *testing.T) {
	old := GlobalSettings
	t.Cleanup(func() { GlobalSettings = old })
	GlobalSettings.TaskSort = api.SortCreatedDesc

	svc := &countingService{}
	tl := newTaskList(svc, ui.NewSignal(""))
	var persisted api.TaskSort
	tl.onSortChange = func(sort api.TaskSort) { persisted = sort }

	tl.toggleSort(tl.headerNameSort())
	if GlobalSettings.TaskSort != api.SortNameAsc || persisted != api.SortNameAsc {
		t.Fatalf("名称表头首次点击: settings=%q persisted=%q, want name_asc", GlobalSettings.TaskSort, persisted)
	}
	if got := svc.sortUsed(); got != api.SortNameAsc {
		t.Fatalf("重新取数使用的排序 = %q, want name_asc", got)
	}
	tl.toggleSort(tl.headerNameSort())
	if GlobalSettings.TaskSort != api.SortNameDesc {
		t.Fatalf("名称表头再次点击 = %q, want name_desc", GlobalSettings.TaskSort)
	}

}
