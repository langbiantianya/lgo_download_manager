// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"reflect"
	"testing"
	"time"

	"lgo_download_manager/internal/bittorrent"
)

// stubSeedMonitor 把监控 goroutine 替换为空实现,避免测试用零值句柄启动
// 真实的分享率轮询;返回还原函数。
func stubSeedMonitor(t *testing.T) func() {
	t.Helper()
	old := startSeedMonitor
	startSeedMonitor = func(*Scheduler, string, *bittorrent.Handle, int64) {}
	return func() { startSeedMonitor = old }
}

// seedOrderQueue 读取当前的活动集合与等待队列快照。
func seedOrderQueue(s *Scheduler) (order, queue []string) {
	s.seedsMu.Lock()
	defer s.seedsMu.Unlock()
	return append([]string(nil), s.btSeedOrder...), append([]string(nil), s.btSeedQueue...)
}

// TestForceSeedExemptFromMaxSeeding 验证手动恢复做种(force)不占
// BTMaxSeeding 的自动做种名额,但仍受 BTMaxUploading 的同时上传名额约束。
func TestForceSeedExemptFromMaxSeeding(t *testing.T) {
	defer stubSeedMonitor(t)()

	s := &Scheduler{
		btCfg:   bittorrent.Config{SeedRatio: 10, MaxSeeding: 1, MaxUploading: 2},
		btSeeds: map[string]*seedEntry{},
	}
	if !s.keepSeeding("auto-1", &bittorrent.Handle{}, 100) {
		t.Fatal("auto-1 rejected")
	}
	// 自动做种名额已满, auto-2 必须排队。
	if !s.keepSeeding("auto-2", &bittorrent.Handle{}, 100) {
		t.Fatal("auto-2 rejected")
	}
	// force 豁免自动做种名额, 总上传名额还有 1 个空位, 应直接上传。
	if !s.keepSeedingMode("force-1", &bittorrent.Handle{}, 100, 0, true) {
		t.Fatal("force-1 rejected")
	}

	order, queue := seedOrderQueue(s)
	if !reflect.DeepEqual(order, []string{"auto-1", "force-1"}) {
		t.Fatalf("order = %v, want [auto-1 force-1]", order)
	}
	if !reflect.DeepEqual(queue, []string{"auto-2"}) {
		t.Fatalf("queue = %v, want [auto-2]", queue)
	}
}

// TestRebalanceSeedsKeepsForceSeed 验证收紧 BTMaxSeeding 时只降级超额
// 的自动种子, 不会把 force 种子换下; 收紧 BTMaxUploading 时 force 也受约束。
func TestRebalanceSeedsKeepsForceSeed(t *testing.T) {
	defer stubSeedMonitor(t)()

	s := &Scheduler{
		btCfg:   bittorrent.Config{SeedRatio: 10, MaxSeeding: 2, MaxUploading: 3},
		btSeeds: map[string]*seedEntry{},
	}
	for _, id := range []string{"auto-1", "auto-2"} {
		if !s.keepSeeding(id, &bittorrent.Handle{}, 100) {
			t.Fatalf("%s rejected", id)
		}
	}
	if !s.keepSeedingMode("force-1", &bittorrent.Handle{}, 100, 0, true) {
		t.Fatal("force-1 rejected")
	}

	s.btMu.Lock()
	s.btCfg.MaxSeeding = 1
	s.btMu.Unlock()
	s.rebalanceSeeds()
	order, queue := seedOrderQueue(s)
	if !reflect.DeepEqual(order, []string{"auto-1", "force-1"}) {
		t.Fatalf("after lowering MaxSeeding: order = %v, want [auto-1 force-1]", order)
	}
	if !reflect.DeepEqual(queue, []string{"auto-2"}) {
		t.Fatalf("after lowering MaxSeeding: queue = %v, want [auto-2]", queue)
	}

	// force 不豁免 BTMaxUploading: 收紧总名额后活动集合收缩到 1 个。
	s.btMu.Lock()
	s.btCfg.MaxUploading = 1
	s.btMu.Unlock()
	s.rebalanceSeeds()
	order, _ = seedOrderQueue(s)
	if len(order) != 1 {
		t.Fatalf("after lowering MaxUploading: order = %v, want 1 entry", order)
	}
}

