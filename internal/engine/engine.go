// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package engine 将统一的 ProtocolDriver 和字节区间规划
// 转换为对一个预分配输出文件的并发、可恢复写入。
//
// 本文件只负责 Job 的生命周期与 worker 池编排；分片规划见 plan.go，
// 单分片的下载与限速见 chunk.go，速度计算见 progress.go，重试与退避
// 见 retry.go。
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"lgo_download_manager/internal/protocol"
)

type Progress struct {
	TaskID           string
	TotalSize        int64
	DownloadedBytes  int64
	SpeedBPS         float64
	CompletedChunks  int
	ActiveChunkIndex int
}

type Options struct {
	ChunkCount    int
	ChunkSizes    []int64
	ResumeFrom    []int64
	MinChunkSize  int64
	Progress      func(Progress)
	ProgressEvery time.Duration
	TaskID        string
	// MaxRetries 是单分片/单流的连续失败预算；0 使用默认值。
	MaxRetries            int
	OnChunkCountDecreased func(newCount int)
	// OnPlanChanged 在引擎合并或重新规划其分片时触发
	// (例如当服务器不支持字节区间时,引擎回退到单个流式分片)。
	// 该回调以新的 [start0,end0,start1,end1,...] 区间对作为参数调用。
	OnPlanChanged func(ranges []int64)
	// RateLimiter 是所有 HTTP/FTP 任务共享的下载限速器。限速在已读取
	// 数据写入后、进度上报前执行，通过阻塞 protocol 回调形成背压。
	RateLimiter *rate.Limiter
	// Logger 是 engine 内部的诊断输出通道(分片重规划/错误等);
	// 业务侧应传 internal/logging.L() 以统一进入 lgdm 日志系统。
	// 留空时静默,不向任何 handler 写。
	Logger *slog.Logger
	// SegmentLimit 是每个并发线程允许规划的分片数上限；0 使用默认值 16。
	// 它限制向服务器发起的请求总数，避免超大文件产生过多分片。
	SegmentLimit int
	// SpeedWindow 是速度滑动窗口；0 表示默认 4×ProgressEvery。
	// 窗口越长速度曲线越平滑，但对突发变化的反应越迟钝。
	SpeedWindow time.Duration
}

func (o *Options) defaults() {
	if o.ChunkCount <= 0 {
		o.ChunkCount = 4
	}
	if o.MinChunkSize <= 0 {
		o.MinChunkSize = 1 << 20
	}
	if o.ProgressEvery <= 0 {
		o.ProgressEvery = 250 * time.Millisecond
	}
	if o.SpeedWindow <= 0 {
		o.SpeedWindow = 4 * o.ProgressEvery
	}
	if o.MaxRetries <= 0 {
		o.MaxRetries = maxChunkRetries
	}
	if o.SegmentLimit <= 0 {
		o.SegmentLimit = 16
	}
}

// silentLogger 是默认占位:写向 io.Discard,保证 engine 在调用方
// 没传 Logger 时不会去申请默认 stdout。

func silentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type Job struct {
	driver     protocol.ProtocolDriver
	dest       *os.File
	total      int64
	opts       Options
	chunks     []chunk
	stopped    atomic.Bool
	mu         sync.Mutex
	chunkCount int
	log        *slog.Logger
}

const oneMiB = 1 << 20

type chunk struct {
	idx      int
	start    int64
	end      int64
	progress int64
}

// NewJob 构造一个分片下载任务。
//
// 所有权约定：dest 由调用方持有并负责 Close（调度器在引擎 goroutine 退出时
// 关闭它）；Job.Close() 只关闭 driver。Run 只通过 WriteAt 写入 dest，
// 因此 dest 必须支持随机写且已按 total 预分配。

func NewJob(driver protocol.ProtocolDriver, total int64, dest *os.File, opts Options) *Job {
	opts.defaults()
	if opts.Logger == nil {
		opts.Logger = silentLogger()
	}
	j := &Job{
		driver:     driver,
		dest:       dest,
		total:      total,
		opts:       opts,
		chunkCount: opts.ChunkCount,
		log:        opts.Logger,
	}
	j.plan()
	return j
}

func (j *Job) IsStopped() bool { return j.stopped.Load() }

func (j *Job) Stop() { j.stopped.Store(true) }

