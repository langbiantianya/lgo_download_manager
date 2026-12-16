// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件实现 D4 多源选源策略：按源画像加权随机选择镜像源。
// 权重 = throughput_ewma / (1 + fail_rate)，没有新鲜画像的源使用基准
// 权重 1（探测刚写进画像的镜像会立刻带有吞吐，因此通常不是 1）。
package adaptive

import (
	"math/rand/v2"
	"time"

	"lgo_download_manager/internal/engine"
)

// SourceSelector 实现 engine.SourceSelector。
var _ engine.SourceSelector = (*SourceSelector)(nil)

type SourceSelector struct {
	urls  []string
	total int64
	reg   *Registry
	now   func() time.Time
}

// NewSourceSelector 为 urls（[0] 为主源）构造加权选源器。reg 可为 nil
// （所有可用源等权）。
func NewSourceSelector(urls []string, total int64, reg *Registry) *SourceSelector {
	return &SourceSelector{
		urls:  append([]string(nil), urls...),
		total: total,
		reg:   reg,
		now:   time.Now,
	}
}

// PickSource 按权重随机返回一个未被 exclude 的源下标；无可用源返回 -1。
func (s *SourceSelector) PickSource(exclude []bool) int {
	if s == nil || len(s.urls) == 0 {
		return -1
	}
	now := s.now()
	weights := make([]float64, len(s.urls))
	var sum float64
	for i, rawURL := range s.urls {
		if i < len(exclude) && exclude[i] {
			continue
		}
		// 处于源级冷却（画像惩罚期或熔断器 Open）的源不参与选源：
		// 设计 D3 要求新分片/新任务看到 Open 时直接选其它源。
		if s.reg != nil {
			if p, ok := s.reg.Lookup(rawURL, s.total); ok && Penalized(p, now) {
				continue
			}
			if open, _ := s.reg.BreakerOpen(rawURL, now); open {
				continue
			}
		}
		w := 1.0
		if s.reg != nil {
			if p, ok := s.reg.Lookup(rawURL, s.total); ok && Fresh(p, now) {
				failRate := p.FailRate
				if failRate < 0 {
					failRate = 0
				}
				if score := p.ThroughputEWMA / (1 + failRate); score > 0 {
					w = score
				}
			}
		}
		weights[i] = w
		sum += w
	}
	if sum <= 0 {
		return -1
	}
	r := rand.Float64() * sum
	acc := 0.0
	last := -1
	for i, w := range weights {
		if w <= 0 {
			continue
		}
		last = i
		acc += w
		if r < acc {
			return i
		}
	}
	return last
}