// TestSeedRotationPrefersLowRatio 验证加权轮换会优先选中分享率更低的
// 种子, 并更新轮空计数与入选时间。
func TestSeedRotationPrefersLowRatio(t *testing.T) {
	defer stubSeedMonitor(t)()
	oldRand, oldClock := seedRandFloat, seedClock
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	seedRandFloat = func() float64 { return 0.5 }
	seedClock = func() time.Time { return now }
	defer func() { seedRandFloat, seedClock = oldRand, oldClock }()

	s := &Scheduler{
		btCfg: bittorrent.Config{
			SeedRatio: 10, MaxSeeding: 10, MaxUploading: 1,
			SeedRotateMin: 10, SeedMinDwellMin: 0,
		},
		btSeeds: map[string]*seedEntry{},
	}
	// high 先登记占住唯一上传名额, 但累计上传量已较高(分享率更高)。
	if !s.keepSeedingFrom("high", &bittorrent.Handle{}, 100, 150) {
		t.Fatal("high rejected")
	}
	if !s.keepSeedingFrom("low", &bittorrent.Handle{}, 100, 0) {
		t.Fatal("low rejected")
	}

	rotateAt := now.Add(time.Minute)
	s.rotateSeedsAt(rotateAt)

	order, queue := seedOrderQueue(s)
	if !reflect.DeepEqual(order, []string{"low"}) {
		t.Fatalf("order = %v, want [low]", order)
	}
	if !reflect.DeepEqual(queue, []string{"high"}) {
		t.Fatalf("queue = %v, want [high]", queue)
	}
	s.seedsMu.Lock()
	highSkips := s.btSeeds["high"].skips
	lowSkips := s.btSeeds["low"].skips
	lowSelected := s.btSeeds["low"].lastSelected
	s.seedsMu.Unlock()
	if highSkips != 1 || lowSkips != 0 {
		t.Fatalf("skips = high:%d low:%d, want high:1 low:0", highSkips, lowSkips)
	}
	if !lowSelected.Equal(rotateAt) {
		t.Fatalf("low lastSelected = %v, want %v", lowSelected, rotateAt)
	}
}

// TestSeedRotationRespectsMinDwell 验证最短驻留保护: 刚入选的种子在
// 窗口内不被换下, 窗口过后可以被轮换。
func TestSeedRotationRespectsMinDwell(t *testing.T) {
	defer stubSeedMonitor(t)()
	oldRand, oldClock := seedRandFloat, seedClock
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	seedRandFloat = func() float64 { return 0.5 }
	seedClock = func() time.Time { return now }
	defer func() { seedRandFloat, seedClock = oldRand, oldClock }()

	s := &Scheduler{
		btCfg: bittorrent.Config{
			SeedRatio: 10, MaxSeeding: 10, MaxUploading: 1,
			SeedRotateMin: 10, SeedMinDwellMin: 5,
		},
		btSeeds: map[string]*seedEntry{},
	}
	if !s.keepSeedingFrom("high", &bittorrent.Handle{}, 100, 150) {
		t.Fatal("high rejected")
	}
	if !s.keepSeedingFrom("low", &bittorrent.Handle{}, 100, 0) {
		t.Fatal("low rejected")
	}

	// 窗口内: high 锁定, 即使权重更低也继续上传。
	s.rotateSeedsAt(now.Add(time.Minute))
	order, _ := seedOrderQueue(s)
	if !reflect.DeepEqual(order, []string{"high"}) {
		t.Fatalf("during dwell: order = %v, want [high]", order)
	}

	// 窗口过后: low 权重更高, 轮换成功。
	s.rotateSeedsAt(now.Add(6 * time.Minute))
	order, queue := seedOrderQueue(s)
	if !reflect.DeepEqual(order, []string{"low"}) {
		t.Fatalf("after dwell: order = %v, want [low]", order)
	}
	if !reflect.DeepEqual(queue, []string{"high"}) {
		t.Fatalf("after dwell: queue = %v, want [high]", queue)
	}
}

