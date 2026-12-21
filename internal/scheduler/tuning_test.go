// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"testing"
	"time"

	"lgo_download_manager/internal/engine"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

func TestDownloadTuningFrom(t *testing.T) {
	cfg := DownloadTuningFrom(store.Settings{MaxRetries: 5, StallTimeoutSec: 120})
	if cfg.MaxRetries != 5 || cfg.StallTimeout != 120*time.Second {
		t.Fatalf("DownloadTuningFrom = %+v, want 5/120s", cfg)
	}
	cfg = DownloadTuningFrom(store.Settings{})
	if cfg.MaxRetries != store.DefaultMaxRetries ||
		cfg.StallTimeout != time.Duration(store.DefaultStallTimeoutSec)*time.Second {
		t.Fatalf("zero DownloadTuningFrom = %+v", cfg)
	}
	cfg = DownloadTuningFrom(store.Settings{MaxRetries: 999, StallTimeoutSec: 1})
	if cfg.MaxRetries != store.MaxMaxRetries ||
		cfg.StallTimeout != time.Duration(store.MinStallTimeoutSec)*time.Second {
		t.Fatalf("clamped DownloadTuningFrom = %+v", cfg)
	}
}

func TestSchedulerDownloadTuningAppliesToEngineOptions(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	oldStall := protocol.BodyStallTimeout()
	t.Cleanup(func() { protocol.SetBodyStallTimeout(oldStall) })

	sc.SetDownloadTuning(DownloadTuningConfig{MaxRetries: 3, StallTimeout: 45 * time.Second})
	if got := protocol.BodyStallTimeout(); got != 45*time.Second {
		t.Fatalf("protocol stall timeout = %v, want 45s", got)
	}
	sc.SetAdaptiveConfig(AdaptiveConfig{
		Enabled: true, Retry: true,
		MinConcurrency: 1, MaxConcurrency: 32,
	})
	tk := &store.Task{ID: "t1", URL: "https://tuning.example/a.bin"}
	opts := engine.Options{}
	sc.applyAdaptiveOptions(&opts, tk, 20<<20)
	if opts.MaxRetries != 3 {
		t.Fatalf("opts.MaxRetries = %d, want 3", opts.MaxRetries)
	}
	if opts.RetryController == nil {
		t.Fatal("adaptive retry enabled but RetryController is nil")
	}
	if got := opts.RetryController.Budget(20 << 20); got != 3 {
		t.Fatalf("adaptive retry budget = %d, want 3", got)
	}

	// 自适应关闭时旧路径仍使用配置的重试预算。
	sc.SetAdaptiveConfig(AdaptiveConfig{Enabled: false})
	opts = engine.Options{}
	sc.applyAdaptiveOptions(&opts, tk, 20<<20)
	if opts.MaxRetries != 3 || opts.RetryController != nil {
		t.Fatalf("adaptive off opts = %+v", opts)
	}
}
