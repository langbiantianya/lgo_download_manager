// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc"

	"lgo_download_manager/locales"
)

// blockSize 是「完全没有分块信息」时的兜底粒度（1 MiB）：任务还没开始
// 下载、既没有分块布局也没有分块进度时，只能按文件大小粗略切格子。
const blockSize int64 = 1 << 20

// maxTiles 限制马赛克中的格子数量，避免为超大文件绘制成千上万个方格。
// 正常路径下一格就是一个实际分块，格子数与分块数一致；只有分块数
// 多于上限时才把相邻分块合并成组。
const maxTiles = 1024

// tileSize 是每个格子的最小边长（以 DIP 为单位）。
// 小方块会排列成一面瓦片墙。
const tileSize = 12

// maxCellSize 是格子边长的上限（以 DIP 为单位）。分块很少时格子会
// 相应放大以填满面板，但不超过这个上限，避免出现几个巨大的方块。
const maxCellSize = 32

// mosaicDesignWidth 是瓦片墙的设计宽度（DIP）。格子边长按它与列数
// 的比例计算，实际面板更窄时整体等比缩小。
const mosaicDesignWidth = 560

// chunkMosaicColumns keeps the raster layout stable across redraws. The actual
// width determines the tile size on high-DPI displays.
const chunkMosaicColumns = 46

// mosaicThrottle 是两次瓦片重建之间的最小间隔。进度事件远密于此，
// 而每次重建都要重算最多 maxTiles 个瓦片的覆盖比例。
const mosaicThrottle = 400 * time.Millisecond

// chunkMosaic 将文件渲染为一面由小方块组成的瓦片墙。
// 格子与引擎的实际分块一一对应：分块布局随文件大小、线程数、最小分块
// 大小而变，格子数必须跟着它变，不能用固定粒度的网格去套——否则显示
// 的块数与实际分块数对不上。已完成的分块染为绿色；部分完成的分块使用
// 主题的主色；空白范围使用面板的背景色。
//
// mygo 没有 Fyne 的 canvas.Raster：整面墙由 ui.Box().Draw 一次画出，
// 绘制代码在元素画布里直接填矩形。数据变化时只递增 rev 信号，一个
// ui.Effect 读取它并调用 Repaint——不会为最多 1024 个格子分别创建元素。
type chunkMosaic struct {
	total   int64
	blocks  int
	covered []float64
	layout  mosaicLayout
	palette chunkMosaicPalette

	// mu 串行化全部内部状态：update/resizeForTotal 会被事件派发与视图
	// 建立并发调用，绘制函数也在主线程上读同一份数据。
	mu sync.Mutex

	// seq 每次 update() 递增；补渲染捕获自己的值，若期间已有更新的
	// 输入到达就放弃补渲染，避免把旧状态盖回去。
	seq uint64

	// applied* 是上一次实际重建瓦片所用的输入，用于跳过重复渲染。
	appliedAt     time.Time
	appliedProg   []int64
	appliedRanges []int64
	appliedTotal  int64

	// pending* 是节流窗口内被丢弃的最新输入；窗口结束后由 flushPending
	// 补渲染一次，保证最终状态不会因为落在窗口内而永久丢失。
	pending       bool
	pendingSeq    uint64
	pendingProg   []int64
	pendingRanges []int64
	pendingTotal  int64
	flushTimer    *time.Timer

	// rev 是重绘信号：覆盖数据变化后递增，视图里的 Effect 读到就重画。
	rev *ui.Signal[uint64]
	// height 是瓦片墙的高度（DIP），行数变化时跟着变。
	height *ui.Signal[float32]
	// el 是绘制瓦片墙的元素，由 content 建立。
	el ui.Element
	// post 把一次重建投递到主线程（真实窗口里是 *mygo.Window.Update）；
	// 直接构造马赛克的测试走同步执行。
	post func(func())
}

type chunkMosaicPalette struct {
	empty   s.Color
	primary s.Color
	success s.Color
}