// TestSeedRotationAgingAndForceBonus 验证连续轮空会提升权重, force 种子
// 在相同条件下权重更高。
func TestSeedRotationAgingAndForceBonus(t *testing.T) {
	defer stubSeedMonitor(t)()
	oldRand, oldClock := seedRandFloat, seedClock
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	seedRandFloat = func() float64 { return 0.5 }
	seedClock = func() time.Time { return now }
	defer func() { seedRandFloat, seedClock = oldRand, oldClock }()

	t.Run("aging", func(t *testing.T) {
		s := &Scheduler{
			btCfg: bittorrent.Config{
				SeedRatio: 10, MaxSeeding: 10, MaxUploading: 1,
				SeedRotateMin: 10, SeedMinDwellMin: 0,
			},
			btSeeds: map[string]*seedEntry{},
		}
		if !s.keepSeeding("a", &bittorrent.Handle{}, 100) {
			t.Fatal("a rejected")
		}
		if !s.keepSeeding("b", &bittorrent.Handle{}, 100) {
			t.Fatal("b rejected")
		}
		s.seedsMu.Lock()
		s.btSeeds["b"].skips = seedSkipCap
		s.seedsMu.Unlock()

		s.rotateSeedsAt(now.Add(time.Minute))
		order, _ := seedOrderQueue(s)
		if !reflect.DeepEqual(order, []string{"b"}) {
			t.Fatalf("aged seed not selected: order = %v, want [b]", order)
		}
	})

	t.Run("force bonus", func(t *testing.T) {
		s := &Scheduler{
			btCfg: bittorrent.Config{
				SeedRatio: 10, MaxSeeding: 10, MaxUploading: 1,
				SeedRotateMin: 10, SeedMinDwellMin: 0,
			},
			btSeeds: map[string]*seedEntry{},
		}
		if !s.keepSeeding("auto", &bittorrent.Handle{}, 100) {
			t.Fatal("auto rejected")
		}
		if !s.keepSeedingMode("force", &bittorrent.Handle{}, 100, 0, true) {
			t.Fatal("force rejected")
		}

		s.rotateSeedsAt(now.Add(time.Minute))
		order, _ := seedOrderQueue(s)
		if !reflect.DeepEqual(order, []string{"force"}) {
			t.Fatalf("force seed not preferred: order = %v, want [force]", order)
		}
	})
}

// TestSeedRotationDisabledByZeroInterval 验证 BTSeedRotateMin=0 时关闭
// 轮换, maybeRotateSeeds 不会改动集合。
func TestSeedRotationDisabledByZeroInterval(t *testing.T) {
	defer stubSeedMonitor(t)()

	s := &Scheduler{
		btCfg: bittorrent.Config{
			SeedRatio: 10, MaxSeeding: 10, MaxUploading: 1,
			SeedRotateMin: 0, SeedMinDwellMin: 0,
		},
		btSeeds: map[string]*seedEntry{},
	}
	if !s.keepSeedingFrom("high", &bittorrent.Handle{}, 100, 150) {
		t.Fatal("high rejected")
	}
	if !s.keepSeedingFrom("low", &bittorrent.Handle{}, 100, 0) {
		t.Fatal("low rejected")
	}
	s.maybeRotateSeeds()
	order, queue := seedOrderQueue(s)
	if !reflect.DeepEqual(order, []string{"high"}) || !reflect.DeepEqual(queue, []string{"low"}) {
		t.Fatalf("rotation should be disabled: order=%v queue=%v", order, queue)
	}
}

// TestSeedMonitorStartedForQueued 验证排队种子同样在登记时启动监控,
// 且晋升时不会重复启动。
func TestSeedMonitorStartedForQueued(t *testing.T) {
	old := startSeedMonitor
	starts := 0
	startSeedMonitor = func(*Scheduler, string, *bittorrent.Handle, int64) { starts++ }
	defer func() { startSeedMonitor = old }()

	s := &Scheduler{
		btCfg:   bittorrent.Config{SeedRatio: 10, MaxSeeding: 1, MaxUploading: 1},
		btSeeds: map[string]*seedEntry{},
	}
	if !s.keepSeeding("a", &bittorrent.Handle{}, 100) {
		t.Fatal("a rejected")
	}
	if !s.keepSeeding("b", &bittorrent.Handle{}, 100) {
		t.Fatal("b rejected")
	}
	if starts != 2 {
		t.Fatalf("monitor starts = %d, want 2 (active + queued)", starts)
	}

	s.btMu.Lock()
	s.btCfg.MaxSeeding = 2
	s.btCfg.MaxUploading = 2
	s.btMu.Unlock()
	s.rebalanceSeeds()
	if starts != 2 {
		t.Fatalf("promote started extra monitors: starts = %d, want 2", starts)
	}
}

