// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"lgo_download_manager/internal/adaptive"
	"lgo_download_manager/internal/engine"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

func TestApplyAdaptiveOptionsWiresRetryPolicy(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	const rawURL = "https://retry.example.com/a.bin"
	const total int64 = 20 << 20
	tk := &store.Task{ID: "t1", URL: rawURL}

	// 总开关关闭：重试控制器也不挂。
	sc.SetAdaptiveConfig(AdaptiveConfig{Enabled: false, Retry: true})
	var opts engine.Options
	sc.applyAdaptiveOptions(&opts, tk, total)
	if opts.RetryController != nil {
		t.Fatal("总开关关闭时不应挂 RetryController")
	}

	// 仅开重试、关并发：仍应挂上重试控制器与遥测。
	sc.SetAdaptiveConfig(AdaptiveConfig{
		Enabled: true, Concurrency: false, Retry: true,
		MinConcurrency: 1, MaxConcurrency: 32,
	})
	opts = engine.Options{}
	sc.applyAdaptiveOptions(&opts, tk, total)
	if opts.Telemetry == nil {
		t.Error("应挂遥测")
	}
	if opts.ConcurrencyController != nil || opts.OnConcurrencyChanged != nil {
		t.Error("并发关闭时不应挂并发控制器")
	}
	if opts.RetryController == nil {
		t.Fatal("adaptive_retry 开启时应挂 RetryController")
	}

	// 关重试、开并发：不挂 RetryController。
	sc.SetAdaptiveConfig(AdaptiveConfig{
		Enabled: true, Concurrency: true, Retry: false,
		MinConcurrency: 1, MaxConcurrency: 32,
	})
	opts = engine.Options{}
	sc.applyAdaptiveOptions(&opts, tk, total)
	if opts.RetryController != nil {
		t.Error("adaptive_retry 关闭时不应挂 RetryController")
	}
	if opts.ConcurrencyController == nil {
		t.Error("并发开启时应挂控制器")
	}
}

func TestSchedulerRetryPolicyPersistsBreakerPenaltyAndResets(t *testing.T) {
	sc, st := newAdaptiveTestScheduler(t)
	const rawURL = "https://breaker.example.com/a.bin"
	const total int64 = 20 << 20
	tk := &store.Task{ID: "t1", URL: rawURL}

	opts := engine.Options{}
	sc.applyAdaptiveOptions(&opts, tk, total)
	if opts.RetryController == nil {
		t.Fatal("默认配置应挂 RetryController")
	}
	ctrl := opts.RetryController

	// 503 直接触发源级冷却，冷却时长取 Retry-After。
	before := time.Now()
	dir := ctrl.OnError(protocol.NewStatusErrorWithRetryAfter(http.StatusServiceUnavailable, nil, 45*time.Second), 1)
	if dir.Action != engine.RetryActionCooldown || dir.Wait != 45*time.Second {
		t.Fatalf("503 应触发源级冷却: %+v", dir)
	}
	p, ok := sc.profiles.Lookup(rawURL, total)
	if !ok || p.PenaltyUntil.Before(before.Add(45*time.Second)) {
		t.Fatalf("应把冷却截止时间写回画像: ok=%v p=%+v", ok, p)
	}
	if wait, ok := ctrl.Acquire(); ok || wait <= 0 {
		t.Fatalf("冷却期内 Acquire 应等待: (%v, %v)", wait, ok)
	}

	// 刷盘把 penalty_until 持久化。
	sc.flushAll()
	loaded, err := st.LoadSourceProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || loaded[0].PenaltyUntil.IsZero() {
		t.Fatalf("penalty_until 未落盘: %+v", loaded)
	}

	// 重置源画像同时清空熔断状态，立即放行请求。
	if err := sc.ResetSourceProfiles(); err != nil {
		t.Fatal(err)
	}
	if wait, ok := ctrl.Acquire(); !ok || wait != 0 {
		t.Fatalf("重置后应放行: (%v, %v)", wait, ok)
	}
}

func TestSchedulerRetryBudgetUsesTelemetryFailRate(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	const rawURL = "https://budget.example.com/a.bin"
	const total int64 = 20 << 20
	tk := &store.Task{ID: "t1", URL: rawURL}

	opts := engine.Options{}
	sc.applyAdaptiveOptions(&opts, tk, total)
	if opts.RetryController == nil || opts.Telemetry == nil {
		t.Fatal("默认配置应挂遥测与重试控制器")
	}
	if got := opts.RetryController.Budget(total); got != adaptive.RetryBaseBudget {
		t.Fatalf("无画像时预算 = %d, want %d", got, adaptive.RetryBaseBudget)
	}

	// 记录一次可重试失败：失败率 EWMA=0.3 → 预算从 8 收缩到 7。
	opts.Telemetry.RecordChunk(engine.ChunkSample{
		TaskID: "t1", Index: 0, Err: errors.New("connection reset by peer"),
	})
	if got, want := opts.RetryController.Budget(total), adaptive.RetryBaseBudget-1; got != want {
		t.Fatalf("失败画像下预算 = %d, want %d", got, want)
	}
}

func TestSchedulerRetryPolicyLogsBreakerEventWithoutPanic(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	const rawURL = "https://event.example.com/a.bin"
	const total int64 = 20 << 20
	tk := &store.Task{ID: "t1", URL: rawURL}

	opts := engine.Options{}
	sc.applyAdaptiveOptions(&opts, tk, total)
	if opts.RetryController == nil {
		t.Fatal("默认配置应挂 RetryController")
	}
	// 触发一次 open（事件回调写日志）与一次恢复（closed 事件）。
	dir := opts.RetryController.OnError(protocol.NewStatusError(http.StatusTooManyRequests, nil), 1)
	if dir.Action != engine.RetryActionCooldown {
		t.Fatalf("429 应冷却: %+v", dir)
	}
	// 直接清掉画像即可让下一次成功走 closed 事件路径（模拟冷却后探测成功）。
	if err := sc.ResetSourceProfiles(); err != nil {
		t.Fatal(err)
	}
	opts.RetryController.OnSuccess()
}