// httpDetailsPanel 是 HTTP/FTP 等普通任务的详情面板：状态/进度/速度/
// ETA/错误/分块/校验字段随事件流实时刷新，顶部提供暂停/继续/删除操作。
type httpDetailsPanel struct {
	svc  rpc.Client
	task *api.Task
	win  *mygo.Window

	mosaic   *chunkMosaic
	curSpeed float64

	lblStatus       *ui.Signal[string]
	lblProgress     *ui.Signal[string]
	lblSpeed        *ui.Signal[string]
	lblEta          *ui.Signal[string]
	lblError        *ui.Signal[string]
	lblChunks       *ui.Signal[string]
	lblMinChunk     *ui.Signal[string]
	lblResume       *ui.Signal[string]
	lblDigest       *ui.Signal[string]
	lblETag         *ui.Signal[string]
	lblLastModified *ui.Signal[string]
	showStart       *ui.Signal[bool]
	showPause       *ui.Signal[bool]
	showError       *ui.Signal[bool]
}

func newHTTPDetailsPanel(t *api.Task, svc rpc.Client) *httpDetailsPanel {
	p := &httpDetailsPanel{
		svc:             svc,
		mosaic:          newChunkMosaic(t.ID),
		lblStatus:       ui.NewSignal(""),
		lblProgress:     ui.NewSignal(""),
		lblSpeed:        ui.NewSignal(""),
		lblEta:          ui.NewSignal(""),
		lblError:        ui.NewSignal(""),
		lblChunks:       ui.NewSignal(""),
		lblMinChunk:     ui.NewSignal(""),
		lblResume:       ui.NewSignal(""),
		lblDigest:       ui.NewSignal(""),
		lblETag:         ui.NewSignal(""),
		lblLastModified: ui.NewSignal(""),
		showStart:       ui.NewSignal(false),
		showPause:       ui.NewSignal(false),
		showError:       ui.NewSignal(false),
	}
	if t != nil {
		cp := *t
		p.task = &cp
		p.mosaic.resizeForTotal(t.TotalSize)
		p.mosaic.update(t.ChunkProgress, t.ChunkRanges, t.TotalSize)
	}
	p.refresh()
	return p
}

func taskStatusText(t *api.Task) string {
	if t == nil {
		return "-"
	}
	switch t.Status {
	case api.StatusPending:
		return locales.TaskRowStatusPending()
	case api.StatusDownloading:
		return locales.TaskRowStatusDownloading()
	case api.StatusPaused:
		return locales.TaskRowStatusPaused()
	case api.StatusSeeding:
		return locales.TaskRowStatusSeeding()
	case api.StatusCompleted:
		return locales.TaskRowStatusCompleted()
	case api.StatusFileLost:
		return locales.TaskRowStatusFilelost()
	case api.StatusFailed:
		if reason := errorKindText(t.ErrorKind); reason != "" {
			return locales.TaskRowStatusFailedWith(reason)
		}
		return locales.TaskRowStatusFailed()
	}
	return string(t.Status)
}

func (p *httpDetailsPanel) refresh() {
	t := p.task
	if t == nil {
		return
	}
	p.lblStatus.Set(locales.DetailsStatus(taskStatusText(t)))
	progress := "-"
	if t.TotalSize > 0 {
		progress = fmt.Sprintf("%.1f%%", float64(t.Downloaded)*100/float64(t.TotalSize))
	}
	p.lblProgress.Set(locales.DetailsProgress(
		progress, formatBytes(t.Downloaded), taskSizeText(t.TotalSize)))
	p.lblSpeed.Set(locales.DetailsSpeed(formatBPS(p.curSpeed)))
	p.lblEta.Set(locales.DetailsEta(etaText(t, p.curSpeed)))
	if t.ErrorMessage != "" {
		p.lblError.Set(locales.DetailsError(t.ErrorMessage))
		p.showError.Set(true)
	} else {
		p.lblError.Set("")
		p.showError.Set(false)
	}
	p.lblChunks.Set(locales.DetailsChunksCount(strconv.Itoa(t.ChunkCount)))
	p.lblMinChunk.Set(locales.DetailsMinChunk(formatBytes(t.MinChunkSize)))
	resume := locales.DetailsNo()
	if t.SupportRange {
		resume = locales.DetailsYes()
	}
	p.lblResume.Set(locales.DetailsResume(resume))
	digest := "-"
	if t.Digest != "" {
		digest = t.Digest
		if t.DigestAlgorithm != "" {
			digest = t.DigestAlgorithm + ": " + t.Digest
		}
	}
	p.lblDigest.Set(locales.DetailsDigest(digest))
	etag := t.ETag
	if etag == "" {
		etag = "-"
	}
	p.lblETag.Set(locales.DetailsETag(etag))
	lastModified := t.LastModified
	if lastModified == "" {
		lastModified = "-"
	}
	p.lblLastModified.Set(locales.DetailsLastModified(lastModified))
	p.showPause.Set(t.Status == api.StatusDownloading)
	p.showStart.Set(t.Status == api.StatusPending || t.Status == api.StatusPaused ||
		t.Status == api.StatusFailed || t.Status == api.StatusFileLost)
}

