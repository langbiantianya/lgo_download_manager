// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSourceProfilesRoundtripUpsertAndClear(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 空表返回空切片且不报错。
	if got, err := s.LoadSourceProfiles(); err != nil || len(got) != 0 {
		t.Fatalf("empty LoadSourceProfiles = %v, %v", got, err)
	}
	if err := s.UpsertSourceProfiles(nil); err != nil {
		t.Fatalf("empty upsert should be a no-op: %v", err)
	}

	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	p1 := SourceProfile{
		Host:               "cdn.example.com",
		SizeBucket:         2,
		ThroughputEWMA:     1234567.5,
		TTFBMsEWMA:         42.25,
		FailRate:           0.125,
		RateLimitCount:     3,
		RateLimitedAt:      now.Add(-time.Hour),
		MaxConcurrencySeen: 8,
		SupportsRange:      true,
		H2Only:             true,
		ServerInfo:         "nginx/1.25",
		VerifiedAt:         now,
		PenaltyUntil:       now.Add(10 * time.Minute),
	}
	p2 := SourceProfile{
		Host:           "small.example.org",
		SizeBucket:     0,
		SupportsRange:  false,
		ThroughputEWMA: 100,
	}
	if err := s.UpsertSourceProfiles([]SourceProfile{p1, p2}); err != nil {
		t.Fatal(err)
	}

	got, err := s.LoadSourceProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("LoadSourceProfiles = %d 条, want 2", len(got))
	}
	byKey := map[ProfileKey]SourceProfile{}
	for _, p := range got {
		byKey[ProfileKey{Host: p.Host, SizeBucket: p.SizeBucket}] = p
	}
	g1, ok := byKey[ProfileKey{Host: p1.Host, SizeBucket: p1.SizeBucket}]
	if !ok {
		t.Fatal("缺少 p1 画像")
	}
	if g1.ThroughputEWMA != p1.ThroughputEWMA || g1.TTFBMsEWMA != p1.TTFBMsEWMA ||
		g1.FailRate != p1.FailRate || g1.RateLimitCount != p1.RateLimitCount ||
		g1.MaxConcurrencySeen != p1.MaxConcurrencySeen ||
		g1.SupportsRange != p1.SupportsRange || g1.H2Only != p1.H2Only ||
		g1.ServerInfo != p1.ServerInfo {
		t.Errorf("p1 字段往返不一致: got %+v", g1)
	}
	if !g1.RateLimitedAt.Equal(p1.RateLimitedAt) || !g1.VerifiedAt.Equal(p1.VerifiedAt) ||
		!g1.PenaltyUntil.Equal(p1.PenaltyUntil) {
		t.Errorf("p1 时间字段往返不一致: %+v", g1)
	}
	g2 := byKey[ProfileKey{Host: p2.Host, SizeBucket: p2.SizeBucket}]
	if g2.SupportsRange || g2.H2Only || g2.ThroughputEWMA != 100 {
		t.Errorf("p2 字段往返不一致: %+v", g2)
	}
	if !g2.RateLimitedAt.IsZero() || !g2.VerifiedAt.IsZero() || !g2.PenaltyUntil.IsZero() {
		t.Errorf("NULL 时间应扫描为零值: %+v", g2)
	}

	// 同主键 upsert 更新而不是插入新行。
	p1.ThroughputEWMA = 999
	p1.MaxConcurrencySeen = 4
	p1.PenaltyUntil = time.Time{}
	if err := s.UpsertSourceProfiles([]SourceProfile{p1}); err != nil {
		t.Fatal(err)
	}
	got, err = s.LoadSourceProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("upsert 后应有 2 条, got %d", len(got))
	}
	for _, p := range got {
		if p.Host == p1.Host && p.SizeBucket == p1.SizeBucket {
			if p.ThroughputEWMA != 999 || p.MaxConcurrencySeen != 4 {
				t.Errorf("upsert 未更新字段: %+v", p)
			}
			if !p.PenaltyUntil.IsZero() {
				t.Errorf("clear penalty 未生效: %v", p.PenaltyUntil)
			}
		}
	}

	if err := s.ClearSourceProfiles(); err != nil {
		t.Fatal(err)
	}
	got, err = s.LoadSourceProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("ClearSourceProfiles 后仍有 %d 条", len(got))
	}
}

// ProfileKey 是测试侧用于索引画像的简化键。
type ProfileKey struct {
	Host       string
	SizeBucket int
}

