// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件把全局带宽预算器（internal/adaptive.BandwidthBroker）接到调度器：
// 每个 FlushInterval 节拍重算一次分配，为每个非 BT 任务维护独立的
// rate.Limiter，并把 BT 下载/上传整体额度通过 Manager.SetLimits 原地
// 写入客户端。
//
// 「限速」设置拆成两个彼此独立的全局限速：
//   - 全局下行限速：所有下行流量（HTTP/FTP/WebDAV 任务与 BT 下载）共享
//     同一份预算，合计不会超过该值；
//   - 全局上行限速：所有上行流量（BT 下载中上传已有分片与完成后做种）
//     共享同一份预算。
//
// 两者互不影响，各自为 0 表示该方向不限速。无论自适应加权是否开启，
// 预算器都会把全局下行限速分配给各活动下行流量（关闭自适应加权时
// 使用默认权重且不限并发），上行限速直接作为 BT 上传的上限。
package scheduler

import (
	"fmt"
	"sort"
	"strings"

	"golang.org/x/time/rate"

	"lgo_download_manager/internal/adaptive"
	"lgo_download_manager/internal/bittorrent"
	"lgo_download_manager/internal/engine"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/store"
)

// EffectiveGlobalDownloadLimitKiB 返回当前生效的全局下行限速（KiB/s，
// 0 表示不限速）：限速开关关闭时返回 0（配置数值仍保留在设置里，不应用）；
// 开启时优先使用 DownloadLimitKiB，旧版本数据若没有设置它，则回退到
// BTDownloadLimitKiB / BTUploadLimitKiB 中的最大值，避免升级后丢失原有
// 下载限速。BTDownloadLimitKiB / BTUploadLimitKiB 不再作为独立限速生效。
func EffectiveGlobalDownloadLimitKiB(s store.Settings) int {
	if !s.LimitEnabled {
		return 0
	}
	if s.DownloadLimitKiB > 0 {
		return s.DownloadLimitKiB
	}
	if s.BTDownloadLimitKiB > s.BTUploadLimitKiB {
		return s.BTDownloadLimitKiB
	}
	return s.BTUploadLimitKiB
}

// EffectiveGlobalUploadLimitKiB 返回当前生效的全局上行限速（KiB/s，
// 0 表示不限速）：限速开关关闭时返回 0；开启时优先使用 UploadLimitKiB，
// 旧版本数据若没有设置它，则回退到旧的 BTUploadLimitKiB。
func EffectiveGlobalUploadLimitKiB(s store.Settings) int {
	if !s.LimitEnabled {
		return 0
	}
	if s.UploadLimitKiB > 0 {
		return s.UploadLimitKiB
	}
	return s.BTUploadLimitKiB
}

// BandwidthConfigFrom 把持久化设置映射为带宽预算配置。
func BandwidthConfigFrom(s store.Settings) adaptive.BandwidthConfig {
	var schedule []adaptive.BandwidthScheduleEntry
	// 关闭全局限速时不应用任何限速配置，时段表也一并不下发（否则命中
	// 时段表仍会覆盖出非零预算）。
	if s.LimitEnabled {
		if entries, err := adaptive.ParseBandwidthSchedule(s.BandwidthSchedule); err == nil {
			schedule = entries
		}
	}
	return adaptive.BandwidthConfig{
		Enabled:          s.AdaptiveEnabled && s.BandwidthBroker,
		DownloadLimitKiB: EffectiveGlobalDownloadLimitKiB(s),
		UploadLimitKiB:   EffectiveGlobalUploadLimitKiB(s),
		BTDownloadWeight: s.EffectiveBandwidthBTDownloadWeight(),
		BTUploadWeight:   s.EffectiveBandwidthBTUploadWeight(),
		MaxConcurrency:   s.EffectiveAdaptiveMaxConcurrency(),
		Schedule:         schedule,
	}
}

// SetBandwidthConfig 应用最新的带宽预算配置并立即重算一次分配。
func (s *Scheduler) SetBandwidthConfig(cfg adaptive.BandwidthConfig) {
	if cfg.BTDownloadWeight <= 0 {
		cfg.BTDownloadWeight = store.DefaultBandwidthBTDownloadWeight
	}
	if cfg.BTUploadWeight <= 0 {
		cfg.BTUploadWeight = store.DefaultBandwidthBTUploadWeight
	}
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = store.DefaultAdaptiveMaxConcurrency
	}
	s.bandwidthMu.Lock()
	s.bandwidthCfg = cfg
	if s.broker != nil {
		s.broker.SetConfig(cfg)
	}
	s.bandwidthMu.Unlock()
	s.rebalanceBandwidth()
}