// updateTask 用事件里的任务快照刷新面板；hasSpeed 为真时同时更新速度读数。
func (p *httpDetailsPanel) updateTask(t *api.Task, speed float64, hasSpeed bool) {
	if t == nil {
		return
	}
	cp := *t
	p.task = &cp
	if hasSpeed {
		p.curSpeed = speed
	} else if cp.Status != api.StatusDownloading && cp.Status != api.StatusPending {
		p.curSpeed = 0
	}
	p.mosaic.update(t.ChunkProgress, t.ChunkRanges, t.TotalSize)
	p.refresh()
}

func (p *httpDetailsPanel) view() {
	t := p.task
	if t == nil {
		return
	}
	titleStr := locales.DetailsTitle(taskName(t))
	ui.Column().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Gap(8), s.Padding(12))).Children(func() {
		ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
			ui.Text(titleStr).Style(s.Of(s.FontSize(16), s.FontWeight(s.Bold), s.Grow(1)))
			ui.Show(func() bool { return p.showStart.Get() }, func() {
				ui.Button(locales.TaskRowActionStart()).OnClick(func() { p.start() })
			})
			ui.Show(func() bool { return p.showPause.Get() }, func() {
				ui.Button(locales.TaskRowActionPause()).OnClick(func() { p.pause() })
			})
			ui.Button(locales.TaskRowActionDelete()).OnClick(func() { p.deleteSelf() })
		})
		ui.Divider()
		ui.ScrollView().Style(s.Grow(1)).Children(func() {
			ui.Column().Style(s.Of(s.Gap(4))).Children(func() {
				ui.Text(func() string { return p.lblStatus.Get() })
				ui.Text(func() string { return p.lblProgress.Get() })
				ui.Text(func() string { return p.lblSpeed.Get() })
				ui.Text(func() string { return p.lblEta.Get() })
				ui.Show(func() bool { return p.showError.Get() }, func() {
					ui.Text(func() string { return p.lblError.Get() }).
						Style(s.Of(s.TextColor(s.Palette.Danger)))
				})
				ui.Divider()
				ui.Text(locales.DetailsUrl(t.URL))
				ui.Text(locales.DetailsProtocol(t.Protocol))
				ui.Text(locales.DetailsPath(t.SavePath))
				ui.Text(locales.DetailsCreatedAt(formatTime(t.CreatedAt)))
				ui.Text(locales.DetailsCompletedAt(formatTime(t.CompletedAt)))
				ui.Text(uaForTask(t))
				ui.Divider()
				ui.Text(func() string { return p.lblChunks.Get() })
				ui.Text(func() string { return p.lblMinChunk.Get() })
				ui.Text(func() string { return p.lblResume.Get() })
				ui.Text(func() string { return p.lblDigest.Get() })
				ui.Text(func() string { return p.lblETag.Get() })
				ui.Text(func() string { return p.lblLastModified.Get() })
				ui.Divider()
				ui.Text(locales.DetailsSectionChunks()).Style(s.FontWeight(s.Bold))
				p.mosaic.content()
			})
		})
	})
}

func (p *httpDetailsPanel) start() {
	if p.svc == nil || p.task == nil {
		return
	}
	id := p.task.ID
	prev := p.task.Status
	p.task.Status = api.StatusDownloading
	p.refresh()
	if err := p.svc.Start(id); err != nil {
		p.task.Status = prev
		p.refresh()
		showError(p.win, err)
	}
}

func (p *httpDetailsPanel) pause() {
	if p.svc == nil || p.task == nil {
		return
	}
	id := p.task.ID
	prev := p.task.Status
	p.task.Status = api.StatusPaused
	p.refresh()
	if err := p.svc.Pause(id); err != nil {
		p.task.Status = prev
		p.refresh()
		showError(p.win, err)
	}
}

func (p *httpDetailsPanel) deleteSelf() {
	if p.svc == nil || p.task == nil {
		return
	}
	cp := *p.task
	confirmDeleteWith(&cp, p.svc, func() {
		if p.win != nil {
			p.win.Close()
		}
	})
}

