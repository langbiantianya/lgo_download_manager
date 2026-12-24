// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"math"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"lgo_download_manager/internal/adaptive"
	"lgo_download_manager/internal/engine"
	"lgo_download_manager/internal/store"
)

func TestBandwidthConfigFromMapsSettings(t *testing.T) {
	s := store.Settings{
		AdaptiveEnabled:           true,
		BandwidthBroker:           true,
		LimitEnabled:              true,
		DownloadLimitKiB:          512,
		UploadLimitKiB:            256,
		BTDownloadLimitKiB:        100,
		BTUploadLimitKiB:          50,
		BandwidthBTDownloadWeight: 3,
		BandwidthBTUploadWeight:   4,
		AdaptiveMaxConcurrency:    8,
		BandwidthSchedule:         `[{"start_hour":22,"end_hour":6,"limit_kib":256}]`,
	}
	cfg := BandwidthConfigFrom(s)
	if !cfg.Enabled {
		t.Error("adaptive + bandwidth_broker 同时开启时 Enabled 应为 true")
	}
	if cfg.DownloadLimitKiB != 512 || cfg.UploadLimitKiB != 256 {
		t.Errorf("全局上下行限速映射不一致: %+v", cfg)
	}
	// 旧数据只有 BT 独立限速时回退：下行取 BT 两项最大值，上行回退到
	// 旧的 BTUploadLimitKiB，不能丢失原有配置。
	legacy := s
	legacy.DownloadLimitKiB = 0
	legacy.UploadLimitKiB = 0
	legacyCfg := BandwidthConfigFrom(legacy)
	if legacyCfg.DownloadLimitKiB != 100 {
		t.Errorf("旧 BT 限速回退 = %d, want 100", legacyCfg.DownloadLimitKiB)
	}
	if legacyCfg.UploadLimitKiB != 50 {
		t.Errorf("旧 BT 上传限速回退 = %d, want 50", legacyCfg.UploadLimitKiB)
	}
	if cfg.BTDownloadWeight != 3 || cfg.BTUploadWeight != 4 || cfg.MaxConcurrency != 8 {
		t.Errorf("权重/并发映射不一致: %+v", cfg)
	}
	if len(cfg.Schedule) != 1 || cfg.Schedule[0].StartHour != 22 || cfg.Schedule[0].LimitKiB != 256 {
		t.Errorf("时段表未解析: %+v", cfg.Schedule)
	}

	// 限速开关关闭时，即使配置了上下行限速与时段表也不应用：有效限速为 0，
	// 时段表同样不下发（否则命中时段仍会覆盖出限速）。
	disabled := s
	disabled.LimitEnabled = false
	if got := EffectiveGlobalDownloadLimitKiB(disabled); got != 0 {
		t.Errorf("关闭限速后下行生效值 = %d, want 0", got)
	}
	if got := EffectiveGlobalUploadLimitKiB(disabled); got != 0 {
		t.Errorf("关闭限速后上行生效值 = %d, want 0", got)
	}
	disabledCfg := BandwidthConfigFrom(disabled)
	if disabledCfg.DownloadLimitKiB != 0 || disabledCfg.UploadLimitKiB != 0 || len(disabledCfg.Schedule) != 0 {
		t.Errorf("关闭限速后带宽配置仍应用了限速: %+v", disabledCfg)
	}
	if disabled.DownloadLimitKiB != 512 || disabled.UploadLimitKiB != 256 || disabled.BandwidthSchedule == "" {
		t.Fatal("关闭限速不应改动已持久化配置")
	}

	// 任一总开关关闭，预算器都关闭。
	for _, mut := range []func(*store.Settings){
		func(x *store.Settings) { x.AdaptiveEnabled = false },
		func(x *store.Settings) { x.BandwidthBroker = false },
	} {
		cp := s
		mut(&cp)
		if BandwidthConfigFrom(cp).Enabled {
			t.Error("总开关之一关闭时预算器必须关闭")
		}
	}

	// 非法时段 JSON 丢弃而不是让调用方失败；零权重/零并发走默认。
	bad := store.Settings{BandwidthSchedule: `{bad`}
	cfg = BandwidthConfigFrom(bad)
	if len(cfg.Schedule) != 0 {
		t.Errorf("非法时段表应被忽略: %+v", cfg.Schedule)
	}
	if cfg.BTDownloadWeight != store.DefaultBandwidthBTDownloadWeight ||
		cfg.BTUploadWeight != store.DefaultBandwidthBTUploadWeight ||
		cfg.MaxConcurrency != store.DefaultAdaptiveMaxConcurrency {
		t.Errorf("零值未走默认: %+v", cfg)
	}
}

