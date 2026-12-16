// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件实现分片 worker 池与预取流水线：worker 从共享队列领取分片，
// 在下载当前分片的同时把下一个分片的请求发出去，消除分片交接时的
// 速度空档。不支持预取的驱动自动退回同步下载路径。
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"lgo_download_manager/internal/protocol"
)

// segmentQueue 是所有 worker 共享的分片队列。
//
// halt 之后不再派发新分片，但已经在途的分片会跑完并保留各自进度，
// 调用方可以据此安全地重新规划。
type segmentQueue struct {
	mu    sync.Mutex
	items []int
	stop  bool
}

func (q *segmentQueue) take() (int, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stop || len(q.items) == 0 {
		return 0, false
	}
	idx := q.items[0]
	q.items = q.items[1:]
	return idx, true
}

// halt 停止派发新分片。重复调用是安全的。
func (q *segmentQueue) halt() {
	q.mu.Lock()
	q.stop = true
	q.mu.Unlock()
}

// prefetchedSegment 是一次预取的结果：响应流或打开它时的错误，
// 以及响应头声明的区间摘要（启用分片级校验时使用）。
type prefetchedSegment struct {
	body      io.ReadCloser
	algorithm string
	digest    string
	err       error
	openedAt  time.Time // 预取请求发起的时刻，用于估算 TTFB
}

// prefetchEnabled 报告是否启用预取：nil 表示默认启用。
func (j *Job) prefetchEnabled() bool {
	return j.opts.Prefetch == nil || *j.opts.Prefetch
}

// segmentWorker 跑一个 worker 的完整生命周期：从队列领取分片、预取下一片、
// 下载直到队列为空或出错。返回 nil 表示该 worker 把事情做完了。
func (j *Job) segmentWorker(ctx context.Context, q *segmentQueue, prefetch bool,
	bytesDone *atomic.Int64, chunksDone *atomic.Int32, active *atomic.Int32, resumed *atomic.Int64) error {
	// workerCtx 专用于预取请求：worker 退出时用它立刻取消预取，
	// 避免连接泄漏或等待超时。
	workerCtx, workerCancel := context.WithCancel(ctx)
	defer workerCancel()

	canStream := j.primarySupportsStream()
	// prefetch 由 Run 按「剩余分片数 > worker 数」判定：分片太少时预取会
	// 从别的 worker 手里抢走唯一一片活，反而让并发塌成 1 路。
	usePrefetch := prefetch && canStream
	// 启用分片级校验时必须走流式路径：只有区间流响应才带区间摘要头。
	useStreamed := usePrefetch || (j.opts.VerifyChunkDigest && canStream)

	var (
		nextIdx = -1
		nextCh  chan prefetchedSegment
	)
	defer func() {
		// 退出前收掉预取中的请求，否则会泄漏连接。先取消再等结果，
		// 否则一次慢响应的 OpenChunk 会把退出拖到响应头超时。
		if nextCh != nil {
			workerCancel()
			p := <-nextCh
			if p.body != nil {
				_ = p.body.Close()
			}
		}
	}()

	for {
		idx := nextIdx
		if idx < 0 {
			var ok bool
			idx, ok = q.take()
			if !ok {
				return nil
			}
		}
		nextIdx = -1

		// 拿到这一片的流：预取好的直接用，否则同步打开。
		var (
			body              io.ReadCloser
			pErr              error
			openedAt          time.Time
			preAlg, preDigest string
		)
		if nextCh != nil {
			p := <-nextCh
			nextCh = nil
			body, pErr, openedAt = p.body, p.err, p.openedAt
			preAlg, preDigest = p.algorithm, p.digest
		}

		// 立刻为下一片发起预取：等当前分片读完时，下一片的响应头与
		// 连接握手早已完成，字节可以直接开流。
		if usePrefetch {
			if nn, ok := q.take(); ok {
				ch := make(chan prefetchedSegment, 1)
				nextIdx = nn
				nextCh = ch
				go func(i int, c chan prefetchedSegment) {
					start := time.Now()
					b, alg, dig, err := j.openSegment(workerCtx, i)
					c <- prefetchedSegment{body: b, algorithm: alg, digest: dig, err: err, openedAt: start}
				}(nn, ch)
			}
		}

		var err error
		if useStreamed {
			err = j.downloadSegmentStreamed(ctx, idx, body, pErr, openedAt, preAlg, preDigest, bytesDone, chunksDone, active, resumed)
		} else {
			err = j.downloadSegmentLegacy(ctx, idx, bytesDone, chunksDone, active, resumed)
		}
		if err != nil {
			return err
		}
	}
}

