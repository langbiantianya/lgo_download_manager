// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"errors"
	"fmt"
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

// btPollInterval 是 BT 详情面板的刷新周期。peer 数与上下行速度在变,
// 2s 足够看清变化;每次刷新都要取一次全量分片游程与文件清单,再密
// 只是徒增业务进程的采样开销与 IPC 往返。
const btPollInterval = 2 * time.Second

// btDetailsPanel 是「任务详情」窗口里的 BT 专属面板。
//
// 字段组织参照 qBittorrent / aria2 的 BT 信息面板:种子哈希、分片大小与
// 数量、上下行速度、已连接 peer 的构成(做种 / 下载)、做种状态、tracker
// 列表与文件清单。HTTP 任务走的是另一套布局(通用字段 + 分块马赛克),
// 见 chunk_details.go。
//
// 面板内容来自 rpc.Client.BTTaskDetail 的实时快照:这些数据每秒都在变,
// 刻意不落库(api.Task 是静态快照),窗口打开期间按 btPollInterval
// 轮询刷新。
//
// mygo 的视图只在窗口显示时跑一次,之后的变化全部走信号:轮询 goroutine
// 只往这些信号里写值,读取它们的文本与进度条自己重绘。这替代了 Fyne 版
// 逐个 widget SetText 的写法。
type btDetailsPanel struct {
	// 标量字段的信号。刷新只改信号,不重建元素树。
	lblName       *ui.Signal[string]
	lblTotal      *ui.Signal[string]
	lblDownloaded *ui.Signal[string]
	lblUploaded   *ui.Signal[string]
	lblRatio      *ui.Signal[string]
	lblDownSpeed  *ui.Signal[string]
	lblUpSpeed    *ui.Signal[string]
	lblPeers      *ui.Signal[string]
	lblTotalPeers *ui.Signal[string]
	lblSeeders    *ui.Signal[string]
	lblLeechers   *ui.Signal[string]
	lblPieceLen   *ui.Signal[string]
	lblPieces     *ui.Signal[string]
	lblPiecesDone *ui.Signal[string]
	lblState      *ui.Signal[string]
	lblInfoHash   *ui.Signal[string]
	lblNote       *ui.Signal[string]

	// files 是种子内每个文件的一行(名称 + 进度条 + 尺寸),交给 ui.List
	// 虚拟化显示;文件数不变时行对象复用,只改各自的信号。
	files *ui.Signal[[]*btFileRow]
	// peersList / trackers 是逐 peer 与逐 tracker 的列表行。
	peersList     *ui.Signal[[]*btPeerRow]
	peersEmpty    *ui.Signal[bool]
	trackers      *ui.Signal[[]*btTrackerRow]
	trackersEmpty *ui.Signal[bool]

	// mosaic 是分片热力图:把分片级完成度画成马赛克,和 HTTP 面板的
	// 字节马赛克同一套视觉语言。它只能在视图里创建(元素不能在视图外
	// 构造),所以视图第一次运行时才赋值;之前到达的分片数据先存进
	// buckets,视图建好后再补喂一次。
	mosaic *pieceMosaic
	// buckets 是最近一次采样到的分片桶,等 mosaic 建好后补喂。
	buckets     []uint8
	piecesTotal int

	// completeMosaic 是「完整分片热力图」:只画已通过哈希校验的分片,
	// 与上面的字节进度热力图互补——能看出哪些区域真正拿到了手。
	// 同样只能在视图里创建,建好之前的数据先存 completeBuckets。
	completeMosaic *pieceMosaic
	// completeBuckets 是最近一次采样到的完整分片桶。
	completeBuckets []uint8

	// 操作按钮需要的任务状态与业务客户端。状态由事件流更新。
	svc               rpc.Client
	win               *mygo.Window
	task              *api.Task
	showStart         *ui.Signal[bool]
	showPause         *ui.Signal[bool]
	showResumeSeeding *ui.Signal[bool]
	showStopSeeding   *ui.Signal[bool]
	canSelectFiles    *ui.Signal[bool]

	// 打开窗口时的静态快照。api.Task 不会被后续刷新改写,所以这几个
	// 字段只在视图里读一次。
	staticURL       string
	staticProtocol  string
	staticPath      string
	staticCreated   time.Time
	staticCompleted time.Time

	// mu 保护 fileRows:文件清单的行数会随元数据到达而变化。轮询的写入
	// 统一经 post 回到主线程,这把锁只为防御性串行化。
	mu          sync.Mutex
	fileRows    []*btFileRow
	peerRows    []*btPeerRow
	trackerRows []*btTrackerRow

	// post 把一次刷新投递到主线程(真实窗口里是 *mygo.Window.Update);
	// 直接构造面板的测试走同步执行。
	post func(func())

	// done 在窗口关闭时关闭,让轮询 goroutine 退出。
	done      chan struct{}
	closeOnce sync.Once
}

