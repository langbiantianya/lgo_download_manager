// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"encoding/json"
	"image"
	"image/color"
	"math"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc"

	"lgo_download_manager/locales"
)

// blockSize 是马赛克中使用的固定可视分块大小（1 MiB）。
const blockSize int64 = 1 << 20

// maxTiles 限制马赛克中的瓦片数量，避免为超大文件绘制成千上万个方格。
// 1024 ≈ 在默认比例下显示 1 GiB；更大的文件会将多个 MiB 合并到一块瓦片中。
const maxTiles = 1024

// tileSize 是每个马赛克瓦片的边长（以 DIP 为单位）。
// 小方块会排列成一面瓦片墙。
const tileSize = 12

// chunkMosaicColumns keeps the raster layout stable across redraws. The actual
// width determines the tile size on high-DPI displays.
const chunkMosaicColumns = 46

// mosaicThrottle 是两次瓦片重建之间的最小间隔。进度事件远密于此，
// 而每次重建都要重算最多 maxTiles 个瓦片的覆盖比例。
const mosaicThrottle = 400 * time.Millisecond

// chunkMosaic 将文件渲染为一面由小方块组成的瓦片墙。
// 瓦片按引擎实际分块范围切分：每个瓦片都完整落在某一个分块内，
// 分块边界因此与瓦片边界对齐。每块内部默认约每 1 MiB 一格；超大
// 文件或分块过多时等比放大每格字节数，保证瓦片总数不超过 maxTiles。
// 已完成的范围染为绿色；部分完成的范围使用主题的主色；空白范围
// 使用面板的背景色。
//
// mygo 没有 Fyne 的 canvas.Raster：整面墙由 ui.Box().Draw 一次画出，
// 绘制代码在元素画布里直接填矩形。数据变化时只递增 rev 信号，一个
// ui.Effect 读取它并调用 Repaint——不会为最多 1024 个瓦片分别创建元素。
type chunkMosaic struct {
	total   int64
	blockSz int64
	blocks  int
	covered []float64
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
	name := taskName(t)
	titleStr := locales.DetailsTitle(name)

	mosaic := newChunkMosaic(t.ID)
	mosaic.resizeForTotal(t.TotalSize)
	mosaic.update(t.ChunkProgress, t.ChunkRanges, t.TotalSize)

	w := mygo.NewWindow(mygo.WindowOptions{
		Title:     titleStr,
		Width:     640,
		Height:    460,
		MinWidth:  560,
		MinHeight: 360,
		Parent:    parent,
		Content: ui.View(func() {
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Gap(8), s.Padding(12))).Children(func() {
				ui.ScrollView().Style(s.Grow(1)).Children(func() {
					ui.Column().Style(s.Of(s.Gap(4))).Children(func() {
						ui.Text(titleStr).Style(s.Of(s.FontSize(16), s.FontWeight(s.Bold)))
						ui.Divider()
						ui.Text(locales.DetailsUrl(t.URL))
						ui.Text(locales.DetailsProtocol(t.Protocol))
						ui.Text(locales.DetailsPath(t.SavePath))
						ui.Text(locales.DetailsTotal(taskSizeText(t.TotalSize)))
						ui.Text(uaForTask(t))
						ui.Text(locales.DetailsCreatedAt(formatTime(t.CreatedAt)))
						ui.Text(locales.DetailsCompletedAt(formatTime(t.CompletedAt)))
						ui.Divider()
						ui.Text(locales.DetailsSectionChunks()).Style(s.FontWeight(s.Bold))
						mosaic.content()
					})
				})
			})
		}),
	})
	// 节流窗口结束后的补渲染同样要回到主线程。
	mosaic.post = w.Update
	w.Show()

	// 先订阅业务事件流拿到 unsub，再登记窗口（登记时会挂上 OnClosed），
	// 保证窗口关闭时取消订阅。
	ch, unsub := svc.Subscribe()
	events := newUIEventPump(w.Update, func(ev api.Event) {
		mosaic.update(ev.Task.ChunkProgress, ev.Task.ChunkRanges, ev.Task.TotalSize)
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

// paint 把当前覆盖比例画成一格格的方块。r 是元素在窗口里的盒子（DIP）。
func (m *chunkMosaic) paint(p *ui.Painter, r ui.Rect) {
	m.mu.Lock()
	covered := append([]float64(nil), m.covered...)
	pal := m.palette
	m.mu.Unlock()

	p.Fill(r, pal.empty, 0)
	if len(covered) == 0 || r.W <= 0 || r.H <= 0 {
		return
	}
	// 瓦片按 560 DIP 的设计宽度定义，实际宽度不同就等比缩放。
	scale := float64(r.W) / 560
	if scale < 1 {
		scale = 1
	}
	cell := float32(math.Round(float64(tileSize) * scale))
	if cell < 2 {
		cell = 2
	}
	gap := float32(math.Round(scale))
	if gap < 1 {
		gap = 1
	}
	tile := cell - gap

	for i, frac := range covered {
		col := i % chunkMosaicColumns
		row := i / chunkMosaicColumns
		x := r.X + float32(col)*cell
		y := r.Y + float32(row)*cell
		if x+tile > r.X+r.W || y+tile > r.Y+r.H {
			break
		}
		fill := pal.empty
		switch {
		case frac >= 1:
			fill = pal.success
		case frac > 0:
			fill = pal.primary
		}
		p.Fill(ui.Rect{X: x, Y: y, W: tile, H: tile}, fill, 0)
	}
}

// resizeForTotal 根据文件大小重建分片覆盖数据与显示高度。
func (m *chunkMosaic) resizeForTotal(total int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resizeLocked(total)
}

// resizeLocked 是 resizeForTotal 的实现；调用者必须持有 m.mu。
func (m *chunkMosaic) resizeLocked(total int64) {
	// 每个瓦片代表 blockSize 字节（对于超大文件可能更多，
	// 以保证瓦片总数不超过 maxTiles）。
	if total <= 0 {
		m.total = 0
		m.blocks = 0
		m.blockSz = 0
		m.covered = nil
		m.height.Set(float32(tileSize))
		m.bumpLocked()
		return
	}
	blocks := int(total / blockSize)
	if total%blockSize != 0 {
		blocks++
	}
	if blocks > maxTiles {
		blocks = maxTiles
		m.blockSz = total / int64(maxTiles)
		if total%int64(maxTiles) != 0 {
			m.blockSz++
		}
	} else {
		m.blockSz = blockSize
	}
	m.total = total
	m.blocks = blocks
	m.covered = make([]float64, blocks)
	rows := (blocks + chunkMosaicColumns - 1) / chunkMosaicColumns
	if rows <= 0 {
		rows = 1
	}
	m.height.Set(float32(rows * tileSize))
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

// mosaicTile 是瓦片墙里的一格。它只属于一个实际分块，offset 是该瓦片
// 相对分块起点的字节偏移，length 是该格覆盖的字节数。
type mosaicTile struct {
	chunk  int
	offset int64
	length int64
}

// mosaicTilesFor 按实际分块范围切分瓦片，使每个瓦片的边界都与分块边界
// 对齐：每个非空分块至少一格，块内再按约 blockSize 均分；瓦片总数超过
// maxTiles 时放大每格字节数，直到放得下。范围为空、不连续、未覆盖整个
// 文件或分块数超过 maxTiles 时返回 nil，由调用方回退到按文件大小均分
// 的旧布局。
func mosaicTilesFor(ranges []int64, total int64) []mosaicTile {
	if total <= 0 || len(ranges) == 0 || len(ranges)%2 != 0 {
		return nil
	}
	n := len(ranges) / 2
	if n > maxTiles {
		return nil
	}
	lengths := make([]int64, n)
	cursor := int64(0)
	nonEmpty := 0
	for i := 0; i < n; i++ {
		start, end := ranges[2*i], ranges[2*i+1]
		if start != cursor {
			return nil
		}
		if end < start {
			// 零长度占位块(空文件)：不产生瓦片，但仍须与游标对齐。
			continue
		}
		if end >= total {
			return nil
		}
		length := end - start + 1
		lengths[i] = length
		cursor = end + 1
		nonEmpty++
	}
	if cursor != total || nonEmpty == 0 {
		return nil
	}
	tilesFor := func(target int64) int {
		totalTiles := 0
		for _, l := range lengths {
			if l <= 0 {
				continue
			}
			k := l / target
			if l%target != 0 {
				k++
			}
			if k < 1 {
				k = 1
			}
			totalTiles += int(k)
			if totalTiles > maxTiles {
				return totalTiles
			}
		}
		return totalTiles
	}
	target := blockSize
	if target < 1 {
		target = 1
	}
	if tilesFor(target) > maxTiles {
		// 先按文件总大小估一个等比放大后的粒度；分块边界取整仍可能
		// 让总数略超上限，再翻倍直到放得下(最差每块一格，必不超限)。
		scaled := total / int64(maxTiles)
		if total%int64(maxTiles) != 0 {
			scaled++
		}
		if scaled > target {
			target = scaled
		}
		for tilesFor(target) > maxTiles {
			if target >= total {
				return nil
			}
			target *= 2
		}
	}
	tiles := make([]mosaicTile, 0, tilesFor(target))
	for i, l := range lengths {
		if l <= 0 {
			continue
		}
		k := l / target
		if l%target != 0 {
			k++
		}
		if k < 1 {
			k = 1
		}
		base := l / k
		rem := l % k
		offset := int64(0)
		for j := int64(0); j < k; j++ {
			size := base
			if j < rem {
				size++
			}
			tiles = append(tiles, mosaicTile{chunk: i, offset: offset, length: size})
			offset += size
		}
	}
	return tiles
}

// applyLocked 用给定的分块布局和进度重建瓦片。调用者必须持有 m.mu。
func (m *chunkMosaic) applyLocked(chunkProgress, chunkRanges []int64, totalSize int64) {
	// chunkProgress 是每个分块自起始位置的偏移；chunkRanges 是成对的
	// [start0,end0,start1,end1,...]，end 为闭区间。
	m.appliedAt = time.Now()
	m.appliedTotal = totalSize
	m.appliedProg = append(m.appliedProg[:0], chunkProgress...)
	m.appliedRanges = append(m.appliedRanges[:0], chunkRanges...)
	m.palette = currentChunkMosaicPalette()

	if totalSize != m.total {
		m.total = totalSize
		m.resizeLocked(totalSize)
	}
	if totalSize <= 0 || m.blocks == 0 {
		return
	}

	// 正常路径：引擎已给出实际分块布局，瓦片按分块边界对齐。
	if tiles := mosaicTilesFor(chunkRanges, totalSize); tiles != nil {
		covered := m.covered
		if len(covered) != len(tiles) {
			covered = make([]float64, len(tiles))
			m.covered = covered
		}
		for i, tile := range tiles {
			var frac float64
			if tile.chunk < len(chunkProgress) && tile.length > 0 {
				done := chunkProgress[tile.chunk] - tile.offset
				switch {
				case done <= 0:
					frac = 0
				case done >= tile.length:
					frac = 1
				default:
					frac = float64(done) / float64(tile.length)
				}
			}
			covered[i] = frac
		}
		m.blocks = len(tiles)
		rows := (m.blocks + chunkMosaicColumns - 1) / chunkMosaicColumns
		if rows <= 0 {
			rows = 1
		}
		m.height.Set(float32(rows * tileSize))
		m.bumpLocked()
		return
	}

	// 回退路径：没有可用的实际分块范围(旧版本任务)，按文件大小均分
	// 瓦片，并把进度数组视作等分分块来估算覆盖比例。
	ranges := chunkRanges
	progress := chunkProgress
	if len(ranges) == 0 || len(ranges) != 2*len(progress) {
		// 回退方案：基于 progress 数组长度假定 N 个均匀分块。
		threads := len(progress)
		if threads == 0 {
			m.covered = make([]float64, m.blocks)
			m.bumpLocked()
			return
		}
		base := totalSize / int64(threads)
		rem := totalSize % int64(threads)
		ranges = make([]int64, 0, 2*threads)
		cur := int64(0)
		for ti := 0; ti < threads; ti++ {
			size := base
			if ti == threads-1 {
				size += rem
			}
			ranges = append(ranges, cur, cur+size-1)
			cur += size
		}
	}

	covered := m.covered
	if len(covered) != m.blocks {
		covered = make([]float64, m.blocks)
		m.covered = covered
	}
	for b := 0; b < m.blocks; b++ {
		tileStart := int64(b) * m.blockSz
		tileEnd := tileStart + m.blockSz
		if tileEnd > totalSize {
			tileEnd = totalSize
		}
		tileLen := tileEnd - tileStart
		var coveredBytes int64
		for i := 0; i+1 < len(ranges); i += 2 {
			cStart := ranges[i]
			cEnd := ranges[i+1] + 1
			if cEnd <= tileStart || cStart >= tileEnd {
				continue
			}
			overlapStart := max64(cStart, tileStart)
			overlapEnd := min64(cEnd, tileEnd)
			var prog int64
			if i/2 < len(progress) {
				prog = progress[i/2]
			}
			writtenThrough := cStart + prog
			if writtenThrough <= overlapStart {
				continue
			}
			if writtenThrough >= overlapEnd {
				coveredBytes += overlapEnd - overlapStart
			} else {
				coveredBytes += writtenThrough - overlapStart
			}
		}
		var frac float64
		if tileLen > 0 {
			frac = float64(coveredBytes) / float64(tileLen)
			if frac > 1 {
				frac = 1
			}
		}
		covered[b] = frac
	}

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

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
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
