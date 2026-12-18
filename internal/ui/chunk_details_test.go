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

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// rectOverlaps 报告两个矩形是否相交。
func rectOverlaps(a, b ui.Rect) bool {
	return a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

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

// mosaicRangesFor 构造 n 个等长分块的范围。
func mosaicRangesFor(total int64, n int) []int64 {
	if n <= 0 || total <= 0 {
		return nil
	}
	ranges := make([]int64, 0, 2*n)
	base := total / int64(n)
	rem := total % int64(n)
	cur := int64(0)
	for i := 0; i < n; i++ {
		size := base
		if i == n-1 {
			size += rem
		}
		ranges = append(ranges, cur, cur+size-1)
		cur += size
	}
	return ranges
}

// TestChunkMosaicTileCountFollowsChunks 验证「格子数 = 实际分块数」。
//
// 这是本次修复的核心不变量：热力图过去用固定的 1 MiB 网格切格子，
// 格子数只由文件大小决定，而引擎的分块数随文件大小/线程数/最小分块
// 大小浮动，两者对不上（例如 4 个 2 MiB 的分块会被画成 8 格）。
func TestChunkMosaicTileCountFollowsChunks(t *testing.T) {
	const total = 64 * blockSize
	cases := []struct {
		name   string
		chunks int
	}{
		{"one", 1},
		{"four", 4},
		{"eight", 8},
		{"forty-six", 46},
		{"forty-seven", 47},
		{"two-hundred", 200},
	}
	for _, c := range cases {
		m := newChunkMosaic("t1")
		m.resizeForTotal(total)
		ranges := mosaicRangesFor(total, c.chunks)
		progress := make([]int64, c.chunks)
		mosaicApply(m, progress, ranges, total)

		m.mu.Lock()
		blocks := m.blocks
		m.mu.Unlock()
		if blocks != c.chunks {
			t.Errorf("%s: blocks = %d, want %d (one tile per chunk)", c.name, blocks, c.chunks)
		}
		if got := len(mosaicCovered(m)); got != c.chunks {
			t.Errorf("%s: covered tiles = %d, want %d", c.name, got, c.chunks)
		}
	}
}

// TestChunkMosaicResizeRecordsTotalOnly 验证 resizeForTotal 只记录文件
// 总大小：格子数不再由文件大小决定（那会让显示的块数与实际分块数对不上）。
func TestChunkMosaicResizeRecordsTotalOnly(t *testing.T) {
	m := newChunkMosaic("t1")
	m.resizeForTotal(4 * blockSize)
	m.mu.Lock()
	total, blocks := m.total, m.blocks
	m.mu.Unlock()
	if total != 4*blockSize {
		t.Errorf("total = %d, want %d", total, 4*blockSize)
	}
	if blocks != 0 {
		t.Errorf("blocks = %d, want 0 (格子数由分块布局决定)", blocks)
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
			// 无 ranges 时回退成「按 progress 长度均分」:1 个分块覆盖
			// 整个文件，写了一半就是半格。
			name:     "fallback-single-chunk",
			progress: []int64{total / 2},
			ranges:   nil,
			want:     []float64{0.5},
		},
		{
			// 老任务只有 chunk_progress:2 个分块各写了一半。
			name:     "fallback-two-chunks",
			progress: []int64{total / 4, total / 4},
			ranges:   nil,
			want:     []float64{0.5, 0.5},
		},
		{
			// ranges 只覆盖了文件的一半（数据不自洽）：退化成「按进度
			// 数组长度均分」，1 个分块覆盖整个文件，写了 1.5 MiB 就是
			// 37.5%。
			name:     "partial-range-falls-back",
			progress: []int64{3 * blockSize / 2},
			ranges:   []int64{0, 2*blockSize - 1},
			want:     []float64{0.375},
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

// TestMosaicHeightTracksRows 验证瓦片墙高度随行数变化：行数由格子数
// 决定（每行最多 chunkMosaicColumns 格），视图据此撑开。
func TestMosaicHeightTracksRows(t *testing.T) {
	const total = 64 * blockSize
	m := newChunkMosaic("t1")
	mosaicApply(m, make([]int64, chunkMosaicColumns), mosaicRangesFor(total, chunkMosaicColumns), total)
	m.mu.Lock()
	layout := m.layout
	m.mu.Unlock()
	if layout.rows != 1 {
		t.Fatalf("one row: rows = %d, want 1", layout.rows)
	}
	if got, want := m.height.Peek(), float32(layout.rows)*layout.cell; got != want {
		t.Errorf("one row height = %v, want %v", got, want)
	}

	// 超过一行的格子数：行数按均衡后的列数计算。
	chunks := chunkMosaicColumns + 10
	mosaicApply(m, make([]int64, chunks), mosaicRangesFor(total, chunks), total)
	m.mu.Lock()
	layout = m.layout
	m.mu.Unlock()
	if layout.rows != 2 {
		t.Fatalf("two rows: rows = %d, want 2", layout.rows)
	}
	if got, want := m.height.Peek(), float32(layout.rows)*layout.cell; got != want {
		t.Errorf("two rows height = %v, want %v", got, want)
	}
}

// TestMosaicTilesAlignToChunkBoundaries 验证格子与实际分块一一对应：
// 4 个分块就是 4 格格子。第一块完整下载后只有第一格是满格；第二块
// 半程时第二格为半满，不会混入其它分块的字节。
func TestMosaicTilesAlignToChunkBoundaries(t *testing.T) {
	const (
		total    = int64(50128896)
		chunkLen = int64(12532224)
		chunks   = 4
	)
	ranges := make([]int64, 0, 2*chunks)
	for i := 0; i < chunks; i++ {
		start := int64(i) * chunkLen
		ranges = append(ranges, start, start+chunkLen-1)
	}
	m := newChunkMosaic("aligned")
	m.resizeForTotal(total)
	mosaicApply(m, []int64{chunkLen, 0, 0, 0}, ranges, total)

	m.mu.Lock()
	blocks := m.blocks
	m.mu.Unlock()
	if blocks != chunks {
		t.Fatalf("blocks = %d, want %d (one tile per chunk)", blocks, chunks)
	}
	got := mosaicCovered(m)
	want := []float64{1, 0, 0, 0}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("tile %d = %v, want %v", i, got[i], want[i])
		}
	}

	// 第一块完整、第二块半程：第二格显示半满。
	mosaicApply(m, []int64{chunkLen, chunkLen / 2, 0, 0}, ranges, total)
	got = mosaicCovered(m)
	want = []float64{1, 0.5, 0, 0}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("half: tile %d = %v, want %v", i, got[i], want[i])
		}
	}
}

