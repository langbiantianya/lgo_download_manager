// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件实现 D5 全局带宽调度（BandwidthBroker）。
//
// 分配模型是两级：
//
//	全局预算（用户显式限速，或时段策略覆盖的限速）
//	  ├─ HTTP/FTP/WebDAV：按任务逐个分配（权重 = 优先级，带 SRTF 偏置）
//	  ├─ BT 下载：整体一块（权重低于普通 HTTP 任务）
//	  └─ BT 上传（做种）：整体一块（权重最低）
//
// 已知限制：anacrolix 的限速器是客户端级的，BT 内部不能按种子分配，
// 多个 BT 任务平分 BT 那一块预算。
//
// 预算只依据用户显式限速与时段策略，不读取任何系统级网络统计（决策 3）。
// 用户未设限速（且时段未命中）时目标带宽为 0，表示不限速：HTTP 任务
// 不设速率上限，BT 仍受显式 BT 限速约束。
package adaptive

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"lgo_download_manager/internal/store"
)

const (
	// DefaultBTDownloadWeight / DefaultBTUploadWeight 是 BT 类别相对
	// 普通 HTTP 任务（权重 1）的默认权重：BT 下载低于普通 HTTP 任务、
	// BT 上传最低（设计文档 §9 决策 4）。
	DefaultBTDownloadWeight = 2
	DefaultBTUploadWeight   = 1
	// maxBandwidthWeight 是权重允许的上限，防止手滑填出离谱的值。
	maxBandwidthWeight = 16
	// srtfBoostPercent 是 SRTF 偏置：剩余字节最少的一批任务权重 +15%。
	srtfBoostPercent = 115
)

// BandwidthScheduleEntry 是时段限速表的一条：本地时间 [StartHour, EndHour)
// 内把全局下载限速改为 LimitKiB（0 表示不限速）。StartHour > EndHour
// 表示跨午夜的时段；StartHour == EndHour 表示全天。
type BandwidthScheduleEntry struct {
	StartHour int `json:"start_hour"`
	EndHour   int `json:"end_hour"`
	LimitKiB  int `json:"limit_kib"`
}

// ParseBandwidthSchedule 解析设置里的时段限速 JSON 字符串。
// 空串/纯空白返回 nil（未配置时段策略）；非法 JSON 或越界值返回错误。
func ParseBandwidthSchedule(raw string) ([]BandwidthScheduleEntry, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var entries []BandwidthScheduleEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, fmt.Errorf("adaptive: parse bandwidth schedule: %w", err)
	}
	for i, e := range entries {
		if e.StartHour < 0 || e.StartHour > 23 {
			return nil, fmt.Errorf("adaptive: bandwidth schedule[%d] start_hour %d out of range [0,23]", i, e.StartHour)
		}
		if e.EndHour < 0 || e.EndHour > 24 {
			return nil, fmt.Errorf("adaptive: bandwidth schedule[%d] end_hour %d out of range [0,24]", i, e.EndHour)
		}
		if e.LimitKiB < 0 {
			return nil, fmt.Errorf("adaptive: bandwidth schedule[%d] limit_kib %d must be >= 0", i, e.LimitKiB)
		}
	}
	return entries, nil
}

// ScheduleLimitKiB 找出 now（本地时间）命中的时段条目。
// 多条命中时取第一条，便于用更具体的时段覆盖后面的条目。
func ScheduleLimitKiB(entries []BandwidthScheduleEntry, now time.Time) (int, bool) {
	h := now.Local().Hour()
	for _, e := range entries {
		if matchesHour(e, h) {
			return e.LimitKiB, true
		}
	}
	return 0, false
}

func matchesHour(e BandwidthScheduleEntry, h int) bool {
	switch {
	case e.StartHour < e.EndHour:
		return h >= e.StartHour && h < e.EndHour
	case e.StartHour > e.EndHour:
		// 跨午夜，例如 22:00–06:00。
		return h >= e.StartHour || h < e.EndHour
	default:
		// 起点与终点相同视为全天。
		return true
	}
}

