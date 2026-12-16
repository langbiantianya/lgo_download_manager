// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package adaptive

import (
	"testing"
	"time"
)

func TestParseBandwidthSchedule(t *testing.T) {
	entries, err := ParseBandwidthSchedule(`[{"start_hour":0,"end_hour":7,"limit_kib":0}]`)
	if err != nil || len(entries) != 1 || entries[0].EndHour != 7 {
		t.Fatalf("合法时段表解析失败: entries=%+v err=%v", entries, err)
	}
	if entries, err := ParseBandwidthSchedule("  "); err != nil || entries != nil {
		t.Fatalf("空串应返回 nil: entries=%+v err=%v", entries, err)
	}
	for _, bad := range []string{
		`[{"start_hour":24}]`,
		`[{"start_hour":0,"end_hour":25}]`,
		`[{"start_hour":0,"end_hour":7,"limit_kib":-1}]`,
		`{not json`,
	} {
		if _, err := ParseBandwidthSchedule(bad); err == nil {
			t.Errorf("非法时段表 %q 应报错", bad)
		}
	}
}

func TestScheduleLimitMatchesDayAndWrapAround(t *testing.T) {
	entries := []BandwidthScheduleEntry{
		{StartHour: 0, EndHour: 7, LimitKiB: 0},   // 夜间不限速
		{StartHour: 9, EndHour: 18, LimitKiB: 64}, // 白天限速
		{StartHour: 22, EndHour: 6, LimitKiB: 32}, // 跨午夜
	}
	loc := time.Local
	at := func(h int) time.Time { return time.Date(2026, 12, 15, h, 30, 0, 0, loc) }

	if v, ok := ScheduleLimitKiB(entries, at(3)); !ok || v != 0 {
		t.Fatalf("凌晨命中夜间条目: v=%d ok=%v", v, ok)
	}
	if v, ok := ScheduleLimitKiB(entries, at(12)); !ok || v != 64 {
		t.Fatalf("白天命中限速条目: v=%d ok=%v", v, ok)
	}
	if v, ok := ScheduleLimitKiB(entries, at(23)); !ok || v != 32 {
		t.Fatalf("跨午夜条目应命中 23 点: v=%d ok=%v", v, ok)
	}
	if v, ok := ScheduleLimitKiB(entries, at(8)); ok {
		t.Fatalf("8 点不应命中任何条目: v=%d ok=%v", v, ok)
	}
}

func TestBandwidthAllocationWeightsAndConservation(t *testing.T) {
	targetKiB := 700
	cfg := BandwidthConfig{
		Enabled:          true,
		DownloadLimitKiB: targetKiB,
		BTDownloadWeight: DefaultBTDownloadWeight,
		BTUploadWeight:   DefaultBTUploadWeight,
		MaxConcurrency:   8,
	}
	b := NewBandwidthBroker(cfg)
	res := b.Allocate([]BandwidthTask{
		{ID: "http", Priority: 0, RemainingBytes: 10 << 20},
	}, true, true)

	target := int64(targetKiB) * 1024
	if res.TargetBPS != target {
		t.Fatalf("TargetBPS = %d, want %d", res.TargetBPS, target)
	}
	// 单个普通 HTTP 任务权重 400，BT 下载 200，BT 上传 100：
	// 份额 4/7、2/7、1/7。
	a := res.Tasks["http"]
	if got, want := a.RateBPS, target*4/7; got != want {
		t.Errorf("HTTP 速率 = %d, want %d", got, want)
	}
	if got, want := res.BTDownloadBPS, target*2/7; got != want {
		t.Errorf("BT 下载速率 = %d, want %d", got, want)
	}
	if got, want := res.BTUploadBPS, target/7; got != want {
		t.Errorf("BT 上传速率 = %d, want %d", got, want)
	}
	// 权重关系：HTTP > BT 下载 > BT 上传。
	if !(a.RateBPS > res.BTDownloadBPS && res.BTDownloadBPS > res.BTUploadBPS) {
		t.Errorf("权重排序不对: http=%d btDl=%d btUl=%d", a.RateBPS, res.BTDownloadBPS, res.BTUploadBPS)
	}
	if sum := a.RateBPS + res.BTDownloadBPS + res.BTUploadBPS; sum != target {
		t.Errorf("总分配 %d != 目标 %d（应严格守恒）", sum, target)
	}
	if a.Concurrency < 1 || a.Concurrency > 8 {
		t.Errorf("并发上限 = %d, want [1,8]", a.Concurrency)
	}
}

