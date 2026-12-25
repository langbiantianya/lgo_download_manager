// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件已随 internal/ui 迁移到 mygo。删掉的用例与原因:
//   - 用 test.NewApp() 起 Fyne 应用:mygo 的无头测试器不需要 App,纯逻辑
//     用例直接构造 pieceMosaic(元素只在视图里才需要)即可。
//   - 断言 m.palette 由【测试创建面板后】取到:新实现里配色来自绘制阶段
//     拿到的 *ui.Theme(currentPiecePalette(th)),单元测试没有主题对象,
//     所以这里直接注入一份 piecePalette 测颜色计算本身;currentPiecePalette
//     只额外断言 nil 主题时返回零值、不 panic。

package ui

import (
	"image"
	"image/color"
	"math"
	"testing"

	"github.com/egoist/mygo/ui"
)

// pieceTestPalette 是一份三档区分度很高的配色,便于按像素断言。
func pieceTestPalette() piecePalette {
	return piecePalette{
		bg:      color.NRGBA{R: 0, G: 0, B: 0, A: 255},
		primary: color.NRGBA{R: 10, G: 10, B: 10, A: 255},
		success: color.NRGBA{R: 250, G: 250, B: 250, A: 255},
	}
}

// newTestPieceMosaic 构造一个只带数据的最小马赛克(不建元素)。
func newTestPieceMosaic(pal piecePalette, buckets []uint8) *pieceMosaic {
	return &pieceMosaic{
		rev:     ui.NewSignal(0),
		buckets: append([]uint8(nil), buckets...),
		palette: pal,
	}
}

// nrgbaAt 取图像上某个像素的 NRGBA 值。
func nrgbaAt(t *testing.T, img image.Image, x, y int) color.NRGBA {
	t.Helper()
	nrgba, ok := img.(*image.NRGBA)
	if !ok {
		t.Fatalf("image is %T, want *image.NRGBA", img)
	}
	return nrgba.NRGBAAt(x, y)
}

// TestHeatColor 表驱动:0 及以下是背景色,1 及以上是成功色,中间在主色
// 与成功色之间插值。
func TestHeatColor(t *testing.T) {
	pal := pieceTestPalette()
	cases := []struct {
		frac float64
		want color.NRGBA
	}{
		{-1, pal.bg},
		{0, pal.bg},
		{1, pal.success},
		{2, pal.success},
		{0.5, lerpNRGBA(pal.primary, pal.success, 0.5)},
	}
	for _, c := range cases {
		if got := heatColor(pal, c.frac); got != c.want {
			t.Errorf("heatColor(%v) = %+v, want %+v", c.frac, got, c.want)
		}
	}
}

// TestLerpNRGBA 表驱动:两端点原样返回,越界 t 会被夹住。
func TestLerpNRGBA(t *testing.T) {
	a := color.NRGBA{R: 0, G: 10, B: 20, A: 255}
	b := color.NRGBA{R: 100, G: 110, B: 120, A: 128}
	cases := []struct {
		name string
		t    float64
		want color.NRGBA
	}{
		{"clamp-low", -0.5, a},
		{"zero", 0, a},
		{"half", 0.5, color.NRGBA{R: 50, G: 60, B: 70, A: 191}},
		{"one", 1, b},
		{"clamp-high", 1.5, b},
	}
	for _, c := range cases {
		if got := lerpNRGBA(a, b, c.t); got != c.want {
			t.Errorf("%s: lerpNRGBA(_, _, %v) = %+v, want %+v", c.name, c.t, got, c.want)
		}
	}
}

// TestCurrentPiecePalette_NilTheme 防御:没有主题时返回零值而不是 panic。
func TestCurrentPiecePalette_NilTheme(t *testing.T) {
	if got := currentPiecePalette(nil); got != (piecePalette{}) {
		t.Fatalf("currentPiecePalette(nil) = %+v, want the zero palette", got)
	}
}

// TestToNRGBA 表驱动:任意颜色都归一成 NRGBA,nil 返回零值。
func TestToNRGBA(t *testing.T) {
	if got := toNRGBA(nil); got != (color.NRGBA{}) {
		t.Errorf("toNRGBA(nil) = %+v, want zero", got)
	}
	// 半透明预乘色经 NRGBAModel 反预乘后回到非预乘值。
	got := toNRGBA(color.NRGBA{R: 10, G: 20, B: 30, A: 40})
	if want := (color.NRGBA{R: 10, G: 20, B: 30, A: 40}); got != want {
		t.Errorf("toNRGBA = %+v, want %+v", got, want)
	}
}

