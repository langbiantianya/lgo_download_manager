// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"slices"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// pieceMosaicCell 是热力图格子的基准边长(逻辑像素 DIP),缝隙取格子边长的四分之一。
// 和 HTTP 面板的字节马赛克同一套视觉语言:小方块 + 一格缝。
const pieceMosaicCell = 16

// pieceMosaicMaxHeight 是热力图的高度上限(逻辑像素 DIP)。格子不多时容器高度
// 随行数收缩;格子排不满高度上限时按自然高度显示,超出时缩小格子以铺满宽度。
const pieceMosaicMaxHeight = 180

// pieceMosaic 把 BT 的分片级进度画成一幅热力马赛克图。
//
// 数据来自 api.BTDetail.PieceBuckets:全部分片按等宽聚合成的桶,
// 每桶一个字节(0=未开始,255=完整),值是桶内已下载字节的占比。颜色按
// 完成度渐变——没开始的用输入框背景色(融进面板底色),进行中的从主题
// 主色渐变到成功色,下载完的用成功色(绿)。
//
// 分片是 BT 天然的进度单位:每个分片独立校验、独立传输,哪块下完了
// 与整体进度无关。按分片画才能看出「哪些区段已经拿到手」,这正是
// 字节马赛克在 BT 上做不到的(BT 没有连续的字节区间概念)。
//
// 整幅图先算成一张位图,再由元素在绘制阶段贴上去:1024 个分片桶如果
// 每块都做成 widget,每秒轮询一次就要重建上千个元素;一张位图只有一个
// 元素,重画只是重新生成像素。位图按设备像素生成、按 DIP 贴回,所以在
// 任意缩放下都是清晰的方块。
type pieceMosaic struct {
	// el 是热力图本体(一个纯绘制元素),交给详情面板摆放。
	el ui.Element

	// rev 在分片数据变化时加一。它只用来触发下面那个 Effect 重画:
	// 后台 goroutine 不能直接碰 UI,只能写信号。
	rev *ui.Signal[int]

	// mu 保护 buckets/palette/logical/version:更新跑在后台轮询
	// goroutine 上,生成跑在绘制阶段,两边都要碰这些数据。
	mu      sync.Mutex
	buckets []uint8
	palette piecePalette
	// logical 是元素最后一次绘制时的 DIP 宽度,供 scale 换算用。
	logical float64
	// height 是热力图容器的动态高度(DIP),跟随宽度与分片数变化且不超过上限。
	height *ui.Signal[float32]
	// version 每次 buckets 变化加一,位图缓存据此判断是否过期。
	version int

	// bmu 保护下面这张缓存位图:绘制阶段同一块区域可能连着画几帧,
	// 数据没变就不该重新生成像素。
	bmu       sync.Mutex
	bm        *ui.Bitmap
	bmW, bmH  int
	bmVersion int
	bmPalette piecePalette
}

// piecePalette 是画热力图要用的三个主题色。绘制阶段才去问主题
// (主题色是随亮/暗切换的令牌),取好后存下来算像素用。
type piecePalette struct {
	bg      color.NRGBA
	primary color.NRGBA
	success color.NRGBA
}

// newPieceMosaic 创建一个空的热力图。
//
// 元素只能在视图函数里创建,所以这里建好元素并把绘制函数挂上去;
// 之后的刷新只写信号、由 Effect 触发 Repaint。
func newPieceMosaic() *pieceMosaic {
	m := &pieceMosaic{
		rev:    ui.NewSignal(0),
		height: ui.NewSignal(float32(pieceMosaicCell)),
	}
	m.el = ui.Box().
		Style(s.Dynamic(func() s.Attr {
			return s.Of(s.Width(s.Fill), s.Height(m.height.Get()), s.MaxHeight(pieceMosaicMaxHeight))
		})).
		Draw(m.paint)
	ui.Effect(func() {
		m.rev.Get()
		m.el.Repaint()
	})
	// 容器宽度铺满父级,拿到实际布局宽度后按行数推算高度;高度只在数值变化时
	// 才写回信号,避免 Size 同时监听高度引起的重复触发。
	size := m.el.Size()
	ui.Effect(func() {
		m.rev.Get()
		w := float64(size.Get().Width)
		if w <= 0 {
			return
		}
		m.mu.Lock()
		n := len(m.buckets)
		m.mu.Unlock()
		h := float32(layoutPieceGrid(w, n, pieceMosaicCell, pieceMosaicMaxHeight).height)
		if m.height.Peek() != h {
			m.height.Set(h)
		}
	})
	return m
}

// content 返回热力图本体,交给详情面板摆放。
func (m *pieceMosaic) content() ui.Element { return m.el }