func TestBandwidthAllocationPriorityOrder(t *testing.T) {
	b := NewBandwidthBroker(BandwidthConfig{
		Enabled: true, DownloadLimitKiB: 1024,
		BTDownloadWeight: DefaultBTDownloadWeight, BTUploadWeight: DefaultBTUploadWeight,
		MaxConcurrency: 8,
	})
	res := b.Allocate([]BandwidthTask{
		{ID: "urgent", Priority: 2, RemainingBytes: 1000},
		{ID: "high", Priority: 1, RemainingBytes: 1000},
		{ID: "normal", Priority: 0, RemainingBytes: 1000},
	}, false, false)
	u, h, n := res.Tasks["urgent"], res.Tasks["high"], res.Tasks["normal"]
	if !(u.RateBPS > h.RateBPS && h.RateBPS > n.RateBPS) {
		t.Fatalf("优先级速率顺序不对: urgent=%d high=%d normal=%d", u.RateBPS, h.RateBPS, n.RateBPS)
	}
	if !(u.Concurrency >= h.Concurrency && h.Concurrency >= n.Concurrency) {
		t.Errorf("优先级并发上限顺序不对: %d/%d/%d", u.Concurrency, h.Concurrency, n.Concurrency)
	}
	for _, alloc := range []BandwidthAllocation{u, h, n} {
		if alloc.Concurrency < 1 || alloc.Concurrency > 8 {
			t.Errorf("并发上限越界: %+v", alloc)
		}
	}
}

func TestBandwidthAllocationSRTFBias(t *testing.T) {
	b := NewBandwidthBroker(BandwidthConfig{
		Enabled: true, DownloadLimitKiB: 1000,
		MaxConcurrency: 8,
	})
	tasks := []BandwidthTask{
		{ID: "large", Priority: 0, RemainingBytes: 400},
		{ID: "mid1", Priority: 0, RemainingBytes: 300},
		{ID: "mid2", Priority: 0, RemainingBytes: 200},
		{ID: "small", Priority: 0, RemainingBytes: 100},
	}
	res := b.Allocate(tasks, false, false)
	large := res.Tasks["large"].RateBPS
	small := res.Tasks["small"].RateBPS
	if small <= large {
		t.Fatalf("SRTF 偏置未生效: small=%d large=%d", small, large)
	}
	// 偏置仅 15%：小任务不应比同等权重的大任务高出 20% 以上。
	if float64(small) > float64(large)*1.20 {
		t.Fatalf("SRTF 偏置过大: small=%d large=%d", small, large)
	}
}

func TestBandwidthAllocationBTWithoutSeparateCaps(t *testing.T) {
	// BT 没有独立限速：HTTP 与 BT 下载/上传只按权重共享同一份全局限速，
	// 三者合计严格等于目标带宽。
	targetKiB := 7
	b := NewBandwidthBroker(BandwidthConfig{
		Enabled:          true,
		DownloadLimitKiB: targetKiB,
		BTDownloadWeight: DefaultBTDownloadWeight,
		BTUploadWeight:   DefaultBTUploadWeight,
		MaxConcurrency:   8,
	})
	res := b.Allocate([]BandwidthTask{
		{ID: "http", Priority: 0, RemainingBytes: 1000},
	}, true, true)

	target := int64(targetKiB) * 1024
	wantHTTP := target * 400 / 700
	wantBTDl := target * 200 / 700
	wantBTUl := target * 100 / 700
	if res.TargetBPS != target {
		t.Fatalf("TargetBPS = %d, want %d", res.TargetBPS, target)
	}
	if res.Tasks["http"].RateBPS != wantHTTP || res.BTDownloadBPS != wantBTDl || res.BTUploadBPS != wantBTUl {
		t.Errorf("份额 = http:%d btDl:%d btUl:%d, want %d/%d/%d",
			res.Tasks["http"].RateBPS, res.BTDownloadBPS, res.BTUploadBPS,
			wantHTTP, wantBTDl, wantBTUl)
	}
	if sum := res.Tasks["http"].RateBPS + res.BTDownloadBPS + res.BTUploadBPS; sum != res.TargetBPS {
		t.Errorf("总分配 %d != 目标 %d", sum, res.TargetBPS)
	}
}

