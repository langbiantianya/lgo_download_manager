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
	// ETASeconds 是基于三层模型估算的剩余时间（秒）；ETALow/ETAHigh 是
	// 置信区间下/上界。0 表示尚无法估算（刚开始下载或速度为 0）。
	ETASeconds int64
	ETALow     int64
	ETAHigh    int64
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
	// Prefetch 决定是否启用分片预取。nil 表示启用（默认）；显式设为
	// false 可关闭预取，退回「每片一个请求、串行交接」的行为。
	//
	// 预取会在下载当前分片时并行发起下一分片的请求，代价是服务器侧
	// 同时可见的连接数约为线程数的两倍；限制单客户端并发连接数的
	// 服务器上可以关掉它。不支持预取的驱动（FTP）自动忽略该开关。
	Prefetch *bool
	// ConcurrencyController 是可选的自适应并发策略；nil 时走原有的
	// 固定并发 + 出错减半路径，行为与引入该字段前完全一致。
	ConcurrencyController ConcurrencyController
	// Telemetry 接收分片级观测样本；nil 时不采集。
	Telemetry Telemetry
	// RetryController 是可选的自适应重试/熔断策略；nil 时沿用固定预算
	// 与指数退避的旧路径，行为与引入该字段前完全一致。
	RetryController RetryController
	// OnConcurrencyChanged 在自适应并发策略调整目标并发时回调
	// （含出错减半）。回调不持任何引擎锁，可安全写日志或访问调度器。
	OnConcurrencyChanged func(old, new int, reason string)
	// Sources 是多源下载的源池（[0] 为主源）。为空时以 NewJob 的 driver
	// 作为唯一源；长度大于 1 时引擎按分片选源并在失败时换源。
	Sources []Source
	// SourceSelector 为多源任务选择源下标（按画像加权）；nil 时按输入
	// 顺序选择第一个未排除的源。
	SourceSelector SourceSelector
	// VerifyChunkDigest 在来源声明了整文件摘要头时启用分片级摘要校验：
	// 下载响应的区间摘要头与本地分片内容不一致时只重下该分片。成本是
	// 每片完成后额外顺序读一遍该片字节。
	VerifyChunkDigest bool
	// WholeDigestAlgorithm / WholeDigest 是探测到的整文件摘要。用于识别
	// 部分服务器在 206 响应上错误返回整文件摘要的情况（此时跳过区间校验）。
	WholeDigestAlgorithm string
	WholeDigest          string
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
	sources  []Source
	selector SourceSelector
	dest     *os.File
	total    int64
	opts     Options
	chunks   []chunk
	stopped  atomic.Bool
	// sawCooldown 记录本轮是否发生过源级冷却；受控并发路径在下一次
	// 轮次观测时把它当作 HadError 上报，从而使并发按错误回退减半
	// （429/503 冷却结束后以冷却前并发的一半重启）。
	sawCooldown atomic.Bool
	// prefixRecoveries 记录本轮下载因源变化尝试保留前缀的次数；最多一次，
	// 失败后按旧语义全量流式重下。
	prefixRecoveries atomic.Int32
	mu               sync.Mutex
	chunkCount       int
	log              *slog.Logger
}

const oneMiB = 1 << 20

