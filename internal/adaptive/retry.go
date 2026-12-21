// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件实现 D3 智能重试与源级熔断：按错误 Kind 分派动作、动态重试
// 预算，以及按 host 聚合的三态熔断器（Closed / Open / HalfOpen）。
// 熔断器的冷却截止时间会写回画像 penalty_until，供后续任务与重启后
// 的调度参考。
package adaptive

import (
	"time"

	"lgo_download_manager/internal/engine"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

const (
	// RetryBaseBudget 是普通任务单分片的基准重试预算（含首次尝试）。
	RetryBaseBudget = 8
	// retryMaxExtraBudget 是大文件按每 GiB +1 的预算增量上限。
	retryMaxExtraBudget = 4
	// RetryMaxBudget 是预算封顶（base+4），防止「假死」任务无限重试。
	RetryMaxBudget = RetryBaseBudget + retryMaxExtraBudget
	// retryMinBudget 是高失败率源经收缩后的下限，至少保留一次重试。
	retryMinBudget = 2

	// breakerFailureThreshold 是连续可重试失败触发 Open 的阈值。
	breakerFailureThreshold = 5
	// breakerBaseCooldown 是首次 Open 的最小冷却时长（Retry-After 更长
	// 时以 Retry-After 为准）。
	breakerBaseCooldown = 30 * time.Second
	// breakerMaxCooldown 是冷却时长指数增长的上限。
	breakerMaxCooldown = 10 * time.Minute
	// breakerHalfOpenRetry 是 HalfOpen 探测名额被占用时其它 worker 的
	// 轮询等待间隔。
	breakerHalfOpenRetry = 50 * time.Millisecond
	// breakerHalfOpenLease 是半开探测名额的最长占用时间。调用方若在一
	// 次探测后因取消/终态错误等路径没有回报结果，超时后允许新的探测
	// 接管，避免整个 host 永久卡在 HalfOpen。
	breakerHalfOpenLease = 30 * time.Second
)

type breakerState int

const (
	breakerClosed breakerState = iota
	breakerOpen
	breakerHalfOpen
)

// hostBreaker 是单个 host 的三态熔断器状态。仅在 r.mu 保护下访问。
type hostBreaker struct {
	state            breakerState
	consecFails      int
	lastCooldown     time.Duration // 上一次 Open 的冷却时长，用于指数增长
	openedUntil      time.Time
	halfOpenInFlight bool
	halfOpenSince    time.Time // 当前半开探测名额的授予时刻
}

// RetryBudget 计算单分片重试预算：基准 8，大文件每 GiB +1（最多 +4），
// 源历史失败率高时按比例收缩（最多 -4），最终夹在 [2, 12]。
func RetryBudget(totalSize int64, failRate float64) int {
	return RetryBudgetWithBase(totalSize, failRate, RetryBaseBudget)
}

// RetryBudgetWithBase 与 RetryBudget 相同，但基准预算可由设置指定。
// 大文件增量仍最多 +4，失败率收缩仍最多 -4，结果至少为 1。
func RetryBudgetWithBase(totalSize int64, failRate float64, base int) int {
	if base <= 0 {
		base = RetryBaseBudget
	}
	budget := base
	if totalSize > 0 {
		extra := int(totalSize / (1 << 30))
		if extra > retryMaxExtraBudget {
			extra = retryMaxExtraBudget
		}
		budget += extra
	}
	if failRate > 0 {
		if failRate > 1 {
			failRate = 1
		}
		budget -= int(failRate * 4)
	}
	if budget < 1 {
		budget = 1
	}
	if maxBudget := base + retryMaxExtraBudget; budget > maxBudget {
		budget = maxBudget
	}
	return budget
}

// seedBreakersLocked 把持久化的 penalty_until 恢复为内存熔断器状态，
// 避免重启后立刻重新轰炸仍在冷却期的源。调用方需持有 r.mu。
func (r *Registry) seedBreakersLocked(profiles []store.SourceProfile, now time.Time) {
	for _, p := range profiles {
		if p.PenaltyUntil.IsZero() || !now.Before(p.PenaltyUntil) {
			continue
		}
		hb := r.breakers[p.Host]
		if hb == nil {
			hb = &hostBreaker{state: breakerOpen}
			r.breakers[p.Host] = hb
		}
		if p.PenaltyUntil.After(hb.openedUntil) {
			hb.state = breakerOpen
			hb.openedUntil = p.PenaltyUntil
			if hb.lastCooldown == 0 {
				hb.lastCooldown = breakerBaseCooldown
			}
		}
	}
}

// penalizeHostLocked 把一个 host 下所有画像桶的冷却截止时间推到 until。
// 调用方需持有 r.mu。
func (r *Registry) penalizeHostLocked(rawURL string, total int64, until time.Time) {
	key := KeyFor(rawURL, total)
	if _, ok := r.profiles[key]; !ok {
		r.profiles[key] = store.SourceProfile{
			Host:          key.Host,
			SizeBucket:    key.SizeBucket,
			SupportsRange: true,
		}
	}
	for k, p := range r.profiles {
		if k.Host != key.Host {
			continue
		}
		if until.After(p.PenaltyUntil) {
			p.PenaltyUntil = until
			r.profiles[k] = p
			r.dirty[k] = struct{}{}
		}
	}
}

// acquireRetry 检查 host 的熔断门：Closed 放行；Open 未到期要求等待；
// 到期后转 HalfOpen 且只放行一个探测请求，其余调用者短间隔轮询。
func (r *Registry) acquireRetry(rawURL string) (time.Duration, bool) {
	host := HostOf(rawURL)
	r.mu.Lock()
	defer r.mu.Unlock()
	hb := r.breakers[host]
	if hb == nil || hb.state == breakerClosed {
		return 0, true
	}
	now := r.now()
	if hb.state == breakerOpen {
		if now.Before(hb.openedUntil) {
			return hb.openedUntil.Sub(now), false
		}
		hb.state = breakerHalfOpen
		hb.halfOpenInFlight = false
		hb.halfOpenSince = time.Time{}
	}
	// 探测名额超过租约仍未归还（调用方取消、终态失败或异常退出），
	// 允许下一个请求接管探测，避免整个 host 永久停在 HalfOpen。
	if hb.halfOpenInFlight && now.Sub(hb.halfOpenSince) > breakerHalfOpenLease {
		hb.halfOpenInFlight = false
	}
	if !hb.halfOpenInFlight {
		hb.halfOpenInFlight = true
		hb.halfOpenSince = now
		return 0, true
	}
	return breakerHalfOpenRetry, false
}

// releaseProbe 归还一次可能持有的半开探测名额。调用方在 Acquire 成功
// 后若因取消、终态错误或未回报结果就退出，应显式调用它；对 Closed/Open
// 状态无影响，可重复调用。
func (r *Registry) releaseProbe(rawURL string) {
	host := HostOf(rawURL)
	r.mu.Lock()
	defer r.mu.Unlock()
	hb := r.breakers[host]
	if hb == nil || hb.state != breakerHalfOpen {
		return
	}
	hb.halfOpenInFlight = false
	hb.halfOpenSince = time.Time{}
}

// recordRetryFailure 记录一次可重试失败并推进熔断器。
//   - forceOpen 为 true（rate_limited/server_error）时立刻 Open；
//   - 否则连续 breakerFailureThreshold 次失败或 HalfOpen 探测失败才 Open；
//   - Open 冷却取 max(Retry-After, 30s)，连续 Open 时翻倍，封顶 10 分钟。
//
// 返回本次触发的冷却时长与是否发生了 Open 状态转换。
func (r *Registry) recordRetryFailure(rawURL string, total int64, forceOpen bool, retryAfter time.Duration) (time.Duration, bool) {
	host := HostOf(rawURL)
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	hb := r.breakers[host]
	if hb == nil {
		hb = &hostBreaker{}
		r.breakers[host] = hb
	}
	if hb.state == breakerOpen && now.Before(hb.openedUntil) {
		return hb.openedUntil.Sub(now), false
	}
	wasHalfOpen := hb.state == breakerHalfOpen || hb.halfOpenInFlight
	hb.consecFails++
	if !forceOpen && !wasHalfOpen && hb.consecFails < breakerFailureThreshold {
		return 0, false
	}

	cooldown := retryAfter
	if cooldown < breakerBaseCooldown {
		cooldown = breakerBaseCooldown
	}
	// 连续 Open（含 HalfOpen 探测失败）时在上一次冷却基础上翻倍。
	if hb.lastCooldown > 0 {
		doubled := hb.lastCooldown * 2
		if doubled > cooldown {
			cooldown = doubled
		}
	}
	if cooldown > breakerMaxCooldown {
		cooldown = breakerMaxCooldown
	}
	hb.lastCooldown = cooldown
	hb.state = breakerOpen
	hb.openedUntil = now.Add(cooldown)
	hb.consecFails = 0
	hb.halfOpenInFlight = false
	hb.halfOpenSince = time.Time{}
	r.penalizeHostLocked(rawURL, total, hb.openedUntil)
	return cooldown, true
}

// recordRetrySuccess 记录一次成功尝试：关闭熔断器并清空退避档位。
// 返回本次是否把 Open/HalfOpen 状态恢复成了 Closed。
//
// 只有 Closed 状态或持有半开探测名额的 HalfOpen 成功才能改变状态；
// 熔断 Open 期间才返回的旧在途成功不能提前解除熔断（否则会清零指数
// 退避档位，下一轮失败又从 30s 起步）。
func (r *Registry) recordRetrySuccess(rawURL string) bool {
	host := HostOf(rawURL)
	r.mu.Lock()
	defer r.mu.Unlock()
	hb := r.breakers[host]
	if hb == nil {
		return false
	}
	switch hb.state {
	case breakerClosed:
		hb.consecFails = 0
		return false
	case breakerHalfOpen:
		if !hb.halfOpenInFlight {
			return false
		}
	default: // breakerOpen
		return false
	}
	wasOpen := hb.state != breakerClosed
	hb.state = breakerClosed
	hb.consecFails = 0
	hb.lastCooldown = 0
	hb.openedUntil = time.Time{}
	hb.halfOpenInFlight = false
	hb.halfOpenSince = time.Time{}
	return wasOpen
}

// BreakerOpen 报告 host 当前是否处于熔断 Open 冷却期及其截止时间。
func (r *Registry) BreakerOpen(rawURL string, now time.Time) (bool, time.Time) {
	host := HostOf(rawURL)
	r.mu.Lock()
	defer r.mu.Unlock()
	hb := r.breakers[host]
	if hb == nil || hb.state != breakerOpen || !now.Before(hb.openedUntil) {
		return false, time.Time{}
	}
	return true, hb.openedUntil
}

// RetryEvent 描述一次熔断状态转换，供调度器写入决策日志。
type RetryEvent struct {
	Host   string
	Kind   string // 触发事件的最新错误分类
	State  string // "open" / "closed"
	Wait   time.Duration
	Reason string
}

// RetryPolicy 是 engine.RetryController 的实现：每个任务一个实例，
// 但熔断器与画像通过共享的 Registry 跨任务生效。
type RetryPolicy struct {
	reg        *Registry
	rawURL     string
	total      int64
	baseBudget int
	onEvent    func(RetryEvent)
}

// NewRetryPolicy 构造指向 rawURL 的重试策略。onEvent 可为 nil。
func NewRetryPolicy(reg *Registry, rawURL string, total int64, onEvent func(RetryEvent)) *RetryPolicy {
	return NewRetryPolicyWithBase(reg, rawURL, total, RetryBaseBudget, onEvent)
}

// NewRetryPolicyWithBase 构造使用指定基准预算的重试策略。
func NewRetryPolicyWithBase(reg *Registry, rawURL string, total int64, baseBudget int, onEvent func(RetryEvent)) *RetryPolicy {
	if baseBudget <= 0 {
		baseBudget = RetryBaseBudget
	}
	return &RetryPolicy{reg: reg, rawURL: rawURL, total: total, baseBudget: baseBudget, onEvent: onEvent}
}

// Budget 实现 engine.RetryController。
func (p *RetryPolicy) Budget(totalSize int64) int {
	if totalSize <= 0 {
		totalSize = p.total
	}
	failRate := 0.0
	if p.reg != nil {
		p.reg.mu.Lock()
		now := p.reg.now()
		if prof, ok := p.reg.profiles[KeyFor(p.rawURL, totalSize)]; ok &&
			(prof.VerifiedAt.IsZero() || Fresh(prof, now)) {
			failRate = prof.FailRate
		}
		p.reg.mu.Unlock()
	}
	return RetryBudgetWithBase(totalSize, failRate, p.baseBudget)
}

// Acquire 实现 engine.RetryController。
func (p *RetryPolicy) Acquire() (time.Duration, bool) {
	if p.reg == nil {
		return 0, true
	}
	return p.reg.acquireRetry(p.rawURL)
}

// OnSuccess 实现 engine.RetryController。
func (p *RetryPolicy) OnSuccess() {
	if p.reg == nil {
		return
	}
	if closed := p.reg.recordRetrySuccess(p.rawURL); closed {
		p.emit(RetryEvent{
			Host:   HostOf(p.rawURL),
			State:  "closed",
			Reason: "probe_recovered",
		})
	}
}

// Release 在 Acquire 成功后的探测未能得出成功/可重试失败结论时归还
// 半开探测名额（例如取消、终态错误或增量校验失败）。
func (p *RetryPolicy) Release() {
	if p.reg == nil {
		return
	}
	p.reg.releaseProbe(p.rawURL)
}

// OnError 实现 engine.RetryController：按错误 Kind 分派动作。
func (p *RetryPolicy) OnError(err error, attempt int) engine.RetryDirective {
	info := protocol.ClassifyError(err)
	switch info.Kind {
	case "resume_unsupported", "source_changed":
		return engine.RetryDirective{Action: engine.RetryActionFallback}
	}

	if p.reg == nil {
		if info.Retryable {
			return engine.RetryDirective{Action: engine.RetryActionRetry}
		}
		return engine.RetryDirective{Action: engine.RetryActionAbort}
	}

	switch info.Kind {
	case "rate_limited":
		wait, opened := p.reg.recordRetryFailure(p.rawURL, p.total, true, protocol.RetryAfter(err))
		if opened {
			p.emit(RetryEvent{
				Host: HostOf(p.rawURL), Kind: info.Kind, State: "open",
				Wait: wait, Reason: "rate_limited",
			})
		}
		return engine.RetryDirective{Action: engine.RetryActionCooldown, Wait: wait}
	case "server_error":
		// 5xx / FTP 421,425,450,451：直接进入源级冷却。
		wait, opened := p.reg.recordRetryFailure(p.rawURL, p.total, true, protocol.RetryAfter(err))
		if opened {
			p.emit(RetryEvent{
				Host: HostOf(p.rawURL), Kind: info.Kind, State: "open",
				Wait: wait, Reason: "server_error",
			})
		}
		return engine.RetryDirective{Action: engine.RetryActionCooldown, Wait: wait}
	case "timeout", "network", "connection_interrupted", "source_stalled", "tls_handshake":
		return p.onTransient(info.Kind)
	case "dns":
		if !info.Retryable {
			return engine.RetryDirective{Action: engine.RetryActionAbort}
		}
		return p.onTransient(info.Kind)
	default:
		if info.Retryable {
			return engine.RetryDirective{Action: engine.RetryActionRetry}
		}
		return engine.RetryDirective{Action: engine.RetryActionAbort}
	}
}

// onTransient 处理网络/超时类失败：累计到阈值才 Open，否则仅分片级退避。
func (p *RetryPolicy) onTransient(kind string) engine.RetryDirective {
	wait, opened := p.reg.recordRetryFailure(p.rawURL, p.total, false, 0)
	if opened {
		p.emit(RetryEvent{
			Host: HostOf(p.rawURL), Kind: kind, State: "open",
			Wait: wait, Reason: "consecutive_failures",
		})
		return engine.RetryDirective{Action: engine.RetryActionCooldown, Wait: wait}
	}
	return engine.RetryDirective{Action: engine.RetryActionRetry}
}

func (p *RetryPolicy) emit(ev RetryEvent) {
	if p.onEvent != nil {
		p.onEvent(ev)
	}
}