func TestRebalanceBandwidthAllocatesPerTask(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	sc.SetBandwidthConfig(adaptive.BandwidthConfig{
		Enabled:          true,
		DownloadLimitKiB: 70,
		BTDownloadWeight: 2,
		BTUploadWeight:   1,
		MaxConcurrency:   10,
	})

	setJobs := func(jobs map[string]*runningJob) {
		sc.mu.Lock()
		sc.jobs = jobs
		sc.mu.Unlock()
	}

	// 单任务：拿到全部 70 KiB/s，并发取上限。
	soloLimiter := rate.NewLimiter(rate.Inf, 1)
	setJobs(map[string]*runningJob{
		"solo": {
			task:    &store.Task{ID: "solo", Priority: 0, TotalSize: 10000, Downloaded: 9000},
			limiter: soloLimiter,
		},
	})
	sc.rebalanceBandwidth()
	if got := soloLimiter.Limit(); got != rate.Limit(70*1024) {
		t.Errorf("单任务限速 = %v, want %d", got, 70*1024)
	}
	if soloLimiter.Burst() < 32*1024 {
		t.Errorf("突发量 = %d, want >= 32KiB", soloLimiter.Burst())
	}
	if alloc, ok := sc.broker.Lookup("solo"); !ok || alloc.Concurrency != 10 {
		t.Errorf("单任务并发分配 = %+v (ok=%v), want 10", alloc, ok)
	}

	// 两个任务：紧急任务权重远高于普通任务；普通任务剩余更少拿到 SRTF 偏置。
	a := rate.NewLimiter(rate.Inf, 1)
	b := rate.NewLimiter(rate.Inf, 1)
	setJobs(map[string]*runningJob{
		"urgent": {
			task:    &store.Task{ID: "urgent", Priority: 2, TotalSize: 10000, Downloaded: 5000},
			limiter: a,
		},
		"normal": {
			task:    &store.Task{ID: "normal", Priority: 0, TotalSize: 5000, Downloaded: 4000},
			limiter: b,
		},
	})
	sc.rebalanceBandwidth()
	const target = 70 * 1024
	// urgent: 1600 权重, normal: 400*115/100=460 权重, 总 2060。
	wantA := int64(target) * 1600 / 2060
	wantB := int64(target) * 460 / 2060
	delta := func(got, want int64) int64 {
		if got > want {
			return got - want
		}
		return want - got
	}
	gotA, gotB := int64(a.Limit()), int64(b.Limit())
	if delta(gotA, wantA) > 2 || delta(gotB, wantB) > 2 {
		t.Errorf("分配 = %d/%d, want ~%d/%d", gotA, gotB, wantA, wantB)
	}
	if gotA+gotB != target {
		t.Errorf("分配总和 = %d, want 严格守恒 %d", gotA+gotB, target)
	}
	if gotA <= gotB {
		t.Errorf("紧急任务应分到更多带宽: %d vs %d", gotA, gotB)
	}

	// 总大小未知的任务按「剩余最多」处理，不应被 SRTF 偏置当作小任务。
	c := rate.NewLimiter(rate.Inf, 1)
	d := rate.NewLimiter(rate.Inf, 1)
	setJobs(map[string]*runningJob{
		"unknown": {
			task:    &store.Task{ID: "unknown", Priority: 0, TotalSize: -1},
			limiter: c,
		},
		"known": {
			task:    &store.Task{ID: "known", Priority: 0, TotalSize: 10000, Downloaded: 9000},
			limiter: d,
		},
	})
	sc.rebalanceBandwidth()
	if d.Limit() <= c.Limit() {
		t.Errorf("剩余更少的已知任务应拿到偏置: known=%v unknown=%v", d.Limit(), c.Limit())
	}

	// 预算器关闭：非 BT 任务共享全局限速语义。两个运行中任务各自持有
	// 独立限速器时按组均分全局额度，总速率不得超过设置值。
	sc.SetBandwidthConfig(adaptive.BandwidthConfig{
		Enabled:          false,
		DownloadLimitKiB: 30,
		BTDownloadWeight: 2,
		BTUploadWeight:   1,
		MaxConcurrency:   10,
	})
	if c.Limit() != rate.Limit(15*1024) || d.Limit() != rate.Limit(15*1024) {
		t.Errorf("关闭预算器后应均分全局限速: %v / %v, want 15KiB each", c.Limit(), d.Limit())
	}

	// 预算器开启时，按任务的共享限速器指针保持稳定（引擎已持有它）。
	sc.SetBandwidthConfig(adaptive.BandwidthConfig{
		Enabled:          true,
		DownloadLimitKiB: 40,
		BTDownloadWeight: 2,
		BTUploadWeight:   1,
		MaxConcurrency:   10,
	})
	setJobs(map[string]*runningJob{
		"p1": {
			task:    &store.Task{ID: "p1", Priority: 0, TotalSize: 10000, Downloaded: 0},
			limiter: a,
		},
	})
	sc.rebalanceBandwidth()
	if a.Limit() != rate.Limit(40*1024) {
		t.Errorf("设置变更后限速 = %v, want %d", a.Limit(), 40*1024)
	}
}

