// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package engine

import (
	"testing"
	"time"
)

func TestETAEstimatorNeedsTwoSamples(t *testing.T) {
	e := newETAEstimator()
	base := time.Unix(1000, 0)
	if eta, low, high := e.estimate(base, 0, 10000, 10, 8); eta != 0 || low != 0 || high != 0 {
		t.Fatalf("首次采样不应给出估算: %d/%d/%d", eta, low, high)
	}
}

func TestETAEstimatorStableSpeed(t *testing.T) {
	e := newETAEstimator()
	base := time.Unix(1000, 0)
	e.estimate(base, 0, 10000, 10, 8)
	eta, low, high := e.estimate(base.Add(time.Second), 1000, 10000, 10, 8)
	if eta != 10 || low != 10 || high != 10 {
		t.Errorf("稳定速度 1000 B/s 剩 10000 = %d/%d/%d, want 10/10/10", eta, low, high)
	}
	// 再来一拍同速：EWMA 保持 1000，估算不变。
	eta, low, high = e.estimate(base.Add(2*time.Second), 2000, 9000, 9, 8)
	if eta != 9 || low != 9 || high != 9 {
		t.Errorf("稳态第二拍 = %d/%d/%d, want 9/9/9", eta, low, high)
	}
}

func TestETAEstimatorConfidenceIntervalOnJitter(t *testing.T) {
	e := newETAEstimator()
	base := time.Unix(1000, 0)
	e.estimate(base, 0, 18000, 10, 8)
	// 第 1 拍 1000 B/s，第 2 拍 3000 B/s：窗口均值 2000，cv=0.5。
	e.estimate(base.Add(time.Second), 1000, 18000, 10, 8)
	eta, low, high := e.estimate(base.Add(2*time.Second), 4000, 18000, 10, 8)
	// EWMA = 0.4*3000 + 0.6*1000 = 1800 → eta = ceil(18000/1800)=10；
	// 区间 [1800*0.5, 1800*1.5] = [900, 2700] → low=ceil(18000/2700)=7，
	// high=ceil(18000/900)=20。
	if eta != 10 {
		t.Errorf("eta = %d, want 10", eta)
	}
	if low != 7 || high != 20 {
		t.Errorf("置信区间 = %d..%d, want 7..20", low, high)
	}
	if !(low <= eta && eta <= high) {
		t.Errorf("必须满足 low <= eta <= high: %d/%d/%d", low, eta, high)
	}
}

func TestETAEstimatorTailCorrection(t *testing.T) {
	// 同样 1000 B/s、剩余 10000 字节：尾部只剩 2 个分片而并发上限 8 时，
	// worker 吃不饱，可用吞吐按 2/8 折减 → 预计耗时变成 4 倍。
	run := func(remainingChunks, concurrency int) int64 {
		e := newETAEstimator()
		base := time.Unix(1000, 0)
		e.estimate(base, 0, 10000, remainingChunks, concurrency)
		eta, _, _ := e.estimate(base.Add(time.Second), 1000, 10000, remainingChunks, concurrency)
		return eta
	}
	full := run(8, 8)
	tail := run(2, 8)
	if full != 10 {
		t.Errorf("非尾部 eta = %d, want 10", full)
	}
	if tail != 40 {
		t.Errorf("尾部修正 eta = %d, want 40 (4x)", tail)
	}
	// 剩余分片数 >= 并发上限时不做折减。
	if got := run(20, 8); got != 10 {
		t.Errorf("剩余分片充足时 eta = %d, want 10", got)
	}
}

func TestETAEstimatorClampsLowSpeedAndHandlesNoData(t *testing.T) {
	e := newETAEstimator()
	base := time.Unix(1000, 0)
	e.estimate(base, 0, 12000, 10, 8)
	e.estimate(base.Add(time.Second), 1000, 12000, 10, 8)
	// 第 2 拍停摆（速度 0）：cv 被夹到 0.9，lowSpeed 有 0.25*base 下限。
	// 再采样两拍停摆：ewma 衰减但仍有剩余，区间仍满足 low <= eta <= high。
	e.estimate(base.Add(2*time.Second), 1000, 12000, 10, 8)
	e.estimate(base.Add(3*time.Second), 1000, 12000, 10, 8)
	eta, low, high := e.estimate(base.Add(4*time.Second), 1000, 12000, 10, 8)
	if eta <= 0 || low <= 0 || high <= 0 {
		t.Fatalf("停摆但历史有速度时仍应给出估算: %d/%d/%d", eta, low, high)
	}
	if !(low <= eta && eta <= high) {
		t.Errorf("必须满足 low <= eta <= high: %d/%d/%d", low, eta, high)
	}

	// 剩余为 0 或从未观测到速度时返回 0。
	if eta, low, high := e.estimate(base.Add(5*time.Second), 12000, 0, 0, 8); eta != 0 || low != 0 || high != 0 {
		t.Errorf("剩余为 0 应返回 0: %d/%d/%d", eta, low, high)
	}
	fresh := newETAEstimator()
	fresh.estimate(base, 0, 100, 1, 1)
	if eta, _, _ := fresh.estimate(base.Add(time.Second), 0, 100, 1, 1); eta != 0 {
		t.Errorf("从未有字节增长时 eta = %d, want 0", eta)
	}
}
