// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件实现 AIMD（加性增 / 乘性减）自适应并发策略。
//
// 与旧引擎「出错才减半、永不上调」的区别：
//   - 吞吐持续增长时逐级 +1 试探；
//   - 连续 K 轮吞吐没有显著提升时回退一格并记住 ceiling，避免
//     「加到 16 被打回 8 又自动加回 16」的锯齿震荡；
//   - 出错时减半并记住「这里出过问题」；
//   - 只有吞吐重新出现显著增长时才再次尝试突破 ceiling。
//
// 策略是纯内存结构，每个任务一个实例（由 scheduler 按任务构造）。
package adaptive

import (
	"lgo_download_manager/internal/engine"
)

// AIMDConfig 是并发策略的参数。
type AIMDConfig struct {
	Min     int // 并发下限，默认 1
	Max     int // 并发上限（策略上限），默认 32
	Initial int // 初始并发；<=0 表示使用引擎允许的最大值（兼容旧行为）
	Ceiling int // 历史学到的并发上界；<=0 表示未知
	Epsilon float64
	K       int
}

// AIMD 实现 engine.ConcurrencyController。
type AIMD struct {
	cfg            AIMDConfig
	maxConcForTask int
	target         int
	ceiling        int
	lastTP         float64
	stagnant       int
	lastGrew       bool
}

var _ engine.ConcurrencyController = (*AIMD)(nil)

// NewAIMD 构造一个并发策略。
func NewAIMD(cfg AIMDConfig) *AIMD {
	if cfg.Min < 1 {
		cfg.Min = 1
	}
	if cfg.Max < cfg.Min {
		cfg.Max = cfg.Min
	}
	if cfg.Epsilon <= 0 {
		cfg.Epsilon = 0.05
	}
	if cfg.K <= 0 {
		cfg.K = 2
	}
	return &AIMD{cfg: cfg}
}

// InitialTarget 返回起始并发并初始化策略状态。
func (a *AIMD) InitialTarget(maxConc int) int {
	maxConcForTask := maxConc
	if maxConcForTask < 1 {
		maxConcForTask = 1
	}
	a.maxConcForTask = maxConcForTask
	upper := min(a.cfg.Max, maxConcForTask)
	if upper < 1 {
		upper = 1
	}
	lower := min(a.cfg.Min, upper)

	target := a.cfg.Initial
	if target <= 0 {
		target = upper
	}
	if target > upper {
		target = upper
	}
	if target < lower {
		target = lower
	}
	ceiling := a.cfg.Ceiling
	if ceiling <= 0 || ceiling > upper {
		ceiling = upper
	}
	if ceiling < lower {
		ceiling = lower
	}
	if ceiling < target {
		ceiling = target
	}
	a.target = target
	a.ceiling = ceiling
	a.lastTP = 0
	a.stagnant = 0
	a.lastGrew = false
	return target
}

// ObserveRound 实现 engine.ConcurrencyController。
func (a *AIMD) ObserveRound(obs engine.ConcurrencyObservation) engine.ConcurrencyUpdate {
	target := obs.State.Target
	if target < 1 {
		target = 1
	}
	if target > a.maxConcForTask {
		target = a.maxConcForTask
	}
	floor := min(a.cfg.Min, a.maxConcForTask)
	if floor < 1 {
		floor = 1
	}

	if obs.RangeUnavailable {
		a.target = target
		return engine.ConcurrencyUpdate{Target: target, Ceiling: a.ceiling, Reason: "range_unavailable"}
	}

	if obs.HadError {
		next := target / 2
		if next < floor {
			next = floor
		}
		a.ceiling = next
		a.target = next
		a.lastTP = 0
		a.stagnant = 0
		a.lastGrew = false
		return engine.ConcurrencyUpdate{Target: next, Ceiling: next, Reason: "error_backoff"}
	}

	tp := obs.ThroughputBPS
	if a.lastTP <= 0 {
		a.lastTP = tp
		a.stagnant = 0
		a.target = target
		a.lastGrew = false
		return engine.ConcurrencyUpdate{Target: target, Ceiling: a.ceiling, Reason: "baseline"}
	}

	if tp > a.lastTP*(1+a.cfg.Epsilon) {
		a.lastTP = tp
		a.stagnant = 0
		if target < a.ceiling {
			next := min(target+1, a.ceiling)
			a.target = next
			a.lastGrew = true
			return engine.ConcurrencyUpdate{Target: next, Ceiling: a.ceiling, Reason: "additive_increase"}
		}
		// 已经到达已知 ceiling，但吞吐仍在显著上涨（链路可能刚被释放）：
		// 允许向上试探一格，同时把它记为新的 ceiling。
		if a.ceiling < a.maxConcForTask {
			next := min(target+1, a.maxConcForTask)
			a.ceiling = next
			a.target = next
			a.lastGrew = true
			return engine.ConcurrencyUpdate{Target: next, Ceiling: next, Reason: "ceiling_probe"}
		}
		a.target = target
		a.lastGrew = false
		return engine.ConcurrencyUpdate{Target: target, Ceiling: a.ceiling, Reason: "at_ceiling"}
	}

	a.stagnant++
	a.target = target
	if a.stagnant >= a.cfg.K && a.lastGrew && target > floor {
		next := target - 1
		if next < floor {
			next = floor
		}
		// 设计 D2：把停滞时的并发现值记为 ceiling（上界），再回落一格观察。
		a.ceiling = target
		a.target = next
		a.stagnant = 0
		a.lastGrew = false
		return engine.ConcurrencyUpdate{Target: next, Ceiling: target, Reason: "stagnation_backoff"}
	}
	if a.stagnant >= a.cfg.K {
		// 在较低并发上吞吐平稳：保持现状，等吞吐出现显著增长再试探。
		a.stagnant = 0
		a.lastGrew = false
		return engine.ConcurrencyUpdate{Target: target, Ceiling: a.ceiling, Reason: "observing"}
	}
	return engine.ConcurrencyUpdate{Target: target, Ceiling: a.ceiling, Reason: "observing"}
}
