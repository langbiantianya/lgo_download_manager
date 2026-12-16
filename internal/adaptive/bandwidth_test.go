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

func TestBandwidthAllocationBTCapsAndRedistribution(t *testing.T) {
	target := int64(700) * 1024
	b := NewBandwidthBroker(BandwidthConfig{
		Enabled:            true,
		DownloadLimitKiB:   700,
		BTDownloadLimitKiB: 50,
		BTUploadLimitKiB:   10,
		BTDownloadWeight:   DefaultBTDownloadWeight,
		BTUploadWeight:     DefaultBTUploadWeight,
		MaxConcurrency:     8,
	})
	res := b.Allocate([]BandwidthTask{
		{ID: "http", Priority: 0, RemainingBytes: 1000},
	}, true, true)
	if got, want := res.BTDownloadBPS, int64(50)*1024; got != want {
		t.Errorf("BT 下载应受显式上限约束: got %d want %d", got, want)
	}
	if got, want := res.BTUploadBPS, int64(10)*1024; got != want {
		t.Errorf("BT 上传应受显式上限约束: got %d want %d", got, want)
	}
	if res.Tasks["http"].RateBPS != target-res.BTDownloadBPS-res.BTUploadBPS {
		t.Errorf("BT 被上限截断后的余量应回收给 HTTP: http=%d total=%d",
			res.Tasks["http"].RateBPS, res.BTDownloadBPS+res.BTUploadBPS)
	}
	if sum := res.Tasks["http"].RateBPS + res.BTDownloadBPS + res.BTUploadBPS; sum != target {
		t.Errorf("总分配 %d != 目标 %d", sum, target)
	}
}

func TestBandwidthAllocationUnlimitedAndDisabled(t *testing.T) {
	// 不限速（limit=0）：HTTP 不限速且并发取上限，BT 仍受显式限速约束。
	b := NewBandwidthBroker(BandwidthConfig{
		Enabled:            true,
		DownloadLimitKiB:   0,
		BTDownloadLimitKiB: 30,
		BTUploadLimitKiB:   20,
		MaxConcurrency:     6,
	})
	res := b.Allocate([]BandwidthTask{{ID: "http", Priority: 0, RemainingBytes: 100}}, true, false)
	a := res.Tasks["http"]
	if res.TargetBPS != 0 || a.RateBPS != 0 || a.Concurrency != 6 {
		t.Errorf("不限速分配不对: res=%+v alloc=%+v", res, a)
	}
	if res.BTDownloadBPS != 30*1024 {
		t.Errorf("不限速时 BT 仍需遵守显式限速: %d", res.BTDownloadBPS)
	}
	if res.BTUploadBPS != 0 {
		// 没有做种：BT 上传权重为 0，不分配预算。
		t.Errorf("无做种时 BT 上传不应分配: %d", res.BTUploadBPS)
	}

	// 关闭 broker：速率为 0（不约束）、并发不约束、BT 回退显式限速。
	b.SetConfig(BandwidthConfig{
		Enabled: false, DownloadLimitKiB: 100,
		BTDownloadLimitKiB: 30, BTUploadLimitKiB: 20,
		MaxConcurrency: 6,
	})
	res = b.Allocate([]BandwidthTask{{ID: "http", Priority: 0, RemainingBytes: 100}}, true, true)
	if res.Tasks["http"].RateBPS != 0 || res.Tasks["http"].Concurrency != 0 {
		t.Errorf("关闭 broker 时不应约束任务: %+v", res.Tasks["http"])
	}
	if res.BTDownloadBPS != 30*1024 || res.BTUploadBPS != 20*1024 {
		t.Errorf("关闭 broker 时 BT 应回退显式限速: dl=%d ul=%d", res.BTDownloadBPS, res.BTUploadBPS)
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

func TestBandwidthAllocationBTCapsLargeRemainder(t *testing.T) {
	targetKiB := 1024 * 1024 // 1 GiB/s
	target := int64(targetKiB) * 1024
	b := NewBandwidthBroker(BandwidthConfig{
		Enabled:            true,
		DownloadLimitKiB:   targetKiB,
		BTDownloadLimitKiB: 1,
		BTUploadLimitKiB:   1,
		BTDownloadWeight:   DefaultBTDownloadWeight,
		BTUploadWeight:     DefaultBTUploadWeight,
		MaxConcurrency:     8,
	})
	res := b.Allocate([]BandwidthTask{
		{ID: "a", Priority: 0, RemainingBytes: 1000},
		{ID: "b", Priority: 0, RemainingBytes: 1000},
	}, true, true)
	if res.BTDownloadBPS != 1024 || res.BTUploadBPS != 1024 {
		t.Fatalf("BT cap 未生效: dl=%d ul=%d", res.BTDownloadBPS, res.BTUploadBPS)
	}
	a, c := res.Tasks["a"].RateBPS, res.Tasks["b"].RateBPS
	if sum := a + c + res.BTDownloadBPS + res.BTUploadBPS; sum != target {
		t.Fatalf("总分配 %d != 目标 %d", sum, target)
	}
	// 大额余量应在两个 HTTP 任务间按权重分配，而不是全部塞给第一个。
	diff := a - c
	if diff < 0 {
		diff = -diff
	}
	if diff > target/10 {
		t.Fatalf("余量分配严重偏离权重: a=%d b=%d", a, c)
	}
}
