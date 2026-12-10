// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件已随 internal/ui 迁移到 mygo。删掉的用例与原因:
//   - 通过 canvas.Raster / generate() 取像素判断颜色:mygo 版没有 generate,
//     绘制改成 chunkMosaic.paint 用 ui.Painter 直接填矩形,像素断言要
//     先建窗口或自己造 Painter,无法在单元测试里等价表达。改为直接断言
//     马赛克的覆盖比例(covered)——颜色只由覆盖比例决定(1=成功色、
//     (0,1)=主色、0=背景),覆盖算对颜色就对了。
//   - 依赖 time.Sleep 等节流窗口自然结束:改为显式调用 flushPending,
//     结果确定、不依赖墙钟。

package ui

import (
	"testing"
)

// mosaicCovered 在 m.mu 内取一份当前瓦片覆盖比例快照。
func mosaicCovered(m *chunkMosaic) []float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]float64(nil), m.covered...)
}

// mosaicAllCovered 报告所有瓦片是否都已完全覆盖(下载完成)。
func mosaicAllCovered(m *chunkMosaic) bool {
	covered := mosaicCovered(m)
	if len(covered) == 0 {
		return false
	}
	for _, frac := range covered {
		if frac < 1 {
			return false
		}
	}
	return true
}

// mosaicApply 在持锁状态下直接跑一次覆盖计算,绕过节流窗口。
func mosaicApply(m *chunkMosaic, progress, ranges []int64, total int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applyLocked(progress, ranges, total)
}

// mosaicTestInput 构造 4 个等长分块的范围与进度。
func mosaicTestInput(total int64, written int64) (progress, ranges []int64) {
	const chunks = 4
	chunk := total / chunks
	ranges = make([]int64, 0, 2*chunks)
	cur := int64(0)
	for i := range chunks {
		size := chunk
		if i == chunks-1 {
			size = total - cur
		}
		ranges = append(ranges, cur, cur+size-1)
		cur += size
	}
	progress = []int64{written, written, written, written}
	return progress, ranges
}

// TestChunkMosaicResizeBlocks 表驱动:瓦片数按 blockSize 切分,超过
// maxTiles 时封顶并放大每块代表的字节数。
func TestChunkMosaicResizeBlocks(t *testing.T) {
	const total4 = 4 * blockSize
	cases := []struct {
		name       string
		total      int64
		wantBlocks int
		wantBlock  int64
	}{
		{"zero", 0, 0, 0},
		{"one-block", blockSize, 1, blockSize},
		{"partial-block", blockSize + 1, 2, blockSize},
		{"four-blocks", total4, 4, blockSize},
		// 超过 maxTiles 时每块代表 ceil(total/maxTiles) 字节。
		{"capped", int64(maxTiles+1) * blockSize, maxTiles, ((int64(maxTiles+1) * blockSize) + maxTiles - 1) / maxTiles},
	}
	for _, c := range cases {
		m := newChunkMosaic("t1")
		m.resizeForTotal(c.total)
		m.mu.Lock()
		blocks, block := m.blocks, m.blockSz
		covered := len(m.covered)
		m.mu.Unlock()
		if blocks != c.wantBlocks {
			t.Errorf("%s: blocks = %d, want %d", c.name, blocks, c.wantBlocks)
		}
		if block != c.wantBlock {
			t.Errorf("%s: block size = %d, want %d", c.name, block, c.wantBlock)
		}
		if c.wantBlocks > 0 && covered != c.wantBlocks {
			t.Errorf("%s: covered tiles = %d, want %d", c.name, covered, c.wantBlocks)
		}
	}
}