func TestSetDownloadLimitKiBRebalancesTasks(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	l := rate.NewLimiter(rate.Inf, 1)
	sc.mu.Lock()
	sc.jobs["t1"] = &runningJob{
		task:    &store.Task{ID: "t1", TotalSize: 1000, Downloaded: 0},
		limiter: l,
	}
	sc.mu.Unlock()

	sc.SetDownloadLimitKiB(45)
	if got := l.Limit(); got != rate.Limit(45*1024) {
		t.Errorf("任务限速 = %v, want %d", got, 45*1024)
	}

	// 0 表示不限速。
	sc.SetDownloadLimitKiB(0)
	if got := l.Limit(); got != rate.Inf {
		t.Errorf("清零后任务限速 = %v, want Inf", got)
	}
}

func TestRebalanceBandwidthRoutesWithBTActivity(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	sc.SetBandwidthConfig(adaptive.BandwidthConfig{
		Enabled:          true,
		DownloadLimitKiB: 100,
		UploadLimitKiB:   40,
		BTDownloadWeight: 2,
		BTUploadWeight:   1,
		MaxConcurrency:   8,
	})

	// 一个运行中的 BT 任务 + 一个做种中任务：BT 下载从全局下行预算里
	// 分到一块，BT 上传则拿到独立的全局上行限速。
	sc.mu.Lock()
	sc.jobs["bt1"] = &runningJob{bt: true}
	sc.mu.Unlock()
	sc.seedsMu.Lock()
	sc.btSeeds["seed1"] = &seedEntry{total: 100}
	sc.btSeedOrder = []string{"seed1"}
	sc.seedsMu.Unlock()

	sc.rebalanceBandwidth()
	res := sc.broker.Current()
	if res.BTDownloadBPS <= 0 || res.BTUploadBPS <= 0 {
		t.Fatalf("BT 下载/上传未分到额度: %+v", res)
	}
	if res.BTDownloadBPS != 100*1024 {
		t.Errorf("只有 BT 下载时下行额度 = %d, want %d", res.BTDownloadBPS, 100*1024)
	}
	if res.BTUploadBPS != 40*1024 {
		t.Errorf("BT 上传额度 = %d, want 全局上行限速 %d", res.BTUploadBPS, 40*1024)
	}
	if res.TargetBPS != 100*1024 {
		t.Errorf("目标下行带宽 = %d, want %d", res.TargetBPS, 100*1024)
	}
	if res.UploadTargetBPS != 40*1024 {
		t.Errorf("目标上行带宽 = %d, want %d", res.UploadTargetBPS, 40*1024)
	}
}

