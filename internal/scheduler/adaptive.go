// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件把自适应策略（internal/adaptive）接到调度器：设置同步、源画像
// 观测/落盘、按任务构造 AIMD 控制器与遥测适配器。
package scheduler

import (
	"time"

	"lgo_download_manager/internal/adaptive"
	"lgo_download_manager/internal/engine"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

// AdaptiveConfig 是调度器使用的自适应策略配置快照。
type AdaptiveConfig struct {
	Enabled         bool
	Concurrency     bool
	Retry           bool
	MultiSource     bool
	BandwidthBroker bool
	MinConcurrency  int
	MaxConcurrency  int
}

// AdaptiveConfigFrom 把持久化设置映射为自适应配置。
func AdaptiveConfigFrom(s store.Settings) AdaptiveConfig {
	return AdaptiveConfig{
		Enabled:         s.AdaptiveEnabled,
		Concurrency:     s.AdaptiveConcurrency,
		Retry:           s.AdaptiveRetry,
		MultiSource:     s.MultiSource,
		BandwidthBroker: s.BandwidthBroker,
		MinConcurrency:  s.EffectiveAdaptiveMinConcurrency(),
		MaxConcurrency:  s.EffectiveAdaptiveMaxConcurrency(),
	}
}

// SetAdaptiveConfig 应用最新的自适应策略设置。只影响之后启动的任务；
// 运行中的任务在下一个任务开始时沿用新配置（引擎接口有意不热改，
// 避免在并发调整中途改变策略参数）。
func (s *Scheduler) SetAdaptiveConfig(cfg AdaptiveConfig) {
	if cfg.MinConcurrency < 1 {
		cfg.MinConcurrency = store.DefaultAdaptiveMinConcurrency
	}
	if cfg.MaxConcurrency < cfg.MinConcurrency {
		cfg.MaxConcurrency = cfg.MinConcurrency
	}
	s.adaptiveMu.Lock()
	s.adaptiveCfg = cfg
	s.adaptiveMu.Unlock()
	// 预算器的开关与并发上限跟随自适应总开关 / bandwidth_broker / 并发上限。
	s.bandwidthMu.Lock()
	bc := s.bandwidthCfg
	bc.Enabled = cfg.Enabled && cfg.BandwidthBroker
	bc.MaxConcurrency = cfg.MaxConcurrency
	s.bandwidthCfg = bc
	if s.broker != nil {
		s.broker.SetConfig(bc)
	}
	s.bandwidthMu.Unlock()
	s.rebalanceBandwidth()
}

func (s *Scheduler) adaptiveConfig() AdaptiveConfig {
	s.adaptiveMu.RLock()
	defer s.adaptiveMu.RUnlock()
	return s.adaptiveCfg
}

// ResetSourceProfiles 清空学习到的源画像与熔断冷却状态。
func (s *Scheduler) ResetSourceProfiles() error {
	if s.profiles == nil {
		return nil
	}
	s.profilesMu.Lock()
	defer s.profilesMu.Unlock()
	return s.profiles.Reset()
}

// taskTelemetry 是引擎遥测到源画像注册表的适配器。
type taskTelemetry struct {
	reg   *adaptive.Registry
	url   string
	total int64
}

func (t *taskTelemetry) RecordChunk(s engine.ChunkSample) {
	if t == nil || t.reg == nil {
		return
	}
	rawURL := s.SourceURL
	if rawURL == "" {
		rawURL = t.url
	}
	t.reg.ObserveChunk(rawURL, t.total, s.Bytes, s.Dur, s.TTFB, s.Err)
}

// newRetryPolicy 为指定源 URL 构造重试/熔断策略（每个源独立熔断器与
// 画像）。多源任务里镜像源也各自持有一份，冷却不会把其它源一起挡住。
func (s *Scheduler) newRetryPolicy(taskID, rawURL string, total int64) engine.RetryController {
	baseBudget := s.downloadTuning().MaxRetries
	return adaptive.NewRetryPolicyWithBase(s.profiles, rawURL, total, baseBudget, func(ev adaptive.RetryEvent) {
		logging.Printf("adaptive: task %s host=%s breaker %s kind=%s wait=%s reason=%s",
			taskID, ev.Host, ev.State, ev.Kind, ev.Wait, ev.Reason)
	})
}

// applyAdaptiveOptions 在 engine.Options 上按当前配置挂接遥测与 AIMD
// 控制器。关闭自适应或全部相关开关时什么都不做，引擎走旧路径。
func (s *Scheduler) applyAdaptiveOptions(opts *engine.Options, tk *store.Task, total int64) {
	cfg := s.adaptiveConfig()
	opts.MaxRetries = s.downloadTuning().MaxRetries
	if !cfg.Enabled {
		return
	}
	opts.Telemetry = &taskTelemetry{reg: s.profiles, url: tk.URL, total: total}
	taskID := tk.ID
	url := tk.URL

	if cfg.Concurrency {
		initial, ceiling := 0, 0
		if p, ok := s.profiles.Lookup(tk.URL, total); ok && adaptive.Fresh(p, time.Now()) && p.MaxConcurrencySeen > 0 {
			initial = p.MaxConcurrencySeen
			ceiling = p.MaxConcurrencySeen
		}
		var ctrl engine.ConcurrencyController = adaptive.NewAIMD(adaptive.AIMDConfig{
			Min:     cfg.MinConcurrency,
			Max:     cfg.MaxConcurrency,
			Initial: initial,
			Ceiling: ceiling,
		})
		if cfg.BandwidthBroker {
			ctrl = newBrokerConcurrencyController(ctrl, s.broker, taskID)
		}
		opts.ConcurrencyController = ctrl
		opts.OnConcurrencyChanged = func(old, new int, reason string) {
			logging.Printf("adaptive: task %s concurrency %d -> %d (%s)", taskID, old, new, reason)
			// 只有收敛后的上界/错误回退才写回画像；试探性上调不写，
			// 避免把未经证实的并发当成下次任务的起点。
			switch reason {
			case "stagnation_backoff", "error_backoff":
				s.profiles.RecordConcurrency(url, total, new)
			}
		}
	}

	if cfg.Retry && s.profiles != nil {
		opts.RetryController = s.newRetryPolicy(taskID, tk.URL, total)
	}
}

// recordProbeProfile 把探测阶段的能力与测速结果写进源画像。
func (s *Scheduler) recordProbeProfile(rawURL string, caps *protocol.DriverCapabilities) {
	if s.profiles == nil || caps == nil {
		return
	}
	s.profiles.ObserveProbe(rawURL, caps.TotalSize, caps)
}

// flushProfiles 把本轮被观测更新的画像批量落盘；失败时重新标脏，
// 下个刷盘节拍再试。
func (s *Scheduler) flushProfiles() {
	if s.profiles == nil {
		return
	}
	s.profilesMu.Lock()
	defer s.profilesMu.Unlock()
	dirty := s.profiles.DrainDirty()
	if len(dirty) == 0 {
		return
	}
	if err := s.st.UpsertSourceProfiles(dirty); err != nil {
		logging.Printf("scheduler: persist source profiles: %v", err)
		s.profiles.Requeue(dirty)
	}
}
