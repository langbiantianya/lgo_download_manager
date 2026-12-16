// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"lgo_download_manager/internal/bittorrent"
	"lgo_download_manager/internal/engine"
	"lgo_download_manager/internal/store"
)

// TestTotalDownloadBPSSumsRunningJobs 验证全局下载速度是各运行任务最近
// 进度快照的合计，没有速度或为 nil 的槽位不干扰结果。
func TestTotalDownloadBPSSumsRunningJobs(t *testing.T) {
	s := &Scheduler{jobs: map[string]*runningJob{
		"a":    {lastSnapshot: engine.Progress{SpeedBPS: 100}},
		"b":    {lastSnapshot: engine.Progress{SpeedBPS: 150}},
		"idle": {},
		"nil":  nil,
	}}
	if got := s.totalDownloadBPS(); got != 250 {
		t.Fatalf("totalDownloadBPS() = %v, want 250", got)
	}
}

// TestTotalUploadBPSHandlesEmptyAndZeroValue 验证上传汇总在空表与零值
// 句柄下安全返回 0（不会去碰未初始化的种子对象）。
func TestTotalUploadBPSHandlesEmptyAndZeroValue(t *testing.T) {
	if got := (&Scheduler{}).totalUploadBPS(); got != 0 {
		t.Fatalf("空 btTasks 的 totalUploadBPS() = %v, want 0", got)
	}
	s := &Scheduler{btTasks: map[string]*bittorrent.Handle{
		"zero": {},
		"nil":  nil,
	}}
	if got := s.totalUploadBPS(); got != 0 {
		t.Fatalf("零值句柄的 totalUploadBPS() = %v, want 0", got)
	}
}

// TestPublishTrafficSpeedEmitsSpeedEvent 验证会向订阅者推送 why="speed"
// 的全局速度事件，Task 为 nil，上下行分别落在 SpeedBPS/UploadBPS。
func TestPublishTrafficSpeedEmitsSpeedEvent(t *testing.T) {
	s := &Scheduler{jobs: map[string]*runningJob{
		"a": {lastSnapshot: engine.Progress{SpeedBPS: 2048}},
	}}
	ch, unsub := s.Subscribe()
	defer unsub()

	s.publishTrafficSpeed()

	select {
	case ev := <-ch:
		if ev.Why != "speed" || ev.Task != nil || ev.SpeedBPS != 2048 || ev.UploadBPS != 0 {
			t.Fatalf("速度事件不对: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("没有收到全局速度事件")
	}
}

// TestPublishTrafficSpeedSkipsWithoutSubscribers 验证没有订阅者时不往
// 通道写入，避免后台空跑。
func TestPublishTrafficSpeedSkipsWithoutSubscribers(t *testing.T) {
	s := &Scheduler{jobs: map[string]*runningJob{
		"a": {lastSnapshot: engine.Progress{SpeedBPS: 2048}},
	}}
	// 没有订阅者时调用不应阻塞也不应留下任何状态。
	s.publishTrafficSpeed()
	if len(s.subs) != 0 {
		t.Fatalf("未订阅时不应创建订阅者，现有 %d 个", len(s.subs))
	}
}

// TestRunPublishesTrafficSpeed 验证 Run 的周期循环会真正把速度事件推给
// 订阅者（而不只是 publishTrafficSpeed 单独可用）。
func TestRunPublishesTrafficSpeed(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "traffic.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	s := New(st)
	s.jobs["a"] = &runningJob{lastSnapshot: engine.Progress{SpeedBPS: 1024}}
	ch, unsub := s.Subscribe()
	defer unsub()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	select {
	case ev := <-ch:
		if ev.Why != "speed" || ev.SpeedBPS != 1024 || ev.Task != nil {
			t.Fatalf("Run 推送的速度事件不对: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run 没有按周期推送全局速度事件")
	}
}