// showChunkDetails 打开一个窗口，展示任务的下载进度。
//
// HTTP/FTP 等任务按分块渲染为瓦片墙(参见 chunkMosaic);BT 任务换一套
// 面板——种子哈希、分片、上下行速度、peer 构成、tracker 与文件清单
// (参见 bt_details.go),与 qBittorrent / aria2 的 BT 信息面板一致。
//
// 一个任务只开一个详情窗口:已经开着的把老窗口置前(参见
// details_window.go),不再新开一个。
//
// 返回值是本次新建的 BT 面板(非 BT 任务、或者窗口已存在时为 nil),
// 供测试断言渲染内容。
func showChunkDetails(t *api.Task, svc rpc.Client, parent *mygo.Window) *btDetailsPanel {
	if isBittorrentTask(t) {
		return showBTDetails(t, svc, parent)
	}
	// 同一任务已经开着详情窗口:置前即可,别再开一个一模一样的。
	if focusExistingDetails(t.ID) {
		return nil
	}
	p := newHTTPDetailsPanel(t, svc)
	w := mygo.NewWindow(mygo.WindowOptions{
		Title:     locales.DetailsTitle(taskName(t)),
		Width:     640,
		Height:    460,
		MinWidth:  560,
		MinHeight: 360,
		Parent:    parent,
		Content:   ui.View(p.view),
	})
	p.win = w
	// 节流窗口结束后的补渲染同样要回到主线程。
	p.mosaic.post = w.Update
	w.Show()

	// 先订阅业务事件流拿到 unsub，再登记窗口（登记时会挂上 OnClosed），
	// 保证窗口关闭时取消订阅。
	ch, unsub := svc.Subscribe()
	events := newUIEventPump(w.Update, func(ev api.Event) {
		speed := 0.0
		hasSpeed := ev.Why == "progress"
		if hasSpeed {
			speed = ev.SpeedBPS
		}
		p.updateTask(ev.Task, speed, hasSpeed)
	})
	registerDetailsWindow(t.ID, w, func() {
		events.stop()
		unsub()
	})
	go func() {
		for ev := range ch {
			if ev.Task == nil || ev.Task.ID != t.ID {
				continue
			}
			events.enqueue(ev)
		}
	}()
	return nil
}

// newChunkMosaic 创建一个空马赛克；resizeForTotal 会在知道文件大小后
// 分配瓦片网格。
func newChunkMosaic(taskID string) *chunkMosaic {
	return &chunkMosaic{
		palette: currentChunkMosaicPalette(),
		rev:     ui.NewSignal(uint64(0)),
		height:  ui.NewSignal(float32(tileSize)),
		post:    func(f func()) { f() },
	}
}

// content 返回马赛克元素：一个整面绘制的方块，高度跟随 rows 信号。
func (m *chunkMosaic) content() ui.Element {
	el := ui.Box().Ref(&m.el).Style(s.Dynamic(func() s.Attr {
		return s.Of(s.Width(s.Fill), s.MinWidth(320), s.Height(m.height.Get()))
	}))
	el.Draw(func(p *ui.Painter, r ui.Rect) { m.paint(p, r) })
	// 覆盖数据变了就重画；绘制本身不订阅信号，所以用 Effect 显式转发。
	ui.Effect(func() {
		m.rev.Get()
		m.el.Repaint()
	})
	return el
}

// mosaicGeometry 是瓦片墙在面板里的几何：格子边长、格子缝隙与墙面起点。
type mosaicGeometry struct {
	cell float32
	tile float32
	gap  float32
	x0   float32
	cols int
}

