// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package adaptive

import (
	"context"
	"math"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

func TestSizeBucketOf(t *testing.T) {
	cases := []struct {
		name  string
		total int64
		want  int
	}{
		{"unknown size", -1, 1},
		{"zero size", 0, 1},
		{"tiny", 1, 0},
		{"below 10MiB", 10<<20 - 1, 0},
		{"exactly 10MiB", 10 << 20, 1},
		{"under 1GiB", 1<<30 - 1, 1},
		{"exactly 1GiB", 1 << 30, 1},
		{"above 1GiB", 1<<30 + 1, 2},
	}
	for _, tc := range cases {
		if got := SizeBucketOf(tc.total); got != tc.want {
			t.Errorf("%s: SizeBucketOf(%d) = %d, want %d", tc.name, tc.total, got, tc.want)
		}
	}
}

func TestHostOf(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"https://Example.COM:8443/path/file.bin", "example.com"},
		{"http://cdn.example.com/a", "cdn.example.com"},
		{"https://[::1]:8080/a", "::1"},
		{"  https://MiXeD.example/x  ", "mixed.example"},
		// 解析失败或无 host 时退化为原始字符串的小写形式，不能返回空。
		{"not a url", "not a url"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := HostOf(tc.raw); got != tc.want {
			t.Errorf("HostOf(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestKeyForGroupsByHostAndBucket(t *testing.T) {
	a := KeyFor("https://Example.com:443/a.bin", 5<<20)
	b := KeyFor("https://example.com/other.bin", 1<<20)
	if a != b {
		t.Fatalf("同 host 同档位应聚合到同一画像键: %+v vs %+v", a, b)
	}
	c := KeyFor("https://example.com/big.bin", 2<<30)
	if a == c {
		t.Fatal("不同大小档位不应聚合到同一画像键")
	}
	if a.Host != "example.com" || a.SizeBucket != 0 {
		t.Fatalf("KeyFor = %+v", a)
	}
}

func newTestRegistry(t *testing.T) (*Registry, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	reg, err := NewRegistry(st)
	if err != nil {
		t.Fatal(err)
	}
	return reg, st
}

func TestObserveProbePopulatesCapabilitiesAndEWMA(t *testing.T) {
	reg, _ := newTestRegistry(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return now }

	const rawURL = "https://cdn.example.com/file.bin"
	const total int64 = 2 << 20
	// caps 为 nil 时忽略。
	reg.ObserveProbe(rawURL, total, nil)
	if _, ok := reg.Lookup(rawURL, 2<<20); ok {
		t.Fatal("nil caps 不应产生画像")
	}

	reg.ObserveProbe(rawURL, 0, &protocol.DriverCapabilities{
		TotalSize:       total,
		SupportRange:    true,
		ServerInfo:      "nginx/1.25",
		TTFB:            80 * time.Millisecond,
		ProbeThroughput: 1000,
		HTTP2Only:       true,
	})
	p, ok := reg.Lookup(rawURL, total)
	if !ok {
		t.Fatal("探测后应存在画像")
	}
	if p.Host != "cdn.example.com" || p.SizeBucket != 0 {
		t.Fatalf("画像键不对: %+v", p)
	}
	if !p.SupportsRange || p.ServerInfo != "nginx/1.25" || !p.H2Only {
		t.Fatalf("能力位未写入: %+v", p)
	}
	if math.Abs(p.ThroughputEWMA-1000) > 1e-6 {
		t.Errorf("首次探测吞吐 = %v, want 1000", p.ThroughputEWMA)
	}
	if math.Abs(p.TTFBMsEWMA-80) > 1e-6 {
		t.Errorf("首次探测 TTFB = %v ms, want 80", p.TTFBMsEWMA)
	}
	if !p.VerifiedAt.Equal(now) {
		t.Errorf("VerifiedAt = %v, want %v", p.VerifiedAt, now)
	}

	// 第二次探测使用 probeAlpha=0.5 平滑。
	now = now.Add(time.Minute)
	reg.ObserveProbe(rawURL, total, &protocol.DriverCapabilities{
		TotalSize:       total,
		SupportRange:    true,
		ServerInfo:      "nginx/1.26",
		TTFB:            40 * time.Millisecond,
		ProbeThroughput: 3000,
	})
	p, _ = reg.Lookup(rawURL, total)
	if math.Abs(p.ThroughputEWMA-2000) > 1e-6 {
		t.Errorf("二次探测吞吐 EWMA = %v, want 2000", p.ThroughputEWMA)
	}
	if math.Abs(p.TTFBMsEWMA-60) > 1e-6 {
		t.Errorf("二次探测 TTFB EWMA = %v, want 60", p.TTFBMsEWMA)
	}
	if p.ServerInfo != "nginx/1.26" {
		t.Errorf("ServerInfo = %q, want 最新值", p.ServerInfo)
	}
	// 第二次探测没带 HTTP2Only，历史已学到的能力不应被抹掉。
	if !p.H2Only {
		t.Error("H2Only 不应被后续探测清除")
	}
	if !p.VerifiedAt.Equal(now) {
		t.Errorf("VerifiedAt 应刷新到 %v, got %v", now, p.VerifiedAt)
	}
}

func TestObserveChunkUpdatesThroughputLatencyAndFailRate(t *testing.T) {
	reg, _ := newTestRegistry(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return now }

	const rawURL = "https://cdn.example.com/file.bin"
	const total int64 = 20 << 20

	// 首次成功：吞吐直接取实测值，TTFB 直接取实测值，失败率保持 0。
	reg.ObserveChunk(rawURL, total, 1<<20, 2*time.Second, 50*time.Millisecond, nil)
	p, ok := reg.Lookup(rawURL, total)
	if !ok {
		t.Fatal("ObserveChunk 后应存在画像")
	}
	const firstRate = float64(1<<20) / 2.0
	if math.Abs(p.ThroughputEWMA-firstRate) > 1e-3 {
		t.Errorf("首次吞吐 = %v, want %v", p.ThroughputEWMA, firstRate)
	}
	if math.Abs(p.TTFBMsEWMA-50) > 1e-6 {
		t.Errorf("首次 TTFB = %v, want 50", p.TTFBMsEWMA)
	}
	if p.FailRate != 0 {
		t.Errorf("成功分片不应拉高失败率: %v", p.FailRate)
	}
	if !p.VerifiedAt.Equal(now) {
		t.Errorf("VerifiedAt = %v, want %v", p.VerifiedAt, now)
	}

	// 第二次成功：吞吐用 alpha=0.3 平滑，TTFB 同理。
	now = now.Add(time.Second)
	const secondRate = float64(2<<20) / 2.0
	reg.ObserveChunk(rawURL, total, 2<<20, 2*time.Second, 150*time.Millisecond, nil)
	p, _ = reg.Lookup(rawURL, total)
	wantRate := throughputAlpha*secondRate + (1-throughputAlpha)*firstRate
	if math.Abs(p.ThroughputEWMA-wantRate) > 1e-3 {
		t.Errorf("吞吐 EWMA = %v, want %v", p.ThroughputEWMA, wantRate)
	}
	wantTTFB := throughputAlpha*150 + (1-throughputAlpha)*50
	if math.Abs(p.TTFBMsEWMA-wantTTFB) > 1e-6 {
		t.Errorf("TTFB EWMA = %v, want %v", p.TTFBMsEWMA, wantTTFB)
	}

	// 失败：失败率按 alpha=0.3 抬升，且不刷新 VerifiedAt。
	verifiedBefore := p.VerifiedAt
	reg.ObserveChunk(rawURL, total, 0, 0, 0, protocol.NewStatusError(http.StatusTooManyRequests, nil))
	p, _ = reg.Lookup(rawURL, total)
	if math.Abs(p.FailRate-failAlpha) > 1e-6 {
		t.Errorf("失败率 = %v, want %v", p.FailRate, failAlpha)
	}
	if p.RateLimitCount != 1 || p.RateLimitedAt.IsZero() {
		t.Errorf("429 应计入限流: count=%d at=%v", p.RateLimitCount, p.RateLimitedAt)
	}
	if !p.VerifiedAt.Equal(verifiedBefore) {
		t.Error("失败不应刷新 VerifiedAt")
	}

	// 503 也计入限流。
	reg.ObserveChunk(rawURL, total, 0, 0, 0, protocol.NewStatusError(http.StatusServiceUnavailable, nil))
	p, _ = reg.Lookup(rawURL, total)
	if p.RateLimitCount != 2 {
		t.Errorf("503 应计入限流, count=%d", p.RateLimitCount)
	}
	wantFail := (1-failAlpha)*failAlpha + failAlpha
	if math.Abs(p.FailRate-wantFail) > 1e-6 {
		t.Errorf("连续失败后失败率 = %v, want %v", p.FailRate, wantFail)
	}

	// 随后成功：失败率衰减。
	reg.ObserveChunk(rawURL, total, 1<<20, time.Second, 10*time.Millisecond, nil)
	p, _ = reg.Lookup(rawURL, total)
	if math.Abs(p.FailRate-(1-failAlpha)*wantFail) > 1e-6 {
		t.Errorf("成功后失败率 = %v, want %v", p.FailRate, (1-failAlpha)*wantFail)
	}
}

func TestObserveChunkIgnoresContextCanceled(t *testing.T) {
	reg, _ := newTestRegistry(t)
	const rawURL = "https://cdn.example.com/cancel.bin"
	reg.ObserveChunk(rawURL, 20<<20, 0, 0, 0, context.Canceled)
	reg.ObserveChunk(rawURL, 20<<20, 0, 0, 0, context.DeadlineExceeded)
	if _, ok := reg.Lookup(rawURL, 20<<20); ok {
		t.Fatal("上下文取消不应写入画像")
	}
}

func TestFreshAndPenalized(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if Fresh(store.SourceProfile{}, now) {
		t.Error("零值 VerifiedAt 不应视为新鲜")
	}
	if !Fresh(store.SourceProfile{VerifiedAt: now.Add(-profileTTL + time.Second)}, now) {
		t.Error("TTL 内应视为新鲜")
	}
	if Fresh(store.SourceProfile{VerifiedAt: now.Add(-profileTTL - time.Second)}, now) {
		t.Error("过期画像不应视为新鲜")
	}
	if Penalized(store.SourceProfile{}, now) {
		t.Error("没有冷却期不应视为熔断")
	}
	if !Penalized(store.SourceProfile{PenaltyUntil: now.Add(time.Minute)}, now) {
		t.Error("冷却期未到应视为熔断")
	}
	if Penalized(store.SourceProfile{PenaltyUntil: now.Add(-time.Second)}, now) {
		t.Error("冷却期已过不应视为熔断")
	}
}

func TestRegistryConcurrencyPenaltyAndDirtyLifecycle(t *testing.T) {
	reg, _ := newTestRegistry(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return now }
	const rawURL = "https://cdn.example.com/a.bin"
	const total int64 = 20 << 20

	reg.RecordConcurrency(rawURL, total, 6)
	p, ok := reg.Lookup(rawURL, total)
	if !ok || p.MaxConcurrencySeen != 6 {
		t.Fatalf("RecordConcurrency 未写入: ok=%v p=%+v", ok, p)
	}
	if p.SupportsRange != true {
		t.Error("新建画像默认应假设支持 Range")
	}
	dirty := reg.DrainDirty()
	if len(dirty) != 1 {
		t.Fatalf("DrainDirty = %d 条, want 1", len(dirty))
	}
	if len(reg.DrainDirty()) != 0 {
		t.Fatal("DrainDirty 后应清空 dirty 集合")
	}

	// 相同值不重复标脏。
	reg.RecordConcurrency(rawURL, total, 6)
	if len(reg.DrainDirty()) != 0 {
		t.Fatal("并发上界未变化时不应重新标脏")
	}
	// 非法值被忽略。
	reg.RecordConcurrency(rawURL, total, 0)
	if len(reg.DrainDirty()) != 0 {
		t.Fatal("ceiling<=0 应被忽略")
	}

	// 落盘失败后 Requeue 可重新标脏。
	reg.RecordConcurrency(rawURL, total, 4)
	dirty = reg.DrainDirty()
	if len(dirty) != 1 || dirty[0].MaxConcurrencySeen != 4 {
		t.Fatalf("dirty = %+v", dirty)
	}
	reg.Requeue(dirty)
	if got := reg.DrainDirty(); len(got) != 1 || got[0].MaxConcurrencySeen != 4 {
		t.Fatalf("Requeue 后 DrainDirty = %+v", got)
	}

	// SetPenalty 只向后延伸冷却期。
	until := now.Add(5 * time.Minute)
	reg.SetPenalty(rawURL, total, until)
	p, _ = reg.Lookup(rawURL, total)
	if !p.PenaltyUntil.Equal(until) {
		t.Fatalf("PenaltyUntil = %v, want %v", p.PenaltyUntil, until)
	}
	reg.SetPenalty(rawURL, total, now.Add(time.Minute))
	p, _ = reg.Lookup(rawURL, total)
	if !p.PenaltyUntil.Equal(until) {
		t.Error("更早的冷却截止时间不应覆盖已有的更晚时间")
	}
}

func TestRegistryPersistsToStoreAndResetClearsBoth(t *testing.T) {
	reg, st := newTestRegistry(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reg.now = func() time.Time { return now }

	const rawURL = "https://cdn.example.com/file.bin"
	const total int64 = 2 << 20
	reg.ObserveProbe(rawURL, total, &protocol.DriverCapabilities{
		TotalSize:       total,
		SupportRange:    true,
		ServerInfo:      "nginx",
		TTFB:            80 * time.Millisecond,
		ProbeThroughput: 1000,
	})
	reg.ObserveChunk(rawURL, total, 1<<20, 2*time.Second, 50*time.Millisecond, nil)
	reg.RecordConcurrency(rawURL, total, 4)
	reg.SetPenalty(rawURL, total, now.Add(time.Hour))

	dirty := reg.DrainDirty()
	if len(dirty) != 1 {
		t.Fatalf("DrainDirty = %d 条, want 1", len(dirty))
	}
	if err := st.UpsertSourceProfiles(dirty); err != nil {
		t.Fatal(err)
	}

	// 新注册表应从 store 载入同样的画像。
	reg2, err := NewRegistry(st)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := reg2.Lookup(rawURL, total)
	if !ok {
		t.Fatal("重启后未能从 store 载入画像")
	}
	if p.ServerInfo != "nginx" || p.MaxConcurrencySeen != 4 || !p.SupportsRange {
		t.Errorf("载入的画像字段不对: %+v", p)
	}
	if !p.VerifiedAt.Equal(now) || !p.PenaltyUntil.Equal(now.Add(time.Hour)) {
		t.Errorf("时间字段未往返: verified=%v penalty=%v", p.VerifiedAt, p.PenaltyUntil)
	}
	if math.Abs(p.TTFBMsEWMA-71) > 1e-6 {
		t.Errorf("TTFB EWMA = %v, want 71", p.TTFBMsEWMA)
	}

	// Reset 同时清空内存和持久化表。
	if err := reg2.Reset(); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg2.Lookup(rawURL, total); ok {
		t.Error("Reset 后内存画像应被清空")
	}
	loaded, err := st.LoadSourceProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 0 {
		t.Errorf("Reset 后持久化表应为空, got %d 条", len(loaded))
	}
}

func TestNewRegistryNilStoreAndReset(t *testing.T) {
	reg, err := NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	reg.ObserveChunk("https://example.com/a", 20<<20, 1024, time.Second, 0, nil)
	if len(reg.Snapshot()) != 1 {
		t.Fatal("nil store 时内存画像仍应工作")
	}
	if err := reg.Reset(); err != nil {
		t.Fatalf("nil store 的 Reset 不应报错: %v", err)
	}
	if len(reg.Snapshot()) != 0 {
		t.Fatal("Reset 后 Snapshot 应为空")
	}
}