// TestRebalanceBandwidthAppliesUploadLimitDuringBTDownload 回归用例：
// BT 下载过程中也会上传已有分片，即使还没有任务进入做种集合，全局上行
// 限速也必须下发给 BT 客户端；没有任何 BT 任务时保持 0（不限速）。
func TestRebalanceBandwidthAppliesUploadLimitDuringBTDownload(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	sc.SetBandwidthConfig(adaptive.BandwidthConfig{
		Enabled:          true,
		DownloadLimitKiB: 100,
		UploadLimitKiB:   40,
		BTDownloadWeight: 2,
		BTUploadWeight:   1,
		MaxConcurrency:   8,
	})

	sc.mu.Lock()
	sc.jobs["bt1"] = &runningJob{bt: true}
	sc.mu.Unlock()
	sc.rebalanceBandwidth()
	res := sc.broker.Current()
	if got, want := res.BTUploadBPS, int64(40*1024); got != want {
		t.Fatalf("仅下载中的 BT 任务时 BTUploadBPS = %d, want %d", got, want)
	}

	sc.mu.Lock()
	delete(sc.jobs, "bt1")
	sc.mu.Unlock()
	sc.rebalanceBandwidth()
	if got := sc.broker.Current().BTUploadBPS; got != 0 {
		t.Fatalf("没有 BT 活动时 BTUploadBPS = %d, want 0", got)
	}
}

type fixedConcurrencyController struct {
	initial int
	update  engine.ConcurrencyUpdate
}

func (f *fixedConcurrencyController) InitialTarget(maxConc int) int {
	if f.initial <= 0 || f.initial > maxConc {
		return maxConc
	}
	return f.initial
}

func (f *fixedConcurrencyController) ObserveRound(engine.ConcurrencyObservation) engine.ConcurrencyUpdate {
	return f.update
}

func TestBrokerConcurrencyControllerCapsTarget(t *testing.T) {
	broker := adaptive.NewBandwidthBroker(adaptive.BandwidthConfig{
		Enabled:          true,
		DownloadLimitKiB: 100,
		MaxConcurrency:   2,
	})
	tasks := make([]adaptive.BandwidthTask, 8)
	for i := range tasks {
		tasks[i] = adaptive.BandwidthTask{ID: "t" + string(rune('0'+i)), Priority: 0, RemainingBytes: 1000}
	}
	broker.Allocate(tasks, false, false)
	alloc, ok := broker.Lookup("t0")
	if !ok || alloc.Concurrency != 1 {
		t.Fatalf("测试前置：t0 并发 = %+v (ok=%v), want 1", alloc, ok)
	}

	inner := &fixedConcurrencyController{
		initial: 8,
		update:  engine.ConcurrencyUpdate{Target: 6, Ceiling: 8, Reason: "up"},
	}
	ctrl := newBrokerConcurrencyController(inner, broker, "t0")
	if got := ctrl.InitialTarget(8); got != 1 {
		t.Errorf("InitialTarget = %d, want 1 (broker cap)", got)
	}
	upd := ctrl.ObserveRound(engine.ConcurrencyObservation{})
	if upd.Target != 1 || upd.Ceiling != 1 || upd.Reason != "broker_cap" {
		t.Errorf("ObserveRound = %+v, want Target/Ceiling=1 Reason=broker_cap", upd)
	}

	// 未被预算器分配的任务不夹取。
	other := newBrokerConcurrencyController(inner, broker, "missing")
	if got := other.InitialTarget(8); got != 8 {
		t.Errorf("未分配任务 InitialTarget = %d, want 8", got)
	}
	if got := other.ObserveRound(engine.ConcurrencyObservation{}); got.Target != 6 || got.Reason != "up" {
		t.Errorf("未分配任务 ObserveRound = %+v, want 6/up", got)
	}

	// broker 为 nil 时直接返回内层控制器。
	if got := newBrokerConcurrencyController(inner, nil, "t0"); got != inner {
		t.Errorf("nil broker 应原样返回内层控制器")
	}
}

