// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件实现多源下载的源池访问、分片源分配与失败换源决策。
// 单源任务（Options.Sources 为空或长度为 1）走原有行为，不受影响。
package engine

import (
	"errors"
	"sync/atomic"

	"lgo_download_manager/internal/protocol"
)

// maxChunkFailsPerSource 是同一分片在同一源上连续失败多少次后触发换源
// （设计文档 D3：连续 3 次同一片失败 → 该片换源）。
const maxChunkFailsPerSource = 3

var errSourceNotStreamer = errors.New("engine: source does not support chunk streaming")

// primaryDriver 返回主源（下标 0）驱动。
func (j *Job) primaryDriver() protocol.ProtocolDriver {
	if len(j.sources) == 0 {
		return nil
	}
	return j.sources[0].Driver
}

// sourceDriver 返回指定下标源的驱动；越界回落主源。
func (j *Job) sourceDriver(idx int) protocol.ProtocolDriver {
	if idx < 0 || idx >= len(j.sources) {
		idx = 0
	}
	if len(j.sources) == 0 {
		return nil
	}
	return j.sources[idx].Driver
}

// sourceURL 返回指定下标源的 URL（仅用于日志/遥测归因）。
func (j *Job) sourceURL(idx int) string {
	if idx < 0 || idx >= len(j.sources) {
		idx = 0
	}
	if len(j.sources) == 0 {
		return ""
	}
	return j.sources[idx].URL
}

// primarySupportsStream 报告主源是否支持 ChunkStreamer 预取。镜像与主源
// 同协议类型，通常具备同样的能力。
func (j *Job) primarySupportsStream() bool {
	if len(j.sources) == 0 || j.sources[0].Driver == nil {
		return false
	}
	_, ok := j.sources[0].Driver.(protocol.ChunkStreamer)
	return ok
}

// retryControllerForSource 返回指定源的重试控制器：优先使用源自己的，
// 否则回落到任务级 Options.RetryController。
func (j *Job) retryControllerForSource(idx int) RetryController {
	if idx >= 0 && idx < len(j.sources) && j.sources[idx].RetryController != nil {
		return j.sources[idx].RetryController
	}
	return j.opts.RetryController
}

// hasAnyRetryController 报告是否存在任何可用的重试控制器。
func (j *Job) hasAnyRetryController() bool {
	if j.opts.RetryController != nil {
		return true
	}
	for i := range j.sources {
		if j.sources[i].RetryController != nil {
			return true
		}
	}
	return false
}

// assignSourceForChunkLocked 为新分片按画像权重选源。调用方须持有 j.mu。
// 已有恢复进度的分片固定回主源：磁盘上的既有字节来源未知，只有主源
// 在一致性上最保守。
func (j *Job) assignSourceForChunkLocked(c *chunk) {
	c.src = 0
	if len(j.sources) < 2 || j.selector == nil {
		return
	}
	if c.progress > c.start {
		return
	}
	if idx := j.selector.PickSource(nil); idx >= 0 && idx < len(j.sources) {
		c.src = idx
	}
}

// chunkSource 返回分片当前源下标。
func (j *Job) chunkSource(idx int) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	if idx < 0 || idx >= len(j.chunks) {
		return 0
	}
	return j.chunks[idx].src
}

// resetChunkProgressForSwitch 把分片进度回退到分片起点，并从累计计数中
// 扣回本会话写入的字节与恢复字节。仅在换源且两端不都是拼接安全源时调用：
// 未通过强校验器确认内容一致的源之间不能拼接半片数据。
func (j *Job) resetChunkProgressForSwitch(idx int, bytesDone, resumed *atomic.Int64) {
	j.mu.Lock()
	if idx < 0 || idx >= len(j.chunks) {
		j.mu.Unlock()
		return
	}
	c := &j.chunks[idx]
	old := atomic.LoadInt64(&c.progress)
	if old <= c.start {
		j.mu.Unlock()
		return
	}
	total := old - c.start
	resumedPart := c.initialResumed
	if resumedPart > total {
		resumedPart = total
	}
	if resumedPart < 0 {
		resumedPart = 0
	}
	sessionPart := total - resumedPart
	atomic.StoreInt64(&c.progress, c.start)
	c.initialResumed = 0
	j.mu.Unlock()
	if bytesDone != nil && sessionPart > 0 {
		bytesDone.Add(-sessionPart)
	}
	if resumed != nil && resumedPart > 0 {
		resumed.Add(-resumedPart)
	}
}