// mosaicGeometryFor 按布局与面板宽度算出瓦片墙的几何。
//
// 格子边长由布局按「列数」算出：格子少时放大、格子多时缩小，始终保持
// 一面墙的样子。面板比设计宽度窄时整体等比缩小；比设计宽度宽时不放大
// ——元素高度是按布局尺寸算出来的，放大会把最后一行挤出可视区域。
func mosaicGeometryFor(layout mosaicLayout, r ui.Rect) mosaicGeometry {
	cell := layout.cell
	if cell < 2 {
		cell = 2
	}
	if scale := float64(r.W) / mosaicDesignWidth; scale < 1 {
		cell = float32(math.Round(float64(cell) * scale))
		if cell < 2 {
			cell = 2
		}
	}
	gap := float32(math.Round(float64(cell) / 12))
	if gap < 1 {
		gap = 1
	}
	tile := cell - gap
	if tile < 1 {
		tile = 1
	}
	cols := layout.cols
	if cols < 1 {
		cols = 1
	}
	// 整面墙在面板里水平居中。
	wallW := float32(cols) * cell
	x0 := r.X + (r.W-wallW)/2
	if x0 < r.X {
		x0 = r.X
	}
	return mosaicGeometry{cell: cell, tile: tile, gap: gap, x0: x0, cols: cols}
}

// rect 返回第 i 格在面板里的矩形。整格落在面板外时返回 false——
// 调用方据此停止，避免把格子画到可视区域之外。
func (g mosaicGeometry) rect(i int, r ui.Rect) (ui.Rect, bool) {
	col := i % g.cols
	row := i / g.cols
	x := g.x0 + float32(col)*g.cell
	y := r.Y + float32(row)*g.cell
	if x+g.tile > r.X+r.W || y+g.tile > r.Y+r.H {
		return ui.Rect{}, false
	}
	return ui.Rect{X: x, Y: y, W: g.tile, H: g.tile}, true
}

// paint 把当前覆盖比例画成一格格的方块。r 是元素在窗口里的盒子（DIP）。
func (m *chunkMosaic) paint(p *ui.Painter, r ui.Rect) {
	m.mu.Lock()
	covered := append([]float64(nil), m.covered...)
	pal := m.palette
	layout := m.layout
	m.mu.Unlock()

	p.Fill(r, pal.empty, 0)
	if len(covered) == 0 || r.W <= 0 || r.H <= 0 {
		return
	}
	geo := mosaicGeometryFor(layout, r)

	for i, frac := range covered {
		rect, ok := geo.rect(i, r)
		if !ok {
			break
		}
		fill := pal.empty
		switch {
		case frac >= 1:
			fill = pal.success
		case frac > 0:
			fill = pal.primary
		}
		p.Fill(rect, fill, 0)
	}
}

// resizeForTotal 记录文件总大小。
//
// 格子数不再由文件大小决定：固定粒度的网格会让显示的块数与引擎实际
// 分块数对不上（分块数随文件大小、线程数、最小分块大小浮动）。真正的
// 格子数在 applyLocked 里按分块布局算出，这里只更新总大小。
func (m *chunkMosaic) resizeForTotal(total int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.total = total
	m.bumpLocked()
}

// bumpLocked 递增重绘信号。调用者必须持有 m.mu。
func (m *chunkMosaic) bumpLocked() {
	m.rev.Set(m.rev.Peek() + 1)
}

// update 根据给定的分块布局和进度重绘整张瓦片图。
//
// 进度事件远比肉眼可辨的刷新率密集。因此这里做两件事：
//   - 输入与上一次实际渲染完全相同 → 直接返回；
//   - 距上次重建不足 mosaicThrottle → 只记下最新输入，
//     窗口结束后由 flushPending 补渲染（最终状态不会丢失）。
func (m *chunkMosaic) update(chunkProgress, chunkRanges []int64, totalSize int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++

	if !m.appliedAt.IsZero() && m.appliedTotal == totalSize &&
		slices.Equal(m.appliedProg, chunkProgress) &&
		slices.Equal(m.appliedRanges, chunkRanges) {
		return
	}

	if since := time.Since(m.appliedAt); since < mosaicThrottle {
		m.pending = true
		m.pendingSeq = m.seq
		// 拷贝输入：调用方的切片可能被复用/改写。
		m.pendingProg = append(m.pendingProg[:0], chunkProgress...)
		m.pendingRanges = append(m.pendingRanges[:0], chunkRanges...)
		m.pendingTotal = totalSize
		if m.flushTimer == nil {
			m.flushTimer = time.AfterFunc(mosaicThrottle-since, m.flushPending)
		}
		return
	}

	m.applyLocked(chunkProgress, chunkRanges, totalSize)
}