// TestChunkMosaicCoverage 表驱动:覆盖比例按「分块范围 ∩ 瓦片范围」与
// 已写字节的交叉部分计算。
func TestChunkMosaicCoverage(t *testing.T) {
	const total = 4 * blockSize
	fullRanges := []int64{
		0, blockSize - 1,
		blockSize, 2*blockSize - 1,
		2 * blockSize, 3*blockSize - 1,
		3 * blockSize, 4*blockSize - 1,
	}
	cases := []struct {
		name     string
		progress []int64
		ranges   []int64
		want     []float64
	}{
		{
			name:     "nothing",
			progress: []int64{0, 0, 0, 0},
			ranges:   fullRanges,
			want:     []float64{0, 0, 0, 0},
		},
		{
			name:     "mixed",
			progress: []int64{blockSize, blockSize / 2, 0, blockSize},
			ranges:   fullRanges,
			want:     []float64{1, 0.5, 0, 1},
		},
		{
			// 无 ranges 时回退成「按 progress 长度均分」:单个线程覆盖
			// 整个文件,写了 2 MiB 就是前两个瓦片满、后两个为空。
			name:     "fallback-single-thread",
			progress: []int64{total / 2},
			ranges:   nil,
			want:     []float64{1, 1, 0, 0},
		},
		{
			name:     "one-range-spans-two-tiles",
			progress: []int64{3 * blockSize / 2},
			ranges:   []int64{0, 2*blockSize - 1},
			want:     []float64{1, 0.5, 0, 0},
		},
	}
	for _, c := range cases {
		m := newChunkMosaic("t1")
		m.resizeForTotal(total)
		mosaicApply(m, c.progress, c.ranges, total)
		got := mosaicCovered(m)
		if len(got) != len(c.want) {
			t.Fatalf("%s: covered = %v, want %v", c.name, got, c.want)
		}
		for i := range c.want {
			if got[i] != c.want[i] {
				t.Errorf("%s: tile %d = %v, want %v", c.name, i, got[i], c.want[i])
			}
		}
	}
}

// TestMosaicUpdateSkipsIdenticalInput 验证与上次渲染完全相同的输入不会
// 再重建瓦片(重建要重算最多 maxTiles 个瓦片)。
func TestMosaicUpdateSkipsIdenticalInput(t *testing.T) {
	const total = 4 * blockSize
	m := newChunkMosaic("t1")
	m.resizeForTotal(total)

	progress, ranges := mosaicTestInput(total, blockSize/2)
	m.update(progress, ranges, total)

	before := mosaicCovered(m)
	if len(before) != 4 {
		t.Fatalf("瓦片数 = %d, 期望 4", len(before))
	}
	m.mu.Lock()
	appliedAt := m.appliedAt
	m.mu.Unlock()
	m.update(progress, ranges, total)
	m.mu.Lock()
	after := m.appliedAt
	m.mu.Unlock()
	if !after.Equal(appliedAt) {
		t.Fatal("相同输入不应重建瓦片")
	}
}

// TestMosaicThrottleKeepsLatestState 验证节流窗口内被推迟的更新最终一定
// 会补渲染——否则最后一个状态会永久丢失。直接调 flushPending,不 sleep。
func TestMosaicThrottleKeepsLatestState(t *testing.T) {
	const total = 4 * blockSize
	m := newChunkMosaic("t1")
	m.resizeForTotal(total)

	empty, ranges := mosaicTestInput(total, 0)
	m.update(empty, ranges, total)

	done, _ := mosaicTestInput(total, blockSize)
	m.update(done, ranges, total)
	if mosaicAllCovered(m) {
		t.Fatal("节流窗口内的更新不应立即生效")
	}
	m.mu.Lock()
	pending := m.pending
	if m.flushTimer != nil {
		m.flushTimer.Stop()
	}
	m.mu.Unlock()
	if !pending {
		t.Fatal("throttled update was not recorded as pending")
	}

	m.flushPending()
	if !mosaicAllCovered(m) {
		t.Fatalf("after flush covered = %v, want all fully covered", mosaicCovered(m))
	}
}

// TestMosaicHeightTracksRows 验证瓦片墙高度随行数变化(每行
// chunkMosaicColumns 块),视图据此撑开。
func TestMosaicHeightTracksRows(t *testing.T) {
	m := newChunkMosaic("t1")
	m.resizeForTotal(chunkMosaicColumns * blockSize)
	if got := m.height.Peek(); got != float32(tileSize) {
		t.Errorf("one row height = %v, want %v", got, float32(tileSize))
	}
	m.resizeForTotal(2 * chunkMosaicColumns * blockSize)
	if got := m.height.Peek(); got != float32(2*tileSize) {
		t.Errorf("two rows height = %v, want %v", got, float32(2*tileSize))
	}
}