// stop 停止轮询。窗口关闭时调用,重复调用是安全的。
func (p *btDetailsPanel) stop() {
	p.closeOnce.Do(func() { close(p.done) })
}

// btFileRow 是文件清单里的一行:文件名 + 进度条 + 尺寸/进度文本。
type btFileRow struct {
	path     string
	selected *ui.Signal[bool]
	frac     *ui.Signal[float64]
	info     *ui.Signal[string]
}

// btPeerRow 是已连接 peer 列表的一行:地址 + 速率/分片/来源。
type btPeerRow struct {
	addr *ui.Signal[string]
	info *ui.Signal[string]
}

// btTrackerRow 是 tracker 列表的一行:地址 + 最近 announce 状态。
type btTrackerRow struct {
	url    *ui.Signal[string]
	status *ui.Signal[string]
}

// showBTDetails 打开 BT 任务的详情窗口。
//
// 与 showChunkDetails 的 HTTP 版布局完全不同:这里不放「字节区间马赛克」
// (BT 没有字节区间分片的概念),而是给出种子特有的实时信息,并且按分片
// 画一张热力马赛克图(参见 piece_mosaic.go)——分片是 BT 真正的进度单位。
//
// 一个任务只开一个详情窗口:已经开着的把老窗口置前(参见
// details_window.go),不再新开一个。
//
// 返回值是本次新建的面板(窗口已存在时为 nil),供测试断言渲染内容。
func showBTDetails(t *api.Task, svc rpc.Client, parent *mygo.Window) *btDetailsPanel {
	// 同一任务已经开着详情窗口:置前即可,别再开一个一模一样的。
	if focusExistingDetails(t.ID) {
		return nil
	}
	name := taskName(t)
	titleStr := locales.DetailsTitle(name)

	p := newBTDetailsPanel(t)
	p.svc = svc

	w := mygo.NewWindow(mygo.WindowOptions{
		Title:     titleStr,
		Width:     780,
		Height:    720,
		MinWidth:  560,
		MinHeight: 400,
		Parent:    parent,
		Content:   p.content(),
	})
	// 轮询 goroutine 经窗口的 Update 回到主线程再写信号。
	p.post = w.Update
	p.win = w
	w.Show()

	ch, unsub := svc.Subscribe()
	events := newUIEventPump(w.Update, func(ev api.Event) {
		if ev.Task != nil {
			p.updateTask(ev.Task)
		}
	})
	registerDetailsWindow(t.ID, w, func() {
		p.stop()
		events.stop()
		unsub()
	})
	go p.poll(svc, t.ID)
	go func() {
		for ev := range ch {
			if ev.Task == nil || ev.Task.ID != t.ID {
				continue
			}
			events.enqueue(ev)
		}
	}()
	return p
}