// openSegment 打开分片的响应流。起点取该分片当前进度与当前源，因此
// 重试/换源后自动从正确位置继续。返回 (nil, "", "", nil) 表示该分片已经完成。
func (j *Job) openSegment(ctx context.Context, idx int) (io.ReadCloser, string, string, error) {
	j.mu.Lock()
	c := &j.chunks[idx]
	start := atomic.LoadInt64(&c.progress)
	end := c.end
	src := c.src
	j.mu.Unlock()
	if start > end {
		return nil, "", "", nil
	}
	drv := j.sourceDriver(src)
	if j.opts.VerifyChunkDigest {
		if ds, ok := drv.(protocol.ChunkDigestStreamer); ok {
			return ds.OpenChunkWithDigest(ctx, start, end)
		}
	}
	streamer, ok := drv.(protocol.ChunkStreamer)
	if !ok {
		return nil, "", "", errSourceNotStreamer
	}
	body, err := streamer.OpenChunk(ctx, start, end)
	return body, "", "", err
}

// downloadSegmentLegacy 是不支持预取的驱动走的同步路径：驱动直接把
// 分片写进目标文件。
func (j *Job) downloadSegmentLegacy(ctx context.Context, idx int,
	bytesDone *atomic.Int64, chunksDone *atomic.Int32, active *atomic.Int32, resumed *atomic.Int64) error {
	return j.retrySegment(ctx, idx, func(attempt int) error {
		j.mu.Lock()
		c := &j.chunks[idx]
		start := atomic.LoadInt64(&c.progress)
		end := c.end
		src := c.src
		j.mu.Unlock()
		if start > end {
			chunksDone.Add(1)
			return nil
		}

		active.Store(int32(idx))
		callCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		attemptStart := time.Now()
		var (
			throttleErr error
			written     int64
			ttfb        time.Duration
		)
		err := j.sourceDriver(src).DownloadChunk(callCtx, start, end, j.dest, func(n int) {
			if throttleErr = j.throttle(callCtx, n); throttleErr != nil {
				cancel()
				return
			}
			if ttfb == 0 {
				ttfb = time.Since(attemptStart)
			}
			written += int64(n)
			bytesDone.Add(int64(n))
			atomic.AddInt64(&c.progress, int64(n))
		})
		if throttleErr != nil {
			err = throttleErr
		}
		if err == nil && atomic.LoadInt64(&c.progress) <= end {
			err = fmt.Errorf("chunk stopped at %d, want through %d: %w",
				atomic.LoadInt64(&c.progress)-1, end, protocol.ErrUnexpectedEOF)
		}
		if err == nil {
			chunksDone.Add(1)
		}
		j.emitChunkSample(ChunkSample{
			TaskID:      j.opts.TaskID,
			Index:       idx,
			Bytes:       written,
			Dur:         time.Since(attemptStart),
			TTFB:        ttfb,
			Err:         err,
			Attempt:     attempt,
			SourceIndex: src,
			SourceURL:   j.sourceURL(src),
		})
		return err
	}, bytesDone, resumed)
}

