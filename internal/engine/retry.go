// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件集中分片重试与退避策略：重试次数、重规划轮数、抖动与等待。
package engine

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync/atomic"
	"time"

	"lgo_download_manager/internal/protocol"
)

const maxChunkRetries = 8

// maxReplanRounds 限制「失败 → 重新规划」的轮数：单个区间的总尝试次数
// 约为 maxChunkRetries × maxReplanRounds。

const maxReplanRounds = 3

// errJobStopped 表示任务被显式 Stop()（区别于 ctx 取消导致的暂停）。

var errJobStopped = errors.New("engine: job stopped")

// retryProbeReleaser 是 RetryController 的可选扩展：Acquire 授予半开探测
// 名额后，若本次尝试因取消/终态错误/未回报结果退出，用它归还名额。
type retryProbeReleaser interface {
	Release()
}

func releaseRetryProbe(ctrl RetryController) {
	if ctrl == nil {
		return
	}
	if r, ok := ctrl.(retryProbeReleaser); ok {
		r.Release()
	}
}

// preferRoundError 汇总同一轮多个 worker 的错误：终态错误、Range 不可用
// 与源变化优先于普通可重试错误，避免终态错误被先到达的瞬态错误掩盖。
func preferRoundError(last, err error) error {
	if err == nil {
		return last
	}
	if last == nil {
		return err
	}
	important := func(e error) bool {
		return protocol.IsTerminal(e) ||
			errors.Is(e, protocol.ErrRangeUnavailable) ||
			errors.Is(e, protocol.ErrSourceChanged)
	}
	if important(err) && !important(last) {
		return err
	}
	return last
}

// jitter 返回 [0, d/2) 的随机抖动，避免多个任务在同一时刻重试形成尖峰。

func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(d) / 2))
}

// retrySegmentControlled 是接过 RetryController 的分片重试循环：
//   - 每次请求前经当前源的 Acquire 过源级熔断门（冷却等待 / 半开单探测）；
//   - 成功回调 OnSuccess 关闭熔断器；
//   - 失败按策略指令重试、源级冷却、回退或中止，并受动态预算约束；
//   - 多源任务在终态/源变化/策略中止或同源连续失败达阈值时换源重试。
func (j *Job) retrySegmentControlled(ctx context.Context, idx int, attempt func(attempt int) error, bytesDone, resumed *atomic.Int64) error {
	backoff := 500 * time.Millisecond
	attempts := 0
	consecutiveFails := 0
	for {
		if j.stopped.Load() || ctx.Err() != nil {
			return ctx.Err()
		}
		src := j.chunkSource(idx)
		ctrl := j.retryControllerForSource(src)
		if ctrl == nil {
			// 该源没有控制器（不应发生）：退回普通退避路径。
			return j.retrySegmentLegacy(ctx, idx, attempt, bytesDone, resumed)
		}
		budget := ctrl.Budget(j.total)
		if budget < 1 {
			budget = 1
		}
		if wait, ok := ctrl.Acquire(); !ok {
			if wait <= 0 {
				wait = 50 * time.Millisecond
			}
			if waitErr := waitRetry(ctx, wait); waitErr != nil {
				return waitErr
			}
			continue
		}
		attempts++
		err := attempt(attempts)
		if err == nil {
			ctrl.OnSuccess()
			return nil
		}
		if j.stopped.Load() || ctx.Err() != nil {
			releaseRetryProbe(ctrl)
			return ctx.Err()
		}
		if protocol.IsTerminal(err) {
			releaseRetryProbe(ctrl)
			if j.tryFailover(idx, err, bytesDone, resumed) {
				attempts = 0
				consecutiveFails = 0
				backoff = 500 * time.Millisecond
				continue
			}
			j.log.Warn("segment terminal error", "err", err, "kind", protocol.ClassifyError(err).Kind)
			return err
		}
		if len(j.sources) > 1 && (errors.Is(err, protocol.ErrRangeUnavailable) || errors.Is(err, protocol.ErrSourceChanged)) {
			releaseRetryProbe(ctrl)
			if j.tryFailover(idx, err, bytesDone, resumed) {
				attempts = 0
				consecutiveFails = 0
				backoff = 500 * time.Millisecond
				continue
			}
			return err
		}
		dir := ctrl.OnError(err, attempts)
		// OnError 已按错误分类推进熔断器（可重试失败会自行清理/打开）；
		// 对未走失败计数的动作（如 Fallback/Retry）仍须归还半开探测名额。
		releaseRetryProbe(ctrl)
		if dir.Action == RetryActionCooldown {
			j.sawCooldown.Store(true)
		}
		if dir.Action == RetryActionAbort || dir.Action == RetryActionFallback {
			if j.tryFailover(idx, err, bytesDone, resumed) {
				attempts = 0
				consecutiveFails = 0
				backoff = 500 * time.Millisecond
				continue
			}
			j.log.Warn("segment retry aborted", "err", err,
				"kind", protocol.ClassifyError(err).Kind, "action", dir.Action)
			return err
		}
		if j.tryFailover(idx, err, bytesDone, resumed) {
			attempts = 0
			consecutiveFails = 0
			backoff = 500 * time.Millisecond
			continue
		}
		consecutiveFails++
		if consecutiveFails >= budget {
			j.log.Warn("segment retry budget exhausted", "err", err,
				"kind", protocol.ClassifyError(err).Kind,
				"fails", consecutiveFails, "budget", budget)
			return err
		}
		wait := retryDelay(err, backoff)
		if dir.Action == RetryActionCooldown {
			wait = dir.Wait
		} else if dir.Wait > wait {
			wait = dir.Wait
		}
		j.log.Warn("segment retry", "err", err,
			"kind", protocol.ClassifyError(err).Kind,
			"action", dir.Action, "wait", wait,
			"fails", consecutiveFails, "budget", budget)
		if waitErr := waitRetry(ctx, wait); waitErr != nil {
			return waitErr
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// downloadFallbackWithRetry 是 streaming 路径（不支持 Range）下的重试包装:
// 业务错误(4xx)立即返回让上层标记 Failed;瞬断则在重试预算内退避重连。

func retryDelay(err error, backoff time.Duration) time.Duration {
	const maxServerHint = 5 * time.Minute
	if hint := protocol.RetryAfter(err); hint > 0 {
		if hint > maxServerHint {
			hint = maxServerHint
		}
		return hint
	}
	return backoff + jitter(backoff)
}

// waitRetry 使用可停止的 Timer；暂停时 time.After 留下的定时器会一直
// 存活到原定触发时间，高并发分片同时取消时会制造一批无意义堆对象。

func waitRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
