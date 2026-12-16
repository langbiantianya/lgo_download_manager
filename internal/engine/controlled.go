// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件实现引擎的受控并发路径：把剩余分片切成若干「批次轮次」，
// 每轮以固定 worker 数跑完一批分片后，把本轮吞吐/错误观测交给
// ConcurrencyController，由策略层给出下一轮的目标并发。
//
// 与旧路径的区别只在「并发是否随观测变化」：分片规划、预取、写入、
// 限速、进度上报全部复用同一套实现。Options.ConcurrencyController
// 为 nil 时根本不会走到这里。
package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"lgo_download_manager/internal/protocol"
)

// chunksPerWorkerPerRound 是每一轮给每个 worker 分配的分片数。
// 2 片可以在轮内继续启用预取（当前片下载时预取下一片），同时让
// 轮次粒度保持足够细，使 AIMD 能在几十秒内观察到吞吐变化。
const chunksPerWorkerPerRound = 2

func (j *Job) runControlled(ctx context.Context, ctrl ConcurrencyController,
	runStreaming func(progress int64) error,
	bytesDone *atomic.Int64, chunksDone *atomic.Int32, activeIdx *atomic.Int32,
	resumed *atomic.Int64) error {
	maxConc := j.chunkConcurrencyLimit()
	target := ctrl.InitialTarget(maxConc)
	if target > maxConc {
		target = maxConc
	}
	if target < 1 {
		target = 1
	}
	ceiling := 0
	backoff := time.Second
	replans := 0

	apply := func(old, new int, reason string) {
		if old == new {
			return
		}
		j.log.Info("adaptive concurrency changed", "old", old, "new", new, "reason", reason)
		if j.opts.OnConcurrencyChanged != nil {
			j.opts.OnConcurrencyChanged(old, new, reason)
		}
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if j.stopped.Load() {
			return errJobStopped
		}

		remaining := j.unfinishedIndexes()
		if len(remaining) == 0 {
			if j.opts.Progress != nil {
				j.opts.Progress(Progress{
					TaskID:          j.opts.TaskID,
					TotalSize:       j.total,
					DownloadedBytes: bytesDone.Load() + resumed.Load(),
					CompletedChunks: int(chunksDone.Load()),
				})
			}
			return nil
		}

		spawn := target
		if spawn > len(remaining) {
			spawn = len(remaining)
		}
		batch := spawn * chunksPerWorkerPerRound
		if batch > len(remaining) {
			batch = len(remaining)
		}
		q := &segmentQueue{items: remaining[:batch]}
		prefetch := j.prefetchEnabled() && len(q.items) > spawn

		roundCtx, roundCancel := context.WithCancel(ctx)
		results := make(chan error, spawn)
		var wg sync.WaitGroup
		roundStart := time.Now()
		roundBytesStart := bytesDone.Load()
		for i := 0; i < spawn; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results <- j.segmentWorker(roundCtx, q, prefetch, bytesDone, chunksDone, activeIdx, resumed)
			}()
		}

		var lastErr error
		for i := 0; i < spawn; i++ {
			err := <-results
			if err == nil {
				continue
			}
			lastErr = preferRoundError(lastErr, err)
			if protocol.IsTerminal(err) {
				roundCancel()
				continue
			}
			q.halt()
		}
		roundCancel()
		wg.Wait()

		if err := ctx.Err(); err != nil {
			return err
		}
		if j.stopped.Load() {
			return errJobStopped
		}

		roundDur := time.Since(roundStart)
		roundBytes := bytesDone.Load() - roundBytesStart
		throughput := 0.0
		if roundDur > 0 {
			throughput = float64(roundBytes) / roundDur.Seconds()
		}
		remainingAfter := len(j.unfinishedIndexes())

		if lastErr == nil {
			if remainingAfter == 0 {
				continue
			}
			upd := ctrl.ObserveRound(ConcurrencyObservation{
				State: ConcurrencyState{
					Target:          target,
					Ceiling:         ceiling,
					Floor:           1,
					RemainingChunks: remainingAfter,
				},
				RoundBytes:    roundBytes,
				RoundDuration: roundDur,
				ThroughputBPS: throughput,
				HadError:      j.sawCooldown.Swap(false),
			})
			if upd.Ceiling > 0 {
				ceiling = upd.Ceiling
			}
			next := clampConcurrency(upd.Target, maxConc, remainingAfter)
			apply(target, next, upd.Reason)
			target = next
			continue
		}

		if errors.Is(lastErr, protocol.ErrRangeUnavailable) || errors.Is(lastErr, protocol.ErrSourceChanged) {
			if prefix, ok := j.tryPreservePrefix(ctx); ok {
				j.log.Warn("source changed mid-download; keeping verified prefix", "prefix", prefix, "total", j.total)
				j.keepVerifiedPrefix(prefix, bytesDone, chunksDone, resumed)
				continue
			}
			// 暂停/取消导致的探测失败不是前缀不一致，不要截断已有文件。
			if err := ctx.Err(); err != nil {
				return err
			}
			if j.stopped.Load() {
				return errJobStopped
			}
			j.log.Warn("server stopped honoring byte ranges; restarting as a stream", "err", lastErr)
			return runStreaming(0)
		}
		if protocol.IsTerminal(lastErr) {
			return lastErr
		}

		replans++
		if replans > maxReplanRounds {
			j.log.Warn("giving up after replan rounds", "rounds", replans-1, "err", lastErr)
			return lastErr
		}

		j.sawCooldown.Store(false)
		upd := ctrl.ObserveRound(ConcurrencyObservation{
			State: ConcurrencyState{
				Target:          target,
				Ceiling:         ceiling,
				Floor:           1,
				RemainingChunks: remainingAfter,
			},
			RoundBytes:    roundBytes,
			RoundDuration: roundDur,
			ThroughputBPS: throughput,
			HadError:      true,
		})
		if upd.Ceiling > 0 {
			ceiling = upd.Ceiling
		}
		next := clampConcurrency(upd.Target, maxConc, remainingAfter)
		if next < target {
			j.log.Warn("reducing chunk concurrency", "old", target, "new", next, "reason", upd.Reason, "err", lastErr)
			if j.opts.OnChunkCountDecreased != nil {
				j.opts.OnChunkCountDecreased(next)
			}
		} else {
			j.log.Warn("chunk error", "err", lastErr, "reason", upd.Reason)
		}
		apply(target, next, upd.Reason)
		target = next

		ranges := j.replan()
		if j.opts.OnPlanChanged != nil {
			j.opts.OnPlanChanged(ranges)
		}
		wait := retryDelay(lastErr, backoff)
		if backoff < 30*time.Second {
			backoff *= 2
		}
		if waitErr := waitRetry(ctx, wait); waitErr != nil {
			return waitErr
		}
	}
}

func clampConcurrency(n, maxConc, remaining int) int {
	if n < 1 {
		n = 1
	}
	if maxConc < 1 {
		maxConc = 1
	}
	if n > maxConc {
		n = maxConc
	}
	if remaining > 0 && n > remaining {
		n = remaining
	}
	return n
}