func TestApplyAdaptiveOptionsWrapsControllerWithBroker(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	tk := &store.Task{ID: "wrap-1", URL: "https://wrap.example.com/a.bin"}

	sc.SetAdaptiveConfig(AdaptiveConfig{
		Enabled: true, Concurrency: true, Retry: false, BandwidthBroker: true,
		MinConcurrency: 1, MaxConcurrency: 8,
	})
	var opts engine.Options
	sc.applyAdaptiveOptions(&opts, tk, 20<<20)
	if _, ok := opts.ConcurrencyController.(*brokerConcurrencyController); !ok {
		t.Errorf("带宽预算开启时应包装并发控制器, got %T", opts.ConcurrencyController)
	}

	sc.SetAdaptiveConfig(AdaptiveConfig{
		Enabled: true, Concurrency: true, Retry: false, BandwidthBroker: false,
		MinConcurrency: 1, MaxConcurrency: 8,
	})
	opts = engine.Options{}
	sc.applyAdaptiveOptions(&opts, tk, 20<<20)
	if _, ok := opts.ConcurrencyController.(*brokerConcurrencyController); ok {
		t.Error("带宽预算关闭时不应包装并发控制器")
	}
	if opts.ConcurrencyController == nil {
		t.Error("并发开启时应挂内层控制器")
	}
}

func TestSortPendingByPriorityETAAndFIFO(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	const total int64 = 20 << 20 // SizeBucket 1

	// fast 源吞吐 1000 B/s，slow 源 100 B/s；两者画像均为新鲜画像。
	sc.profiles.ObserveChunk("https://fast.example.com/f", total, 1000, time.Second, 0, nil)
	sc.profiles.ObserveChunk("https://slow.example.com/s", total, 100, time.Second, 0, nil)

	t0 := time.Now().Add(-time.Hour)
	mk := func(id, rawURL string, prio int, created time.Time, remaining int64) *store.Task {
		return &store.Task{
			ID: id, URL: rawURL, Priority: prio,
			TotalSize: total, Downloaded: total - remaining, CreatedAt: created,
		}
	}
	fresh := func() []*store.Task {
		return []*store.Task{
			mk("urgent", "https://no-profile.example.com/u", 2, t0.Add(20*time.Second), 1000),
			mk("high-late", "https://no-profile.example.com/h", 1, t0.Add(10*time.Second), 1000),
			mk("normal-unknown", "https://unknown.example.com/u", 0, t0.Add(1*time.Second), 1000),
			mk("normal-fast", "https://fast.example.com/f", 0, t0.Add(3*time.Second), 1000),
			mk("normal-slow", "https://slow.example.com/s", 0, t0.Add(4*time.Second), 1000),
			mk("tie-early", "https://fast.example.com/f", 0, t0.Add(2*time.Second), 1000),
			mk("tie-late", "https://fast.example.com/f", 0, t0.Add(5*time.Second), 1000),
		}
	}

	// 开启优先级：priority DESC → estimated_finish ASC → created_at ASC。
	pending := fresh()
	sc.sortPending(pending, true)
	want := []string{
		"urgent", "high-late",
		"tie-early", "normal-fast", "tie-late",
		"normal-slow", "normal-unknown",
	}
	for i, id := range want {
		if pending[i].ID != id {
			got := make([]string, len(pending))
			for j, tk := range pending {
				got[j] = tk.ID
			}
			t.Fatalf("priorityFirst 排序 = %v, want %v", got, want)
		}
	}

	// 关闭优先级：纯 FIFO。
	pending = fresh()
	sc.sortPending(pending, false)
	wantFIFO := []string{
		"normal-unknown", "tie-early", "normal-fast", "normal-slow",
		"tie-late", "high-late", "urgent",
	}
	for i, id := range wantFIFO {
		if pending[i].ID != id {
			got := make([]string, len(pending))
			for j, tk := range pending {
				got[j] = tk.ID
			}
			t.Fatalf("FIFO 排序 = %v, want %v", got, wantFIFO)
		}
	}
}

