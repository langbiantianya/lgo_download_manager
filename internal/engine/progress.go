// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件放进度相关的纯计算。速度由滑动窗口（speedMeter）给出：引擎按
// 固定节拍采样累计字节数，窗口内的字节增量除以时间跨度即为平均速度。
package engine

import (
	"math"
	"sync"
	"time"
)

// speedMeter 用滑动窗口计算平均速度。
//
// 引擎按固定节拍采样累计字节数；速度取最近 window 个采样点内的字节
// 增量除以时间跨度。相比"相邻两次采样的瞬时差分"，滑动窗口能压掉
// 单次抖动（例如分片交接时的瞬时掉速），让界面上的速度曲线平稳。
type speedMeter struct {
	mu      sync.Mutex
	samples []speedSample
	window  int
}

// speedSample 是一个采样点：采样时刻与当时的累计字节数。
type speedSample struct {
	at    time.Time
	bytes int64
}

// newSpeedMeter 构造一个保留最近 window 个采样点的测速器。
// window 小于 1 时按 1 处理。
func newSpeedMeter(window int) *speedMeter {
	if window < 1 {
		window = 1
	}
	return &speedMeter{window: window}
}

// sample 记录一个采样点并返回窗口内的平均速度（字节/秒）。
//
// 速度 = 窗口内"最后一次字节增长"所覆盖的字节数 ÷ 该增长所用的时间：
// 增长之后到 now 之间是空闲期，不计入时间跨度——否则停摆的下载会被算成
// 一个被稀释的假速度。窗口内没有新字节时返回 0，如实反映"此刻没有数据
// 到达"，而不是保留上一次的陈旧读数。
func (m *speedMeter) sample(now time.Time, total int64) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.samples = append(m.samples, speedSample{at: now, bytes: total})
	if len(m.samples) > m.window {
		m.samples = m.samples[len(m.samples)-m.window:]
	}
	// 从后往前找最后一次字节增长的位置。
	active := -1
	for i := len(m.samples) - 1; i > 0; i-- {
		if m.samples[i].bytes > m.samples[i-1].bytes {
			active = i
			break
		}
	}
	if active <= 0 {
		// 窗口内没有任何字节增长：下载停摆（或字节计数被重置）。
		return 0
	}
	first := m.samples[0]
	elapsed := m.samples[active].at.Sub(first.at)
	if elapsed <= 0 {
		return 0
	}
	if now.Sub(m.samples[active].at) > elapsed {
		// 空闲期已经比字节增长本身还长：下载早已停摆，报 0 而不是陈旧读数。
		return 0
	}
	delta := m.samples[active].bytes - first.bytes
	if delta < 0 {
		// 字节计数被重置（流式回退）：不能报负速度。
		return 0
	}
	return float64(delta) / elapsed.Seconds()
}

// reset 清空采样窗口。引擎在切换到流式下载时调用。
func (m *speedMeter) reset() {
	m.mu.Lock()
	m.samples = m.samples[:0]
	m.mu.Unlock()
}

// etaEstimator 实现设计文档 D6 的三层 ETA 模型：
//  1. 最近 4 个进度节拍（≈1s）的区间吞吐，用于估计波动（方差）；
//  2. 任务级 EWMA 平滑分片交接空窗带来的跳变；
//  3. 尾部修正：剩余分片数少于并发上限时，可用带宽按
//     remainingChunks/concurrency 折减（worker 吃不饱的尾部阶段），
//     避免用满速吞吐把剩余时间算得过短。
//
// 输出的 ETALow/ETAHigh 来自最近窗口吞吐的变异系数（cv），并夹在基准
// ETA 的 [0.25x, ...] 内，保证 low <= eta <= high。
type etaEstimator struct {
	mu        sync.Mutex
	prevAt    time.Time
	prevBytes int64
	havePrev  bool
	speeds    []float64
	ewma      float64
}

const (
	etaWindow = 4
	etaAlpha  = 0.4
)

func newETAEstimator() *etaEstimator { return &etaEstimator{} }

// estimate 用累计已下载字节数（含断点续传前已有的量）更新估算。
func (e *etaEstimator) estimate(now time.Time, downloaded, remaining int64, remainingChunks, concurrency int) (eta, low, high int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.havePrev {
		dt := now.Sub(e.prevAt).Seconds()
		if dt > 0 {
			sp := float64(downloaded-e.prevBytes) / dt
			if sp < 0 {
				sp = 0
			}
			e.speeds = append(e.speeds, sp)
			if len(e.speeds) > etaWindow {
				e.speeds = e.speeds[len(e.speeds)-etaWindow:]
			}
			if e.ewma <= 0 {
				e.ewma = sp
			} else {
				e.ewma = etaAlpha*sp + (1-etaAlpha)*e.ewma
			}
		}
	}
	e.prevAt = now
	e.prevBytes = downloaded
	e.havePrev = true

	if remaining <= 0 || e.ewma <= 0 {
		return 0, 0, 0
	}

	// 尾部修正：剩余分片少于并发上限时，吞吐按可用 worker 比例折减。
	factor := 1.0
	if remainingChunks > 0 && concurrency > 0 && remainingChunks < concurrency {
		factor = float64(remainingChunks) / float64(concurrency)
	}

	// 最近窗口吞吐的均值与标准差 → 变异系数。
	mean := e.ewma
	cv := 0.0
	if n := len(e.speeds); n > 0 {
		var sum float64
		for _, s := range e.speeds {
			sum += s
		}
		mean = sum / float64(n)
		if mean > 0 {
			var sumSq float64
			for _, s := range e.speeds {
				d := s - mean
				sumSq += d * d
			}
			cv = math.Sqrt(sumSq/float64(n)) / mean
			if cv > 0.9 {
				cv = 0.9
			}
		}
	}

	base := e.ewma * factor
	lowSpeed := e.ewma * (1 - cv) * factor
	if lowSpeed < base*0.25 {
		lowSpeed = base * 0.25
	}
	highSpeed := e.ewma * (1 + cv) * factor

	eta = int64(math.Ceil(float64(remaining) / base))
	low = int64(math.Ceil(float64(remaining) / highSpeed))
	high = int64(math.Ceil(float64(remaining) / lowSpeed))
	if low < 0 {
		low = 0
	}
	if low > eta {
		low = eta
	}
	if high < eta {
		high = eta
	}
	return eta, low, high
}
