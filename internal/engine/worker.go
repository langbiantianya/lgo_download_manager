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

// prefetchedSegment 是一次预取的结果：响应流或打开它时的错误。
type prefetchedSegment struct {
	body io.ReadCloser
	err  error
}

// prefetchEnabled 报告是否启用预取：nil 表示默认启用。
func (j *Job) prefetchEnabled() bool {
	return j.opts.Prefetch == nil || *j.opts.Prefetch
}

// segmentWorker 跑一个 worker 的完整生命周期：从队列领取分片、预取下一片、
// 下载直到队列为空或出错。返回 nil 表示该 worker 把事情做完了。
func (j *Job) segmentWorker(ctx context.Context, q *segmentQueue, prefetch bool,
	bytesDone *atomic.Int64, chunksDone *atomic.Int32, active *atomic.Int32) error {
	// workerCtx 专用于预取请求：worker 退出时用它立刻取消预取，
	// 避免连接泄漏或等待超时。
	workerCtx, workerCancel := context.WithCancel(ctx)
	defer workerCancel()

	streamer, canPrefetch := j.driver.(protocol.ChunkStreamer)
	// prefetch 由 Run 按「剩余分片数 > worker 数」判定：分片太少时预取会
	// 从别的 worker 手里抢走唯一一片活，反而让并发塌成 1 路。
	usePrefetch := prefetch && canPrefetch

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
			body io.ReadCloser
			pErr error
		)
		if nextCh != nil {
			p := <-nextCh
			nextCh = nil
			body, pErr = p.body, p.err
		}

		// 立刻为下一片发起预取：等当前分片读完时，下一片的响应头与
		// 连接握手早已完成，字节可以直接开流。
		if usePrefetch {
			if nn, ok := q.take(); ok {
				ch := make(chan prefetchedSegment, 1)
				nextIdx = nn
				nextCh = ch
				go func(i int, c chan prefetchedSegment) {
					b, err := j.openSegment(workerCtx, streamer, i)
					c <- prefetchedSegment{body: b, err: err}
				}(nn, ch)
			}
		}

		var err error
		if usePrefetch {
			err = j.downloadSegmentStreamed(ctx, streamer, idx, body, pErr, bytesDone, chunksDone, active)
		} else {
			err = j.downloadSegmentLegacy(ctx, idx, bytesDone, chunksDone, active)
		}
		if err != nil {
			return err
		}
	}
}

// openSegment 打开分片的响应流。起点取该分片当前进度，因此重试时
// 自动从断点继续。返回 (nil, nil) 表示该分片已经完成。
func (j *Job) openSegment(ctx context.Context, streamer protocol.ChunkStreamer, idx int) (io.ReadCloser, error) {
	j.mu.Lock()
	c := &j.chunks[idx]
	start := atomic.LoadInt64(&c.progress)
	end := c.end
	j.mu.Unlock()
	if start > end {
		return nil, nil
	}
	return streamer.OpenChunk(ctx, start, end)
}

// downloadSegmentLegacy 是不支持预取的驱动走的同步路径：驱动直接把
// 分片写进目标文件。
func (j *Job) downloadSegmentLegacy(ctx context.Context, idx int,
	bytesDone *atomic.Int64, chunksDone *atomic.Int32, active *atomic.Int32) error {
	return j.retrySegment(ctx, func() error {
		j.mu.Lock()
		c := &j.chunks[idx]
		start := atomic.LoadInt64(&c.progress)
		end := c.end
		j.mu.Unlock()
		if start > end {
			chunksDone.Add(1)
			return nil
		}

		active.Store(int32(idx))
		callCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var throttleErr error
		err := j.driver.DownloadChunk(callCtx, start, end, j.dest, func(n int) {
			if throttleErr = j.throttle(callCtx, n); throttleErr != nil {
				cancel()
				return
			}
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
		return err
	})
}

// downloadSegmentStreamed 是预取路径：把已经打开的分片流写到目标文件。
// preopened/preopenErr 是预取得到的流（可能带错误）；用掉之后重试会
// 重新打开。
func (j *Job) downloadSegmentStreamed(ctx context.Context, streamer protocol.ChunkStreamer, idx int,
	preopened io.ReadCloser, preopenErr error,
	bytesDone *atomic.Int64, chunksDone *atomic.Int32, active *atomic.Int32) error {
	return j.retrySegment(ctx, func() error {
		j.mu.Lock()
		c := &j.chunks[idx]
		start := atomic.LoadInt64(&c.progress)
		end := c.end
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
		preopened, preopenErr = nil, nil
		if body == nil && openErr == nil {
			var err error
			body, err = streamer.OpenChunk(ctx, start, end)
			if err != nil {
				return err
			}
		}
		if openErr != nil {
			return openErr
		}
		defer body.Close()

		active.Store(int32(idx))
		want := end - start + 1
		var throttleErr error
		n, err := protocol.CopyRangeBody(body, j.dest, start, want, func(n int) {
			if throttleErr = j.throttle(ctx, n); throttleErr != nil {
				return
			}
			bytesDone.Add(int64(n))
			atomic.AddInt64(&c.progress, int64(n))
		})
		if throttleErr != nil {
			return throttleErr
		}
		if err != nil {
			return err
		}
		if n != want {
			return fmt.Errorf("segment %d stopped at %d, want through %d: %w",
				idx, start+n-1, end, protocol.ErrUnexpectedEOF)
		}
		chunksDone.Add(1)
		return nil
	})
}

// retrySegment 按指数退避重试一个分片的下载；attempt 返回 nil 表示该分片
// 已经完成。
func (j *Job) retrySegment(ctx context.Context, attempt func() error) error {
	backoff := 500 * time.Millisecond
	consecutiveFails := 0
	for {
		if j.stopped.Load() || ctx.Err() != nil {
			return ctx.Err()
		}
		err := attempt()
		if err == nil {
			return nil
		}
		if j.stopped.Load() || ctx.Err() != nil {
			return ctx.Err()
		}
		if protocol.IsTerminal(err) {
			j.log.Warn("segment terminal error", "err", err)
			return err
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