// bandwidthSnapshot 返回当前带宽配置与预算器的快照。
func (s *Scheduler) bandwidthSnapshot() (adaptive.BandwidthConfig, *adaptive.BandwidthBroker) {
	s.bandwidthMu.RLock()
	defer s.bandwidthMu.RUnlock()
	return s.bandwidthCfg, s.broker
}

// newTaskLimiter 为一个刚启动的非 BT 任务创建独立限速器。初值取全局
// 下行限速与单任务限速中更严格的那个，引擎启动前 rebalanceBandwidth 会
// 把预算分配写进来。无论自适应加权是否开启，每个任务都要独立限速器：
// 由预算器把全局下行限速在所有下行任务与 BT 下载间分配，单任务限速
// 则作为每个任务自己的上限叠加在分配结果之上。
func (s *Scheduler) newTaskLimiter(downloadLimitKiB int) *rate.Limiter {
	cfg, _ := s.bandwidthSnapshot()
	l := rate.NewLimiter(rate.Inf, 1)
	limitKiB := cfg.DownloadLimitKiB
	if downloadLimitKiB > 0 && (limitKiB <= 0 || downloadLimitKiB < limitKiB) {
		limitKiB = downloadLimitKiB
	}
	applyLimiterRate(l, int64(limitKiB)*1024)
	return l
}

// applyLimiterRate 把字节/秒速率写进限速器；0 表示不限速。突发量沿用
// 旧 SetDownloadLimitKiB 的规则（至少 32 KiB），避免小速率下突发窗口
// 过窄把交互式请求卡死。
func applyLimiterRate(l *rate.Limiter, bytesPerSec int64) {
	if l == nil {
		return
	}
	if bytesPerSec <= 0 {
		l.SetLimit(rate.Inf)
		l.SetBurst(1)
		return
	}
	burst := int(bytesPerSec)
	if burst < 32*1024 {
		burst = 32 * 1024
	}
	l.SetBurst(burst)
	l.SetLimit(rate.Limit(bytesPerSec))
}

// rebalanceBandwidth 重算全局带宽分配并应用到各任务限速器与 BT 客户端。
// 它由 FlushInterval 节拍（flushAll）驱动，也在设置变更时立即调用。
func (s *Scheduler) rebalanceBandwidth() {
	cfg, broker := s.bandwidthSnapshot()
	if broker == nil {
		return
	}

	// 先在 s.mu 下拿任务与限速器指针，再逐个进 dirtyMu 读任务字段：
	// 锁序与 markProgress/flushAll 一致（不持 dirtyMu 调引擎或做 I/O）。
	// task 指针也在 s.mu 内快照（rj.task 只在该锁下写入），后续不再在
	// 锁外读 rj.task，避免启动准备与刷盘并发时的数据竞争。
	s.mu.Lock()
	jobs := make([]*runningJob, 0, len(s.jobs))
	for _, rj := range s.jobs {
		if rj != nil {
			jobs = append(jobs, rj)
		}
	}
	limiterRefs := make([]bwLimiterRef, 0, len(jobs))
	btDownloading := false
	for _, rj := range jobs {
		limiterRefs = append(limiterRefs, bwLimiterRef{
			rj: rj, limiter: rj.limiter, bt: rj.bt, task: rj.task,
		})
		if rj.bt {
			btDownloading = true
		}
	}
	s.mu.Unlock()

	s.seedsMu.Lock()
	btSeeding := len(s.btSeedOrder) > 0 || len(s.btSeeds) > 0
	seedSnapshots := make([]btSeedSnapshot, 0, len(s.btSeedOrder))
	for _, id := range s.btSeedOrder {
		e := s.btSeeds[id]
		if e == nil || e.handle == nil || e.handle.Closed() {
			continue
		}
		seedSnapshots = append(seedSnapshots, btSeedSnapshot{
			taskID:           id,
			handle:           e.handle,
			downloadLimitKiB: e.downloadLimitKiB,
			uploadLimitKiB:   e.uploadLimitKiB,
		})
	}
	s.seedsMu.Unlock()
	// BT 下载过程中也会向其他 peer 上传已有分片，因此有下载中的 BT
	// 任务同样属于上行活动，需要套用全局上行限速。
	btUploading := btDownloading || btSeeding

	tasks := make([]adaptive.BandwidthTask, 0, len(jobs))
	taskIDByRJ := make(map[*runningJob]string, len(jobs))
	taskLimits := make(map[string][2]int, len(jobs))
	btDownloadJobs := make(map[string]struct{})
	for _, ref := range limiterRefs {
		if ref.task == nil {
			continue
		}
		rj := ref.rj
		rj.dirtyMu.Lock()
		taskID := ref.task.ID
		priority := ref.task.Priority
		total := ref.task.TotalSize
		downloaded := ref.task.Downloaded
		downloadLimitKiB := ref.task.DownloadLimitKiB
		uploadLimitKiB := ref.task.UploadLimitKiB
		rj.dirtyMu.Unlock()
		// [0] 下载限速，[1] 上传限速（KiB/s，0=不限速）。
		taskLimits[taskID] = [2]int{downloadLimitKiB, uploadLimitKiB}
		if ref.bt {
			btDownloadJobs[taskID] = struct{}{}
			continue
		}
		remain := int64(0)
		if total > 0 {
			remain = total - downloaded
			if remain < 0 {
				remain = 0
			}
		} else {
			// 总大小未知时按「剩余最多」处理，避免被 SRTF 偏置误判为
			// 快要完成的小任务。
			remain = 1 << 62
		}
		taskIDByRJ[rj] = taskID
		tasks = append(tasks, adaptive.BandwidthTask{
			ID:             taskID,
			Priority:       priority,
			RemainingBytes: remain,
		})
	}

	res := broker.Allocate(tasks, btDownloading, btUploading)
	s.logBandwidthDecision(cfg, res, tasks)

	// 应用 HTTP 侧限速：每个任务拿到的都是全局下行限速的一部分，再叠加
	// 单任务下载限速；所有任务与 BT 下载的额度合计不超过全局下行限速。
	for _, ref := range limiterRefs {
		if ref.bt || ref.limiter == nil {
			continue
		}
		if id, ok := taskIDByRJ[ref.rj]; ok {
			if alloc, ok := res.Tasks[id]; ok {
				taskLimitBPS := int64(taskLimits[id][0]) * 1024
				applyLimiterRate(ref.limiter, effectiveTaskRateBPS(alloc.RateBPS, taskLimitBPS))
			}
		}
	}

	// 应用 BT 限速：BT 整体仍由预算器分到一块预算，再把该预算按活跃
	// 种子均分并叠加各自的单任务限速，写入每个种子独立的限速器。
	s.applyBTLimits(res, btDownloadJobs, taskLimits, seedSnapshots)
}

