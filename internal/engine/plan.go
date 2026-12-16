// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件负责分片规划与重规划：把总字节数切成可并发的工作单元，并在
// 失败后按需重划尚未完成的部分。
package engine

import (
	"sync/atomic"
)

func (j *Job) plan() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.planLocked()
}

// segmentCount 根据总大小、最小分片大小与最大并发数计算逻辑分片数。
//
// 规则：
//   - 片数不超过 total/minChunkSize，保证每一片都不小于 minChunkSize；
//   - 片数向下取整到 maxConc 的倍数，使每个 worker 拿到相同数量的片，
//     下载尾部仍然保持满并发（不需要动态拆段）；
//   - 片数不超过 maxConc*limit，避免请求数随文件大小失控。
//
// 文件小到片数不足 maxConc 时返回实际片数：此时并发本来就铺不满。
func segmentCount(total, minChunkSize int64, maxConc, limit int) int {
	if maxConc < 1 {
		maxConc = 1
	}
	if limit < 1 {
		limit = 1
	}
	if minChunkSize < 1 {
		minChunkSize = 1
	}
	if total <= 0 {
		return 1
	}
	n := int(total / minChunkSize)
	if n < 1 {
		n = 1
	}
	if n < maxConc {
		return n
	}
	// 向下取整到并发的倍数：尾部也保持满并发。
	n = (n / maxConc) * maxConc
	if maxAllowed := maxConc * limit; n > maxAllowed {
		n = maxAllowed
	}
	return n
}

// planLocked 是 plan 的主体，调用方须持有 j.mu。

func (j *Job) planLocked() {
	j.chunks = nil

	if len(j.opts.ChunkSizes) > 0 {
		for i := 0; i+1 < len(j.opts.ChunkSizes); i += 2 {
			start := j.opts.ChunkSizes[i]
			end := j.opts.ChunkSizes[i+1]
			progress := start
			if i/2 < len(j.opts.ResumeFrom) {
				progress += j.opts.ResumeFrom[i/2]
				if progress < start {
					progress = start
				}
				if progress > end {
					progress = end + 1
				}
			}
			c := chunk{idx: i / 2, start: start, end: end, progress: progress}
			if d := progress - start; d > 0 {
				c.initialResumed = d
			}
			j.assignSourceForChunkLocked(&c)
			j.chunks = append(j.chunks, c)
		}
		return
	}
	if j.total <= 0 {
		j.chunks = append(j.chunks, chunk{idx: 0, start: 0, end: -1})
		return
	}
	// 文件小于 1 MiB：不分块，单个流式 chunk。
	if j.total < oneMiB {
		progress := int64(0)
		if len(j.opts.ResumeFrom) > 0 {
			progress = j.opts.ResumeFrom[0]
			if progress < 0 {
				progress = 0
			}
			if progress > j.total {
				progress = j.total
			}
		}
		c := chunk{idx: 0, start: 0, end: j.total - 1, progress: progress}
		if d := progress; d > 0 {
			c.initialResumed = d
		}
		j.assignSourceForChunkLocked(&c)
		j.chunks = append(j.chunks, c)
		return
	}

	// 文件大于等于 1 MiB 但小于 MinChunkSize：
	// 按 ChunkCount 等分，忽略 MinChunkSize。
	if j.total < j.opts.MinChunkSize {
		n := j.chunkCount
		if n <= 0 {
			n = 1
		}
		step := j.total / int64(n)
		rem := j.total % int64(n)
		start := int64(0)
		for i := 0; i < n; i++ {
			size := step
			if i == n-1 {
				size += rem
			}
			end := start + size - 1
			c := chunk{idx: i, start: start, end: end, progress: start}
			if i < len(j.opts.ResumeFrom) {
				c.progress = c.start + j.opts.ResumeFrom[i]
				if c.progress < c.start {
					c.progress = c.start
				}
				if c.progress > c.end {
					c.progress = c.end + 1
				}
			}
			if d := c.progress - c.start; d > 0 {
				c.initialResumed = d
			}
			j.assignSourceForChunkLocked(&c)
			j.chunks = append(j.chunks, c)
			start = end + 1
		}
		return
	}

	// 文件大于等于 MinChunkSize：每片至少 MinChunkSize，
	// 片数取并发数的倍数（尾部满并发），并受 SegmentLimit 上限约束。
	maxConc := max(j.chunkCount, 1)
	var n int
	if len(j.opts.ResumeFrom) > 0 {
		// 兼容旧版本任务：历史 ChunkProgress 是按 ChunkCount 个等分块
		// 记录的。此时保持旧切分，避免把偏移套到另一套边界上。
		// ceil 用除法+余数计算，避免 total 接近 MaxInt64 时加法溢出。
		ceilN := int(j.total / j.opts.MinChunkSize)
		if j.total%j.opts.MinChunkSize != 0 {
			ceilN++
		}
		n = min(ceilN, maxConc)
	} else {
		n = segmentCount(j.total, j.opts.MinChunkSize, maxConc, j.opts.SegmentLimit)
	}
	if n < 1 {
		n = 1
	}
	step := j.total / int64(n)
	rem := j.total % int64(n)
	start := int64(0)
	for i := 0; i < n; i++ {
		size := step
		if i == n-1 {
			size += rem
		}
		end := start + size - 1
		c := chunk{idx: i, start: start, end: end, progress: start}
		if i < len(j.opts.ResumeFrom) {
			c.progress = c.start + j.opts.ResumeFrom[i]
			if c.progress < c.start {
				c.progress = c.start
			}
			if c.progress > c.end {
				c.progress = c.end + 1
			}
		}
		if d := c.progress - c.start; d > 0 {
			c.initialResumed = d
		}
		j.assignSourceForChunkLocked(&c)
		j.chunks = append(j.chunks, c)
		start = end + 1
	}
}

