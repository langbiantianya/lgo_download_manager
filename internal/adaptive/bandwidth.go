// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件实现 D5 全局带宽调度（BandwidthBroker）。
//
// 分配模型按「下行」「上行」两个彼此独立的方向分别预算：
//
//	全局下行预算（DownloadLimitKiB）
//	  ├─ HTTP/FTP/WebDAV：按任务逐个分配（权重 = 优先级，带 SRTF 偏置）
//	  └─ BT 下载：整体一块（权重低于普通 HTTP 任务）
//
//	全局上行预算（UploadLimitKiB）
//	  └─ BT 上传（下载中上传已有分片 + 完成后做种）：整体一块
//
// 两个预算互不影响：下行限速只约束下行流量之和，上行限速只约束上行流量，
// 各自为 0 表示该方向不限速。BT 不再有独立的下载/上传限速设置。
//
// 已知限制：BT 内部由调度器把 BT 下载/上传预算按活动句柄分摊后，通过
// 每个种子独立的限速器写入；本预算器只负责 BT 类别的整体额度。
//
// 预算只依据用户显式限速与时段策略，不读取任何系统级网络统计。
// 时段限速表（Schedule）命中时覆盖的是**全局下行限速**；全局上行限速
// 不受时段表影响。
//
// Enabled 控制是否启用自适应加权分配（优先级、SRTF 偏置、自定义 BT
// 权重、时段表与并发上限）；关闭后仍按默认权重分配下行预算（HTTP 任务
// 与 BT 下载合计不超过全局下行限速），上行预算照常生效。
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
	// BT 上传权重最低。BTUploadWeight 仅作兼容保留。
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
//
// DownloadLimitKiB 与 UploadLimitKiB 是两个彼此独立的全局限速
// （KiB/s，0 表示不限速）：
//   - DownloadLimitKiB 约束所有下行流量（HTTP/FTP/WebDAV 任务 + BT 下载）
//     之和；
//   - UploadLimitKiB 约束所有上行流量（BT 上传/做种）之和。
//
// 时段限速表（Schedule）命中时只覆盖全局下行限速，不改变上行限速。
// Enabled 只控制是否启用自适应加权（优先级、SRTF 偏置、自定义 BT 权重、
// 时段表与并发上限）；关闭后仍按默认权重分配下行预算，保证下行总速率
// 不超过 DownloadLimitKiB。
type BandwidthConfig struct {
	Enabled bool
	// DownloadLimitKiB 是全局下行限速（KiB/s）；0 表示不限速。
	DownloadLimitKiB int
	// UploadLimitKiB 是全局上行限速（KiB/s）；0 表示不限速。
	UploadLimitKiB int
	// BTDownloadWeight 是 BT 下载在全局下行预算中的权重。
	// BTUploadWeight 仅为配置兼容保留：全局上行预算独立后只有 BT 上传
	// 一类上行流量，权重不再参与分配。
	BTDownloadWeight int
	BTUploadWeight   int
	// MaxConcurrency 是单个 HTTP 任务可获得的并发育上界（通常是自适应
	// 并发上限）；<=0 使用默认值。
	MaxConcurrency int
	// Schedule 是时段限速表（覆盖全局下行限速）。
	Schedule []BandwidthScheduleEntry
}

// EffectiveDownloadLimitKiB 返回 now 时刻生效的全局下行限速：
// 命中时段表时以时段值为准，否则使用用户显式限速。
func (c BandwidthConfig) EffectiveDownloadLimitKiB(now time.Time) (limitKiB int, scheduled bool) {
	if limit, ok := ScheduleLimitKiB(c.Schedule, now); ok {
		return limit, true
	}
	return c.DownloadLimitKiB, false
}