// newBTDetailsPanel 构造面板与它的一组信号。
func newBTDetailsPanel(t *api.Task) *btDetailsPanel {
	p := &btDetailsPanel{
		lblName:           ui.NewSignal(""),
		lblTotal:          ui.NewSignal("-"),
		lblDownloaded:     ui.NewSignal("-"),
		lblUploaded:       ui.NewSignal("-"),
		lblRatio:          ui.NewSignal("-"),
		lblDownSpeed:      ui.NewSignal("-"),
		lblUpSpeed:        ui.NewSignal("-"),
		lblPeers:          ui.NewSignal("-"),
		lblTotalPeers:     ui.NewSignal("-"),
		lblSeeders:        ui.NewSignal("-"),
		lblLeechers:       ui.NewSignal("-"),
		lblPieceLen:       ui.NewSignal("-"),
		lblPieces:         ui.NewSignal("-"),
		lblPiecesDone:     ui.NewSignal("-"),
		lblState:          ui.NewSignal(locales.DetailsBtStateWaiting()),
		lblInfoHash:       ui.NewSignal("-"),
		lblNote:           ui.NewSignal(""),
		files:             ui.NewSignalFunc([]*btFileRow(nil), slices.Equal),
		peersList:         ui.NewSignalFunc([]*btPeerRow(nil), slices.Equal),
		peersEmpty:        ui.NewSignal(true),
		trackers:          ui.NewSignalFunc([]*btTrackerRow(nil), slices.Equal),
		trackersEmpty:     ui.NewSignal(true),
		showStart:         ui.NewSignal(false),
		showPause:         ui.NewSignal(false),
		showResumeSeeding: ui.NewSignal(false),
		showStopSeeding:   ui.NewSignal(false),
		canSelectFiles:    ui.NewSignal(false),
		post:              func(f func()) { f() },
		done:              make(chan struct{}),
	}
	if t != nil {
		cp := *t
		p.task = &cp
		p.lblName.Set(taskName(t))
		p.staticURL = t.URL
		p.staticProtocol = t.Protocol
		p.staticPath = t.SavePath
		p.staticCreated = t.CreatedAt
		p.staticCompleted = t.CompletedAt
		p.applyTaskStatus(t.Status)
	}
	return p
}

// applyTaskStatus 根据任务状态更新操作按钮的可见性。
func (p *btDetailsPanel) applyTaskStatus(status api.Status) {
	p.showStart.Set(status == api.StatusPending || status == api.StatusPaused ||
		status == api.StatusFailed || status == api.StatusFileLost)
	p.showPause.Set(status == api.StatusDownloading)
	p.showResumeSeeding.Set(status == api.StatusCompleted)
	p.showStopSeeding.Set(status == api.StatusSeeding)
	p.canSelectFiles.Set(status == api.StatusDownloading)
}

// updateTask 用事件里的任务快照更新操作按钮状态。
func (p *btDetailsPanel) updateTask(t *api.Task) {
	if t == nil {
		return
	}
	cp := *t
	p.task = &cp
	p.applyTaskStatus(cp.Status)
}

func (p *btDetailsPanel) taskID() string {
	if p.task == nil {
		return ""
	}
	return p.task.ID
}

func (p *btDetailsPanel) runAction(action func(string) error, optimistic *api.Status) {
	if p.svc == nil || p.task == nil {
		return
	}
	id := p.task.ID
	prev := p.task.Status
	if optimistic != nil {
		p.task.Status = *optimistic
		p.applyTaskStatus(*optimistic)
	}
	if err := action(id); err != nil {
		p.task.Status = prev
		p.applyTaskStatus(prev)
		showError(p.win, err)
	}
}

func (p *btDetailsPanel) start() {
	if p.svc == nil {
		return
	}
	down := api.StatusDownloading
	p.runAction(p.svc.Start, &down)
}

func (p *btDetailsPanel) pause() {
	if p.svc == nil {
		return
	}
	paused := api.StatusPaused
	p.runAction(p.svc.Pause, &paused)
}

func (p *btDetailsPanel) resumeSeeding() {
	if p.svc == nil {
		return
	}
	seeding := api.StatusSeeding
	p.runAction(p.svc.ResumeSeeding, &seeding)
}

func (p *btDetailsPanel) stopSeeding() {
	if p.svc == nil {
		return
	}
	completed := api.StatusCompleted
	p.runAction(p.svc.StopSeeding, &completed)
}

