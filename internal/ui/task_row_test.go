// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"sync"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"lgo_download_manager/internal/api"
)

// rowActionSvc 记录任务行上触发过的动作调用。其余 rpc.Client 方法由
// nopClient 提供。
type rowActionSvc struct {
	nopClient
	mu      sync.Mutex
	deleted []string
}

func (s *rowActionSvc) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleted = append(s.deleted, id)
	return nil
}

func (s *rowActionSvc) deleteCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.deleted...)
}

// stubConfirm 替换掉确认对话框:confirmed 决定是否执行回调,模拟用户
// 点「删除」还是点「取消」。
func stubConfirm(t *testing.T, confirmed bool, shown *bool) {
	t.Helper()
	orig := showConfirmDialog
	showConfirmDialog = func(parent fyne.Window, title, message, confirmText string, onConfirm func()) {
		if shown != nil {
			*shown = true
		}
		if confirmed && onConfirm != nil {
			onConfirm()
		}
	}
	t.Cleanup(func() { showConfirmDialog = orig })
}

// TestDelete_AsksBeforeRemoving 回归测试。
//
// 删除任务会连同已下载的 .part 数据一起删掉(scheduler.Delete →
// removeTaskData),之前点一下删除按钮就直接删,零确认——手滑一下,
// 几个 GB 的进度就没了。这里锁定:点删除只弹确认框,真正删除必须等
// 用户点头。
func TestDelete_AsksBeforeRemoving(t *testing.T) {
	test.NewApp()
	defer test.NewApp()

	old := globalWin
	defer func() { globalWin = old }()
	w := test.NewWindow(widget.NewLabel("main"))
	globalWin = w
	defer w.Close()

	svc := &rowActionSvc{}
	tk := &api.Task{ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin"}
	row := newTaskRow(tk)
	row.bind(tk, svc)

	// 用户还没确认:不许删。
	shown := false
	stubConfirm(t, false, &shown)
	row.cancelBtn.OnTapped()
	if !shown {
		t.Fatal("no confirmation dialog was shown before deleting")
	}
	if got := svc.deleteCalls(); len(got) != 0 {
		t.Fatalf("task deleted without confirmation: %v", got)
	}

	// 用户确认了:这时才删。
	stubConfirm(t, true, nil)
	row.cancelBtn.OnTapped()
	got := svc.deleteCalls()
	if len(got) != 1 || got[0] != "t1" {
		t.Fatalf("delete calls = %v, want [t1]", got)
	}
}

// TestDelete_CancelKeepsTask 确认框点「取消」时任务必须还在。
func TestDelete_CancelKeepsTask(t *testing.T) {
	test.NewApp()
	defer test.NewApp()

	old := globalWin
	defer func() { globalWin = old }()
	w := test.NewWindow(widget.NewLabel("main"))
	globalWin = w
	defer w.Close()

	svc := &rowActionSvc{}
	tk := &api.Task{ID: "t2", URL: "https://example.com/b.bin", SavePath: "/tmp/b.bin"}
	row := newTaskRow(tk)
	row.bind(tk, svc)

	shown := false
	stubConfirm(t, false, &shown)
	row.cancelBtn.OnTapped()
	if !shown {
		t.Fatal("no confirmation dialog was shown")
	}
	if got := svc.deleteCalls(); len(got) != 0 {
		t.Fatalf("task deleted after cancelling the dialog: %v", got)
	}
}

// TestTaskRowOnProgressAcceptsZeroSpeed 验证进度事件上报 0 速度时，
// 界面不再保留上一次的旧速度读数。
func TestTaskRowOnProgressAcceptsZeroSpeed(t *testing.T) {
	test.NewApp()
	defer test.NewApp()

	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusDownloading, TotalSize: 100, Downloaded: 10,
	}
	row := newTaskRow(task)
	row.bind(task, nopClient{})
	row.curSpeed = 12345
	row.onProgress(api.Event{
		Why:      "progress",
		Task:     task,
		SpeedBPS: 0,
	})
	if row.curSpeed != 0 {
		t.Fatalf("curSpeed=%v, want 0", row.curSpeed)
	}
}

// TestShowConfirm_NoWindowDoesNothing 防御:没有窗口可挂时不能 panic,
// 也不能执行确认动作——「没法问」的时候直接动手比悄悄删掉任务更糟。
func TestShowConfirm_NoWindowDoesNothing(t *testing.T) {
	test.NewApp()
	defer test.NewApp()

	old := globalWin
	defer func() { globalWin = old }()
	globalWin = nil

	called := false
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("showConfirm without any window panicked: %v", r)
		}
	}()
	showConfirm(nil, "title", "message", "ok", func() { called = true })
	if called {
		t.Error("onConfirm ran although no dialog could be shown")
	}
}

// preparingService 统计 IsPreparing 的调用次数。
type preparingService struct {
	nopClient
	mu    sync.Mutex
	calls int
}

func (s *preparingService) IsPreparing(string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return true
}

func (s *preparingService) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// TestTaskRowCachesIsPreparing 回归测试。
//
// effectiveStatus 在每次 refresh 里都会问一次 IsPreparing，而它是一次
// 阻塞 RPC、refresh 又跑在渲染路径上。等待中的任务一多，界面就会为了
// 同一个判定反复往返。缓存窗口内只许问一次。
func TestTaskRowCachesIsPreparing(t *testing.T) {
	test.NewApp()
	defer test.NewApp()

	svc := &preparingService{}
	tk := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusPending,
	}
	row := newTaskRow(tk)
	row.bind(tk, svc)
	for i := 0; i < 5; i++ {
		row.refresh()
	}
	if got := svc.callCount(); got != 1 {
		t.Fatalf("IsPreparing 调用 = %d 次, want 1（缓存窗口内不应重复询问）", got)
	}
}

// preparingByID 让 IsPreparing 按任务 ID 返回不同结果。
type preparingByID struct {
	nopClient
	ids map[string]bool
}

func (s *preparingByID) IsPreparing(id string) bool { return s.ids[id] }

// TestTaskRowPreparingCacheFollowsTaskID 回归测试。
//
// 「准备中」缓存挂在行控件上，而 Fyne 会把滚出视口的行复用给别的任务。
// 缓存必须带上任务 ID，否则新任务会继承上一个任务的判定，最多错 500ms。
func TestTaskRowPreparingCacheFollowsTaskID(t *testing.T) {
	test.NewApp()
	defer test.NewApp()

	svc := &preparingByID{ids: map[string]bool{"a": true}}
	a := &api.Task{ID: "a", URL: "https://e/a", SavePath: "/tmp/a", Status: api.StatusPending}
	b := &api.Task{ID: "b", URL: "https://e/b", SavePath: "/tmp/b", Status: api.StatusPending}

	row := newTaskRow(a)
	row.bind(a, svc)
	if !row.st.preparing {
		t.Fatal("任务 a 已预留 slot，应显示「准备中」")
	}

	// 同一行被复用给任务 b（不在准备中）：不能沿用 a 的缓存。
	row.bind(b, svc)
	if row.st.preparing {
		t.Fatal("行复用后仍显示上一个任务的「准备中」")
	}
}