// expandBuckets 把最多 maxPieceBuckets 个聚合桶按等距映射展开成 totalPieces
// 个格子（一片一格）。totalPieces 无效时保持桶原样。
func expandBuckets(buckets []uint8, totalPieces int) []uint8 {
	if len(buckets) == 0 {
		return nil
	}
	if totalPieces <= 0 || totalPieces == len(buckets) {
		return append([]uint8(nil), buckets...)
	}
	out := make([]uint8, totalPieces)
	for i := range out {
		out[i] = buckets[i*len(buckets)/totalPieces]
	}
	return out
}

// update 用一次分片采样刷新热力图。后端桶数最多 1024，这里按真实分片总数
// totalPieces 展开，使马赛克格子总数与实际分片数一致（每桶颜色映射到对应分片）。
func (m *pieceMosaic) update(buckets []uint8, totalPieces int) {
	next := expandBuckets(buckets, totalPieces)
	m.mu.Lock()
	changed := !slices.Equal(m.buckets, next)
	if changed {
		m.buckets = append(m.buckets[:0], next...)
		m.version++
	}
	m.mu.Unlock()
	// BT 详情每秒轮询一次,但完成中的分片通常不会每秒变化。数据没变
	// 就不写信号,也就不会有重画。
	if changed {
		m.rev.Update(func(v int) int { return v + 1 })
	}
}

// snapshot 复制一份当前的分片数据与配色,供绘制阶段使用。
func (m *pieceMosaic) snapshot() ([]uint8, piecePalette) {
	m.mu.Lock()
	defer m.mu.Unlock()
	buckets := make([]uint8, len(m.buckets))
	copy(buckets, m.buckets)
	return buckets, m.palette
}

// paint 在绘制阶段把热力图贴到元素盒子里。
//
// Draw 的矩形是 DIP,而格子边长按逻辑像素定义:先换算成屏幕像素生成
// 位图,再按 FillBox 贴回同一个矩形,得到 1:1 的像素对应。
func (m *pieceMosaic) paint(p *ui.Painter, r ui.Rect) {
	if r.W <= 0 || r.H <= 0 || p == nil {
		return
	}
	scale := float64(p.Scale())
	if scale <= 0 {
		scale = 1
	}
	w := int(math.Round(float64(r.W) * scale))
	h := int(math.Round(float64(r.H) * scale))
	if w <= 0 || h <= 0 {
		return
	}
	if bm := m.bitmap(w, h, p.Theme(), float64(r.W)); bm != nil {
		p.Image(bm, r, ui.FillBox)
	}
}

// bitmap 返回当前尺寸/数据下该显示的位图,只在确实变化时才重新生成。
func (m *pieceMosaic) bitmap(w, h int, th *ui.Theme, logicalWidth float64) *ui.Bitmap {
	pal := currentPiecePalette(th)
	m.mu.Lock()
	m.logical = logicalWidth
	m.palette = pal
	ver := m.version
	m.mu.Unlock()

	m.bmu.Lock()
	defer m.bmu.Unlock()
	if m.bm != nil && m.bmW == w && m.bmH == h && m.bmVersion == ver && m.bmPalette == pal {
		return m.bm
	}
	m.bm = ui.NewBitmap(m.generate(w, h))
	m.bmW, m.bmH = w, h
	m.bmVersion = ver
	m.bmPalette = pal
	return m.bm
}