// TestSeedWeightFactorDirections 验证权重各因子的方向: 冷门优先、分享率低
// 优先、轮空久优先、没人下载时降权但不降到 0、force 额外加成。
func TestSeedWeightFactorDirections(t *testing.T) {
	noStats := bittorrent.SwarmStats{}
	base := seedWeightFrom(0, 100, noStats, 0, false)

	cold := seedWeightFrom(0, 100, bittorrent.SwarmStats{ConnectedSeeders: 5}, 0, false)
	if !(cold < base) {
		t.Errorf("cold factor: weight with more seeders = %v, want < %v", cold, base)
	}

	highRatio := seedWeightFrom(500, 100, noStats, 0, false)
	if !(highRatio < base) {
		t.Errorf("ratio factor: high ratio weight = %v, want < %v", highRatio, base)
	}

	aged := seedWeightFrom(0, 100, noStats, seedSkipCap, false)
	if !(aged > base) {
		t.Errorf("aging factor: aged weight = %v, want > %v", aged, base)
	}

	demand := seedWeightFrom(0, 100, bittorrent.SwarmStats{ActivePeers: 4}, 0, false)
	if !(demand > base) {
		t.Errorf("demand factor: weight with leechers = %v, want > %v", demand, base)
	}
	if base <= 0 {
		t.Errorf("weight with no demand = %v, want > 0", base)
	}

	forced := seedWeightFrom(0, 100, noStats, 0, true)
	if !(forced > base) {
		t.Errorf("force bonus: forced weight = %v, want > %v", forced, base)
	}
}

// TestSeedRotationFirstTickWaitsInterval 验证 maybeRotateSeeds 首次检查只
// 记录起点,要等满一个轮换间隔才会真正重排上传名额。
func TestSeedRotationFirstTickWaitsInterval(t *testing.T) {
	defer stubSeedMonitor(t)()
	oldRand, oldClock := seedRandFloat, seedClock
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	seedRandFloat = func() float64 { return 0.5 }
	seedClock = func() time.Time { return now }
	defer func() { seedRandFloat, seedClock = oldRand, oldClock }()

	s := &Scheduler{
		btCfg: bittorrent.Config{
			SeedRatio: 10, MaxSeeding: 10, MaxUploading: 1,
			SeedRotateMin: 10, SeedMinDwellMin: 0,
		},
		btSeeds: map[string]*seedEntry{},
	}
	if !s.keepSeedingFrom("high", &bittorrent.Handle{}, 100, 150) {
		t.Fatal("high rejected")
	}
	if !s.keepSeedingFrom("low", &bittorrent.Handle{}, 100, 0) {
		t.Fatal("low rejected")
	}

	// 首次检查只记录起点,不应立刻轮换。
	s.maybeRotateSeeds()
	if order, _ := seedOrderQueue(s); !reflect.DeepEqual(order, []string{"high"}) {
		t.Fatalf("first tick rotated immediately: order = %v, want [high]", order)
	}
	// 未满间隔不轮换。
	now = now.Add(5 * time.Minute)
	s.maybeRotateSeeds()
	if order, _ := seedOrderQueue(s); !reflect.DeepEqual(order, []string{"high"}) {
		t.Fatalf("rotated before interval: order = %v, want [high]", order)
	}
	// 满一个间隔后按权重轮换到低分享率的种子。
	now = now.Add(6 * time.Minute)
	s.maybeRotateSeeds()
	if order, _ := seedOrderQueue(s); !reflect.DeepEqual(order, []string{"low"}) {
		t.Fatalf("rotation did not run after interval: order = %v, want [low]", order)
	}
}

// TestSeedMonitorNotRestartedForSameHandle 验证同一句柄重复登记时复用
// 已有监控,不会重复启动 goroutine。
func TestSeedMonitorNotRestartedForSameHandle(t *testing.T) {
	old := startSeedMonitor
	starts := 0
	startSeedMonitor = func(*Scheduler, string, *bittorrent.Handle, int64) { starts++ }
	defer func() { startSeedMonitor = old }()

	s := &Scheduler{
		btCfg:   bittorrent.Config{SeedRatio: 10, MaxSeeding: 2, MaxUploading: 2},
		btSeeds: map[string]*seedEntry{},
	}
	h := &bittorrent.Handle{}
	if !s.keepSeeding("a", h, 100) {
		t.Fatal("a rejected")
	}
	if !s.keepSeeding("a", h, 100) {
		t.Fatal("a re-register rejected")
	}
	if starts != 1 {
		t.Fatalf("monitor starts = %d, want 1 for repeated registration of the same handle", starts)
	}
}