// BandwidthConfig 是 broker 每个节拍使用的配置快照。
// 它由设置映射而来，解析后的时段表与权重已经过归一。
type BandwidthConfig struct {
	Enabled bool
	// DownloadLimitKiB 是用户显式设置的全局下载限速（KiB/s）；0 表示不限速。
	DownloadLimitKiB int
	// BTDownloadLimitKiB / BTUploadLimitKiB 是 BT 原有独立限速，在预算内
	// 作为 BT 类别的上限；0 表示不额外限制。
	BTDownloadLimitKiB int
	BTUploadLimitKiB   int
	// BTDownloadWeight / BTUploadWeight 是 BT 下载/上传在预算中的权重。
	BTDownloadWeight int
	BTUploadWeight   int
	// MaxConcurrency 是单个 HTTP 任务可获得的并发育上界（通常是自适应
	// 并发上限）；<=0 使用默认值。
	MaxConcurrency int
	// Schedule 是时段限速表。
	Schedule []BandwidthScheduleEntry
}

// EffectiveDownloadLimitKiB 返回 now 时刻生效的全局下载限速：
// 命中时段表时以时段值为准，否则使用用户显式限速。
func (c BandwidthConfig) EffectiveDownloadLimitKiB(now time.Time) (limitKiB int, scheduled bool) {
	if limit, ok := ScheduleLimitKiB(c.Schedule, now); ok {
		return limit, true
	}
	return c.DownloadLimitKiB, false
}

func clampWeight(v, def int) int {
	if v <= 0 {
		return def
	}
	if v > maxBandwidthWeight {
		return maxBandwidthWeight
	}
	return v
}

func (c BandwidthConfig) effectiveBTDownloadWeight() int {
	return clampWeight(c.BTDownloadWeight, DefaultBTDownloadWeight)
}

func (c BandwidthConfig) effectiveBTUploadWeight() int {
	return clampWeight(c.BTUploadWeight, DefaultBTUploadWeight)
}

func (c BandwidthConfig) effectiveMaxConcurrency() int {
	if c.MaxConcurrency <= 0 {
		return store.DefaultAdaptiveMaxConcurrency
	}
	if c.MaxConcurrency > store.MaxAdaptiveConcurrencyLimit {
		return store.MaxAdaptiveConcurrencyLimit
	}
	return c.MaxConcurrency
}

// BandwidthTask 是参与 HTTP 侧分配的任务快照。
type BandwidthTask struct {
	ID             string
	Priority       int   // 0=普通，1=高，2=紧急
	RemainingBytes int64 // 剩余字节，用于 SRTF 偏置
}

// BandwidthAllocation 是单个 HTTP 任务本次分到的额度。
// RateBPS 为 0 表示不限速；Concurrency 为 0 表示不约束并发。
type BandwidthAllocation struct {
	RateBPS     int64
	Concurrency int
}

// BandwidthResult 是一次分配的结果快照，同时供调度器写决策日志与测试断言。
type BandwidthResult struct {
	// TargetBPS 是本次生效的全局目标带宽（字节/秒），0 表示不限速。
	TargetBPS int64
	// EffectiveLimitKiB 是生效的全局下载限速（KiB/s），0 表示不限速。
	EffectiveLimitKiB int
	// Scheduled 表示本次目标来自时段策略而非用户显式限速。
	Scheduled bool
	// Tasks 是各 HTTP 任务的速率与并发上限。
	Tasks map[string]BandwidthAllocation
	// BTDownloadBPS / BTUploadBPS 是 BT 客户端整体的下载/上传速率上限；
	// 0 表示不限速。
	BTDownloadBPS int64
	BTUploadBPS   int64
}

// BandwidthBroker 是全局带宽分配器。方法并发安全：调度器在节拍上
// 重算分配，任务的并发控制器在轮次边界读取本任务的并发上限。
type BandwidthBroker struct {
	mu   sync.Mutex
	cfg  BandwidthConfig
	now  func() time.Time
	last BandwidthResult
}

// NewBandwidthBroker 构造带宽分配器。初始结果为空分配（全部不限速）。
func NewBandwidthBroker(cfg BandwidthConfig) *BandwidthBroker {
	b := &BandwidthBroker{cfg: cfg, now: time.Now}
	b.last = BandwidthResult{Tasks: map[string]BandwidthAllocation{}}
	return b
}

// SetConfig 更新配置；下一次 Allocate 起生效。
func (b *BandwidthBroker) SetConfig(cfg BandwidthConfig) {
	b.mu.Lock()
	b.cfg = cfg
	b.mu.Unlock()
}

// Config 返回当前配置副本。
func (b *BandwidthBroker) Config() BandwidthConfig {
	b.mu.Lock()
	defer b.mu.Unlock()
	cp := b.cfg
	if b.cfg.Schedule != nil {
		cp.Schedule = append([]BandwidthScheduleEntry(nil), b.cfg.Schedule...)
	}
	return cp
}