func (p *btDetailsPanel) deleteSelf() {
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

// content 返回面板的视图。种子信息、文件清单与两张分片热力图放在
// 同一个纵向滚动容器里:BT 任务的信息量大(字段、tracker、文件清单与
// 热力图合计高度远超窗口),只让信息区滚动会让下半部分热力图被挤出
// 窗口,必须整页一起滚动。
//
// 元素只在视图里创建一次;之后所有变化由信号驱动,轮询 goroutine 不碰
// 元素树。
func (p *btDetailsPanel) content() *ui.Content {
	return ui.View(p.contentView)
}

// contentView 构建整页内容,拆出来供测试直接渲染。
func (p *btDetailsPanel) contentView() {
	ui.Column().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Padding(12))).Children(func() {
		ui.ScrollView().Style(s.Grow(1)).Children(func() {
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(8))).Children(func() {
				p.infoView()
				ui.Divider()
				ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(4))).Children(func() {
					btSectionLabel(locales.DetailsBtSectionPieces())
					p.piecesView()
				})
				ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(4))).Children(func() {
					btSectionLabel(locales.DetailsBtSectionPiecesComplete())
					p.completePiecesView()
				})
			})
		})
	})
}

// infoView 构建种子信息区(名称、通用字段、种子字段、tracker、文件清单)。
func (p *btDetailsPanel) infoView() {
	ui.Column().Style(s.Of(s.Gap(6))).Children(func() {
		ui.Text(func() string { return p.lblName.Get() }).
			Style(s.Of(s.FontSize(16), s.FontWeight(s.Bold), s.SingleLine(true)))
		ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
			ui.Show(func() bool { return p.showStart.Get() }, func() {
				ui.Button(locales.TaskRowActionStart()).OnClick(func() { p.start() })
			})
			ui.Show(func() bool { return p.showPause.Get() }, func() {
				ui.Button(locales.TaskRowActionPause()).OnClick(func() { p.pause() })
			})
			ui.Show(func() bool { return p.showResumeSeeding.Get() }, func() {
				ui.Button(locales.TaskRowActionResumeSeeding()).OnClick(func() { p.resumeSeeding() })
			})
			ui.Show(func() bool { return p.showStopSeeding.Get() }, func() {
				ui.Button(locales.TaskRowActionStopSeeding()).OnClick(func() { p.stopSeeding() })
			})
			ui.Button(locales.TaskRowActionExportTorrent()).OnClick(func() {
				exportTorrentTask(p.task, p.svc, p.win)
			})
			ui.Button(locales.TaskRowActionDelete()).OnClick(func() { p.deleteSelf() })
		})
		ui.Divider()

		ui.Text(locales.DetailsUrl(p.staticURL))
		ui.Text(locales.DetailsProtocol(p.staticProtocol))
		ui.Text(locales.DetailsPath(p.staticPath))
		ui.Divider()

		// 种子哈希单独一行:换行断行显示。
		ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
			btFieldLabel(locales.DetailsBtInfoHash())
			ui.Text(func() string { return p.lblInfoHash.Get() }).
				Style(s.Of(s.Grow(1), s.FontSize(12)))
		})

		btSectionLabel(locales.DetailsBtSection())
		// 四列「标签 + 值」,每行两组,紧凑且对齐。
		p.fieldPair(
			func() { p.field(locales.DetailsBtState(), p.lblState) },
			func() { p.field(locales.DetailsBtDownloadSpeed(), p.lblDownSpeed) },
		)
		p.fieldPair(
			func() { p.field(locales.DetailsBtUploadSpeed(), p.lblUpSpeed) },
			func() { p.field(locales.DetailsBtTotal(), p.lblTotal) },
		)
		p.fieldPair(
			func() { p.field(locales.DetailsBtDownloaded(), p.lblDownloaded) },
			func() { p.field(locales.DetailsBtUploaded(), p.lblUploaded) },
		)
		p.fieldPair(
			func() { p.field(locales.DetailsBtPeers(), p.lblPeers) },
			func() { p.field(locales.DetailsBtTotalPeers(), p.lblTotalPeers) },
		)
		p.fieldPair(
			func() { p.field(locales.DetailsBtSeeders(), p.lblSeeders) },
			func() { p.field(locales.DetailsBtLeechers(), p.lblLeechers) },
		)
		p.fieldPair(
			func() { p.field(locales.DetailsBtPieceLength(), p.lblPieceLen) },
			func() { p.field(locales.DetailsBtPieces(), p.lblPieces) },
		)
		p.fieldPair(
			func() { p.field(locales.DetailsBtPiecesDone(), p.lblPiecesDone) },
			func() { p.field(locales.DetailsBtRatio(), p.lblRatio) },
		)
		p.fieldPair(
			func() { p.staticField(locales.DetailsBtCreatedAt(), formatTime(p.staticCreated)) },
			func() { p.staticField(locales.DetailsBtCompletedAt(), formatTime(p.staticCompleted)) },
		)
		ui.Divider()

		btSectionLabel(locales.DetailsBtSectionPeers())
		ui.Show(p.peersEmpty.Get, func() {
			ui.Text(locales.DetailsBtPeersEmpty()).
				Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted)))
		})
		ui.Show(func() bool { return !p.peersEmpty.Get() }, func() {
			ui.List(p.peersList, func(r *btPeerRow) *btPeerRow { return r }, func(r *btPeerRow, _ ui.ListRow) {
				ui.Column().Style(s.Of(s.Gap(2), s.Padding(2, 0))).Children(func() {
					ui.Text(r.addr).Style(s.Of(s.FontSize(12), s.FontWeight(s.Bold), s.SingleLine(true)))
					ui.Text(r.info).Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true)))
				})
			}).RowHeight(44).Style(s.Height(132))
		})
		ui.Divider()

		btSectionLabel(locales.DetailsBtSectionTrackers())
		ui.Show(p.trackersEmpty.Get, func() {
			ui.Text(locales.DetailsBtTrackersEmpty()).
				Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted)))
		})
		ui.Show(func() bool { return !p.trackersEmpty.Get() }, func() {
			ui.List(p.trackers, func(r *btTrackerRow) *btTrackerRow { return r }, func(r *btTrackerRow, _ ui.ListRow) {
				ui.Column().Style(s.Of(s.Gap(2), s.Padding(2, 0))).Children(func() {
					ui.Text(r.url).Style(s.Of(s.FontSize(12), s.FontWeight(s.Bold), s.SingleLine(true)))
					ui.Text(r.status).Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true)))
				})
			}).RowHeight(44).Style(s.Height(120))
		})
		ui.Divider()

		btSectionLabel(locales.DetailsBtSectionFiles())
		// 文件清单用原生虚拟化列表;运行中可通过复选框切换选择性下载。
		ui.List(p.files, func(r *btFileRow) *btFileRow { return r }, func(r *btFileRow, _ ui.ListRow) {
			ui.Row().Style(s.Of(s.Gap(6), s.Align(s.Center), s.Padding(2, 0))).Children(func() {
				ui.Checkbox(r.selected, "").
					Disabled(func() bool { return !p.canSelectFiles.Get() }).
					OnChange(func() { p.toggleBTFile(r.path) })
				ui.Column().Style(s.Of(s.Grow(1), s.Gap(2))).Children(func() {
					ui.Text(r.path).Style(s.Of(s.FontSize(12), s.FontWeight(s.Bold), s.SingleLine(true)))
					ui.ProgressBar(r.frac).Style(s.Height(6))
					ui.Text(r.info).Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true)))
				})
			})
		}).RowHeight(64).Style(s.Height(220))

		ui.Text(func() string { return p.lblNote.Get() }).
			Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.Danger), s.Italic(true)))
	})
}