// flushPending 在节流窗口结束后补渲染最后一次被丢弃的输入。
func (m *chunkMosaic) flushPending() {
	m.mu.Lock()
	m.flushTimer = nil
	if !m.pending {
		m.mu.Unlock()
		return
	}
	seq := m.pendingSeq
	prog := m.pendingProg
	ranges := m.pendingRanges
	total := m.pendingTotal
	m.pending = false
	m.mu.Unlock()

	// 定时器回调不在主线程上；重建与信号写入必须回到主线程。
	m.post(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.seq != seq || m.pending {
			// 期间已有更新的输入：要么已经渲染，要么已有新的补渲染在排队。
			return
		}
		m.applyLocked(prog, ranges, total)
	})
}

// mosaicSpan 是瓦片墙里一格所代表的实际分块：闭区间 [start,end]，
// idx 是它在 chunk_progress 数组里的下标。
type mosaicSpan struct {
	idx   int
	start int64
	end   int64
}

// length 返回该分块的字节数（闭区间）。
func (s mosaicSpan) length() int64 { return s.end - s.start + 1 }

// spansFromRanges 把引擎给出的分块布局 [start0,end0,start1,end1,...]
// 解析成分块列表。布局为空、长度不是偶数、区间不连续、未覆盖整个
// 文件或越过文件末尾时返回 nil，交由调用方走回退路径。
func spansFromRanges(ranges []int64, total int64) []mosaicSpan {
	if total <= 0 || len(ranges) == 0 || len(ranges)%2 != 0 {
		return nil
	}
	n := len(ranges) / 2
	spans := make([]mosaicSpan, 0, n)
	cursor := int64(0)
	for i := 0; i < n; i++ {
		start, end := ranges[2*i], ranges[2*i+1]
		if start != cursor {
			return nil
		}
		if end < start {
			// 零长度占位块(空文件)：不占格子，游标保持不变。
			continue
		}
		if end >= total {
			return nil
		}
		spans = append(spans, mosaicSpan{idx: i, start: start, end: end})
		cursor = end + 1
	}
	if cursor != total || len(spans) == 0 {
		return nil
	}
	return spans
}

// uniformSpans 把文件按 n 份等分。它是「只知道分块数、不知道每块边界」
// 时的回退：老版本任务只记录了 chunk_progress，数组长度就是当时的
// 分块数（引擎按分块数等分整个文件）。
func uniformSpans(total int64, n int) []mosaicSpan {
	if total <= 0 || n <= 0 {
		return nil
	}
	spans := make([]mosaicSpan, 0, n)
	base := total / int64(n)
	rem := total % int64(n)
	start := int64(0)
	for i := 0; i < n; i++ {
		size := base
		if i == n-1 {
			size += rem
		}
		if size <= 0 {
			break
		}
		spans = append(spans, mosaicSpan{idx: i, start: start, end: start + size - 1})
		start += size
	}
	return spans
}

// groupSpans 把相邻分块合并成不超过 maxGroups 组，每组对应一格。
// 分块数不多时每块自成一组（一块一格）；只有分块数多于上限时才把
// 相邻分块合并，组内按字节数汇总进度。
func groupSpans(spans []mosaicSpan, maxGroups int) [][]mosaicSpan {
	if len(spans) == 0 {
		return nil
	}
	if len(spans) <= maxGroups {
		groups := make([][]mosaicSpan, len(spans))
		for i, sp := range spans {
			groups[i] = []mosaicSpan{sp}
		}
		return groups
	}
	groups := make([][]mosaicSpan, 0, maxGroups)
	base := len(spans) / maxGroups
	rem := len(spans) % maxGroups
	pos := 0
	for g := 0; g < maxGroups; g++ {
		size := base
		if g < rem {
			size++
		}
		groups = append(groups, spans[pos:pos+size])
		pos += size
	}
	return groups
}

// mosaicLayout 描述瓦片墙的排布：列数、行数与格子边长（DIP）。
type mosaicLayout struct {
	cols int
	rows int
	cell float32
}

// layoutFor 按格子数排布瓦片墙。列数不超过 chunkMosaicColumns，行数
// 取「让最后一行不至于太空」的均衡值；格子边长随列数放大以填满面板，
// 但不超过 maxCellSize，避免少量分块时出现几个巨大的方块。
func layoutFor(n int) mosaicLayout {
	if n <= 0 {
		return mosaicLayout{cols: 1, rows: 1, cell: tileSize}
	}
	cols := chunkMosaicColumns
	if n < cols {
		cols = n
	}
	rows := (n + cols - 1) / cols
	if rows < 1 {
		rows = 1
	}
	// 重新均衡列数，让最后一行也有内容。
	cols = (n + rows - 1) / rows
	cell := float32(mosaicDesignWidth / cols)
	if cell < tileSize {
		cell = tileSize
	}
	if cell > maxCellSize {
		cell = maxCellSize
	}
	return mosaicLayout{cols: cols, rows: rows, cell: cell}
}

