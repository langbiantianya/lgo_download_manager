// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"path/filepath"
	"reflect"
	"testing"

	"golang.org/x/time/rate"

	"lgo_download_manager/internal/adaptive"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

func TestSchedulerTaskLimitAddAndEdit(t *testing.T) {
	st := openScheduleTestStore(t)
	sc := New(st)

	tk, err := sc.Add(AddTaskInput{
		URL: "https://example.com/l.bin", SavePath: filepath.Join(t.TempDir(), "l.bin"),
		Protocol: protocol.ProtoHTTPS, ChunkCount: 2,
		DownloadLimitKiB: 128, UploadLimitKiB: 64,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DownloadLimitKiB != 128 || got.UploadLimitKiB != 64 {
		t.Fatalf("limits after Add = %d/%d, want 128/64", got.DownloadLimitKiB, got.UploadLimitKiB)
	}

	if err := sc.EditTask(tk.ID, EditTaskInput{
		SavePath: tk.SavePath, ChunkCount: 2,
		DownloadLimitKiB: 0, UploadLimitKiB: -5,
	}); err != nil {
		t.Fatalf("EditTask limits: %v", err)
	}
	got, _ = st.GetTask(tk.ID)
	if got.DownloadLimitKiB != 0 || got.UploadLimitKiB != 0 {
		t.Fatalf("normalized limits = %d/%d, want 0/0", got.DownloadLimitKiB, got.UploadLimitKiB)
	}

	// 超上限夹到 maxTaskLimitKiB。
	big := maxTaskLimitKiB + 100
	if err := sc.EditTask(tk.ID, EditTaskInput{
		SavePath: tk.SavePath, ChunkCount: 2,
		DownloadLimitKiB: big, UploadLimitKiB: 32,
	}); err != nil {
		t.Fatalf("EditTask big limit: %v", err)
	}
	got, _ = st.GetTask(tk.ID)
	if got.DownloadLimitKiB != maxTaskLimitKiB || got.UploadLimitKiB != 32 {
		t.Fatalf("clamped limits = %d/%d, want %d/32", got.DownloadLimitKiB, got.UploadLimitKiB, maxTaskLimitKiB)
	}
}

func TestTaskLimiterAndRebalanceRespectTaskLimit(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	sc.SetBandwidthConfig(adaptive.BandwidthConfig{
		Enabled:          true,
		DownloadLimitKiB: 0,
		BTDownloadWeight: 2,
		BTUploadWeight:   1,
		MaxConcurrency:   4,
	})
	if got := sc.newTaskLimiter(32).Limit(); got != rate.Limit(32*1024) {
		t.Fatalf("newTaskLimiter(32) = %v, want 32KiB（全局不限速时只受单任务限速）", got)
	}
	if got := sc.newTaskLimiter(0).Limit(); got != rate.Inf {
		t.Fatalf("newTaskLimiter(0) with unlimited global = %v, want Inf", got)
	}
	// 全局不限速时：单任务限速独立生效，未设置的任务保持不限速。
	l1 := rate.NewLimiter(rate.Inf, 1)
	l2 := rate.NewLimiter(rate.Inf, 1)
	sc.mu.Lock()
	sc.jobs = map[string]*runningJob{
		"capped": {task: &store.Task{ID: "capped", TotalSize: 10000, DownloadLimitKiB: 10}, limiter: l1},
		"free":   {task: &store.Task{ID: "free", TotalSize: 10000}, limiter: l2},
	}
	sc.mu.Unlock()
	sc.rebalanceBandwidth()
	if got := l1.Limit(); got != rate.Limit(10*1024) {
		t.Fatalf("capped task limiter = %v, want 10KiB", got)
	}
	if got := l2.Limit(); got != rate.Inf {
		t.Fatalf("uncapped task limiter = %v, want Inf", got)
	}

	// 全局限速与单任务限速同时存在：取更严格的那个，总和不超过全局。
	// 关闭自适应加权让两份配额按等权分配，便于精确断言。
	sc.SetBandwidthConfig(adaptive.BandwidthConfig{
		Enabled:          false,
		DownloadLimitKiB: 100,
		BTDownloadWeight: 2,
		BTUploadWeight:   1,
		MaxConcurrency:   4,
	})
	sc.rebalanceBandwidth()
	const target = int64(100 * 1024)
	if got := l1.Limit(); got != rate.Limit(10*1024) {
		t.Fatalf("capped task under global limit = %v, want 10KiB", got)
	}
	if got := l2.Limit(); got != rate.Limit(50*1024) {
		t.Fatalf("uncapped task share = %v, want 50KiB", got)
	}
	if int64(l1.Limit())+int64(l2.Limit())+sc.broker.Current().BTDownloadBPS > target {
		t.Fatalf("allocations exceed global target %d", target)
	}

	// 单任务限速大于全局份额时，全局份额优先（更严格）。
	sc.mu.Lock()
	sc.jobs = map[string]*runningJob{
		"capped": {task: &store.Task{ID: "capped", TotalSize: 10000, DownloadLimitKiB: 500}, limiter: l1},
	}
	sc.mu.Unlock()
	sc.rebalanceBandwidth()
	if got := l1.Limit(); got != rate.Limit(100*1024) {
		t.Fatalf("task cap above global should use global: got %v, want 100KiB", got)
	}
}

func TestSplitBTBPS(t *testing.T) {
	kiB := int64(1024)
	const total = 100 * 1024
	cases := []struct {
		name   string
		total  int64
		caps   []int64
		want   []int64
		maxSum int64
	}{
		{"unlimited-no-caps", 0, []int64{0, 0}, []int64{0, 0}, 0},
		{"unlimited-caps", 0, []int64{10 * kiB, 0}, []int64{10 * kiB, 0}, 0},
		{"single", total, []int64{0}, []int64{total}, total},
		{"equal-two", total, []int64{0, 0}, []int64{50 * kiB, 50 * kiB}, total},
		{"cap-redistributes", total, []int64{10 * kiB, 0}, []int64{10 * kiB, 90 * kiB}, total},
		{"all-capped", total, []int64{10 * kiB, 20 * kiB}, []int64{10 * kiB, 20 * kiB}, total},
		{"three-with-cap", 90 * kiB, []int64{10 * kiB, 0, 0}, []int64{10 * kiB, 40 * kiB, 40 * kiB}, 90 * kiB},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := splitBTBPS(tc.total, tc.caps)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("splitBTBPS(%d, %v) = %v, want %v", tc.total, tc.caps, got, tc.want)
			}
			var sum int64
			for _, v := range got {
				sum += v
			}
			if tc.maxSum > 0 && sum > tc.maxSum {
				t.Fatalf("sum = %d exceeds budget %d", sum, tc.maxSum)
			}
			if tc.total > 0 && tc.maxSum == tc.total && sum > tc.maxSum {
				t.Fatalf("sum = %d exceeds total %d", sum, tc.maxSum)
			}
		})
	}
}

func TestEffectiveTaskRateBPS(t *testing.T) {
	cases := []struct {
		global, task, want int64
	}{
		{0, 0, 0},
		{0, 100, 100},
		{100, 0, 100},
		{100, 40, 40},
		{40, 100, 40},
		{40, 40, 40},
	}
	for _, tc := range cases {
		if got := effectiveTaskRateBPS(tc.global, tc.task); got != tc.want {
			t.Errorf("effectiveTaskRateBPS(%d, %d) = %d, want %d", tc.global, tc.task, got, tc.want)
		}
	}
}