// fieldPair 把两个字段并排放进一行。
func (p *btDetailsPanel) fieldPair(left, right func()) {
	ui.Row().Style(s.Of(s.Gap(16))).Children(func() {
		left()
		right()
	})
}

// field 构建一个「标签 + 值」单元,值跟随信号。
func (p *btDetailsPanel) field(label string, v *ui.Signal[string]) {
	ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center), s.Grow(1))).Children(func() {
		btFieldLabel(label)
		ui.Text(func() string { return v.Get() }).Style(s.Of(s.Grow(1), s.SingleLine(true)))
	})
}

// staticField 构建一个不会变化的「标签 + 值」单元。
func (p *btDetailsPanel) staticField(label, value string) {
	ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center), s.Grow(1))).Children(func() {
		btFieldLabel(label)
		ui.Text(value).Style(s.Of(s.SingleLine(true)))
	})
}

// poll 周期性拉取 BT 详情并刷新面板,直到窗口关闭。
func (p *btDetailsPanel) poll(svc rpc.Client, taskID string) {
	// 先立刻取一次,避免面板在打开的第一秒里全是占位符。
	p.fetch(svc, taskID)
	ticker := time.NewTicker(btPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-ticker.C:
		}
		p.fetch(svc, taskID)
	}
}

// fetch 取一次实时详情并刷新面板。任务不在运行时把状态切到「会话已
// 结束」,其余字段保留最后一次采样到的值。
//
// 只有主线程能写信号,所以快照先取回来,再经 post 投递。
func (p *btDetailsPanel) fetch(svc rpc.Client, taskID string) {
	select {
	case <-p.done:
		return
	default:
	}
	d, err := svc.BTTaskDetail(taskID)
	p.post(func() {
		select {
		case <-p.done:
			return
		default:
		}
		if err != nil {
			p.markInactive(err)
			return
		}
		p.update(d)
	})
}