// applyLocked 用给定的分块布局和进度重建瓦片。调用者必须持有 m.mu。
//
// 格子与实际分块一一对应：格子数 = 分块数，每格的填充比例按该分块
// 自己的字节进度算。分块布局缺失时退化为「按进度数组长度等分」，
// 连进度都没有（任务还没开始）时才按文件大小粗略切格子。
func (m *chunkMosaic) applyLocked(chunkProgress, chunkRanges []int64, totalSize int64) {
	// chunkProgress 是每个分块自起始位置的偏移；chunkRanges 是成对的
	// [start0,end0,start1,end1,...]，end 为闭区间。
	m.appliedAt = time.Now()
	m.appliedTotal = totalSize
	m.appliedProg = append(m.appliedProg[:0], chunkProgress...)
	m.appliedRanges = append(m.appliedRanges[:0], chunkRanges...)
	m.palette = currentChunkMosaicPalette()
	m.total = totalSize

	// 正常路径：引擎已给出实际分块布局，一块一格。
	spans := spansFromRanges(chunkRanges, totalSize)
	if spans == nil {
		// 回退路径：没有可用的分块范围(旧版本任务)，按进度数组长度
		// 假定 N 个等分块——数组长度就是那时的分块数。
		spans = uniformSpans(totalSize, len(chunkProgress))
	}
	if len(spans) == 0 {
		// 既没有分块布局也没有进度：只知道文件大小时，按 blockSize
		// 粗略切格子（任务尚未开始下载时属于这种情况）。
		if totalSize > 0 {
			spans = uniformSpans(totalSize, int((totalSize+blockSize-1)/blockSize))
		}
	}
	if len(spans) == 0 {
		m.blocks = 0
		m.covered = nil
		m.layout = layoutFor(0)
		m.height.Set(float32(tileSize))
		m.bumpLocked()
		return
	}

	groups := groupSpans(spans, maxTiles)
	covered := make([]float64, len(groups))
	for gi, group := range groups {
		var written, length int64
		for _, sp := range group {
			l := sp.length()
			length += l
			var p int64
			if sp.idx < len(chunkProgress) {
				p = chunkProgress[sp.idx]
			}
			if p < 0 {
				p = 0
			}
			if p > l {
				p = l
			}
			written += p
		}
		var frac float64
		if length > 0 {
			frac = float64(written) / float64(length)
			if frac > 1 {
				frac = 1
			}
		}
		covered[gi] = frac
	}

	m.covered = covered
	m.blocks = len(groups)
	m.layout = layoutFor(len(groups))
	m.height.Set(float32(m.layout.rows) * m.layout.cell)
	m.bumpLocked()
}

func fillNRGBA(img *image.NRGBA, rect image.Rectangle, c color.NRGBA) {
	rect = rect.Intersect(img.Bounds())
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		row := img.Pix[y*img.Stride:]
		for x := rect.Min.X; x < rect.Max.X; x++ {
			off := x * 4
			row[off] = c.R
			row[off+1] = c.G
			row[off+2] = c.B
			row[off+3] = c.A
		}
	}
}

// currentChunkMosaicPalette 取当前主题下的三个颜色。
func currentChunkMosaicPalette() chunkMosaicPalette {
	return chunkMosaicPalette{
		empty:   s.Palette.Surface,
		primary: s.Palette.Accent,
		success: s.Palette.Success,
	}
}

// uaForTask 返回应用于该任务下载的 User-Agent 字符串。
func uaForTask(t *api.Task) string {
	if t.AuthData == "" {
		return locales.DetailsUaDefault()
	}
	var a struct {
		UserAgent string `json:"UserAgent"`
	}
	if err := json.Unmarshal([]byte(t.AuthData), &a); err == nil && a.UserAgent != "" {
		return locales.DetailsUaUsed(a.UserAgent)
	}
	return locales.DetailsUaDefault()
}

// taskName 返回任务保存路径中的文件名部分。
func taskName(t *api.Task) string {
	return filepath.Base(t.SavePath)
}