// TestMosaicTilesAlignToUnequalChunks 验证不等长分块同样一块一格，
// 且每格进度按各自分块的长度计算。
func TestMosaicTilesAlignToUnequalChunks(t *testing.T) {
	const total = int64(3 * blockSize)
	ranges := []int64{0, blockSize - 1, blockSize, total - 1}
	m := newChunkMosaic("unequal")
	m.resizeForTotal(total)
	mosaicApply(m, []int64{blockSize, blockSize}, ranges, total)

	m.mu.Lock()
	blocks := m.blocks
	m.mu.Unlock()
	if blocks != 2 {
		t.Fatalf("blocks = %d, want 2 (one tile per chunk)", blocks)
	}
	got := mosaicCovered(m)
	want := []float64{1, 0.5}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("tile %d = %v, want %v", i, got[i], want[i])
		}
	}
}

// TestMosaicTilesStayWithinCap 验证分块数多于上限时相邻分块被合并，
// 格子总数仍不超过 maxTiles。
func TestMosaicTilesStayWithinCap(t *testing.T) {
	const chunks = maxTiles + 100
	const total = int64(chunks) * blockSize
	ranges := mosaicRangesFor(total, chunks)
	progress := make([]int64, chunks)
	for i := range progress {
		progress[i] = blockSize
	}
	m := newChunkMosaic("huge")
	m.resizeForTotal(total)
	mosaicApply(m, progress, ranges, total)

	m.mu.Lock()
	blocks := m.blocks
	m.mu.Unlock()
	if blocks != maxTiles {
		t.Fatalf("blocks = %d, want %d", blocks, maxTiles)
	}
	// 合并后所有分块都已写满，格子应全部显示为满格。
	for i, frac := range mosaicCovered(m) {
		if frac != 1 {
			t.Fatalf("tile %d = %v, want 1", i, frac)
		}
	}
}

