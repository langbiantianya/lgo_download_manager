// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package adaptive

import (
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"lgo_download_manager/internal/engine"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

func TestRetryBudgetDynamic(t *testing.T) {
	cases := []struct {
		name     string
		total    int64
		failRate float64
		want     int
	}{
		{"base", 20 << 20, 0, RetryBaseBudget},
		{"large adds per GiB", 3<<30 + 1, 0, RetryBaseBudget + 3},
		{"huge capped at +4", 10 << 30, 0, RetryMaxBudget},
		{"negative size ignored", -1, 0, RetryBaseBudget},
		{"high fail rate shrinks", 20 << 20, 1, RetryBaseBudget - 4},
		{"fail rate clamped above 1", 20 << 20, 5, RetryBaseBudget - 4},
		{"large but unhealthy", 10 << 30, 1, RetryMaxBudget - 4},
		{"fractional fail rate", 20 << 20, 0.6, RetryBaseBudget - 2},
	}
	for _, tc := range cases {
		if got := RetryBudget(tc.total, tc.failRate); got != tc.want {
			t.Errorf("%s: RetryBudget(%d, %v) = %d, want %d",
				tc.name, tc.total, tc.failRate, got, tc.want)
		}
	}
	if got := RetryBudget(0, 100); got < retryMinBudget {
		t.Errorf("预算不应低于下限 %d, got %d", retryMinBudget, got)
	}
}

func TestBreakerOpensAfterConsecutiveTransientFailures(t *testing.T) {
	reg, _ := newTestRegistry(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return now }
	const rawURL = "https://cdn.example.com/big.bin"
	const total int64 = 20 << 20

	for i := 1; i < breakerFailureThreshold; i++ {
		wait, opened := reg.recordRetryFailure(rawURL, total, false, 0)
		if opened || wait != 0 {
			t.Fatalf("第 %d 次瞬时失败不应 Open: wait=%v opened=%v", i, wait, opened)
		}
		if _, ok := reg.acquireRetry(rawURL); !ok {
			t.Fatalf("熔断器尚未 Open 时应放行请求")
		}
	}
	wait, opened := reg.recordRetryFailure(rawURL, total, false, 0)
	if !opened || wait != breakerBaseCooldown {
		t.Fatalf("第 %d 次失败应 Open 并冷却 %v: wait=%v opened=%v",
			breakerFailureThreshold, breakerBaseCooldown, wait, opened)
	}
	p, ok := reg.Lookup(rawURL, total)
	if !ok || !p.PenaltyUntil.Equal(now.Add(breakerBaseCooldown)) {
		t.Fatalf("Open 应把 penalty_until 写回画像并与冷却一致: %+v", p)
	}
	if isOpen, until := reg.BreakerOpen(rawURL, now); !isOpen || !until.Equal(now.Add(breakerBaseCooldown)) {
		t.Fatalf("BreakerOpen = %v/%v", isOpen, until)
	}

	// 冷却期内所有请求被门挡住，等待剩余时长。
	w, ok := reg.acquireRetry(rawURL)
	if ok || w != breakerBaseCooldown {
		t.Fatalf("冷却期内 Acquire = (%v, %v), want (%v, false)", w, ok, breakerBaseCooldown)
	}

	// 冷却结束后转 HalfOpen：只放行 1 个探测请求，其余调用者短间隔轮询。
	now = now.Add(breakerBaseCooldown)
	if w, ok := reg.acquireRetry(rawURL); !ok || w != 0 {
		t.Fatalf("冷却结束后应放行一个探测请求: (%v, %v)", w, ok)
	}
	if w, ok := reg.acquireRetry(rawURL); ok || w != breakerHalfOpenRetry {
		t.Fatalf("HalfOpen 只应放行一个探测: (%v, %v), want (%v, false)",
			w, ok, breakerHalfOpenRetry)
	}

	// 探测失败：立即重新 Open，且冷却时长翻倍。
	wait, opened = reg.recordRetryFailure(rawURL, total, false, 0)
	if !opened || wait != 2*breakerBaseCooldown {
		t.Fatalf("HalfOpen 探测失败应翻倍冷却: wait=%v opened=%v", wait, opened)
	}
	now = now.Add(2 * breakerBaseCooldown)
	if _, ok := reg.acquireRetry(rawURL); !ok {
		t.Fatal("第二次冷却结束后应放行探测")
	}
	// 探测成功：关闭熔断器并清空退避档位。
	if closed := reg.recordRetrySuccess(rawURL); !closed {
		t.Fatal("从 HalfOpen 恢复应报告 closed")
	}
	if isOpen, _ := reg.BreakerOpen(rawURL, now); isOpen {
		t.Fatal("成功后熔断器应关闭")
	}
	if closed := reg.recordRetrySuccess(rawURL); closed {
		t.Fatal("Closed 状态下不应报告状态转换")
	}
	// 成功后退避档位清零：再次连续 4 次瞬时失败仍不 Open。
	for i := 1; i < breakerFailureThreshold; i++ {
		if _, opened := reg.recordRetryFailure(rawURL, total, false, 0); opened {
			t.Fatalf("恢复后第 %d 次失败不应立刻 Open", i)
		}
		if _, ok := reg.acquireRetry(rawURL); !ok {
			// 上一次测试遗留的 HalfOpen 已关闭；此处应放行。
			t.Fatalf("恢复后未 Open 时应放行")
		}
	}
}

func TestBreakerRateLimitedOpensImmediatelyAndCapsCooldown(t *testing.T) {
	reg, _ := newTestRegistry(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return now }
	const rawURL = "https://limit.example.com/a.bin"
	const total int64 = 20 << 20

	// Retry-After 长于基准冷却时以 Retry-After 为准。
	wait, opened := reg.recordRetryFailure(rawURL, total, true, 45*time.Second)
	if !opened || wait != 45*time.Second {
		t.Fatalf("429 应立即 Open 并遵守 Retry-After: wait=%v opened=%v", wait, opened)
	}
	p, _ := reg.Lookup(rawURL, total)
	if !p.PenaltyUntil.Equal(now.Add(45 * time.Second)) {
		t.Fatalf("PenaltyUntil = %v, want %v", p.PenaltyUntil, now.Add(45*time.Second))
	}

	// 冷却结束放行探测；探测失败后冷却时长翻倍。
	now = now.Add(wait)
	if _, ok := reg.acquireRetry(rawURL); !ok {
		t.Fatal("冷却结束后应放行探测")
	}
	wait, opened = reg.recordRetryFailure(rawURL, total, false, 0)
	if !opened || wait != 90*time.Second {
		t.Fatalf("HalfOpen 探测失败应翻倍冷却: wait=%v opened=%v", wait, opened)
	}

	// 反复失败冷却指数增长，直到封顶 10 分钟。
	cooldown := wait
	for i := 0; i < 10 && cooldown < breakerMaxCooldown; i++ {
		now = now.Add(cooldown)
		if _, ok := reg.acquireRetry(rawURL); !ok {
			t.Fatalf("冷却结束后应放行探测")
		}
		wait, opened = reg.recordRetryFailure(rawURL, total, false, 0)
		if !opened {
			t.Fatal("HalfOpen 探测失败应重新 Open")
		}
		if wait > breakerMaxCooldown {
			t.Fatalf("冷却时长超过上限: %v", wait)
		}
		cooldown = wait
	}
	if cooldown != breakerMaxCooldown {
		t.Errorf("反复失败后冷却应增长到上限 %v, got %v", breakerMaxCooldown, cooldown)
	}

	// 单次超大 Retry-After 被夹到上限。
	const hugeURL = "https://huge.example.com/a.bin"
	wait, opened = reg.recordRetryFailure(hugeURL, total, true, time.Hour)
	if !opened || wait != breakerMaxCooldown {
		t.Fatalf("超大 Retry-After 应夹到上限: wait=%v opened=%v", wait, opened)
	}

	// 短 Retry-After 不降低基准冷却下限。
	const shortURL = "https://short.example.com/a.bin"
	wait, opened = reg.recordRetryFailure(shortURL, total, true, 2*time.Second)
	if !opened || wait != breakerBaseCooldown {
		t.Fatalf("不足基准的 Retry-After 应抬到基准: wait=%v opened=%v", wait, opened)
	}
}

func TestRetryPolicyOnErrorActionDispatch(t *testing.T) {
	reg, _ := newTestRegistry(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return now }
	const total int64 = 20 << 20

	// timeout/network 类：先分片级重试，连续 5 次才源级冷却。
	transient := NewRetryPolicy(reg, "https://transient.example.com/a.bin", total, nil)
	connErr := errors.New("connection reset by peer")
	for i := 1; i < breakerFailureThreshold; i++ {
		dir := transient.OnError(connErr, i)
		if dir.Action != engine.RetryActionRetry {
			t.Fatalf("第 %d 次瞬时失败应 Retry, got %+v", i, dir)
		}
	}
	dir := transient.OnError(connErr, breakerFailureThreshold)
	if dir.Action != engine.RetryActionCooldown || dir.Wait != breakerBaseCooldown {
		t.Fatalf("连续失败达到阈值应 Cooldown: %+v", dir)
	}

	// rate_limited：单次即冷却，遵守 Retry-After；事件回调记录 open。
	var events []RetryEvent
	limited := NewRetryPolicy(reg, "https://limited.example.com/a.bin", total, func(ev RetryEvent) {
		events = append(events, ev)
	})
	rateErr := protocol.NewStatusErrorWithRetryAfter(http.StatusTooManyRequests, nil, 2*time.Minute)
	dir = limited.OnError(rateErr, 1)
	if dir.Action != engine.RetryActionCooldown || dir.Wait != 2*time.Minute {
		t.Fatalf("429 应直接冷却并遵守 Retry-After: %+v", dir)
	}
	if len(events) != 1 || events[0].State != "open" || events[0].Reason != "rate_limited" ||
		events[0].Kind != "rate_limited" || events[0].Host != "limited.example.com" ||
		events[0].Wait != 2*time.Minute {
		t.Fatalf("open 事件不对: %+v", events)
	}
	// 再次 429（已在 Open 期内）仍返回剩余冷却且不重复 open 事件。
	dir = limited.OnError(rateErr, 2)
	if dir.Action != engine.RetryActionCooldown || dir.Wait <= 0 || dir.Wait > 2*time.Minute {
		t.Fatalf("Open 期内 429 应返回剩余冷却: %+v", dir)
	}
	if len(events) != 1 {
		t.Fatalf("Open 期内不应重复触发 open 事件: %+v", events)
	}

	// server_error（5xx / FTP 421 等）：直接源级冷却。
	serverErr := NewRetryPolicy(reg, "https://5xx.example.com/a.bin", total, nil)
	dir = serverErr.OnError(protocol.NewStatusError(http.StatusBadGateway, nil), 1)
	if dir.Action != engine.RetryActionCooldown || dir.Wait != breakerBaseCooldown {
		t.Fatalf("5xx 应直接冷却: %+v", dir)
	}

	// resume_unsupported / source_changed：交给上层回退，不进冷却。
	fallback := NewRetryPolicy(reg, "https://fallback.example.com/a.bin", total, nil)
	if d := fallback.OnError(protocol.ErrRangeUnavailable, 1); d.Action != engine.RetryActionFallback {
		t.Fatalf("ErrRangeUnavailable 应 Fallback: %+v", d)
	}
	if d := fallback.OnError(protocol.ErrSourceChanged, 1); d.Action != engine.RetryActionFallback {
		t.Fatalf("ErrSourceChanged 应 Fallback: %+v", d)
	}

	// 不可重试的未知错误：Abort。
	other := NewRetryPolicy(reg, "https://other.example.com/a.bin", total, nil)
	if d := other.OnError(errors.New("weird failure"), 1); d.Action != engine.RetryActionAbort {
		t.Fatalf("非重试错误应 Abort: %+v", d)
	}

	// nil Registry 降级：只按 Retryable 位给 Retry/Abort，不 panic。
	nilReg := NewRetryPolicy(nil, "https://nil.example.com/a.bin", total, nil)
	if d := nilReg.OnError(connErr, 1); d.Action != engine.RetryActionRetry {
		t.Fatalf("nil registry 可重试错误应 Retry: %+v", d)
	}
	if d := nilReg.OnError(errors.New("weird"), 1); d.Action != engine.RetryActionAbort {
		t.Fatalf("nil registry 不可重试错误应 Abort: %+v", d)
	}
	if wait, ok := nilReg.Acquire(); !ok || wait != 0 {
		t.Fatalf("nil registry Acquire 应放行: (%v, %v)", wait, ok)
	}
	nilReg.OnSuccess()
}

func TestRetryPolicyHalfOpenRecoveryEmitsClosedEvent(t *testing.T) {
	reg, _ := newTestRegistry(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return now }
	const rawURL = "https://recover.example.com/a.bin"
	const total int64 = 20 << 20
	var events []RetryEvent
	p := NewRetryPolicy(reg, rawURL, total, func(ev RetryEvent) { events = append(events, ev) })

	dir := p.OnError(protocol.NewStatusError(http.StatusTooManyRequests, nil), 1)
	if dir.Action != engine.RetryActionCooldown {
		t.Fatalf("429 应进入冷却: %+v", dir)
	}
	if wait, ok := p.Acquire(); ok || wait != breakerBaseCooldown {
		t.Fatalf("冷却期内 Acquire 应等待: (%v, %v)", wait, ok)
	}
	now = now.Add(breakerBaseCooldown)
	if wait, ok := p.Acquire(); !ok || wait != 0 {
		t.Fatalf("冷却结束后应放行探测: (%v, %v)", wait, ok)
	}
	p.OnSuccess()
	if len(events) != 2 || events[1].State != "closed" || events[1].Reason != "probe_recovered" {
		t.Fatalf("探测成功应触发 closed 事件: %+v", events)
	}
	if wait, ok := p.Acquire(); !ok || wait != 0 {
		t.Fatalf("恢复后 Acquire 应放行: (%v, %v)", wait, ok)
	}
}

func TestRetryPolicyBudgetUsesFreshProfileFailRate(t *testing.T) {
	reg, _ := newTestRegistry(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return now }
	const rawURL = "https://unhealthy.example.com/a.bin"
	const total int64 = 20 << 20

	reg.mu.Lock()
	reg.profiles[KeyFor(rawURL, total)] = store.SourceProfile{
		Host: "unhealthy.example.com", SizeBucket: 1, FailRate: 1.0, VerifiedAt: now,
	}
	reg.mu.Unlock()
	p := NewRetryPolicy(reg, rawURL, total, nil)
	if got, want := p.Budget(total), RetryBudget(total, 1.0); got != want {
		t.Fatalf("预算未使用新鲜画像失败率: got %d, want %d", got, want)
	}

	// 超过 TTL 的画像只作初始猜测，其高失败率不再收缩预算。
	now = now.Add(8 * 24 * time.Hour)
	if got, want := p.Budget(total), RetryBudget(total, 0); got != want {
		t.Fatalf("过期画像不应影响预算: got %d, want %d", got, want)
	}
}

func TestBreakerPenaltyPersistsAndSeedsAfterRestart(t *testing.T) {
	reg, st := newTestRegistry(t)
	// 用当前时间作为基准：NewRegistry 内部用真实时钟恢复熔断器，
	// 写死过去的时间会在之后某天让冷却被当成「已过期」。
	now := time.Now().UTC()
	reg.now = func() time.Time { return now }
	const rawURL = "https://restart.example.com/a.bin"
	const total int64 = 20 << 20

	if _, opened := reg.recordRetryFailure(rawURL, total, true, 0); !opened {
		t.Fatal("应触发 Open")
	}
	if err := st.UpsertSourceProfiles(reg.DrainDirty()); err != nil {
		t.Fatal(err)
	}

	// 新进程：从持久化 penalty_until 恢复 Open 状态。
	reg2, err := NewRegistry(st)
	if err != nil {
		t.Fatal(err)
	}
	reg2.now = func() time.Time { return now.Add(10 * time.Second) }
	if wait, ok := reg2.acquireRetry(rawURL); ok || wait != 20*time.Second {
		t.Fatalf("重启后应继承冷却剩余时间: (%v, %v), want (20s, false)", wait, ok)
	}
	// 重置源画像同时清空熔断状态。
	if err := reg2.Reset(); err != nil {
		t.Fatal(err)
	}
	if wait, ok := reg2.acquireRetry(rawURL); !ok || wait != 0 {
		t.Fatalf("Reset 后应清空熔断门: (%v, %v)", wait, ok)
	}
	if isOpen, _ := reg2.BreakerOpen(rawURL, reg2.now()); isOpen {
		t.Fatal("Reset 后 BreakerOpen 应为 false")
	}
}

func TestSeedBreakersIgnoresExpiredPenalty(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC()
	// 一条过期、一条仍在冷却。
	if err := st.UpsertSourceProfiles([]store.SourceProfile{
		{Host: "expired.example.com", SizeBucket: 1, PenaltyUntil: now.Add(-time.Minute)},
		{Host: "active.example.com", SizeBucket: 1, PenaltyUntil: now.Add(time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}
	reg, err := NewRegistry(st)
	if err != nil {
		t.Fatal(err)
	}
	reg.now = func() time.Time { return now }
	if _, ok := reg.acquireRetry("https://expired.example.com/a.bin"); !ok {
		t.Fatal("过期冷却不应恢复为 Open")
	}
	if wait, ok := reg.acquireRetry("https://active.example.com/a.bin"); ok || wait != time.Minute {
		t.Fatalf("未过期冷却应恢复为 Open: (%v, %v), want (1m, false)", wait, ok)
	}
}

func TestRegistryReleaseProbeAndHalfOpenLease(t *testing.T) {
	reg, _ := newTestRegistry(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return now }
	const rawURL = "https://probe.example/a.bin"
	const total int64 = 20 << 20

	if _, opened := reg.recordRetryFailure(rawURL, total, true, 0); !opened {
		t.Fatal("首次强失败应 Open")
	}
	now = now.Add(breakerBaseCooldown)
	if w, ok := reg.acquireRetry(rawURL); !ok || w != 0 {
		t.Fatalf("冷却结束应放行探测: (%v,%v)", w, ok)
	}
	if w, ok := reg.acquireRetry(rawURL); ok || w != breakerHalfOpenRetry {
		t.Fatalf("探测名额占用时应轮询等待: (%v,%v)", w, ok)
	}
	// 调用方取消/终态退出后归还名额，下一个请求应能重新探测。
	reg.releaseProbe(rawURL)
	if w, ok := reg.acquireRetry(rawURL); !ok || w != 0 {
		t.Fatalf("Release 后应允许新探测: (%v,%v)", w, ok)
	}
	// 即使调用方忘记归还，超过租约后也应放行新探测，避免永久卡死。
	now = now.Add(breakerHalfOpenLease + time.Second)
	if w, ok := reg.acquireRetry(rawURL); !ok || w != 0 {
		t.Fatalf("租约过期后应放行新探测: (%v,%v)", w, ok)
	}
	reg.releaseProbe(rawURL)
}

func TestRecordRetrySuccessIgnoredWhileOpen(t *testing.T) {
	reg, _ := newTestRegistry(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return now }
	const rawURL = "https://stale.example/a.bin"
	const total int64 = 20 << 20

	wait, opened := reg.recordRetryFailure(rawURL, total, true, 0)
	if !opened || wait != breakerBaseCooldown {
		t.Fatalf("Open = (%v,%v)", wait, opened)
	}
	// 熔断 Open 期间才返回的旧在途成功，不得提前解除熔断或清零退避档位。
	if closed := reg.recordRetrySuccess(rawURL); closed {
		t.Fatal("Open 期间的旧成功不应报告 closed")
	}
	if open, _ := reg.BreakerOpen(rawURL, now); !open {
		t.Fatal("Open 期间旧成功不应关闭熔断器")
	}
	if _, opened := reg.recordRetryFailure(rawURL, total, true, 0); opened {
		t.Fatal("已在 Open 期内不应重复触发状态转换")
	}
	// 冷却结束后探测成功仍应正常恢复，且退避档位仍保留（下一次 Open 继续翻倍）。
	now = now.Add(breakerBaseCooldown)
	if _, ok := reg.acquireRetry(rawURL); !ok {
		t.Fatal("冷却结束应放行探测")
	}
	if closed := reg.recordRetrySuccess(rawURL); !closed {
		t.Fatal("半开探测成功应报告 closed")
	}
	if open, _ := reg.BreakerOpen(rawURL, now); open {
		t.Fatal("成功后熔断器应关闭")
	}
}

func TestRetryPolicyChunkDigestMismatchRetries(t *testing.T) {
	reg, _ := newTestRegistry(t)
	p := NewRetryPolicy(reg, "https://digest.example/a.bin", 1<<20, nil)
	dir := p.OnError(protocol.ErrChunkDigestMismatch, 1)
	if dir.Action != engine.RetryActionRetry {
		t.Fatalf("分片摘要不匹配应分片级重试, got %+v", dir)
	}
}