func TestBandwidthAllocationUnlimitedAndDisabled(t *testing.T) {
	// 不限速（limit=0）：HTTP 任务与 BT 都不设速率上限；启用自适应加权时
	// 并发取上限。
	b := NewBandwidthBroker(BandwidthConfig{
		Enabled:          true,
		DownloadLimitKiB: 0,
		MaxConcurrency:   6,
	})
	res := b.Allocate([]BandwidthTask{{ID: "http", Priority: 0, RemainingBytes: 100}}, true, true)
	a := res.Tasks["http"]
	if res.TargetBPS != 0 || a.RateBPS != 0 || a.Concurrency != 6 {
		t.Errorf("不限速分配不对: res=%+v alloc=%+v", res, a)
	}
	if res.BTDownloadBPS != 0 || res.BTUploadBPS != 0 {
		t.Errorf("不限速时 BT 也不应受限: dl=%d ul=%d", res.BTDownloadBPS, res.BTUploadBPS)
	}

	// 关闭自适应加权：仍要把全局限速按默认权重分配给 HTTP 与 BT，
	// 合计严格等于目标；并发不约束；时段表在加权关闭时不生效。
	b.SetConfig(BandwidthConfig{
		Enabled:          false,
		DownloadLimitKiB: 70,
		MaxConcurrency:   6,
		Schedule:         []BandwidthScheduleEntry{{StartHour: 0, EndHour: 24, LimitKiB: 1}},
	})
	res = b.Allocate([]BandwidthTask{{ID: "http", Priority: 0, RemainingBytes: 100}}, true, true)
	a = res.Tasks["http"]
	target := int64(70) * 1024
	if res.TargetBPS != target || res.Scheduled {
		t.Fatalf("关闭自适应加权时应使用用户全局限速且忽略时段表: %+v", res)
	}
	if a.Concurrency != 0 {
		t.Errorf("关闭自适应加权时并发不应被限制: %d", a.Concurrency)
	}
	if want := target * 4 / 7; a.RateBPS != want {
		t.Errorf("HTTP 速率 = %d, want %d", a.RateBPS, want)
	}
	if want := target * 2 / 7; res.BTDownloadBPS != want {
		t.Errorf("BT 下载速率 = %d, want %d", res.BTDownloadBPS, want)
	}
	if want := target * 1 / 7; res.BTUploadBPS != want {
		t.Errorf("BT 上传速率 = %d, want %d", res.BTUploadBPS, want)
	}
	if sum := a.RateBPS + res.BTDownloadBPS + res.BTUploadBPS; sum != target {
		t.Errorf("总分配 %d != 目标 %d（必须守恒）", sum, target)
	}
}

func TestBandwidthScheduleOverridesTarget(t *testing.T) {
	entries := []BandwidthScheduleEntry{{StartHour: 0, EndHour: 7, LimitKiB: 128}}
	b := NewBandwidthBroker(BandwidthConfig{
		Enabled:          true,
		DownloadLimitKiB: 1024,
		Schedule:         entries,
		MaxConcurrency:   4,
	})
	night := time.Date(2026, 12, 15, 3, 0, 0, 0, time.Local)
	res := b.AllocateAt([]BandwidthTask{{ID: "a", Priority: 0, RemainingBytes: 100}}, false, false, night)
	if res.TargetBPS != 128*1024 || !res.Scheduled || res.EffectiveLimitKiB != 128 {
		t.Fatalf("命中时段未覆盖目标: %+v", res)
	}
	day := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	res = b.AllocateAt([]BandwidthTask{{ID: "a", Priority: 0, RemainingBytes: 100}}, false, false, day)
	if res.TargetBPS != 1024*1024 || res.Scheduled || res.EffectiveLimitKiB != 1024 {
		t.Fatalf("未命中时段应使用显式限速: %+v", res)
	}
}

func TestBandwidthLookupAndCurrentAreSnapshots(t *testing.T) {
	b := NewBandwidthBroker(BandwidthConfig{
		Enabled: true, DownloadLimitKiB: 512, MaxConcurrency: 4,
	})
	res := b.Allocate([]BandwidthTask{{ID: "t1", Priority: 0, RemainingBytes: 100}}, false, false)
	alloc, ok := b.Lookup("t1")
	if !ok || alloc != res.Tasks["t1"] {
		t.Fatalf("Lookup 与 Allocate 结果不一致: ok=%v alloc=%+v", ok, alloc)
	}
	if _, ok := b.Lookup("missing"); ok {
		t.Fatal("未分配任务不应命中 Lookup")
	}
	// 修改调用方拿到的 map 不应影响内部缓存。
	res.Tasks["t1"] = BandwidthAllocation{}
	if got, _ := b.Lookup("t1"); got != alloc {
		t.Fatalf("Allocate 返回值不是副本: %+v", got)
	}
}

func TestBandwidthAllocationLargeRemainder(t *testing.T) {
	targetKiB := 1024 * 1024 // 1 GiB/s
	target := int64(targetKiB) * 1024
	b := NewBandwidthBroker(BandwidthConfig{
		Enabled:          true,
		DownloadLimitKiB: targetKiB,
		BTDownloadWeight: DefaultBTDownloadWeight,
		BTUploadWeight:   DefaultBTUploadWeight,
		MaxConcurrency:   8,
	})
	res := b.Allocate([]BandwidthTask{
		{ID: "a", Priority: 0, RemainingBytes: 1000},
	}, true, true)
	if sum := res.Tasks["a"].RateBPS + res.BTDownloadBPS + res.BTUploadBPS; sum != target {
		t.Fatalf("总分配 %d != 目标 %d", sum, target)
	}
	// 大额目标下各份额与 4:2:1 权重比例误差不超过几个字节。
	checkNear := func(name string, got, want int64) {
		t.Helper()
		d := got - want
		if d < 0 {
			d = -d
		}
		if d > 3 {
			t.Errorf("%s = %d, want ~%d (diff %d)", name, got, want, d)
		}
	}
	checkNear("http", res.Tasks["a"].RateBPS, target*400/700)
	checkNear("btDl", res.BTDownloadBPS, target*200/700)
	checkNear("btUl", res.BTUploadBPS, target*100/700)
}