// TestMosaicGeometryFitsPanel 验证瓦片墙的几何：每一格都落在面板内、
// 互不重叠，而且一格不多一格不少地画出来。布局算错时最容易出的问题
// 就是最后一行被挤出可视区域（少画几格），这里逐格断言。
func TestMosaicGeometryFitsPanel(t *testing.T) {
	const total = 64 * blockSize
	for _, chunks := range []int{1, 2, 4, 8, 46, 47, 100, 512} {
		m := newChunkMosaic("geo")
		mosaicApply(m, make([]int64, chunks), mosaicRangesFor(total, chunks), total)
		m.mu.Lock()
		layout := m.layout
		covered := append([]float64(nil), m.covered...)
		m.mu.Unlock()

		// 面板宽度取设计宽度、高度取布局给出的高度——真实布局就是这样。
		r := ui.Rect{X: 0, Y: 0, W: mosaicDesignWidth, H: float32(layout.rows) * layout.cell}
		geo := mosaicGeometryFor(layout, r)
		seen := make([]ui.Rect, 0, len(covered))
		for i := range covered {
			rect, ok := geo.rect(i, r)
			if !ok {
				t.Fatalf("chunks=%d: tile %d 落在面板外", chunks, i)
			}
			for _, prev := range seen {
				if rectOverlaps(prev, rect) {
					t.Fatalf("chunks=%d: tile %d 与前面的格子重叠", chunks, i)
				}
			}
			seen = append(seen, rect)
		}
		if len(seen) != len(covered) {
			t.Fatalf("chunks=%d: 画出 %d 格, 期望 %d 格", chunks, len(seen), len(covered))
		}
	}
}

// TestHTTPDetailsPanelShowsFieldsAndUpdates 校验 HTTP 详情面板展示状态、
// 进度、速度、ETA、错误、分块/续传/校验字段，并随事件快照更新。
func TestHTTPDetailsPanelShowsFieldsAndUpdates(t *testing.T) {
	setTestLocale(t, "zh-Hans")
	tk := &api.Task{
		ID: "http-1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Protocol: "http", Status: api.StatusDownloading,
		TotalSize: 1000, Downloaded: 250, ChunkCount: 4, MinChunkSize: 256,
		SupportRange: true, DigestAlgorithm: "md5", Digest: "abc",
		ETag: `"etag-1"`, LastModified: "Wed, 01 Jan 2026 00:00:00 GMT",
		ChunkProgress: []int64{250, 0, 0, 0},
	}
	p := newHTTPDetailsPanel(tk, nopClient{})
	if got := p.lblStatus.Peek(); got != locales.DetailsStatus(locales.TaskRowStatusDownloading()) {
		t.Fatalf("status = %q", got)
	}
	if got := p.lblProgress.Peek(); got != locales.DetailsProgress("25.0%", "250 B", "1000 B") {
		t.Fatalf("progress = %q", got)
	}
	if got := p.lblChunks.Peek(); got != locales.DetailsChunksCount("4") {
		t.Fatalf("chunks = %q", got)
	}
	if got := p.lblMinChunk.Peek(); got != locales.DetailsMinChunk("256 B") {
		t.Fatalf("min chunk = %q", got)
	}
	if got := p.lblResume.Peek(); got != locales.DetailsResume(locales.DetailsYes()) {
		t.Fatalf("resume = %q", got)
	}
	if got := p.lblDigest.Peek(); got != locales.DetailsDigest("md5: abc") {
		t.Fatalf("digest = %q", got)
	}
	if got := p.lblETag.Peek(); got != locales.DetailsETag(`"etag-1"`) {
		t.Fatalf("etag = %q", got)
	}
	if got := p.lblLastModified.Peek(); got != locales.DetailsLastModified("Wed, 01 Jan 2026 00:00:00 GMT") {
		t.Fatalf("last-modified = %q", got)
	}
	if !p.showPause.Peek() || p.showStart.Peek() {
		t.Fatalf("downloading 按钮可见性错误: start=%v pause=%v", p.showStart.Peek(), p.showPause.Peek())
	}

	paused := *tk
	paused.Status = api.StatusPaused
	paused.ErrorMessage = "boom"
	p.updateTask(&paused, 0, false)
	if got := p.lblStatus.Peek(); got != locales.DetailsStatus(locales.TaskRowStatusPaused()) {
		t.Fatalf("paused status = %q", got)
	}
	if !p.showStart.Peek() || p.showPause.Peek() {
		t.Fatalf("paused 按钮可见性错误: start=%v pause=%v", p.showStart.Peek(), p.showPause.Peek())
	}
	if !p.showError.Peek() || p.lblError.Peek() != locales.DetailsError("boom") {
		t.Fatalf("error row = %q (shown=%v)", p.lblError.Peek(), p.showError.Peek())
	}

	running := *tk
	running.Downloaded = 500
	p.updateTask(&running, 2048, true)
	if got := p.lblSpeed.Peek(); got != locales.DetailsSpeed("2.0 KB/s") {
		t.Fatalf("speed = %q", got)
	}
	if got := p.lblProgress.Peek(); got != locales.DetailsProgress("50.0%", "500 B", "1000 B") {
		t.Fatalf("progress after update = %q", got)
	}
}

