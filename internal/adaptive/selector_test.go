// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package adaptive

import (
	"testing"
	"time"

	"lgo_download_manager/internal/store"
)

func TestSourceSelectorNoAvailableReturnsMinusOne(t *testing.T) {
	s := NewSourceSelector([]string{"https://a/x", "https://b/x"}, 1024, nil)
	if got := s.PickSource([]bool{true, true}); got != -1 {
		t.Fatalf("全部排除时 PickSource = %d, want -1", got)
	}
	if got := s.PickSource(nil); got < 0 || got >= 2 {
		t.Fatalf("PickSource = %d, want [0,2)", got)
	}
	// 只放行一个源时必然选中它。
	for range 20 {
		if got := s.PickSource([]bool{true, false}); got != 1 {
			t.Fatalf("排除下标 0 后 PickSource = %d, want 1", got)
		}
	}
	if got := (*SourceSelector)(nil).PickSource(nil); got != -1 {
		t.Fatalf("nil selector = %d, want -1", got)
	}
	if got := NewSourceSelector(nil, 0, nil).PickSource(nil); got != -1 {
		t.Fatalf("空源池 = %d, want -1", got)
	}
}

func TestSourceSelectorWeightsByThroughputAndFailRate(t *testing.T) {
	reg, _ := newTestRegistry(t)
	now := time.Now()
	// 直接写入内存画像：高吞吐低失败 vs 低吞吐高失败。
	fastKey := KeyFor("https://fast.example/x", 1024)
	slowKey := KeyFor("https://slow.example/x", 1024)
	reg.mu.Lock()
	reg.profiles[fastKey] = store.SourceProfile{
		Host: fastKey.Host, SizeBucket: fastKey.SizeBucket,
		ThroughputEWMA: 10_000_000, FailRate: 0, VerifiedAt: now,
	}
	reg.profiles[slowKey] = store.SourceProfile{
		Host: slowKey.Host, SizeBucket: slowKey.SizeBucket,
		ThroughputEWMA: 1_000, FailRate: 0.9, VerifiedAt: now,
	}
	reg.mu.Unlock()

	s := NewSourceSelector([]string{"https://fast.example/x", "https://slow.example/x"}, 1024, reg)
	s.now = func() time.Time { return now }
	fast := 0
	const trials = 200
	for range trials {
		idx := s.PickSource(nil)
		if idx < 0 || idx >= 2 {
			t.Fatalf("PickSource = %d", idx)
		}
		if idx == 0 {
			fast++
		}
	}
	if fast < trials/2 {
		t.Fatalf("高吞吐低失败源被选中 %d/%d 次，权重未生效", fast, trials)
	}
}

func TestSourceSelectorSkipsPenalizedAndOpenSource(t *testing.T) {
	reg, _ := newTestRegistry(t)
	now := time.Now()
	badKey := KeyFor("https://bad.example/x", 1024)
	reg.mu.Lock()
	reg.profiles[badKey] = store.SourceProfile{
		Host: badKey.Host, SizeBucket: badKey.SizeBucket,
		ThroughputEWMA: 100_000_000, FailRate: 0, VerifiedAt: now,
		PenaltyUntil: now.Add(time.Minute),
	}
	reg.mu.Unlock()

	s := NewSourceSelector([]string{"https://bad.example/x", "https://good.example/x"}, 1024, reg)
	s.now = func() time.Time { return now }
	for range 100 {
		if got := s.PickSource(nil); got != 1 {
			t.Fatalf("冷却中的源不应被选中: got %d", got)
		}
	}
	// 全部冷却时返回 -1，由调用方决定等待或回退。
	onlyBad := NewSourceSelector([]string{"https://bad.example/x"}, 1024, reg)
	onlyBad.now = func() time.Time { return now }
	if got := onlyBad.PickSource(nil); got != -1 {
		t.Fatalf("全部冷却时 PickSource = %d, want -1", got)
	}
}