func TestEstimatedFinish(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	const total int64 = 20 << 20
	now := time.Now()

	if got := sc.estimatedFinish(&store.Task{TotalSize: 0, Downloaded: 0}, now); !math.IsInf(got, 1) {
		t.Errorf("未知大小 = %v, want +Inf", got)
	}
	if got := sc.estimatedFinish(&store.Task{TotalSize: 100, Downloaded: 100}, now); math.Abs(got-float64(now.UnixNano())/1e9) > 1 {
		t.Errorf("已完成任务 finish = %v, want ~now", got)
	}
	if got := sc.estimatedFinish(&store.Task{URL: "https://never.example.com/x", TotalSize: total, Downloaded: 0}, now); !math.IsInf(got, 1) {
		t.Errorf("无画像 = %v, want +Inf", got)
	}

	sc.profiles.ObserveChunk("https://rate.example.com/x", total, 1000, time.Second, 0, nil)
	got := sc.estimatedFinish(&store.Task{
		URL: "https://rate.example.com/x", TotalSize: total, Downloaded: total - 1000,
	}, now)
	want := float64(now.UnixNano())/1e9 + 1.0
	if math.Abs(got-want) > 0.2 {
		t.Errorf("有画像 finish = %v, want ~%v", got, want)
	}
}

func TestNewTaskLimiterAlwaysIndependentAndSharesGlobalLimit(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	sc.SetBandwidthConfig(adaptive.BandwidthConfig{
		Enabled:          false,
		DownloadLimitKiB: 64,
		BTDownloadWeight: 2,
		BTUploadWeight:   1,
		MaxConcurrency:   4,
	})
	l1 := sc.newTaskLimiter(0)
	l2 := sc.newTaskLimiter(0)
	if l1 == l2 {
		t.Fatal("每个任务应有独立限速器，由预算器分配全局限速的一部分")
	}
	if got := l1.Limit(); got != rate.Limit(64*1024) {
		t.Fatalf("初始限速器 = %v, want 64KiB 兜底", got)
	}

	// 自适应加权关闭时仍按默认权重共享全局限速：两个等权 HTTP 任务
	// 各拿一半，合计不超过全局限速。
	sc.mu.Lock()
	sc.jobs["t1"] = &runningJob{task: &store.Task{ID: "t1", TotalSize: 1000}, limiter: l1}
	sc.jobs["t2"] = &runningJob{task: &store.Task{ID: "t2", TotalSize: 1000}, limiter: l2}
	sc.mu.Unlock()
	sc.rebalanceBandwidth()
	if l1.Limit() != rate.Limit(32*1024) || l2.Limit() != rate.Limit(32*1024) {
		t.Fatalf("分配后限速 = %v/%v, want 32KiB each", l1.Limit(), l2.Limit())
	}
}

