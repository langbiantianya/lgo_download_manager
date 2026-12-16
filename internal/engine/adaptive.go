// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件定义引擎与外部策略层之间的可选契约：遥测采样与并发控制。
//
// 决策逻辑刻意放在 engine 之外（internal/adaptive）：引擎只把观测值
// 以值类型交给控制器，并接受它返回的值类型指令。这样决策层不持任何
// 引擎锁、不接触分片计划，可以被单测、替换或整体关闭——Options 中
// 接口为 nil 时，引擎行为与引入自适应前逐字节一致。
package engine

import (
	"time"

	"lgo_download_manager/internal/protocol"
)

// ChunkSample 是对单个分片一次下载尝试的观测样本。
type ChunkSample struct {
	TaskID  string
	Index   int
	Bytes   int64
	Dur     time.Duration // 本次尝试的墙钟耗时（含响应头等待与落盘）
	TTFB    time.Duration // 从发起请求到收到首个数据块的时间；无数据时为零
	Err     error
	Attempt int // 第几次尝试，从 1 开始
	// Prefetched 表示本次尝试复用了预取流（响应头已在上一片下载期间拿到）。
	Prefetched bool
	// SourceIndex / SourceURL 标记本次尝试使用的源（0 为主源）。
	SourceIndex int
	SourceURL   string
}

// Telemetry 接收分片级遥测。nil 表示不采集。
// 实现必须并发安全：不同 worker 会同时调用它。
type Telemetry interface {
	RecordChunk(ChunkSample)
}

// ConcurrencyState 是交给并发控制器的当前状态快照。
type ConcurrencyState struct {
	Target          int // 当前目标并发
	Ceiling         int // 记住的并发上界（0 表示尚未确定）
	Floor           int // 并发下限
	RemainingChunks int // 尚未完成的分片数
}

// ConcurrencyObservation 是每一轮（一批分片）结束后的观测结果。
type ConcurrencyObservation struct {
	State         ConcurrencyState
	RoundBytes    int64
	RoundDuration time.Duration
	ThroughputBPS float64
	HadError      bool
	// RangeUnavailable 表示本轮因服务端不再支持 Range 而失败，
	// 引擎即将退化为单流，控制器应停止给出建议。
	RangeUnavailable bool
}

// ConcurrencyUpdate 是控制器对当前状态给出的新指令。
type ConcurrencyUpdate struct {
	Target  int
	Ceiling int
	Reason  string // 供结构化日志/UI 归因的短原因码
}

// Source 是多源下载中的一个源。Sources[0] 是主源；其余为用户填写的
// 镜像。引擎只负责按源下标路由请求，一致性校验与候选筛选由调度器完成。
type Source struct {
	Driver protocol.ProtocolDriver
	// SpliceSafe 表示该源内容可由强校验器（强 ETag / Digest）确认与主源
	// 一致，分片可在中途切换到/离开该源而不必整片重下。非拼接安全源只
	// 作为「整片独占源」：换源涉及它时整片进度回退到分片起点。
	SpliceSafe bool
	// RetryController 是该源独立的熔断/重试策略；nil 时回落到
	// Options.RetryController。
	RetryController RetryController
	// URL 仅用于日志与逐源遥测归因，不参与请求路由。
	URL string
}

// SourceSelector 为多源任务选择源下标（0 = 主源）。
type SourceSelector interface {
	// PickSource 返回源下标；exclude[i] 为 true 的源不可选。
	// 没有可用源时返回 -1。
	PickSource(exclude []bool) int
}

// ConcurrencyController 是自适应并发策略的可选接口。
//
// 引擎会在每一轮（受控批次）结束时调用 ObserveRound，并按返回的
// Target 调整下一轮的 worker 数。控制器实现必须纯内存、无阻塞、
// 并发安全（同一 Job 串行调用，但不同 Job 可能共享实例）。
type ConcurrencyController interface {
	// InitialTarget 返回本轮任务的起始并发；maxConc 为引擎允许的上限。
	InitialTarget(maxConc int) int
	// ObserveRound 在一轮结束后被调用，返回下一轮的目标并发。
	ObserveRound(obs ConcurrencyObservation) ConcurrencyUpdate
}

// RetryAction 是重试控制器对一次失败尝试给出的处置指令。
type RetryAction int

const (
	// RetryActionRetry 表示按普通退避重试该分片。
	RetryActionRetry RetryAction = iota
	// RetryActionCooldown 表示源级冷却后再重试（所有 worker 暂停请求）。
	RetryActionCooldown
	// RetryActionAbort 表示不再重试，直接把错误上抛。
	RetryActionAbort
	// RetryActionFallback 表示错误需要上层回退（如 Range 不可用/源已变）。
	RetryActionFallback
)

// RetryDirective 是 RetryController.OnError 的返回值。
type RetryDirective struct {
	Action RetryAction
	// Wait 在 Action==Cooldown 时是源级冷却时长；Action==Retry 时可作为
	// 建议的最低退避时间（0 表示沿用引擎的指数退避 + Retry-After）。
	Wait time.Duration
}

// RetryController 是可选的自适应重试策略。Options 中为 nil 时，引擎
// 沿用「固定预算 + 指数退避 + Retry-After」的旧路径。
//
// 实现必须并发安全：同一任务的所有 worker 会同时调用各个方法。
type RetryController interface {
	// Budget 返回本任务单个分片/单流允许的最大尝试次数（含首次）。
	Budget(totalSize int64) int
	// Acquire 在每次真正发起请求前调用。ok=false 时调用方应至少等待
	// wait 后重试（源处于熔断冷却或半开探测名额被占用）。
	Acquire() (wait time.Duration, ok bool)
	// OnSuccess 在一次尝试成功后调用，用于关闭熔断器与回写健康状态。
	OnSuccess()
	// OnError 对一次失败分类并给出下一步指令；attempt 从 1 开始。
	// 终态错误不会交给它（引擎会先检查 protocol.IsTerminal）。
	OnError(err error, attempt int) RetryDirective
}