// TestPieceMosaicColorsByCompletion 校验热力图按完成度着色:没开始的格子
// 是背景色,下载完的是成功色,中间的在主色与成功色之间。
func TestPieceMosaicColorsByCompletion(t *testing.T) {
	pal := pieceTestPalette()
	m := newTestPieceMosaic(pal, []uint8{0, 128, 255})

	const w, h = 120, 40
	img := m.generate(w, h)

	g := layoutPieceGrid(w, 3, pieceMosaicCell, h)
	wants := []color.NRGBA{
		pal.bg,
		heatColor(pal, 128.0/255.0),
		pal.success,
	}
	for i, want := range wants {
		col, row := i%g.cols, i/g.cols
		x := int(float64(col)*g.pitch + g.tile/2)
		y := int(float64(row)*g.pitch + g.tile/2)
		if got := nrgbaAt(t, img, x, y); got != want {
			t.Errorf("tile %d color = %+v, want %+v", i, got, want)
		}
	}
}

// TestPieceMosaicEmptyIsBackground 校验还没有分片数据时热力图是干净的
// 背景色,而不是画出一堆「未下载」的假块。
func TestPieceMosaicEmptyIsBackground(t *testing.T) {
	pal := pieceTestPalette()
	m := newTestPieceMosaic(pal, nil)

	img := m.generate(64, 32)
	for y := 0; y < 32; y++ {
		for x := 0; x < 64; x++ {
			if got := nrgbaAt(t, img, x, y); got != pal.bg {
				t.Fatalf("pixel (%d,%d) = %+v, want the background %+v", x, y, got, pal.bg)
			}
		}
	}
}

// TestPieceMosaicFillsEveryBucket 校验每个分片桶都画出了格子:少画一块
// 就意味着那一段文件的进度被吞掉了。
func TestPieceMosaicFillsEveryBucket(t *testing.T) {
	const n = 64
	buckets := make([]uint8, n)
	for i := range buckets {
		buckets[i] = uint8(i * 4)
	}
	m := newTestPieceMosaic(pieceTestPalette(), buckets)

	const w, h = 400, 200
	img := m.generate(w, h)

	seen := map[color.NRGBA]int{}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			seen[nrgbaAt(t, img, x, y)]++
		}
	}
	// 64 个桶里 0 号是背景色,其余 63 个完成度各不相同(加上背景色共 64 种)。
	if len(seen) < n {
		t.Errorf("rendered %d distinct colors, want at least %d", len(seen), n)
	}
}

// TestPieceMosaicKeepsBucketCount 校验更新后桶数与传入的一致。
func TestPieceMosaicKeepsBucketCount(t *testing.T) {
	m := newTestPieceMosaic(pieceTestPalette(), nil)
	buckets := []uint8{1, 2, 3, 4, 5}
	m.update(buckets, len(buckets))
	got, _ := m.snapshot()
	if len(got) != len(buckets) {
		t.Fatalf("buckets = %d, want %d", len(got), len(buckets))
	}
	for i := range buckets {
		if got[i] != buckets[i] {
			t.Errorf("bucket %d = %d, want %d", i, got[i], buckets[i])
		}
	}
}

// TestPieceMosaicShrinksBucketSnapshot 校验新的采样比旧采样短时不会残留
// 上一次的尾部桶。
func TestPieceMosaicShrinksBucketSnapshot(t *testing.T) {
	m := newTestPieceMosaic(pieceTestPalette(), nil)
	m.update([]uint8{1, 2, 3, 4, 5}, 5)
	m.update([]uint8{9, 8}, 2)
	got, _ := m.snapshot()
	if len(got) != 2 || got[0] != 9 || got[1] != 8 {
		t.Fatalf("buckets = %v, want [9 8]", got)
	}
}

// TestPieceMosaicUpdateSkipsIdentical 校验相同数据不推进版本号(轮询每秒
// 一次,数据没变就不该重画)。
func TestPieceMosaicUpdateSkipsIdentical(t *testing.T) {
	m := newTestPieceMosaic(pieceTestPalette(), []uint8{1, 2, 3})
	m.mu.Lock()
	before := m.version
	m.mu.Unlock()
	m.update([]uint8{1, 2, 3}, 3)
	m.mu.Lock()
	after := m.version
	m.mu.Unlock()
	if after != before {
		t.Fatal("identical buckets should not bump the version")
	}
}