// resetChunkAttemptProgress 把分片进度回退到本次尝试开始的位置，只扣回
// 本次尝试写入的字节。用于分片级摘要校验失败：已验证的前缀与既有续传
// 字节仍可信，只需重下本次新写入的部分。
func (j *Job) resetChunkAttemptProgress(idx int, attemptStart int64, bytesDone *atomic.Int64) {
	j.mu.Lock()
	if idx < 0 || idx >= len(j.chunks) {
		j.mu.Unlock()
		return
	}
	c := &j.chunks[idx]
	cur := atomic.LoadInt64(&c.progress)
	if cur <= attemptStart || attemptStart < c.start {
		j.mu.Unlock()
		return
	}
	atomic.StoreInt64(&c.progress, attemptStart)
	j.mu.Unlock()
	if bytesDone != nil {
		bytesDone.Add(-(cur - attemptStart))
	}
}

// tryFailover 在分片 idx 一次尝试失败后判断是否换源。
//
// 触发条件：
//   - 终态错误 / Range 不可用 / 源内容变化：立即尝试换源；
//   - 同一源上同一分片连续失败达到 maxChunkFailsPerSource 次；
//   - 其它错误继续由上层退避重试，未达阈值不换源。
//
// 返回 true 表示已切换到新源（分片进度在必要时已整片回退），调用方应
// 立刻重试；返回 false 表示不换源（未达阈值或已无可用替代源）。
func (j *Job) tryFailover(idx int, err error, bytesDone, resumed *atomic.Int64) bool {
	if len(j.sources) < 2 {
		return false
	}
	force := protocol.IsTerminal(err) ||
		errors.Is(err, protocol.ErrRangeUnavailable) ||
		errors.Is(err, protocol.ErrSourceChanged)

	j.mu.Lock()
	if idx < 0 || idx >= len(j.chunks) {
		j.mu.Unlock()
		return false
	}
	c := &j.chunks[idx]
	cur := c.src
	c.srcFails++
	if c.srcFails >= maxChunkFailsPerSource {
		force = true
	}
	if !force {
		j.mu.Unlock()
		return false
	}
	dead := append(append([]int(nil), c.deadSrcs...), cur)
	j.mu.Unlock()

	exclude := make([]bool, len(j.sources))
	for _, d := range dead {
		if d >= 0 && d < len(exclude) {
			exclude[d] = true
		}
	}
	next := -1
	if j.selector != nil {
		// 不持 j.mu 调用策略层，避免锁序耦合。
		next = j.selector.PickSource(exclude)
	} else {
		for i := range exclude {
			if !exclude[i] {
				next = i
				break
			}
		}
	}
	if next < 0 || next >= len(j.sources) || exclude[next] {
		j.mu.Lock()
		j.chunks[idx].deadSrcs = dead
		j.mu.Unlock()
		return false
	}

	j.mu.Lock()
	c = &j.chunks[idx]
	c.deadSrcs = dead
	oldSrc := c.src
	c.src = next
	c.srcFails = 0
	j.mu.Unlock()

	oldSplice := j.sources[oldSrc].SpliceSafe
	newSplice := j.sources[next].SpliceSafe
	// 源内容变化（ErrSourceChanged）意味着旧源已下载的半片字节属于旧
	// 版本，即使两端启动时都标了 SpliceSafe 也不能继续拼接。
	if !(oldSplice && newSplice) || errors.Is(err, protocol.ErrSourceChanged) {
		j.resetChunkProgressForSwitch(idx, bytesDone, resumed)
	}
	j.log.Warn("switching chunk source",
		"chunk", idx, "from", oldSrc, "to", next,
		"from_url", j.sourceURL(oldSrc), "to_url", j.sourceURL(next), "err", err)
	return true
}