// update 用一次实时快照刷新面板。
func (p *btDetailsPanel) update(d *api.BTDetail) {
	if d == nil {
		return
	}
	if d.Name != "" {
		p.lblName.Set(d.Name)
	}
	p.lblTotal.Set(formatBytes(d.Total))
	p.lblDownloaded.Set(formatBytes(d.Downloaded))
	p.lblUploaded.Set(formatBytes(d.Uploaded))
	p.lblRatio.Set(btFormatRatio(d.Uploaded, d.Downloaded))
	p.lblDownSpeed.Set(formatBPS(d.SpeedBPS))
	p.lblUpSpeed.Set(formatBPS(d.UploadBPS))
	p.lblPeers.Set(strconv.Itoa(d.Peers))
	p.lblTotalPeers.Set(strconv.Itoa(d.TotalPeers))
	p.lblSeeders.Set(strconv.Itoa(d.Seeders))
	p.lblLeechers.Set(strconv.Itoa(d.Leechers))
	p.lblPieceLen.Set(formatBytes(d.PieceLength))
	p.lblPieces.Set(strconv.Itoa(d.Pieces))
	p.lblPiecesDone.Set(fmt.Sprintf("%d / %d", d.PiecesDone, d.Pieces))
	p.lblState.Set(btStateText(d))
	if d.InfoHash != "" {
		p.lblInfoHash.Set(d.InfoHash)
	}
	p.lblNote.Set("")
	p.updatePeers(d.PeerList, d.Pieces)
	p.updateTrackers(d.TrackerStatuses, d.Trackers)
	p.updateFiles(d.Files)
	p.updatePieces(d.PieceBuckets, d.Pieces)
	p.updateCompletePieces(d.CompletePieceBuckets, d.Pieces)
}

// piecesView 在视图里创建分片热力图,并把建好之前采到的桶补喂进去。
func (p *btDetailsPanel) piecesView() {
	p.mu.Lock()
	m := p.mosaic
	if m == nil {
		m = newPieceMosaic()
		p.mosaic = m
	}
	buckets := append([]uint8(nil), p.buckets...)
	total := p.piecesTotal
	p.mu.Unlock()
	m.update(buckets, total)
	m.content()
}

// updatePieces 记录最新一次分片采样;热力图还没建好时只存着,等视图来取。
func (p *btDetailsPanel) updatePieces(buckets []uint8, totalPieces int) {
	p.mu.Lock()
	p.buckets = append(p.buckets[:0], buckets...)
	p.piecesTotal = totalPieces
	m := p.mosaic
	snapshot := append([]uint8(nil), p.buckets...)
	p.mu.Unlock()
	if m != nil {
		m.update(snapshot, totalPieces)
	}
}

// completePiecesView 在视图里创建完整分片热力图,并把建好之前采到的
// 桶补喂进去。
func (p *btDetailsPanel) completePiecesView() {
	p.mu.Lock()
	m := p.completeMosaic
	if m == nil {
		m = newPieceMosaic()
		p.completeMosaic = m
	}
	buckets := append([]uint8(nil), p.completeBuckets...)
	total := p.piecesTotal
	p.mu.Unlock()
	m.update(buckets, total)
	m.content()
}