// Allocate 用当前时间重算一次分配并缓存结果。
func (b *BandwidthBroker) Allocate(tasks []BandwidthTask, btDownloading, btSeeding bool) BandwidthResult {
	b.mu.Lock()
	now := b.now()
	b.mu.Unlock()
	return b.AllocateAt(tasks, btDownloading, btSeeding, now)
}

// AllocateAt 在指定时刻重算分配（便于测试时段策略）。
func (b *BandwidthBroker) AllocateAt(tasks []BandwidthTask, btDownloading, btSeeding bool, now time.Time) BandwidthResult {
	b.mu.Lock()
	defer b.mu.Unlock()
	cfg := b.cfg
	res := allocateBandwidth(cfg, tasks, btDownloading, btSeeding, now)
	b.last = res
	return cloneBandwidthResult(res)
}

// Lookup 返回某任务最近一次分配到的额度；尚未分配返回零值。
func (b *BandwidthBroker) Lookup(taskID string) (BandwidthAllocation, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	alloc, ok := b.last.Tasks[taskID]
	return alloc, ok
}

// Current 返回最近一次分配结果的副本。
func (b *BandwidthBroker) Current() BandwidthResult {
	b.mu.Lock()
	defer b.mu.Unlock()
	return cloneBandwidthResult(b.last)
}

func cloneBandwidthResult(res BandwidthResult) BandwidthResult {
	cp := res
	cp.Tasks = make(map[string]BandwidthAllocation, len(res.Tasks))
	for k, v := range res.Tasks {
		cp.Tasks[k] = v
	}
	return cp
}

