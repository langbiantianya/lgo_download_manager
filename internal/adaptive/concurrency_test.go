// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package adaptive

import (
	"testing"

	"lgo_download_manager/internal/engine"
)

func obs(target int, tp float64, hadErr bool) engine.ConcurrencyObservation {
	return engine.ConcurrencyObservation{
		State:         engine.ConcurrencyState{Target: target, Floor: 1},
		ThroughputBPS: tp,
		HadError:      hadErr,
	}
}

func TestAIMDInitialTargetClamping(t *testing.T) {
	cases := []struct {
		name     string
		cfg      AIMDConfig
		maxConc  int
		want     int
		wantCeil int
	}{
		{
			name:     "零值配置取引擎上限",
			cfg:      AIMDConfig{Max: 32},
			maxConc:  8,
			want:     8,
			wantCeil: 8,
		},
		{
			name:     "初始值受 maxConc 限制",
			cfg:      AIMDConfig{Min: 1, Max: 32, Initial: 16},
			maxConc:  4,
			want:     4,
			wantCeil: 4,
		},
		{
			name:     "maxConc 为 0 时不小于 1",
			cfg:      AIMDConfig{Min: 1, Max: 8},
			maxConc:  0,
			want:     1,
			wantCeil: 1,
		},
		{
			name:     "历史 ceiling 限制起点但不超过任务上限",
			cfg:      AIMDConfig{Min: 2, Max: 16, Initial: 4, Ceiling: 6},
			maxConc:  8,
			want:     4,
			wantCeil: 6,
		},
		{
			name:     "初始值低于下限时抬到下限",
			cfg:      AIMDConfig{Min: 3, Max: 16, Initial: 1},
			maxConc:  8,
			want:     3,
			wantCeil: 8,
		},
		{
			name:     "ceiling 不低于初始目标",
			cfg:      AIMDConfig{Min: 1, Max: 16, Initial: 6, Ceiling: 2},
			maxConc:  8,
			want:     6,
			wantCeil: 6,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := NewAIMD(tc.cfg)
			if got := a.InitialTarget(tc.maxConc); got != tc.want {
				t.Fatalf("InitialTarget=%d, want %d", got, tc.want)
			}
			if a.ceiling != tc.wantCeil {
				t.Fatalf("ceiling=%d, want %d", a.ceiling, tc.wantCeil)
			}
		})
	}
}

func TestAIMDAdditiveIncreaseOnThroughputGrowth(t *testing.T) {
	a := NewAIMD(AIMDConfig{Min: 1, Max: 8, Initial: 2})
	if got := a.InitialTarget(8); got != 2 {
		t.Fatalf("InitialTarget=%d", got)
	}
	// 第一轮只建立基线。
	upd := a.ObserveRound(obs(2, 100, false))
	if upd.Target != 2 || upd.Reason != "baseline" {
		t.Fatalf("baseline: %+v", upd)
	}
	// 吞吐提升超过 5% → 加一。
	upd = a.ObserveRound(obs(2, 120, false))
	if upd.Target != 3 || upd.Reason != "additive_increase" || upd.Ceiling != 8 {
		t.Fatalf("additive_increase: %+v", upd)
	}
	// 再次提升 → 继续加一。
	upd = a.ObserveRound(obs(3, 150, false))
	if upd.Target != 4 || upd.Reason != "additive_increase" {
		t.Fatalf("second increase: %+v", upd)
	}
	// 提升幅度在 epsilon 内不算增长。
	upd = a.ObserveRound(obs(4, 151, false))
	if upd.Target != 4 || upd.Reason != "observing" {
		t.Fatalf("within epsilon: %+v", upd)
	}
}

func TestAIMDErrorBackoffHalvesAndRemembersCeiling(t *testing.T) {
	a := NewAIMD(AIMDConfig{Min: 1, Max: 8, Initial: 8})
	a.InitialTarget(8)

	upd := a.ObserveRound(obs(8, 500, true))
	if upd.Target != 4 || upd.Ceiling != 4 || upd.Reason != "error_backoff" {
		t.Fatalf("error_backoff: %+v", upd)
	}

	// 出错后重新建立基线，仍停在学到的上界。
	upd = a.ObserveRound(obs(4, 300, false))
	if upd.Target != 4 || upd.Ceiling != 4 || upd.Reason != "baseline" {
		t.Fatalf("baseline after error: %+v", upd)
	}
	// 吞吐没有显著增长：不应擅自突破 ceiling。
	upd = a.ObserveRound(obs(4, 301, false))
	if upd.Target != 4 || upd.Ceiling != 4 || upd.Reason != "observing" {
		t.Fatalf("stay at ceiling: %+v", upd)
	}
	// 吞吐重新显著增长（链路恢复）→ 允许试探性突破一格。
	upd = a.ObserveRound(obs(4, 500, false))
	if upd.Target != 5 || upd.Ceiling != 5 || upd.Reason != "ceiling_probe" {
		t.Fatalf("ceiling_probe: %+v", upd)
	}
}