func TestAdaptiveSettingsDefaultsAndEffective(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 全新库占位行由列默认值填出「自适应默认开启」。
	got, saved, err := s.LoadSettingsEx()
	if err != nil {
		t.Fatal(err)
	}
	if saved {
		t.Fatal("全新库不应标记为已保存")
	}
	// 首次调用返回零值（真正默认值由 settings.Load 首启分支套用）；
	// 再读一次就会拿到刚插入的占位行，其布尔列走列级 DEFAULT 1。
	got, saved, err = s.LoadSettingsEx()
	if err != nil {
		t.Fatal(err)
	}
	if saved {
		t.Fatal("占位行不应标记为已保存")
	}
	if !got.AdaptiveEnabled || !got.AdaptiveConcurrency || !got.AdaptiveRetry ||
		!got.MultiSource || !got.BandwidthBroker {
		t.Errorf("自适应开关列默认应全部为 true: %+v", got)
	}
	if got.AdaptiveMinConcurrency != 0 || got.AdaptiveMaxConcurrency != 0 {
		t.Errorf("并发边界列默认应为 0（未配置）: %d/%d", got.AdaptiveMinConcurrency, got.AdaptiveMaxConcurrency)
	}
	if got.EffectiveAdaptiveMinConcurrency() != DefaultAdaptiveMinConcurrency ||
		got.EffectiveAdaptiveMaxConcurrency() != DefaultAdaptiveMaxConcurrency {
		t.Errorf("有效边界 = %d/%d, want %d/%d",
			got.EffectiveAdaptiveMinConcurrency(), got.EffectiveAdaptiveMaxConcurrency(),
			DefaultAdaptiveMinConcurrency, DefaultAdaptiveMaxConcurrency)
	}

	// Effective* 夹取与 min<=max 约束。
	cases := []struct {
		name     string
		min, max int
		wantMin  int
		wantMax  int
	}{
		{"零值默认", 0, 0, DefaultAdaptiveMinConcurrency, DefaultAdaptiveMaxConcurrency},
		{"负数默认", -5, -2, DefaultAdaptiveMinConcurrency, DefaultAdaptiveMaxConcurrency},
		{"正常值", 4, 16, 4, 16},
		{"min 大于 max", 20, 8, 8, 8},
		{"超过上限", 100, 200, MaxAdaptiveConcurrencyLimit, MaxAdaptiveConcurrencyLimit},
		{"下限 1", 0, 1, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			set := Settings{AdaptiveMinConcurrency: tc.min, AdaptiveMaxConcurrency: tc.max}
			if gotMin := set.EffectiveAdaptiveMinConcurrency(); gotMin != tc.wantMin {
				t.Errorf("EffectiveAdaptiveMinConcurrency = %d, want %d", gotMin, tc.wantMin)
			}
			if gotMax := set.EffectiveAdaptiveMaxConcurrency(); gotMax != tc.wantMax {
				t.Errorf("EffectiveAdaptiveMaxConcurrency = %d, want %d", gotMax, tc.wantMax)
			}
		})
	}
}

func TestAdaptiveSettingsRoundtrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	want := Settings{
		DefaultSaveDir:         "/tmp/dl",
		AdaptiveEnabled:        false,
		AdaptiveConcurrency:    true,
		AdaptiveRetry:          false,
		MultiSource:            true,
		BandwidthBroker:        false,
		AdaptiveMinConcurrency: 2,
		AdaptiveMaxConcurrency: 12,
	}
	if err := s.SaveSettings(want); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, saved, err := s2.LoadSettingsEx()
	if err != nil {
		t.Fatal(err)
	}
	if !saved {
		t.Fatal("保存后应标记为已保存")
	}
	if got.AdaptiveEnabled != want.AdaptiveEnabled ||
		got.AdaptiveConcurrency != want.AdaptiveConcurrency ||
		got.AdaptiveRetry != want.AdaptiveRetry ||
		got.MultiSource != want.MultiSource ||
		got.BandwidthBroker != want.BandwidthBroker {
		t.Errorf("自适应开关往返不一致: got %+v", got)
	}
	if got.AdaptiveMinConcurrency != 2 || got.AdaptiveMaxConcurrency != 12 {
		t.Errorf("并发边界往返不一致: %d/%d, want 2/12", got.AdaptiveMinConcurrency, got.AdaptiveMaxConcurrency)
	}
}

// TestAdaptiveSettingsLegacyMigration 模拟从没有自适应列的旧库升级：
// 已有设置行必须保留原有内容，新列由 ALTER DEFAULT 1 补成「默认开启」。
func TestAdaptiveSettingsLegacyMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(Settings{DefaultSaveDir: "/tmp/old", DefaultThreads: 7}); err != nil {
		t.Fatal(err)
	}
	for _, col := range []string{
		"adaptive_enabled", "adaptive_concurrency", "adaptive_retry",
		"multi_source", "bandwidth_broker", "adaptive_min_concurrency", "adaptive_max_concurrency",
	} {
		if _, err := s.db.Exec(`ALTER TABLE settings DROP COLUMN ` + col); err != nil {
			t.Fatalf("drop column %s: %v", col, err)
		}
	}
	_ = s.Close()

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("升级旧库失败: %v", err)
	}
	defer s2.Close()
	got, saved, err := s2.LoadSettingsEx()
	if err != nil {
		t.Fatal(err)
	}
	if !saved {
		t.Fatal("旧库原有设置行应保持已保存状态")
	}
	if got.DefaultSaveDir != "/tmp/old" || got.DefaultThreads != 7 {
		t.Errorf("升级不应丢失旧设置: dir=%q threads=%d", got.DefaultSaveDir, got.DefaultThreads)
	}
	if !got.AdaptiveEnabled || !got.AdaptiveConcurrency || !got.AdaptiveRetry ||
		!got.MultiSource || !got.BandwidthBroker {
		t.Errorf("旧库升级后自适应开关应默认开启: %+v", got)
	}
	if got.AdaptiveMinConcurrency != 0 || got.AdaptiveMaxConcurrency != 0 {
		t.Errorf("旧库新增并发边界列应为 0: %d/%d", got.AdaptiveMinConcurrency, got.AdaptiveMaxConcurrency)
	}
	if got.EffectiveAdaptiveMinConcurrency() != DefaultAdaptiveMinConcurrency ||
		got.EffectiveAdaptiveMaxConcurrency() != DefaultAdaptiveMaxConcurrency {
		t.Errorf("旧库有效边界 = %d/%d", got.EffectiveAdaptiveMinConcurrency(), got.EffectiveAdaptiveMaxConcurrency())
	}
}