// TestHTTPDetailsPanelActions 校验详情窗口上的暂停/继续/删除会调用业务侧。
func TestHTTPDetailsPanelActions(t *testing.T) {
	setTestLocale(t, "en")
	svc := &rowActionSvc{}
	tk := &api.Task{ID: "http-act", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusPaused}
	p := newHTTPDetailsPanel(tk, svc)

	p.start()
	if got := svc.startCalls(); len(got) != 1 || got[0] != "http-act" {
		t.Fatalf("start calls = %v", got)
	}
	if p.task.Status != api.StatusDownloading {
		t.Fatalf("optimistic status = %v, want Downloading", p.task.Status)
	}

	p.pause()
	if got := svc.pauseCalls(); len(got) != 1 || got[0] != "http-act" {
		t.Fatalf("pause calls = %v", got)
	}
	if p.task.Status != api.StatusPaused {
		t.Fatalf("optimistic status = %v, want Paused", p.task.Status)
	}

	stubDeleteChoice(t, 1, nil)
	p.deleteSelf()
	if got := svc.deleteCalls(); len(got) != 1 || got[0] != "http-act" {
		t.Fatalf("delete calls = %v", got)
	}
	if files := svc.deleteFilesCalls(); len(files) != 1 || !files[0] {
		t.Fatalf("delete files = %v, want [true]", files)
	}
}

// TestBTDetailsPanelActionButtons 校验 BT 详情面板按任务状态显示操作按钮，
// 且各操作转发到业务侧。
func TestBTDetailsPanelActionButtons(t *testing.T) {
	setTestLocale(t, "en")
	svc := &rowActionSvc{}
	tk := &api.Task{ID: "bt-act", URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		SavePath: "/tmp/bt-act", Protocol: "bt", Status: api.StatusPaused}
	p := newBTDetailsPanel(tk)
	p.svc = svc
	if !p.showStart.Peek() || p.showPause.Peek() {
		t.Fatalf("paused 按钮可见性错误: start=%v pause=%v", p.showStart.Peek(), p.showPause.Peek())
	}

	p.start()
	if got := svc.startCalls(); len(got) != 1 || got[0] != "bt-act" {
		t.Fatalf("bt start calls = %v", got)
	}
	if !p.showPause.Peek() || p.showStart.Peek() {
		t.Fatalf("start 后按钮可见性错误: start=%v pause=%v", p.showStart.Peek(), p.showPause.Peek())
	}

	running := *tk
	running.Status = api.StatusDownloading
	p.updateTask(&running)
	p.pause()
	if got := svc.pauseCalls(); len(got) != 1 || got[0] != "bt-act" {
		t.Fatalf("bt pause calls = %v", got)
	}

	seeding := *tk
	seeding.Status = api.StatusSeeding
	p.updateTask(&seeding)
	if !p.showStopSeeding.Peek() || p.showStart.Peek() {
		t.Fatalf("seeding 按钮可见性错误: start=%v stop=%v", p.showStart.Peek(), p.showStopSeeding.Peek())
	}
	p.stopSeeding()
	if got := svc.stopSeedingCalls(); len(got) != 1 || got[0] != "bt-act" {
		t.Fatalf("bt stopSeeding calls = %v", got)
	}

	completed := *tk
	completed.Status = api.StatusCompleted
	p.updateTask(&completed)
	if !p.showResumeSeeding.Peek() || p.showStopSeeding.Peek() {
		t.Fatalf("completed 按钮可见性错误: resume=%v stop=%v", p.showResumeSeeding.Peek(), p.showStopSeeding.Peek())
	}
	p.resumeSeeding()
	if got := svc.resumeSeedingCalls(); len(got) != 1 || got[0] != "bt-act" {
		t.Fatalf("bt resumeSeeding calls = %v", got)
	}

	stubDeleteChoice(t, 0, nil)
	p.deleteSelf()
	if got := svc.deleteCalls(); len(got) != 1 || got[0] != "bt-act" {
		t.Fatalf("bt delete calls = %v", got)
	}
}