// TestRebalanceBandwidthGlobalLimitSharedByHTTPAndBT 锁定全局下行限速
// 作用于所有下行流量：HTTP/FTP 任务与 BT 下载分到的速率合计严格等于
// 全局下行限速（自适应加权开启与关闭都必须守恒）；BT 上传则拿到独立的
// 全局上行限速，不挤占下行预算。
func TestRebalanceBandwidthGlobalLimitSharedByHTTPAndBT(t *testing.T) {
	const limitKiB = 100
	const upLimitKiB = 40
	const want = int64(limitKiB) * 1024

	for _, enabled := range []bool{true, false} {
		name := "adaptive off"
		if enabled {
			name = "adaptive on"
		}
		t.Run(name, func(t *testing.T) {
			sc, _ := newAdaptiveTestScheduler(t)
			sc.SetBandwidthConfig(adaptive.BandwidthConfig{
				Enabled:          enabled,
				DownloadLimitKiB: limitKiB,
				UploadLimitKiB:   upLimitKiB,
				BTDownloadWeight: 2,
				BTUploadWeight:   1,
				MaxConcurrency:   8,
			})
			l1 := rate.NewLimiter(rate.Inf, 1)
			l2 := rate.NewLimiter(rate.Inf, 1)
			sc.mu.Lock()
			sc.jobs = map[string]*runningJob{
				"http1": {task: &store.Task{ID: "http1", TotalSize: 10000, Downloaded: 0}, limiter: l1},
				"http2": {task: &store.Task{ID: "http2", TotalSize: 10000, Downloaded: 0}, limiter: l2},
				"bt1":   {bt: true},
			}
			sc.mu.Unlock()
			sc.seedsMu.Lock()
			sc.btSeeds["seed1"] = &seedEntry{total: 100}
			sc.btSeedOrder = []string{"seed1"}
			sc.seedsMu.Unlock()

			sc.rebalanceBandwidth()
			res := sc.broker.Current()
			if res.TargetBPS != want {
				t.Fatalf("下行目标带宽 = %d, want %d", res.TargetBPS, want)
			}
			sum := int64(l1.Limit()) + int64(l2.Limit()) + res.BTDownloadBPS
			if sum != want {
				t.Fatalf("HTTP(%d+%d) + BT下载(%d) = %d, want 全局下行限速 %d",
					int64(l1.Limit()), int64(l2.Limit()), res.BTDownloadBPS, sum, want)
			}
			if res.BTDownloadBPS <= 0 {
				t.Fatalf("BT 下载应分到下行预算: dl=%d", res.BTDownloadBPS)
			}
			if got, wantUp := res.BTUploadBPS, int64(upLimitKiB)*1024; got != wantUp {
				t.Fatalf("BT 上传额度 = %d, want 全局上行限速 %d", got, wantUp)
			}
		})
	}
}

// TestGlobalLimitUnlimitedClearsAllCategories 锁定 0 表示不限速：HTTP 任务
// 限速器与 BT 预算都回到不限速，不再受旧的 BT 独立限速影响。
func TestGlobalLimitUnlimitedClearsAllCategories(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	sc.SetBandwidthConfig(adaptive.BandwidthConfig{
		Enabled:          true,
		DownloadLimitKiB: 0,
		BTDownloadWeight: 2,
		BTUploadWeight:   1,
		MaxConcurrency:   8,
	})
	l := rate.NewLimiter(rate.Limit(4096), 4096)
	sc.mu.Lock()
	sc.jobs = map[string]*runningJob{
		"http1": {task: &store.Task{ID: "http1", TotalSize: 10000}, limiter: l},
		"bt1":   {bt: true},
	}
	sc.mu.Unlock()
	sc.seedsMu.Lock()
	sc.btSeeds["seed1"] = &seedEntry{total: 100}
	sc.btSeedOrder = []string{"seed1"}
	sc.seedsMu.Unlock()
	sc.rebalanceBandwidth()
	if got := l.Limit(); got != rate.Inf {
		t.Fatalf("不限速时 HTTP 限速器 = %v, want Inf", got)
	}
	res := sc.broker.Current()
	if res.TargetBPS != 0 || res.BTDownloadBPS != 0 || res.BTUploadBPS != 0 {
		t.Fatalf("不限速时 BT 预算应为 0（不限速）: %+v", res)
	}
}