// updateCompletePieces 记录最新一次完整分片采样;热力图还没建好时只存着,
// 等视图来取。
func (p *btDetailsPanel) updateCompletePieces(buckets []uint8, totalPieces int) {
	p.mu.Lock()
	p.completeBuckets = append(p.completeBuckets[:0], buckets...)
	p.piecesTotal = totalPieces
	m := p.completeMosaic
	snapshot := append([]uint8(nil), p.completeBuckets...)
	p.mu.Unlock()
	if m != nil {
		m.update(snapshot, totalPieces)
	}
}

// markInactive 在任务不在运行(未启动 / 已暂停 / 已完成且未做种)时调用:
// 状态切到「会话已结束」,其余字段保留最后一次采样到的值。
func (p *btDetailsPanel) markInactive(err error) {
	p.lblState.Set(locales.DetailsBtStateInactive())
	if err != nil {
		p.lblNote.Set(locales.DetailsBtNote(err.Error()))
	}
}

// updatePeers 刷新已连接 peer 列表。行数不变时复用行对象,只更新信号。
func (p *btDetailsPanel) updatePeers(peers []api.PeerInfo, totalPieces int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.peersEmpty.Set(len(peers) == 0)
	if len(peers) == len(p.peerRows) {
		for i, pi := range peers {
			p.peerRows[i].update(pi, totalPieces)
		}
		return
	}
	rows := make([]*btPeerRow, 0, len(peers))
	for _, pi := range peers {
		row := newBTPeerRow()
		row.update(pi, totalPieces)
		rows = append(rows, row)
	}
	p.peerRows = rows
	p.peersList.Set(rows)
}

func newBTPeerRow() *btPeerRow {
	return &btPeerRow{addr: ui.NewSignal(""), info: ui.NewSignal("")}
}

func (r *btPeerRow) update(p api.PeerInfo, totalPieces int) {
	addr := p.Addr
	if addr == "" {
		addr = "-"
	}
	source := p.Source
	if source == "" {
		source = "-"
	}
	r.addr.Set(addr)
	r.info.Set(locales.DetailsBtPeerInfo(
		formatBPS(p.DownBPS),
		formatBPS(p.UpBPS),
		strconv.Itoa(p.Pieces),
		strconv.Itoa(totalPieces),
		source,
	))
}