type chunk struct {
	idx      int
	start    int64
	end      int64
	progress int64
	// src 是该分片当前使用的源下标（0 = 主源）。
	src int
	// deadSrcs 是在本分片上已确认不可用的源下标。
	deadSrcs []int
	// srcFails 是当前源上本分片的连续失败次数（守 j.mu）。
	srcFails int
	// initialResumed 是本次会话开始前该分片已从磁盘恢复的字节数；
	// 换源整片回退时用于把恢复字节与本次写入字节分开扣回。
	initialResumed int64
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
	sources := opts.Sources
	if len(sources) == 0 {
		sources = []Source{{Driver: driver, SpliceSafe: true}}
	}
	j := &Job{
		sources:    sources,
		selector:   opts.SourceSelector,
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
	eta := newETAEstimator()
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
				j.reportProgress(now, &bytesDone, &chunksDone, &activeIdx, meter, eta, &resumed)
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

	if ctrl := j.opts.ConcurrencyController; ctrl != nil {
		return j.runControlled(ctx, ctrl, runStreaming, &bytesDone, &chunksDone, &activeIdx, &resumed)
	}

	// ---- 分片路径：worker 池 + 预取流水线 ----
	//
	// 并发从第一秒起跑满：细粒度分片保证每个 worker 都有活干，预取保证
	// 分片交接时没有速度空档。出现非终态失败时立即停止派发新分片并减半，
	// 等本轮所有 worker 退出后再重新规划——旧 goroutine 仍在写同一区间
	// 时重规划会造成重复下载与 bytesDone 重复计数。
	maxConc := j.chunkConcurrencyLimit()
	target := maxConc
	backoff := time.Second
	rounds := 0

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if j.stopped.Load() {
			return errJobStopped
		}

		q := &segmentQueue{items: j.unfinishedIndexes()}
		if len(q.items) == 0 {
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

		// 只有剩余分片多于 worker 数时才值得预取：否则预取会从其它
		// worker 手里抢走唯一一片活，把并发压成串行。
		prefetch := j.prefetchEnabled() && len(q.items) > target

		roundCtx, roundCancel := context.WithCancel(ctx)
		results := make(chan error, target)
		var wg sync.WaitGroup
		for i := 0; i < target; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// results 容量足够，worker 永不阻塞。
				results <- j.segmentWorker(roundCtx, q, prefetch, &bytesDone, &chunksDone, &activeIdx, &resumed)
			}()
		}

		var lastErr error
		for i := 0; i < target; i++ {
			err := <-results
			if err == nil {
				continue
			}
			lastErr = preferRoundError(lastErr, err)
			if protocol.IsTerminal(err) {
				roundCancel()
				continue
			}
			// 非终态错误不打断其它健康分片：停止派发新分片，让在途的
			// 分片跑完并保留进度，随后统一重规划。
			q.halt()
		}
		roundCancel()
		// 等本轮所有 worker 真正退出，之后才能安全地重新规划。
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
		if errors.Is(lastErr, protocol.ErrRangeUnavailable) || errors.Is(lastErr, protocol.ErrSourceChanged) {
			// 源变化但总大小可能未变：先尝试核对已下载前缀是否仍与新源
			// 一致，一致则保留前缀继续下后缀；否则回退到全量流式重下。
			if prefix, ok := j.tryPreservePrefix(ctx); ok {
				j.log.Warn("source changed mid-download; keeping verified prefix", "prefix", prefix, "total", j.total)
				j.keepVerifiedPrefix(prefix, &bytesDone, &chunksDone, &resumed)
				continue
			}
			// 暂停/取消时 tryPreservePrefix 会因上下文取消而失败，不能把
			// 它当作「前缀不一致」进入全量重下并截断已有进度。
			if err := ctx.Err(); err != nil {
				return err
			}
			if j.stopped.Load() {
				return errJobStopped
			}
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
	activeIdx *atomic.Int32, meter *speedMeter, eta *etaEstimator, resumed *atomic.Int64) {
	if j.opts.Progress == nil {
		return
	}
	cur := bytesDone.Load()
	downloaded := cur + resumed.Load()
	speed := meter.sample(now, cur)

	// 尾部修正需要知道剩余分片数与当前并发上限。两者都从引擎当前
	// 计划读取；取数顺序遵守现有锁序（先完成业务计算再取 j.mu）。
	j.mu.Lock()
	chunkCount := len(j.chunks)
	j.mu.Unlock()
	completed := int(chunksDone.Load())
	remainingChunks := chunkCount - completed
	if remainingChunks < 0 {
		remainingChunks = 0
	}
	conc := j.chunkConcurrencyLimit()
	var etaSecs, etaLow, etaHigh int64
	if eta != nil {
		etaSecs, etaLow, etaHigh = eta.estimate(now, downloaded, j.total-downloaded, remainingChunks, conc)
	}
	j.opts.Progress(Progress{
		TaskID:           j.opts.TaskID,
		TotalSize:        j.total,
		DownloadedBytes:  downloaded,
		SpeedBPS:         speed,
		CompletedChunks:  completed,
		ActiveChunkIndex: int(activeIdx.Load()),
		ETASeconds:       etaSecs,
		ETALow:           etaLow,
		ETAHigh:          etaHigh,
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

// Close 关闭所有源驱动，合并错误返回。
func (j *Job) Close() error {
	var errs []error
	for _, src := range j.sources {
		if src.Driver == nil {
			continue
		}
		if err := src.Driver.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// maxChunkRetries 限制单 chunk 或 streaming 路径上的连续失败次数。
// 超过此次数后,engine 把 lastErr 返回给 scheduler.fail(),任务变为 Failed。

func (j *Job) sanityCheck() error {
	_, err := j.dest.Stat()
	return err
}