// EffectiveUploadLimitKiB 返回全局上行限速（KiB/s，0 表示不限速）。
// 上行限速不受时段表影响：时段表只覆盖全局下行限速。
func (c BandwidthConfig) EffectiveUploadLimitKiB() int {
	return c.UploadLimitKiB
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
	// TargetBPS 是本次生效的全局下行目标带宽（字节/秒），0 表示不限速。
	TargetBPS int64
	// EffectiveLimitKiB 是生效的全局下行限速（KiB/s），0 表示不限速。
	EffectiveLimitKiB int
	// UploadTargetBPS 是本次生效的全局上行目标（字节/秒），0 表示不限速。
	UploadTargetBPS int64
	// EffectiveUploadLimitKiB 是生效的全局上行限速（KiB/s），0 表示不限速。
	EffectiveUploadLimitKiB int
	// Scheduled 表示本次下行目标来自时段策略而非用户显式限速。
	Scheduled bool
	// Tasks 是各 HTTP 任务的速率与并发上限。
	Tasks map[string]BandwidthAllocation
	// BTDownloadBPS 是 BT 下载的速率上限（属于全局下行预算的一份，
	// 与 HTTP 任务合计不超过 TargetBPS）；0 表示不限速。
	BTDownloadBPS int64
	// BTUploadBPS 是 BT 上传（下载中上传已有分片与完成后做种）的速率
	// 上限（来自独立的全局上行预算）；0 表示不限速。
	BTUploadBPS int64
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

// Allocate 用当前时间重算一次分配并缓存结果。btDownloading 表示存在
// BT 下载活动，btUploading 表示存在 BT 上传活动（下载中上传与做种均算）。
func (b *BandwidthBroker) Allocate(tasks []BandwidthTask, btDownloading, btUploading bool) BandwidthResult {
	b.mu.Lock()
	now := b.now()
	b.mu.Unlock()
	return b.AllocateAt(tasks, btDownloading, btUploading, now)
}

// AllocateAt 在指定时刻重算分配（便于测试时段策略）。
func (b *BandwidthBroker) AllocateAt(tasks []BandwidthTask, btDownloading, btUploading bool, now time.Time) BandwidthResult {
	b.mu.Lock()
	defer b.mu.Unlock()
	cfg := b.cfg
	res := allocateBandwidth(cfg, tasks, btDownloading, btUploading, now)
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

func allocateBandwidth(cfg BandwidthConfig, tasks []BandwidthTask, btDownloading, btUploading bool, now time.Time) BandwidthResult {
	limitKiB := cfg.DownloadLimitKiB
	scheduled := false
	if cfg.Enabled {
		limitKiB, scheduled = cfg.EffectiveDownloadLimitKiB(now)
	}
	upLimitKiB := cfg.EffectiveUploadLimitKiB()
	target := int64(limitKiB) * 1024
	upTarget := int64(upLimitKiB) * 1024
	res := BandwidthResult{
		TargetBPS:               target,
		EffectiveLimitKiB:       limitKiB,
		UploadTargetBPS:         upTarget,
		EffectiveUploadLimitKiB: upLimitKiB,
		Scheduled:               scheduled,
		Tasks:                   make(map[string]BandwidthAllocation, len(tasks)),
	}

	// ---- 上行预算（独立于下行预算） ----
	// 上行流量全部来自 BT（下载中上传已有分片与完成后做种）：全局上行
	// 限速 >0 时整个额度就是 BT 客户端的上传上限；0 表示不限速。没有
	// BT 上传活动时保持 0（无流量）。
	if btUploading && upTarget > 0 {
		res.BTUploadBPS = upTarget
	}

	// ---- 下行预算 ----
	if target <= 0 {
		// 全局下行不限速：HTTP 任务与 BT 下载都不设速率上限。
		conc := 0
		if cfg.Enabled {
			conc = cfg.effectiveMaxConcurrency()
		}
		for _, t := range tasks {
			res.Tasks[t.ID] = BandwidthAllocation{RateBPS: 0, Concurrency: conc}
		}
		return res
	}

	// ---- 权重计算 ----
	// 以 100 为基准单位（优先级 1/2/4 → 100/200/400），SRTF 偏置乘
	// 115/100 后仍是整数。全局下行限速按权重在 HTTP 任务与 BT 下载之间
	// 分配，整数余数按份额顺序补齐，保证总和严格等于目标带宽。
	n := len(tasks)
	weights := make([]int64, n)
	if cfg.Enabled {
		remaining := make([]int64, n)
		for i, t := range tasks {
			weights[i] = int64(priorityWeight(t.Priority) * 100)
			remaining[i] = t.RemainingBytes
		}
		if n >= 2 {
			order := make([]int, n)
			for i := range order {
				order[i] = i
			}
			// 按剩余字节升序；相同剩余量时保持输入顺序。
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
	} else {
		// 自适应加权关闭时所有 HTTP 任务等权，不应用优先级与 SRTF 偏置。
		for i := range weights {
			weights[i] = int64(priorityWeight(0) * 100)
		}
	}

	var httpWeight int64
	for _, w := range weights {
		httpWeight += w
	}
	var btDlWeight int64
	if btDownloading {
		w := DefaultBTDownloadWeight
		if cfg.Enabled {
			w = cfg.effectiveBTDownloadWeight()
		}
		btDlWeight = int64(w * 100)
	}
	totalWeight := httpWeight + btDlWeight
	if totalWeight == 0 {
		return res
	}

	// ---- 按权重分配下行目标带宽（整数运算，严格守恒） ----
	shares := make([]bwShare, 0, n+1)
	for i := range tasks {
		shares = append(shares, bwShare{taskIdx: i, weight: weights[i]})
	}
	if btDlWeight > 0 {
		shares = append(shares, bwShare{taskIdx: -1, btDL: true, weight: btDlWeight})
	}
	var distributed int64
	for i := range shares {
		shares[i].rate = target * shares[i].weight / totalWeight
		distributed += shares[i].rate
	}
	for i := 0; i < len(shares) && distributed < target; i++ {
		shares[i].rate++
		distributed++
	}

	maxConc := cfg.effectiveMaxConcurrency()
	for i := range shares {
		s := &shares[i]
		if s.taskIdx >= 0 {
			conc := 0
			if cfg.Enabled {
				// 并发按 HTTP 内部权重份额分配：权重越高分到的并发越多，
				// 至少 1、至多 maxConc。
				conc = maxConc
				if httpWeight > 0 {
					conc = int((int64(maxConc)*s.weight + httpWeight - 1) / httpWeight)
				}
				if conc < 1 {
					conc = 1
				}
				if conc > maxConc {
					conc = maxConc
				}
			}
			res.Tasks[tasks[s.taskIdx].ID] = BandwidthAllocation{RateBPS: s.rate, Concurrency: conc}
			continue
		}
		if s.btDL {
			res.BTDownloadBPS = s.rate
		}
	}
	return res
}

// bwShare 是分配过程中的一份权重份额（一个 HTTP 任务或 BT 下载）。
type bwShare struct {
	taskIdx int // -1 表示 BT 下载类别
	btDL    bool
	weight  int64
	rate    int64
}

// priorityWeight 把任务优先级映射为权重倍数：0=普通 4，1=高 8，2=紧急 16。
// 普通任务的基准权重刻意高于 BT 下载默认权重（2），让 BT 下载在下行
// 预算中的份额低于一个下载中的普通 HTTP 任务。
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