// TestLayoutPieceGridDynamicHeight 校验格子少时容器高度随行数收缩,不撑满上限。
func TestLayoutPieceGridDynamicHeight(t *testing.T) {
	g := layoutPieceGrid(560, 3, pieceMosaicCell, pieceMosaicMaxHeight)
	if g.rows != 1 || g.height >= pieceMosaicMaxHeight/2 {
		t.Fatalf("few pieces: rows = %d, height = %v, want one short row", g.rows, g.height)
	}
	if g.cols <= g.rows || g.cols <= 3 {
		t.Fatalf("cols = %d, want width-derived column count so tiles stay near base size", g.cols)
	}
	// 多几行但仍在高度上限内时,高度等于整幅马赛克的真实高度。
	g2 := layoutPieceGrid(200, 40, pieceMosaicCell, pieceMosaicMaxHeight)
	if g2.height >= pieceMosaicMaxHeight {
		t.Fatalf("40 pieces height = %v, want below max height", g2.height)
	}
	if g2.rows*g2.cols < 40 {
		t.Fatalf("grid %dx%d cannot hold 40 tiles", g2.cols, g2.rows)
	}
}

// TestLayoutPieceGridScalesToFitHeight 校验分片很多时高度不超过上限,且行内铺满宽度。
func TestLayoutPieceGridScalesToFitHeight(t *testing.T) {
	for _, w := range []float64{320, 560, 1000} {
		const n = 2500
		g := layoutPieceGrid(w, n, pieceMosaicCell, pieceMosaicMaxHeight)
		if g.height > pieceMosaicMaxHeight {
			t.Errorf("w=%v: height = %v, want <= %d", w, g.height, pieceMosaicMaxHeight)
		}
		if g.cols*g.rows < n {
			t.Errorf("w=%v: grid %dx%d cannot hold %d tiles", w, g.cols, g.rows, n)
		}
		if right := (float64(g.cols) - 0.2) * g.pitch; math.Abs(right-w) > 1e-9 {
			t.Errorf("w=%v: full row right edge = %v, want flush with width %v", w, right, w)
		}
		// 再多一行时高度就会超上限,说明格子已在高度限制内放到最大。
		moreRows := g.rows + 1
		moreCols := (n + moreRows - 1) / moreRows
		pitch := w / (float64(moreCols) - 0.2)
		if nextH := float64(moreRows)*pitch - pitch/5; nextH <= pieceMosaicMaxHeight {
			t.Errorf("w=%v: %d rows need height %v, could fit larger tiles than %dx%d",
				w, moreRows, nextH, g.cols, g.rows)
		}
	}
}

// TestPieceMosaicGenerateIsSafeForTinyCanvas 校验画布很小时不会越界。
func TestPieceMosaicGenerateIsSafeForTinyCanvas(t *testing.T) {
	m := newTestPieceMosaic(pieceTestPalette(), []uint8{0, 255, 128, 64})
	for _, size := range []image.Point{{0, 0}, {1, 1}, {3, 2}} {
		img := m.generate(size.X, size.Y)
		if img.Bounds().Dx() != size.X || img.Bounds().Dy() != size.Y {
			t.Errorf("generate(%d,%d) bounds = %v", size.X, size.Y, img.Bounds())
		}
	}
}

func TestPieceMosaicExpandsToRealPieceCount(t *testing.T) {
	pal := pieceTestPalette()
	src := make([]uint8, 1024)
	for i := 0; i < 512; i++ {
		src[i] = 255
	}
	m := newTestPieceMosaic(pal, nil)
	m.update(src, 2500)

	got, _ := m.snapshot()
	if len(got) != 2500 {
		t.Fatalf("展开后格子数 = %d, want 2500", len(got))
	}
	for i, v := range got {
		want := uint8(0)
		if i < 1250 {
			want = 255
		}
		if v != want {
			t.Fatalf("格子 %d = %d, want %d", i, v, want)
		}
	}

	// 全满数据下最后一个格子必须画在画布上（此前高度收缩不足时尾部会被 break 丢弃）。
	m.update([]uint8{255}, 2500)
	const w, h = 560, 180
	img := m.generate(w, h)
	g := layoutPieceGrid(w, 2500, pieceMosaicCell, h)
	lastCol, lastRow := 2499%g.cols, 2499/g.cols
	lastX := int(float64(lastCol)*g.pitch + g.tile/2)
	lastY := int(float64(lastRow)*g.pitch + g.tile/2)
	if got := nrgbaAt(t, img, lastX, lastY); got != pal.success {
		t.Errorf("最后一个格子像素 = %+v, want %v", got, pal.success)
	}
	// 完整行的最后一格右边缘与画布右边缘齐平,第一行底部以上都有内容。
	rightX := int(float64(g.cols-1)*g.pitch + g.tile - 1)
	if got := nrgbaAt(t, img, rightX, int(g.tile/2)); got != pal.success {
		t.Errorf("首行最右侧格子像素 = %+v, want %v(宽度铺满)", got, pal.success)
	}
}