// btSeedSnapshot 是重算 BT 限速时对活动做种任务拍的只读快照。
type btSeedSnapshot struct {
	taskID           string
	handle           *bittorrent.Handle
	downloadLimitKiB int
	uploadLimitKiB   int
}

// applyBTLimits 把 BT 整体预算分配到每个活动种子的独立限速器上。
// 下载方向只分配给正在下载的 BT 任务，上传方向覆盖下载中的 BT 任务与
// 活动做种任务；单任务限速作为每个种子自己的上限参与均分。
func (s *Scheduler) applyBTLimits(res adaptive.BandwidthResult, btDownloadJobs map[string]struct{}, taskLimits map[string][2]int, seeds []btSeedSnapshot) {
	type target struct {
		handle         *bittorrent.Handle
		downloading    bool
		seeding        bool
		downloadCapBPS int64
		uploadCapBPS   int64
	}
	targets := make(map[string]*target, len(btDownloadJobs)+len(seeds))
	for id := range btDownloadJobs {
		limits := taskLimits[id]
		targets[id] = &target{
			downloading:    true,
			downloadCapBPS: int64(limits[0]) * 1024,
			uploadCapBPS:   int64(limits[1]) * 1024,
		}
	}
	for _, seed := range seeds {
		t, ok := targets[seed.taskID]
		if !ok {
			t = &target{
				downloadCapBPS: int64(seed.downloadLimitKiB) * 1024,
				uploadCapBPS:   int64(seed.uploadLimitKiB) * 1024,
			}
			targets[seed.taskID] = t
		}
		t.seeding = true
		t.handle = seed.handle
	}
	if len(targets) == 0 {
		return
	}
	// 下载中的 BT 任务句柄登记在 btTasks 表里；做种句柄则直接来自
	// seedEntry（部分任务可能在切换窗口里两边都有，以做种句柄为准）。
	s.btTasksMu.Lock()
	handles := make(map[string]*bittorrent.Handle, len(targets))
	for id := range targets {
		if h := s.btTasks[id]; h != nil && !h.Closed() {
			handles[id] = h
		}
	}
	s.btTasksMu.Unlock()

	ids := make([]string, 0, len(targets))
	for id, t := range targets {
		if t.handle == nil {
			t.handle = handles[id]
		}
		if t.handle != nil && !t.handle.Closed() {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		return
	}
	dlIDs := make([]string, 0, len(ids))
	dlCaps := make([]int64, 0, len(ids))
	ulIDs := make([]string, 0, len(ids))
	ulCaps := make([]int64, 0, len(ids))
	for _, id := range ids {
		t := targets[id]
		if t.downloading {
			dlIDs = append(dlIDs, id)
			dlCaps = append(dlCaps, t.downloadCapBPS)
		}
		if t.downloading || t.seeding {
			ulIDs = append(ulIDs, id)
			ulCaps = append(ulCaps, t.uploadCapBPS)
		}
	}
	dlRates := splitBTBPS(res.BTDownloadBPS, dlCaps)
	ulRates := splitBTBPS(res.BTUploadBPS, ulCaps)
	dlByID := make(map[string]int64, len(dlIDs))
	for i, id := range dlIDs {
		dlByID[id] = dlRates[i]
	}
	ulByID := make(map[string]int64, len(ulIDs))
	for i, id := range ulIDs {
		ulByID[id] = ulRates[i]
	}
	for _, id := range ids {
		h := targets[id].handle
		if h == nil || h.Closed() {
			continue
		}
		h.SetLimits(dlByID[id], ulByID[id])
	}
}

// bwLimiterRef 是重算分配时对运行中任务拍的只读引用。
type bwLimiterRef struct {
	rj      *runningJob
	limiter *rate.Limiter
	bt      bool
	task    *store.Task
}

// logBandwidthDecision 在分配结果或目标带宽变化时写一条结构化日志，
// 相同结果不重复刷屏。
func (s *Scheduler) logBandwidthDecision(cfg adaptive.BandwidthConfig, res adaptive.BandwidthResult, tasks []adaptive.BandwidthTask) {
	var b strings.Builder
	fmt.Fprintf(&b, "enabled=%v limit_kib=%d up_limit_kib=%d scheduled=%v target_bps=%d up_target_bps=%d bt_dl=%d bt_ul=%d tasks=",
		cfg.Enabled, res.EffectiveLimitKiB, res.EffectiveUploadLimitKiB, res.Scheduled,
		res.TargetBPS, res.UploadTargetBPS, res.BTDownloadBPS, res.BTUploadBPS)
	ids := make([]string, 0, len(res.Tasks))
	for id := range res.Tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for i, id := range ids {
		if i > 0 {
			b.WriteString(",")
		}
		a := res.Tasks[id]
		fmt.Fprintf(&b, "%s:%d/%d", id, a.RateBPS, a.Concurrency)
	}
	summary := b.String()
	s.bandwidthMu.Lock()
	changed := summary != s.lastBandwidthLog
	if changed {
		s.lastBandwidthLog = summary
	}
	s.bandwidthMu.Unlock()
	if changed {
		logging.Printf("adaptive: bandwidth %s", summary)
	}
}

// brokerConcurrencyController 包装 AIMD 控制器，把 broker 给该任务分配的
// 并发上限夹在策略输出之上。broker 关闭时不会构造它（引擎直接拿到 AIMD）。
type brokerConcurrencyController struct {
	inner  engine.ConcurrencyController
	broker *adaptive.BandwidthBroker
	taskID string
}

func newBrokerConcurrencyController(inner engine.ConcurrencyController, broker *adaptive.BandwidthBroker, taskID string) engine.ConcurrencyController {
	if broker == nil {
		return inner
	}
	return &brokerConcurrencyController{inner: inner, broker: broker, taskID: taskID}
}

func (c *brokerConcurrencyController) cap() int {
	if c.broker == nil {
		return 0
	}
	alloc, ok := c.broker.Lookup(c.taskID)
	if !ok || alloc.Concurrency <= 0 {
		return 0
	}
	return alloc.Concurrency
}

func (c *brokerConcurrencyController) InitialTarget(maxConc int) int {
	target := c.inner.InitialTarget(maxConc)
	if cap := c.cap(); cap > 0 && target > cap {
		target = cap
	}
	if target < 1 {
		target = 1
	}
	return target
}

func (c *brokerConcurrencyController) ObserveRound(obs engine.ConcurrencyObservation) engine.ConcurrencyUpdate {
	upd := c.inner.ObserveRound(obs)
	if cap := c.cap(); cap > 0 {
		if upd.Target > cap {
			upd.Target = cap
			upd.Reason = "broker_cap"
		}
		if upd.Ceiling > cap {
			upd.Ceiling = cap
		}
		if upd.Target < 1 {
			upd.Target = 1
		}
	}
	return upd
}
