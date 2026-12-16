// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package settings

import (
	"path/filepath"
	"strings"
	"testing"

	"lgo_download_manager/internal/store"
)

func TestLoad_AdaptiveDefaultsAndPersistedWins(t *testing.T) {
	oldPicker := pickBTPort
	pickBTPort = func() int { return 51413 }
	defer func() { pickBTPort = oldPicker }()

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !got.AdaptiveEnabled || !got.AdaptiveConcurrency || !got.AdaptiveRetry ||
		!got.MultiSource || !got.BandwidthBroker {
		t.Errorf("自适应开关首启默认应全部开启: %+v", got)
	}
	if got.AdaptiveMinConcurrency != store.DefaultAdaptiveMinConcurrency ||
		got.AdaptiveMaxConcurrency != store.DefaultAdaptiveMaxConcurrency {
		t.Errorf("并发边界首启默认 = %d/%d, want %d/%d",
			got.AdaptiveMinConcurrency, got.AdaptiveMaxConcurrency,
			store.DefaultAdaptiveMinConcurrency, store.DefaultAdaptiveMaxConcurrency)
	}

	// 首启默认值应已落盘：再次加载保持一致。
	again, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load (second): %v", err)
	}
	if !again.AdaptiveEnabled || !again.AdaptiveConcurrency || !again.AdaptiveRetry ||
		!again.MultiSource || !again.BandwidthBroker {
		t.Errorf("二次加载后自适应开关被重置: %+v", again)
	}

	// 用户关闭部分开关并调小并发边界后必须原样保留。
	want := got
	want.AdaptiveEnabled = false
	want.AdaptiveConcurrency = true
	want.AdaptiveRetry = false
	want.MultiSource = false
	want.BandwidthBroker = false
	want.AdaptiveMinConcurrency = 4
	want.AdaptiveMaxConcurrency = 12
	if err := Save(st, want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err = Load(st, false)
	if err != nil {
		t.Fatalf("Load (after save): %v", err)
	}
	if got.AdaptiveEnabled != want.AdaptiveEnabled ||
		got.AdaptiveConcurrency != want.AdaptiveConcurrency ||
		got.AdaptiveRetry != want.AdaptiveRetry ||
		got.MultiSource != want.MultiSource ||
		got.BandwidthBroker != want.BandwidthBroker {
		t.Errorf("自适应开关未被原样保留: %+v", got)
	}
	if got.AdaptiveMinConcurrency != 4 || got.AdaptiveMaxConcurrency != 12 {
		t.Errorf("并发边界未被原样保留: %d/%d", got.AdaptiveMinConcurrency, got.AdaptiveMaxConcurrency)
	}
}

func TestSave_NormalizesAdaptiveBounds(t *testing.T) {
	oldPicker := pickBTPort
	pickBTPort = func() int { return 51413 }
	defer func() { pickBTPort = oldPicker }()

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cases := []struct {
		name             string
		inMin, inMax     int
		wantMin, wantMax int
	}{
		{"零值落默认", 0, 0, store.DefaultAdaptiveMinConcurrency, store.DefaultAdaptiveMaxConcurrency},
		{"min 大于 max 时夹到 max", 40, 8, 8, 8},
		{"超过上限夹取", 100, 200, store.MaxAdaptiveConcurrencyLimit, store.MaxAdaptiveConcurrencyLimit},
		{"负值落默认", -3, -1, store.DefaultAdaptiveMinConcurrency, store.DefaultAdaptiveMaxConcurrency},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := store.Settings{
				AdaptiveMinConcurrency: tc.inMin,
				AdaptiveMaxConcurrency: tc.inMax,
			}
			if err := Save(st, s); err != nil {
				t.Fatalf("Save: %v", err)
			}
			got, err := Load(st, false)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got.AdaptiveMinConcurrency != tc.wantMin || got.AdaptiveMaxConcurrency != tc.wantMax {
				t.Errorf("边界归一 = %d/%d, want %d/%d",
					got.AdaptiveMinConcurrency, got.AdaptiveMaxConcurrency, tc.wantMin, tc.wantMax)
			}
		})
	}
}

// TestSave_NormalizesBandwidthWeightsAndSchedule 覆盖 D5 设置项落库前归一：
// 权重走默认/夹取，时段表非法 JSON 落空串而不是让预算器每拍报错。
func TestSave_NormalizesBandwidthWeightsAndSchedule(t *testing.T) {
	oldPicker := pickBTPort
	pickBTPort = func() int { return 51413 }
	defer func() { pickBTPort = oldPicker }()

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 首启默认权重 2/1、时段为空。
	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.BandwidthBTDownloadWeight != store.DefaultBandwidthBTDownloadWeight ||
		got.BandwidthBTUploadWeight != store.DefaultBandwidthBTUploadWeight ||
		got.BandwidthSchedule != "" {
		t.Errorf("首启带宽设置 = %d/%d/%q", got.BandwidthBTDownloadWeight,
			got.BandwidthBTUploadWeight, got.BandwidthSchedule)
	}

	const validSchedule = ` [{"start_hour":22,"end_hour":6,"limit_kib":256}] `
	want := got
	want.BandwidthBTDownloadWeight = 3
	want.BandwidthBTUploadWeight = 5
	want.BandwidthSchedule = validSchedule
	if err := Save(st, want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err = Load(st, false)
	if err != nil {
		t.Fatalf("Load (after save): %v", err)
	}
	if got.BandwidthBTDownloadWeight != 3 || got.BandwidthBTUploadWeight != 5 {
		t.Errorf("合法权重 = %d/%d, want 3/5", got.BandwidthBTDownloadWeight, got.BandwidthBTUploadWeight)
	}
	if got.BandwidthSchedule != strings.TrimSpace(validSchedule) {
		t.Errorf("合法时段表 = %q, want %q", got.BandwidthSchedule, strings.TrimSpace(validSchedule))
	}

	// 越界/零权重归一。
	bad := got
	bad.BandwidthBTDownloadWeight = 99
	bad.BandwidthBTUploadWeight = -2
	bad.BandwidthSchedule = `{not json`
	if err := Save(st, bad); err != nil {
		t.Fatalf("Save (bad): %v", err)
	}
	got, err = Load(st, false)
	if err != nil {
		t.Fatalf("Load (after bad save): %v", err)
	}
	if got.BandwidthBTDownloadWeight != store.MaxBandwidthWeight {
		t.Errorf("超上限权重 = %d, want %d", got.BandwidthBTDownloadWeight, store.MaxBandwidthWeight)
	}
	if got.BandwidthBTUploadWeight != store.DefaultBandwidthBTUploadWeight {
		t.Errorf("负权重 = %d, want 默认 %d", got.BandwidthBTUploadWeight, store.DefaultBandwidthBTUploadWeight)
	}
	if got.BandwidthSchedule != "" {
		t.Errorf("非法时段表应归一为空串, got %q", got.BandwidthSchedule)
	}

	// 越界字段（小时 25）同样视为非法。
	bad.BandwidthSchedule = `[{"start_hour":25,"end_hour":6,"limit_kib":1}]`
	if err := Save(st, bad); err != nil {
		t.Fatalf("Save (out-of-range hour): %v", err)
	}
	got, err = Load(st, false)
	if err != nil {
		t.Fatalf("Load (after out-of-range save): %v", err)
	}
	if got.BandwidthSchedule != "" {
		t.Errorf("越界小时时段表应归一为空串, got %q", got.BandwidthSchedule)
	}
}