// updateTrackers 刷新 tracker 列表；旧服务端只给 URL 时按「等待 announce」展示。
func (p *btDetailsPanel) updateTrackers(statuses []api.TrackerStatus, urls []string) {
	if len(statuses) == 0 && len(urls) > 0 {
		statuses = make([]api.TrackerStatus, 0, len(urls))
		for _, u := range urls {
			statuses = append(statuses, api.TrackerStatus{URL: u, Status: "idle"})
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.trackersEmpty.Set(len(statuses) == 0)
	if len(statuses) == len(p.trackerRows) {
		for i, ts := range statuses {
			p.trackerRows[i].update(ts)
		}
		return
	}
	rows := make([]*btTrackerRow, 0, len(statuses))
	for _, ts := range statuses {
		row := newBTTrackerRow()
		row.update(ts)
		rows = append(rows, row)
	}
	p.trackerRows = rows
	p.trackers.Set(rows)
}

func newBTTrackerRow() *btTrackerRow {
	return &btTrackerRow{url: ui.NewSignal(""), status: ui.NewSignal("")}
}

func (r *btTrackerRow) update(ts api.TrackerStatus) {
	r.url.Set(ts.URL)
	r.status.Set(btTrackerStatusText(ts))
}

func btTrackerStatusText(ts api.TrackerStatus) string {
	switch ts.Status {
	case "working":
		return locales.DetailsBtTrackerWorking(strconv.Itoa(ts.Successes), strconv.Itoa(ts.Failures))
	case "error":
		msg := ts.Message
		if msg == "" {
			msg = "-"
		}
		return locales.DetailsBtTrackerError(msg, strconv.Itoa(ts.Successes), strconv.Itoa(ts.Failures))
	default:
		return locales.DetailsBtTrackerIdle()
	}
}

// toggleBTFile 把文件勾选状态变化提交给业务侧。至少保留一个选中文件
// （全部选中时提交空列表以表示下载全部）。
func (p *btDetailsPanel) toggleBTFile(path string) {
	if p.svc == nil || p.task == nil {
		return
	}
	p.mu.Lock()
	rows := append([]*btFileRow(nil), p.fileRows...)
	p.mu.Unlock()
	var clicked *btFileRow
	chosen := make([]string, 0, len(rows))
	allSelected := true
	for _, r := range rows {
		if r.path == path {
			clicked = r
		}
		if r.selected.Peek() {
			chosen = append(chosen, r.path)
		} else {
			allSelected = false
		}
	}
	if clicked == nil {
		return
	}
	if len(chosen) == 0 {
		clicked.selected.Set(true)
		showError(p.win, errors.New(locales.AddTaskBtFilesRequired()))
		return
	}
	var payload []string
	if !allSelected {
		payload = chosen
	}
	if err := p.svc.SetBTFiles(p.task.ID, payload); err != nil {
		clicked.selected.Set(!clicked.selected.Peek())
		showError(p.win, err)
		return
	}
	p.task.BTFiles = append([]string(nil), payload...)
}

// updateFiles 刷新种子内的文件清单。文件数不变时只更新进度,避免重建
// 行对象;元数据刚到(文件数从 0 变成 N)时才整体重建。
func (p *btDetailsPanel) updateFiles(files []api.FileProgress) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(files) == len(p.fileRows) {
		for i, f := range files {
			p.fileRows[i].update(f)
		}
		return
	}
	rows := make([]*btFileRow, 0, len(files))
	for _, f := range files {
		row := newBTFileRow()
		row.update(f)
		rows = append(rows, row)
	}
	p.fileRows = rows
	p.files.Set(rows)
}

// newBTFileRow 构造一行文件条目。
func newBTFileRow() *btFileRow {
	return &btFileRow{
		selected: ui.NewSignal(true),
		frac:     ui.NewSignal(0.0),
		info:     ui.NewSignal(""),
	}
}

// update 用一次文件采样刷新这一行。
func (r *btFileRow) update(f api.FileProgress) {
	r.path = f.Path
	frac := 0.0
	if f.Length > 0 {
		frac = float64(f.Completed) / float64(f.Length)
	}
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	r.selected.Set(f.Selected)
	r.frac.Set(frac)
	r.info.Set(locales.DetailsBtFileProgress(
		formatBytes(f.Completed),
		formatBytes(f.Length),
		fmt.Sprintf("%.1f", frac*100),
	))
}

// btFieldLabel 返回信息面板里的字段名标签(弱化颜色,与值区分开)。
func btFieldLabel(label string) ui.Element {
	return ui.Text(label).Style(s.Of(
		s.FontSize(12),
		s.TextColor(s.Palette.TextMuted),
		s.Italic(true),
		s.NoWrap(true),
		s.MinWidth(76),
	))
}

// btSectionLabel 返回分区标题。
func btSectionLabel(label string) ui.Element {
	return ui.Text(label).Style(s.Of(
		s.FontSize(13),
		s.FontWeight(s.Bold),
	))
}

// btFormatRatio 计算并格式化分享率(已上传 / 已下载)。
func btFormatRatio(uploaded, downloaded int64) string {
	if downloaded <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f", float64(uploaded)/float64(downloaded))
}

// btStateText 把种子的状态翻译成面板上的文字。优先使用后端给出的细化
// 状态；旧后端没有 State 时回退到完成/做种布尔组合。
func btStateText(d *api.BTDetail) string {
	switch d.State {
	case api.BTStateMetadata:
		return locales.DetailsBtStateMetadata()
	case api.BTStateSearching:
		return locales.DetailsBtStateSearching()
	case api.BTStateStalled:
		return locales.DetailsBtStateStalled()
	case api.BTStateDownloading:
		return locales.DetailsBtStateDownloading()
	case api.BTStateCompleted:
		return locales.DetailsBtStateComplete()
	case api.BTStateSeeding:
		return locales.DetailsBtStateSeeding()
	}
	switch {
	case d.Complete && d.Seeding:
		return locales.DetailsBtStateSeeding()
	case d.Complete:
		return locales.DetailsBtStateComplete()
	default:
		return locales.DetailsBtStateDownloading()
	}
}
