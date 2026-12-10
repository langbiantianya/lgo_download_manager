// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2/data/binding"
	"fyne.io/fyne/v2/test"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/ilocale"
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

// waitIdle 等后台取数这一轮彻底结束——包括它在 Fyne 线程上的重绘。
// 此后读取控件状态不会与取数协程交叠。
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
	mu    sync.Mutex
	calls int
	tasks []*api.Task
}

func (c *countingService) List(api.StatusFilter, api.TaskSort) ([]*api.Task, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return append([]*api.Task(nil), c.tasks...), nil
}

func (c *countingService) listCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// TestTaskListEventsDoNotRelist 验证事件派发不会为每个事件重新调用
// svc.List：事件自带任务快照，就地打补丁即可；只有过滤条件变化或
// 集合变化（added/deleted）才重新取数。
func TestTaskListEventsDoNotRelist(t *testing.T) {
	test.NewApp()
	defer test.NewApp()

	dl := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusDownloading, TotalSize: 100, Downloaded: 10,
	}
	other := &api.Task{
		ID: "t2", URL: "https://example.com/b.bin", SavePath: "/tmp/b.bin",
		Status: api.StatusPaused,
	}

	svc := &countingService{tasks: []*api.Task{dl, other}}
	tl := newTaskList(svc, binding.NewString())
	_ = tl.container()

	// 首次渲染：空状态判断需要真实取数一次（并建立缓存）。取数在后台
	// 协程里跑，这里等它落地。
	tl.refresh()
	waitFor(t, "首次取数", func() bool { return svc.listCalls() >= 1 })
	waitIdle(t, tl)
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

	// 搜索条件变化：必须重新取数一次。
	tl.setSearch("a.bin")
	waitFor(t, "搜索后取数", func() bool { return svc.listCalls() == base+1 })
	waitIdle(t, tl)
	afterSearch := svc.listCalls()

	// 不匹配搜索条件的进度事件：就地丢弃,不重新取数。
	tl.onEvent(api.Event{Why: "progress", Task: other})
	time.Sleep(50 * time.Millisecond)
	if got := svc.listCalls(); got != afterSearch {
		t.Fatalf("不匹配搜索的进度事件产生了 %d 次额外的 List,期望 0 次", got-afterSearch)
	}

	// 集合变化：added / deleted 必须重新取数。
	tl.onEvent(api.Event{Why: "added", Task: other})
	waitFor(t, "added 后取数", func() bool { return svc.listCalls() == afterSearch+1 })
	waitIdle(t, tl)
	afterAdded := svc.listCalls()
	tl.onEvent(api.Event{Why: "deleted"})
	waitFor(t, "deleted 后取数", func() bool { return svc.listCalls() == afterAdded+1 })
	waitIdle(t, tl)
}

func TestTaskListBindRowRemovesStaleID(t *testing.T) {
	tl := &taskList{rowMap: map[string]*taskRow{}}
	row := &taskRow{}
	tl.bindRow(row, "old-task")
	tl.bindRow(row, "new-task")

	if _, ok := tl.rowMap["old-task"]; ok {
		t.Fatal("reused Fyne row retained stale task mapping")
	}
	if got := tl.rowMap["new-task"]; got != row {
		t.Fatalf("new task mapping=%p, want %p", got, row)
	}
	if got := tl.rowTask[row]; got != "new-task" {
		t.Fatalf("reverse row mapping=%q, want new-task", got)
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
	test.NewApp()
	defer test.NewApp()
	enableAsyncFetch(t)

	dl := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusDownloading, TotalSize: 100, Downloaded: 10,
	}
	svc := &gatedListService{first: make(chan struct{})}
	svc.setTasks(dl)
	tl := newTaskList(svc, binding.NewString())
	_ = tl.container()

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
// filtered() 会被 widget.List 的 Length()/UpdateItem() 在 Fyne 线程上
// 调用，而 svc.List 是一次最长 30s 的阻塞往返。旧实现在过滤条件变化时
// 直接在调用线程上取数：搜索框每敲一个字、每次切换筛选，界面就会卡到
// 数据回来为止。这里用永不返回的 List 锁住「必须立刻返回」。
func TestTaskListFilteredDoesNotBlockOnRPC(t *testing.T) {
	test.NewApp()
	defer test.NewApp()
	enableAsyncFetch(t)

	svc := &blockingListService{release: make(chan struct{})}
	tl := newTaskList(svc, binding.NewString())
	_ = tl.container()

	done := make(chan struct{})
	go func() {
		// 连续两次调用模拟 Length 与 UpdateItem：都必须立即返回。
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
	waitFor(t, "后台取数结束", func() bool {
		tl.cacheMu.Lock()
		defer tl.cacheMu.Unlock()
		return !tl.fetching
	})
}

// TestTaskListEmptyStateReflectsFilter 回归测试：搜索/筛选无结果时，
// 空状态必须说明「没有匹配的任务」，而不是「暂无任务」。
func TestTaskListEmptyStateReflectsFilter(t *testing.T) {
	test.NewApp()
	defer test.NewApp()

	svc := &countingService{tasks: []*api.Task{{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusDownloading,
	}}}
	tl := newTaskList(svc, binding.NewString())
	_ = tl.container()

	tl.refresh()
	waitFor(t, "首次取数", func() bool { return svc.listCalls() >= 1 })
	waitIdle(t, tl)
	if tl.emptyLabel.Visible() {
		t.Fatal("有任务时不应显示空状态")
	}

	tl.setSearch("no-such-file")
	waitIdle(t, tl)
	if !tl.emptyLabel.Visible() {
		t.Fatal("搜索无结果时应显示空状态")
	}
	if got, want := tl.emptyLabel.Text, ilocale.T("taskList.emptyFiltered"); got != want {
		t.Fatalf("空状态文案 = %q, want %q", got, want)
	}
}