// downloadSegmentStreamed 是预取路径：把已经打开的分片流写到目标文件。
// preopened/preopenErr 是预取得到的流（可能带错误）；用掉之后重试会
// 重新打开。
func (j *Job) downloadSegmentStreamed(ctx context.Context, idx int,
	preopened io.ReadCloser, preopenErr error, openedAt time.Time,
	preAlg, preDigest string,
	bytesDone *atomic.Int64, chunksDone *atomic.Int32, active *atomic.Int32, resumed *atomic.Int64) error {
	return j.retrySegment(ctx, idx, func(attempt int) error {
		j.mu.Lock()
		c := &j.chunks[idx]
		start := atomic.LoadInt64(&c.progress)
		end := c.end
		src := c.src
		j.mu.Unlock()
		if start > end {
			if preopened != nil {
				_ = preopened.Close()
			}
			chunksDone.Add(1)
			return nil
		}

		body := preopened
		openErr := preopenErr
		requestStart := openedAt
		prefetched := body != nil || openErr != nil
		digestAlg, digestVal := preAlg, preDigest
		preopened, preopenErr, openedAt = nil, nil, time.Time{}
		preAlg, preDigest = "", ""
		if body == nil && openErr == nil {
			requestStart = time.Now()
			var err error
			body, digestAlg, digestVal, err = j.openSegment(ctx, idx)
			if err != nil {
				j.emitChunkSample(ChunkSample{
					TaskID:      j.opts.TaskID,
					Index:       idx,
					Dur:         time.Since(requestStart),
					Err:         err,
					Attempt:     attempt,
					Prefetched:  prefetched,
					SourceIndex: src,
					SourceURL:   j.sourceURL(src),
				})
				return err
			}
			prefetched = false
		}
		if openErr != nil {
			j.emitChunkSample(ChunkSample{
				TaskID:      j.opts.TaskID,
				Index:       idx,
				Dur:         time.Since(requestStart),
				Err:         openErr,
				Attempt:     attempt,
				Prefetched:  prefetched,
				SourceIndex: src,
				SourceURL:   j.sourceURL(src),
			})
			return openErr
		}
		defer body.Close()
		if requestStart.IsZero() {
			requestStart = time.Now()
		}

		active.Store(int32(idx))
		want := end - start + 1
		var (
			throttleErr error
			written     int64
			ttfb        time.Duration
		)
		n, err := protocol.CopyRangeBody(body, j.dest, start, want, func(n int) {
			if throttleErr = j.throttle(ctx, n); throttleErr != nil {
				return
			}
			if ttfb == 0 {
				ttfb = time.Since(requestStart)
			}
			written += int64(n)
			bytesDone.Add(int64(n))
			atomic.AddInt64(&c.progress, int64(n))
		})
		if throttleErr != nil {
			err = throttleErr
		}
		if err == nil && n != want {
			err = fmt.Errorf("segment %d stopped at %d, want through %d: %w",
				idx, start+n-1, end, protocol.ErrUnexpectedEOF)
		}
		if err == nil && j.opts.VerifyChunkDigest && digestAlg != "" && digestVal != "" {
			// 部分服务器在 206 响应上会错误附带整文件摘要；范围不是整个
			// 文件且摘要恰好等于已知整文件摘要时跳过，避免误报。
			skip := (start != 0 || end != j.total-1) &&
				j.opts.WholeDigestAlgorithm != "" && j.opts.WholeDigest != "" &&
				digestAlg == j.opts.WholeDigestAlgorithm && digestVal == j.opts.WholeDigest
			if !skip {
				if verr := protocol.VerifyFileRangeDigest(j.dest, start, end, digestAlg, digestVal); verr != nil {
					// 只回退本次尝试写入的区间：下一次 attempt 从本次起点
					// 重下这一片，已验证前缀/续传字节不受影响。
					j.resetChunkAttemptProgress(idx, start, bytesDone)
					err = verr
				}
			}
		}
		if err == nil {
			chunksDone.Add(1)
		}
		j.emitChunkSample(ChunkSample{
			TaskID:      j.opts.TaskID,
			Index:       idx,
			Bytes:       written,
			Dur:         time.Since(requestStart),
			TTFB:        ttfb,
			Err:         err,
			Attempt:     attempt,
			Prefetched:  prefetched,
			SourceIndex: src,
			SourceURL:   j.sourceURL(src),
		})
		return err
	}, bytesDone, resumed)
}

// emitChunkSample 把一次分片尝试交给可选遥测。Telemetry 为 nil 时零开销返回。
func (j *Job) emitChunkSample(s ChunkSample) {
	if j.opts.Telemetry == nil {
		return
	}
	j.opts.Telemetry.RecordChunk(s)
}

// retrySegment 按指数退避重试一个分片的下载；attempt 返回 nil 表示该分片
// 已经完成。attempt 参数从 1 开始递增。
// RetryController 非 nil 时走自适应预算 + 源级冷却门路径，否则保持旧行为。
func (j *Job) retrySegment(ctx context.Context, idx int, attempt func(attempt int) error, bytesDone, resumed *atomic.Int64) error {
	if j.hasAnyRetryController() {
		return j.retrySegmentControlled(ctx, idx, attempt, bytesDone, resumed)
	}
	return j.retrySegmentLegacy(ctx, idx, attempt, bytesDone, resumed)
}

func (j *Job) retrySegmentLegacy(ctx context.Context, idx int, attempt func(attempt int) error, bytesDone, resumed *atomic.Int64) error {
	backoff := 500 * time.Millisecond
	attempts := 0
	consecutiveFails := 0
	for {
		if j.stopped.Load() || ctx.Err() != nil {
			return ctx.Err()
		}
		attempts++
		err := attempt(attempts)
		if err == nil {
			return nil
		}
		if j.stopped.Load() || ctx.Err() != nil {
			return ctx.Err()
		}
		if protocol.IsTerminal(err) {
			if j.tryFailover(idx, err, bytesDone, resumed) {
				attempts = 0
				consecutiveFails = 0
				backoff = 500 * time.Millisecond
				continue
			}
			j.log.Warn("segment terminal error", "err", err)
			return err
		}
		if len(j.sources) > 1 && (errors.Is(err, protocol.ErrRangeUnavailable) || errors.Is(err, protocol.ErrSourceChanged)) {
			if j.tryFailover(idx, err, bytesDone, resumed) {
				attempts = 0
				consecutiveFails = 0
				backoff = 500 * time.Millisecond
				continue
			}
			return err
		}
		if j.tryFailover(idx, err, bytesDone, resumed) {
			attempts = 0
			consecutiveFails = 0
			backoff = 500 * time.Millisecond
			continue
		}
		consecutiveFails++
		if consecutiveFails >= j.opts.MaxRetries {
			return err
		}
		wait := backoff + jitter(backoff)
		if backoff < 30*time.Second {
			backoff *= 2
		}
		if waitErr := waitRetry(ctx, wait); waitErr != nil {
			return waitErr
		}
	}
}