func TestAIMDErrorBackoffHonorsFloor(t *testing.T) {
	a := NewAIMD(AIMDConfig{Min: 3, Max: 8, Initial: 4})
	a.InitialTarget(8)
	upd := a.ObserveRound(obs(4, 0, true))
	if upd.Target != 3 || upd.Ceiling != 3 || upd.Reason != "error_backoff" {
		t.Fatalf("floor clamp: %+v", upd)
	}
}

func TestAIMDStagnationBackoffAndCeilingMemory(t *testing.T) {
	a := NewAIMD(AIMDConfig{Min: 1, Max: 8, Initial: 2, K: 2})
	a.InitialTarget(8)

	if upd := a.ObserveRound(obs(2, 100, false)); upd.Reason != "baseline" {
		t.Fatalf("baseline: %+v", upd)
	}
	if upd := a.ObserveRound(obs(2, 150, false)); upd.Target != 3 || upd.Reason != "additive_increase" {
		t.Fatalf("grow: %+v", upd)
	}
	// 连续 K 轮吞吐停滞：第一轮观察，第二轮回落一格并记住 ceiling。
	if upd := a.ObserveRound(obs(3, 150, false)); upd.Target != 3 || upd.Reason != "observing" {
		t.Fatalf("first stagnant round: %+v", upd)
	}
	upd := a.ObserveRound(obs(3, 150, false))
	if upd.Target != 2 || upd.Ceiling != 3 || upd.Reason != "stagnation_backoff" {
		t.Fatalf("stagnation_backoff: %+v", upd)
	}
	// 回落后吞吐平稳：保持 2，不再往 1 掉。
	for i := 0; i < 4; i++ {
		upd = a.ObserveRound(obs(2, 150, false))
		if upd.Target != 2 || upd.Ceiling != 3 || upd.Reason != "observing" {
			t.Fatalf("round %d after backoff: %+v", i, upd)
		}
	}
	// 吞吐重新显著增长：先加性增回到 ceiling，再增长才试探突破。
	upd = a.ObserveRound(obs(2, 200, false))
	if upd.Target != 3 || upd.Ceiling != 3 || upd.Reason != "additive_increase" {
		t.Fatalf("recover to ceiling: %+v", upd)
	}
	upd = a.ObserveRound(obs(3, 250, false))
	if upd.Target != 4 || upd.Ceiling != 4 || upd.Reason != "ceiling_probe" {
		t.Fatalf("re-probe ceiling: %+v", upd)
	}
}

func TestAIMDAtCeilingDoesNotExceedTaskLimit(t *testing.T) {
	a := NewAIMD(AIMDConfig{Min: 1, Max: 32, Initial: 4})
	a.InitialTarget(4) // 任务上限只有 4
	if upd := a.ObserveRound(obs(4, 100, false)); upd.Reason != "baseline" {
		t.Fatalf("baseline: %+v", upd)
	}
	upd := a.ObserveRound(obs(4, 200, false))
	if upd.Target != 4 || upd.Ceiling != 4 || upd.Reason != "at_ceiling" {
		t.Fatalf("at_ceiling: %+v", upd)
	}
}

func TestAIMDRangeUnavailableKeepsTarget(t *testing.T) {
	a := NewAIMD(AIMDConfig{Min: 1, Max: 8, Initial: 4})
	a.InitialTarget(8)
	upd := a.ObserveRound(engine.ConcurrencyObservation{
		State:            engine.ConcurrencyState{Target: 4, Floor: 1},
		ThroughputBPS:    100,
		RangeUnavailable: true,
	})
	if upd.Target != 4 || upd.Reason != "range_unavailable" {
		t.Fatalf("range_unavailable: %+v", upd)
	}
}

func TestAIMDClampsObservationTarget(t *testing.T) {
	a := NewAIMD(AIMDConfig{Min: 1, Max: 32, Initial: 2})
	a.InitialTarget(4)
	if upd := a.ObserveRound(obs(99, 100, false)); upd.Target != 4 || upd.Reason != "baseline" {
		t.Fatalf("observation target should clamp to task limit: %+v", upd)
	}
}