// generate 画出整幅热力图。w/h 是屏幕像素,不是逻辑像素。
func (m *pieceMosaic) generate(w, h int) image.Image {
	if w < 0 {
		w = 0
	}
	if h < 0 {
		h = 0
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	buckets, pal := m.snapshot()
	// 底色:和输入框背景一致,没下载的部分融进面板里。
	fill := &image.Uniform{C: pal.bg}
	draw.Draw(img, img.Bounds(), fill, image.Point{}, draw.Src)
	if len(buckets) == 0 || w <= 0 || h <= 0 {
		return img
	}

	// 格子基准尺寸按逻辑像素定义,画布是屏幕像素,先换算比例。高度上限取
	// 画布实际高度,保证容器高度取整后所有格子仍完整落在画布内。
	g := layoutPieceGrid(float64(w), len(buckets), pieceMosaicCell*m.scale(w), float64(h))
	for i, b := range buckets {
		col := i % g.cols
		row := i / g.cols
		x := int(math.Round(float64(col) * g.pitch))
		y := int(math.Round(float64(row) * g.pitch))
		right := int(math.Round(float64(col)*g.pitch + g.tile))
		bottom := int(math.Round(float64(row)*g.pitch + g.tile))
		if x >= w || y >= h {
			break
		}
		if right > w {
			right = w
		}
		if bottom > h {
			bottom = h
		}
		if right <= x || bottom <= y {
			continue
		}
		fill.C = heatColor(pal, float64(b)/255)
		draw.Draw(img, image.Rect(x, y, right, bottom), fill, image.Point{}, draw.Src)
	}
	return img
}

// scale 返回屏幕像素与逻辑像素的比例。
func (m *pieceMosaic) scale(deviceWidth int) float64 {
	m.mu.Lock()
	logical := m.logical
	m.mu.Unlock()
	if logical <= 0 || deviceWidth <= 0 {
		return 1
	}
	s := float64(deviceWidth) / logical
	if s <= 0 {
		return 1
	}
	return s
}

// pieceGrid 描述热力马赛克的排布几何:列数、行数、步距(格子边长+缝隙)、
// 格子边长、缝隙与整幅高度,长度单位与传入宽度一致。
type pieceGrid struct {
	cols, rows int
	pitch      float64
	tile, gap  float64
	height     float64
}

// layoutPieceGrid 按可用宽度、格子数与高度上限计算马赛克排布。
// 每一行从左往右均匀铺满整个宽度(最后一个完整行的右边缘恰好落在 w 上),
// 格子始终保持正方形;自然高度不超过 maxH 时高度随行数收缩,超过时缩小
// 格子(等比缩小缝隙)直到整幅高度落入上限内。
func layoutPieceGrid(w float64, n int, baseCell, maxH float64) pieceGrid {
	grid := func(cols, rows int) pieceGrid {
		// 缝隙取步距的 1/5(即格子边长的 1/4),此时
		// cols*tile + (cols-1)*gap = (cols-0.2)*pitch = w。
		pitch := w / (float64(cols) - 0.2)
		gap := pitch / 5
		return pieceGrid{
			cols:   cols,
			rows:   rows,
			pitch:  pitch,
			tile:   pitch - gap,
			gap:    gap,
			height: float64(rows)*pitch - gap,
		}
	}
	if w <= 0 || maxH <= 0 {
		return pieceGrid{cols: 1}
	}
	if n <= 0 {
		g := grid(1, 1)
		g.height = baseCell
		return g
	}

	basePitch := baseCell * 1.25
	cols0 := int(math.Round(w / basePitch))
	if cols0 < 1 {
		cols0 = 1
	}
	rows0 := (n + cols0 - 1) / cols0
	if g := grid(cols0, rows0); g.height <= maxH {
		return g
	}

	// 高度超限时二分最大的可容纳行数:行数越多列数越少、格子越大,
	// 这样能在高度限制内把格子保留得尽量大。
	lo, hi := 1, rows0
	for lo < hi {
		mid := (lo + hi + 1) / 2
		cols := (n + mid - 1) / mid
		if grid(cols, mid).height <= maxH {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	cols := (n + lo - 1) / lo
	g := grid(cols, lo)
	if g.height > maxH {
		// 兜底:仅当高度上限连一行都放不下时整体压缩间距与格子。
		k := maxH / g.height
		g.tile *= k
		g.gap *= k
		g.pitch *= k
		g.height = maxH
	}
	return g
}

// heatColor 按完成度取色:没开始的用背景色,下载完的用成功色,中间的
// 在主色与成功色之间线性插值——这样一眼就能分出「没动」「在传」「好了」。
func heatColor(pal piecePalette, frac float64) color.NRGBA {
	switch {
	case frac <= 0:
		return pal.bg
	case frac >= 1:
		return pal.success
	default:
		return lerpNRGBA(pal.primary, pal.success, frac)
	}
}

// lerpNRGBA 在两个颜色之间线性插值。
func lerpNRGBA(a, b color.NRGBA, t float64) color.NRGBA {
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	mix := func(x, y uint8) uint8 {
		return uint8(float64(x) + (float64(y)-float64(x))*t)
	}
	return color.NRGBA{
		R: mix(a.R, b.R),
		G: mix(a.G, b.G),
		B: mix(a.B, b.B),
		A: mix(a.A, b.A),
	}
}

// currentPiecePalette 取当前主题下的三个颜色。
//
// mygo 的主题色是随亮/暗切换的令牌,必须由绘制阶段拿到的主题解析成
// 具体颜色,才好在 CPU 上做逐通道插值。
func currentPiecePalette(th *ui.Theme) piecePalette {
	if th == nil {
		return piecePalette{}
	}
	resolve := func(c s.Color) color.NRGBA {
		r := th.Resolve(c)
		return toNRGBA(color.NRGBA{R: r.R, G: r.G, B: r.B, A: r.A})
	}
	return piecePalette{
		bg:      resolve(s.Palette.Surface),
		primary: resolve(s.Palette.Accent),
		success: resolve(s.Palette.Success),
	}
}

// toNRGBA 把任意颜色转成 NRGBA,方便做逐通道插值。
func toNRGBA(c color.Color) color.NRGBA {
	if c == nil {
		return color.NRGBA{}
	}
	return color.NRGBAModel.Convert(c).(color.NRGBA)
}