func allocateBandwidth(cfg BandwidthConfig, tasks []BandwidthTask, btDownloading, btSeeding bool, now time.Time) BandwidthResult {
	limitKiB, scheduled := cfg.EffectiveDownloadLimitKiB(now)
	target := int64(limitKiB) * 1024
	res := BandwidthResult{
		TargetBPS:         target,
		EffectiveLimitKiB: limitKiB,
		Scheduled:         scheduled,
		Tasks:             make(map[string]BandwidthAllocation, len(tasks)),
	}

	if !cfg.Enabled {
		// 关闭时不做任何分配：速率为 0（不限速），并发不约束。
		if btDownloading {
			res.BTDownloadBPS = int64(cfg.BTDownloadLimitKiB) * 1024
		}
		if btSeeding {
			res.BTUploadBPS = int64(cfg.BTUploadLimitKiB) * 1024
		}
		return res
	}

	maxConc := cfg.effectiveMaxConcurrency()
	btDlCap := int64(cfg.BTDownloadLimitKiB) * 1024
	btUlCap := int64(cfg.BTUploadLimitKiB) * 1024

	if target <= 0 {
		// 全局不限速：HTTP 任务不限速、并发取上限；BT 仍受显式限速。
		for _, t := range tasks {
			res.Tasks[t.ID] = BandwidthAllocation{RateBPS: 0, Concurrency: maxConc}
		}
		if btDownloading {
			res.BTDownloadBPS = btDlCap
		}
		if btSeeding {
			res.BTUploadBPS = btUlCap
		}
		return res
	}

	// ---- 权重计算 ----
	// 以 100 为基准单位（优先级 1/2/4 → 100/200/400），SRTF 偏置乘
	// 115/100 后仍是整数，分配用整数除法保证总量严格不超过目标带宽。
	n := len(tasks)
	weights := make([]int64, n)
	remaining := make([]int64, n)
	for i, t := range tasks {
		w := int64(priorityWeight(t.Priority) * 100)
		weights[i] = w
		remaining[i] = t.RemainingBytes
	}
	if n >= 2 {
		order := make([]int, n)
		for i := range order {
			order[i] = i
		}
		// 按剩余字节升序；相同剩余量时保持输入顺序（sort.SliceStable）。
		for i := 1; i < len(order); i++ {
			for j := i; j > 0 && lessRemaining(order[j], order[j-1], remaining); j-- {
				order[j], order[j-1] = order[j-1], order[j]
			}
		}
		boosted := (n + 3) / 4 // 最低四分位（至少 1 个）
		for i := 0; i < boosted; i++ {
			idx := order[i]
			weights[idx] = weights[idx] * srtfBoostPercent / 100
		}
	}
	var httpWeight int64
	for _, w := range weights {
		httpWeight += w
	}
	var btDlWeight, btUlWeight int64
	if btDownloading {
		btDlWeight = int64(cfg.effectiveBTDownloadWeight() * 100)
	}
	if btSeeding {
		btUlWeight = int64(cfg.effectiveBTUploadWeight() * 100)
	}
	totalWeight := httpWeight + btDlWeight + btUlWeight
	if totalWeight == 0 {
		return res
	}

	// ---- 按权重分配目标带宽（整数运算，严格守恒） ----
	shares := make([]bwShare, 0, n+2)
	for i := range tasks {
		shares = append(shares, bwShare{taskIdx: i, weight: weights[i]})
	}
	if btDlWeight > 0 {
		shares = append(shares, bwShare{taskIdx: -1, btDL: true, weight: btDlWeight, cap: btDlCap})
	}
	if btUlWeight > 0 {
		shares = append(shares, bwShare{taskIdx: -1, btUL: true, weight: btUlWeight, cap: btUlCap})
	}

	// 按权重做迭代式 water-filling 分配：触顶的份额固定在其 cap 并退出
	// 分配，剩余预算在未触顶份额间按权重重新分配；没有新触顶时余数
	// （小于未触顶份额数）按原顺序补齐。整个过程只与份额数相关，不会
	// 因为大额余数逐字节循环空转，也保证回收的带宽按权重公平分配。
	rates := make([]int64, len(shares))
	fixed := make([]bool, len(shares))
	left := target
	for left > 0 {
		var activeWeight int64
		activeCount := 0
		for i := range shares {
			if fixed[i] {
				continue
			}
			activeWeight += shares[i].weight
			activeCount++
		}
		if activeWeight == 0 || activeCount == 0 {
			break
		}
		var distributed int64
		anyHit := false
		for i := range shares {
			if fixed[i] {
				continue
			}
			s := &shares[i]
			r := left * s.weight / activeWeight
			if s.cap > 0 && r >= s.cap {
				r = s.cap
				fixed[i] = true
				anyHit = true
			}
			rates[i] = r
			distributed += r
		}
		if anyHit {
			var fixedTotal int64
			for i := range shares {
				if fixed[i] {
					fixedTotal += rates[i]
				} else {
					rates[i] = 0
				}
			}
			left = target - fixedTotal
			if left < 0 {
				left = 0
			}
			continue
		}
		remainder := left - distributed
		for i := range shares {
			if remainder <= 0 {
				break
			}
			if fixed[i] {
				continue
			}
			if shares[i].cap > 0 && rates[i] >= shares[i].cap {
				continue
			}
			rates[i]++
			remainder--
		}
		break
	}
	for i := range shares {
		shares[i].rate = rates[i]
	}

	for i := range shares {
		s := &shares[i]
		if s.taskIdx >= 0 {
			// 并发按 HTTP 内部权重份额分配：权重越高分到的并发越多，
			// 至少 1、至多 maxConc。
			conc := maxConc
			if httpWeight > 0 {
				conc = int((int64(maxConc)*s.weight + httpWeight - 1) / httpWeight)
			}
			if conc < 1 {
				conc = 1
			}
			if conc > maxConc {
				conc = maxConc
			}
			res.Tasks[tasks[s.taskIdx].ID] = BandwidthAllocation{RateBPS: s.rate, Concurrency: conc}
			continue
		}
		if s.btDL {
			res.BTDownloadBPS = s.rate
		}
		if s.btUL {
			res.BTUploadBPS = s.rate
		}
	}
	return res
}

// bwShare 是分配过程中的一份权重份额（一个 HTTP 任务或一个 BT 类别）。
type bwShare struct {
	taskIdx int // -1 表示 BT 类别
	btDL    bool
	btUL    bool
	weight  int64
	cap     int64 // >0 时是该份额的额外上限（字节/秒）
	rate    int64
}

// priorityWeight 把任务优先级映射为权重倍数：0=普通 4，1=高 8，2=紧急 16。
// 普通任务的基准权重刻意高于 BT 默认权重（2 / 1），让 BT 下载/上传在
// 预算中的份额低于一个下载中的普通 HTTP 任务（设计文档 §9 决策 4）。
func priorityWeight(p int) int {
	switch {
	case p >= 2:
		return 16
	case p == 1:
		return 8
	default:
		return 4
	}
}

func lessRemaining(a, b int, remaining []int64) bool {
	return remaining[a] < remaining[b]
}