// resumedBytes 返回本次会话开始前磁盘上已有的字节数。plan() 已把
// ResumeFrom 折算进每个分片的 progress，因此这里按「分片内已完成字节」
// 求和即可——不能直接累加 ResumeFrom/ChunkSizes，否则在流式（total<=0）
// 或显式分片场景下会把未落盘的字节也算进去。

func (j *Job) resumedBytes() int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	var n int64
	for i := range j.chunks {
		if d := j.chunks[i].progress - j.chunks[i].start; d > 0 {
			n += d
		}
	}
	return n
}

// chunkConcurrencyLimit 返回分片路径允许的最大并发（受配置与实际分片数限制）。

func (j *Job) chunkConcurrencyLimit() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	n := j.chunkCount
	if n < 1 {
		n = 1
	}
	if n > len(j.chunks) {
		n = len(j.chunks)
	}
	if n < 1 {
		n = 1
	}
	return n
}

// unfinishedIndexes 返回当前计划中尚未完成的分片下标。

func (j *Job) unfinishedIndexes() []int {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]int, 0, len(j.chunks))
	for i := range j.chunks {
		if atomic.LoadInt64(&j.chunks[i].progress) <= j.chunks[i].end {
			out = append(out, i)
		}
	}
	return out
}

// replan 按每个分片已完成的偏移重新切分剩余区间，返回新的
// [start0,end0,start1,end1,...]。必须在所有写者停止后调用（调用方保证）。

func (j *Job) replan() []int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	// 保留每个分片已选定的源与换源状态：重规划只重切分片边界，不重置
	// 多源分配（planLocked 新建的 chunk 默认回主源）。
	old := append([]chunk(nil), j.chunks...)
	resume := make([]int64, len(j.chunks))
	ranges := make([]int64, 0, 2*len(j.chunks))
	for i := range j.chunks {
		d := atomic.LoadInt64(&j.chunks[i].progress) - j.chunks[i].start
		if d < 0 {
			d = 0
		}
		resume[i] = d
		ranges = append(ranges, j.chunks[i].start, j.chunks[i].end)
	}
	j.opts.ChunkSizes = ranges
	j.opts.ResumeFrom = resume
	j.planLocked()
	for i := range j.chunks {
		if i < len(old) {
			j.chunks[i].src = old[i].src
			j.chunks[i].deadSrcs = old[i].deadSrcs
			j.chunks[i].srcFails = old[i].srcFails
			j.chunks[i].initialResumed = old[i].initialResumed
		}
	}
	ranges = ranges[:0]
	for i := range j.chunks {
		ranges = append(ranges, j.chunks[i].start, j.chunks[i].end)
	}
	return ranges
}

// Chunks 返回当前分片进度的快照。持锁读取，避免与 plan()/replan()
// 的切片重建竞争（调度器会在刷盘与事件路径上调用它）。

func (j *Job) Chunks() []ChunkSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]ChunkSnapshot, len(j.chunks))
	for i := range j.chunks {
		c := &j.chunks[i]
		out[i] = ChunkSnapshot{
			Index:    c.idx,
			Start:    c.start,
			End:      c.end,
			Progress: atomic.LoadInt64(&c.progress),
		}
	}
	return out
}

type ChunkSnapshot struct {
	Index    int
	Start    int64
	End      int64
	Progress int64
}

// ChunkProgress 把各分片已完成的字节数（相对分片起点）写入 dst，
// 必要时扩容后返回。
//
// 与 Chunks() 不同，它不分配任何快照结构体：调度器每 250ms 采样一次
// 分片进度，复用同一块缓冲区即可，避免为运行中的每个任务持续制造
// 8 字节 × 分片数 的堆对象。
func (j *Job) ChunkProgress(dst []int64) []int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	if cap(dst) < len(j.chunks) {
		dst = make([]int64, len(j.chunks))
	}
	dst = dst[:len(j.chunks)]
	for i := range j.chunks {
		c := &j.chunks[i]
		d := atomic.LoadInt64(&c.progress) - c.start
		if d < 0 {
			d = 0
		}
		dst[i] = d
	}
	return dst
}