func (j *Job) Run(ctx context.Context, useRange bool) error {
	j.stopped.Store(false)

	j.mu.Lock()
	if len(j.chunks) == 0 {
		j.mu.Unlock()
		return errors.New("engine: empty chunk plan")
	}
	j.mu.Unlock()

	if err := j.sanityCheck(); err != nil {
		return err
	}

	j.mu.Lock()
	j.log.Info("starting download", "total", j.total, "range", useRange, "maxChunks", j.chunkCount)
	j.mu.Unlock()

	// bytesDone 是本次会话累计写入的字节；resumed 是会话开始前磁盘上
	// 已有的字节数。Progress 上报的是两者之和，因此断点续传时 UI 不会回退。
	var (
		bytesDone  atomic.Int64
		chunksDone atomic.Int32
		activeIdx  atomic.Int32
		resumed    atomic.Int64
	)
	resumed.Store(j.resumedBytes())
	j.mu.Lock()
	for i := range j.chunks {
		if j.chunks[i].progress > j.chunks[i].end {
			chunksDone.Add(1)
		}
	}
	j.mu.Unlock()

	// 进度与速度由独立节拍驱动：即使这一拍没有任何字节到达，也照常
	// 上报（速度如实为 0），避免界面保留上一次的陈旧读数。
	meter := newSpeedMeter(int(j.opts.SpeedWindow / j.opts.ProgressEvery))
	stopProgress := make(chan struct{})
	var progressWG sync.WaitGroup
	progressWG.Add(1)
	go func() {
		defer progressWG.Done()
		ticker := time.NewTicker(j.opts.ProgressEvery)
		defer ticker.Stop()
		for {
			select {
			case <-stopProgress:
				return
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				j.reportProgress(now, &bytesDone, &chunksDone, &activeIdx, meter, &resumed)
			}
		}
	}()
	defer func() {
		close(stopProgress)
		progressWG.Wait()
	}()

	j.mu.Lock()
	isStreaming := j.total <= 0 || !useRange || (len(j.chunks) == 1 && j.chunks[0].end == -1)
	j.mu.Unlock()

	// runStreaming 从字节 0 全量覆盖为单个流式分片。它同时用于没有
	// Range 的来源，以及服务端在真实分片请求中临时忽略 Range 的降级路径。
	// 不论磁盘上是否留有旧进度，都必须从头写入；否则会把响应开头写到
	// 中途偏移，制造不可恢复的空洞。
	runStreaming := func(progress int64) error {
		j.mu.Lock()
		end := int64(-1)
		if j.total > 0 {
			end = j.total - 1
		}
		if progress > 0 {
			// 不支持 Range 的来源不能从半途继续：响应一定从字节 0
			// 开始，旧偏移只会制造空洞和错位文件。从头覆盖是唯一安全
			// 的回退方式；支持 Range 时会在重试阶段返回 206 续传。
			progress = 0
		}
		j.chunks = []chunk{{idx: 0, start: progress, end: end, progress: progress}}
		plan := [2]int64{progress, end}
		j.mu.Unlock()

		bytesDone.Store(0)
		chunksDone.Store(0)
		resumed.Store(0)
		meter.reset()
		if err := j.dest.Truncate(0); err != nil {
			return fmt.Errorf("engine: truncate before streaming restart: %w", err)
		}

		// 回调不持锁调用：调度器会在回调里访问引擎与数据库。
		if j.opts.OnPlanChanged != nil {
			j.opts.OnPlanChanged([]int64{plan[0], plan[1]})
		}
		stopErr := downloadFallbackWithRetry(ctx, j, j.streamingChunk(), &bytesDone)
		if j.opts.Progress != nil {
			total := j.total
			completedChunks := 0
			if stopErr == nil {
				completedChunks = 1
			}
			if total <= 0 && stopErr == nil {
				total = bytesDone.Load()
			}
			j.opts.Progress(Progress{
				TaskID:          j.opts.TaskID,
				TotalSize:       total,
				DownloadedBytes: bytesDone.Load() + resumed.Load(),
				CompletedChunks: completedChunks,
			})
		}
		return stopErr
	}

	if isStreaming {
		// 将计划合并为覆盖整个文件的单个分片，这样 Chunks() 只在一个
		// 分片上报告进度，而不是 N 个分片中只有 chunks[0] 真正被写入。
		j.mu.Lock()
		var progress int64
		if len(j.chunks) > 0 {
			progress = j.chunks[0].progress
		}
		j.mu.Unlock()
		return runStreaming(progress)
	}

	// ---- 分片路径：worker 池 ----
	//
	// 以温和的并行度起步（最多 4 路），避免大分片场景前半程完全串行；
	// 出现非终态失败时立即减半，成功后再逐步恢复。
	//
	// 关键：重新规划必须在所有在跑的分片退出之后进行。此前实现收到第一个
	// 错误就立刻重规划并重启分片，旧 goroutine 仍在写同一区间，导致重复
	// 下载与 bytesDone 重复计数。
	maxConc := j.chunkConcurrencyLimit()
	target := min(4, maxConc)
	backoff := time.Second
	rounds := 0

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if j.stopped.Load() {
			return errJobStopped
		}

		queue := j.unfinishedIndexes()
		if len(queue) == 0 {
			// 全部完成：补一次速度归零的终态进度。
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

		roundCtx, roundCancel := context.WithCancel(ctx)
		results := make(chan error, len(queue))
		var wg sync.WaitGroup
		inflight := 0
		var lastErr error

		for {
			for inflight < target && len(queue) > 0 {
				idx := queue[0]
				queue = queue[1:]
				inflight++
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					// results 容量足够，worker 永不阻塞。
					results <- j.downloadChunk(roundCtx, idx, &bytesDone, &chunksDone)
				}(idx)
			}
			if inflight == 0 {
				break
			}
			err := <-results
			inflight--
			if err == nil {
				// 成功完成一路：允许再开一路（保守增长）。
				if target < maxConc {
					target++
				}
				continue
			}
			lastErr = err
			if !protocol.IsTerminal(err) {
				// 非终态错误不应打断其它健康分片。停止派发新分片，
				// 让已在途请求完成并保留其进度，随后再统一重规划。
				for inflight > 0 {
					drainErr := <-results
					inflight--
					if drainErr == nil {
						if target < maxConc {
							target++
						}
						continue
					}
					if protocol.IsTerminal(drainErr) {
						lastErr = drainErr
						roundCancel()
					}
				}
			}
			break
		}
		roundCancel()
		// 等本轮所有分片真正退出，之后才能安全地重新规划。
		wg.Wait()

		if err := ctx.Err(); err != nil {
			return err
		}
		if j.stopped.Load() {
			return errJobStopped
		}
		if lastErr == nil {
			// 本轮队列已空且无错误：回到外层判断是否全部完成。
			continue
		}
		if errors.Is(lastErr, protocol.ErrRangeUnavailable) {
			// 探测阶段可能被代理或短暂的服务端行为误导。已经退出的分片
			// 可能留下零散字节，但全量流从 0 开始并覆盖到 EOF 后仍是
			// 完整文件；此时绝不能把后续 200 响应当作 206 续写。
			j.log.Warn("server stopped honoring byte ranges; restarting as a stream", "err", lastErr)
			return runStreaming(0)
		}
		if protocol.IsTerminal(lastErr) {
			return lastErr
		}
		rounds++
		if rounds > maxReplanRounds {
			j.log.Warn("giving up after replan rounds", "rounds", rounds-1, "err", lastErr)
			return lastErr
		}
		old := target
		target /= 2
		if target < 1 {
			target = 1
		}
		if old != target {
			j.log.Warn("reducing chunk concurrency", "old", old, "new", target, "err", lastErr)
			if j.opts.OnChunkCountDecreased != nil {
				j.opts.OnChunkCountDecreased(target)
			}
		} else {
			j.log.Warn("chunk error", "err", lastErr)
		}
		// 回调不持锁调用：调度器会在回调里访问引擎与数据库。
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

// reportProgress 采样一次进度并上报：速度取滑动窗口平均，
// 字节数为本次会话写入量加上会话开始前磁盘上已有的量。
func (j *Job) reportProgress(now time.Time, bytesDone *atomic.Int64, chunksDone *atomic.Int32,
	activeIdx *atomic.Int32, meter *speedMeter, resumed *atomic.Int64) {
	if j.opts.Progress == nil {
		return
	}
	cur := bytesDone.Load()
	j.opts.Progress(Progress{
		TaskID:           j.opts.TaskID,
		TotalSize:        j.total,
		DownloadedBytes:  cur + resumed.Load(),
		SpeedBPS:         meter.sample(now, cur),
		CompletedChunks:  int(chunksDone.Load()),
		ActiveChunkIndex: int(activeIdx.Load()),
	})
}

// streamingChunk 返回流式路径当前使用的那个分片。

func (j *Job) streamingChunk() *chunk {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.chunks) == 0 {
		return &chunk{idx: 0, start: 0, end: -1}
	}
	return &j.chunks[0]
}

// downloadChunk 运行单个分片的重试循环。返回 nil 表示该分片已完成；
// 返回错误表示它遇到终态错误或已耗尽重试预算。
//
// 调用方须保证计划（j.chunks）在本次调用期间不变：重新规划只会在
// 所有分片退出后（wg.Wait 之后）进行。

func (j *Job) Close() error { return j.driver.Close() }

// maxChunkRetries 限制单 chunk 或 streaming 路径上的连续失败次数。
// 超过此次数后,engine 把 lastErr 返回给 scheduler.fail(),任务变为 Failed。

func (j *Job) sanityCheck() error {
	_, err := j.dest.Stat()
	return err
}
