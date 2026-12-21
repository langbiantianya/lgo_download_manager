// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"time"

	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

// DownloadTuningConfig 是下载重试与超时策略的运行时快照。
type DownloadTuningConfig struct {
	// MaxRetries 是单分片/单流的连续失败重试预算（含首次尝试）。
	MaxRetries int
	// StallTimeout 是下载连接连续无新字节的停滞超时。
	StallTimeout time.Duration
}

// DownloadTuningFrom 把持久化设置映射为下载策略配置。
func DownloadTuningFrom(s store.Settings) DownloadTuningConfig {
	return DownloadTuningConfig{
		MaxRetries:   s.EffectiveMaxRetries(),
		StallTimeout: time.Duration(s.EffectiveStallTimeoutSec()) * time.Second,
	}
}

func normalizeDownloadTuning(cfg DownloadTuningConfig) DownloadTuningConfig {
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = store.DefaultMaxRetries
	}
	if cfg.MaxRetries > store.MaxMaxRetries {
		cfg.MaxRetries = store.MaxMaxRetries
	}
	if cfg.StallTimeout <= 0 {
		cfg.StallTimeout = time.Duration(store.DefaultStallTimeoutSec) * time.Second
	}
	minTimeout := time.Duration(store.MinStallTimeoutSec) * time.Second
	maxTimeout := time.Duration(store.MaxStallTimeoutSec) * time.Second
	if cfg.StallTimeout < minTimeout {
		cfg.StallTimeout = minTimeout
	}
	if cfg.StallTimeout > maxTimeout {
		cfg.StallTimeout = maxTimeout
	}
	return cfg
}

// SetDownloadTuning 应用最新的重试/超时策略：影响之后启动的任务，
// 并可原地调整 HTTP 连接的停滞超时。
func (s *Scheduler) SetDownloadTuning(cfg DownloadTuningConfig) {
	cfg = normalizeDownloadTuning(cfg)
	s.tuningMu.Lock()
	s.tuning = cfg
	s.tuningMu.Unlock()
	protocol.SetBodyStallTimeout(cfg.StallTimeout)
}

func (s *Scheduler) downloadTuning() DownloadTuningConfig {
	s.tuningMu.RLock()
	cfg := s.tuning
	s.tuningMu.RUnlock()
	return normalizeDownloadTuning(cfg)
}
