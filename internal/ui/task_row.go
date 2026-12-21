// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	st "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/urlkind"
	"lgo_download_manager/locales"
)

// startKind 决定「开始/继续」按钮画哪个图标。
type startKind uint8

const (
	startPlay     startKind = iota // 已暂停：继续
	startDownload                  // 文件丢失：重新下载
	startReplay                    // 失败：重试
)

// taskRowSignals 是一个任务行的全部可变状态。
//
// mygo 的视图函数在行的显示期内只跑一次，之后所有变化都走信号：进度事件
// 每秒可能来好几次，写信号只重绘读取它的那几个元素，不会重建整行。
// 这与 Fyne 版逐个 widget 比差异再 SetText 的写法等价，但短路由信号自己做
// （Set 相同值不唤醒任何读取者），所以这里不再需要那一套 rowState 缓存。
type taskRowSignals struct {
	svc  rpc.Client
	task *api.Task

	// search 是列表当前已应用的搜索词（来自 taskList.searchQ），
	// 用于在任务名中高亮命中片段；直接构造的行可以没有它。
	search *ui.Signal[string]

	// optimisticStatus 在用户点击 Start/Pause 后立即覆盖渲染，
	// 真实事件到达（status 与乐观值一致）时由 taskList 清掉。
	// 用于消除按钮点击到后端事件回传之间肉眼可见的「卡顿」。
	optimisticStatus *api.Status

	// preparingID/preparingVal/preparingAt 缓存 IsPreparing 的结果
	// （见 preparingTTL）。缓存必须带上任务 ID，否则行被复用给另一个
	// 任务后会把上一个任务的「准备中」显示到新任务上。
	preparingID  string
	preparingVal bool
	preparingAt  time.Time

	// 在事件之间缓存的速度（进度事件带的就是当前速度，可能为 0）。
	curSpeed float64

	// 第一行：名称、大小、状态、优先级标记。
	name     *ui.Signal[string]
	priority *ui.Signal[string]
	size     *ui.Signal[string]
	created  *ui.Signal[string]
	schedule *ui.Signal[string]
	group    *ui.Signal[string]
	limit    *ui.Signal[string]
	status   *ui.Signal[string]

	// 第二行：进度条。
	pct *ui.Signal[float64]

	// 第三行：速度、剩余时间。
	speed *ui.Signal[string]
	eta   *ui.Signal[string]

	// 可见性与按钮形态。
	showStart         *ui.Signal[bool]
	showPause         *ui.Signal[bool]
	showResumeSeeding *ui.Signal[bool]
	showStopSeeding   *ui.Signal[bool]
	showRedownload    *ui.Signal[bool]
	showFolder        *ui.Signal[bool]
	showFile          *ui.Signal[bool]
	showSpeed         *ui.Signal[bool]
	startKindSig      *ui.Signal[startKind]
}

// newTaskRowSignals 创建一个行的状态容器。
func newTaskRowSignals(t *api.Task, svc rpc.Client) *taskRowSignals {
	// 先用一个临时实例算出初始值，再用这些值直接构造信号：
	// 构造发生在 ui.List 的行回调里，那里只能读不能写，所以不能先建空信号再
	// refresh。
	seed := &taskRowSignals{svc: svc, task: t}
	v := seed.computeValues()
	return &taskRowSignals{
		svc:               svc,
		task:              t,
		name:              ui.NewSignal(v.name),
		priority:          ui.NewSignal(v.priority),
		size:              ui.NewSignal(v.size),
		created:           ui.NewSignal(v.created),
		schedule:          ui.NewSignal(v.schedule),
		group:             ui.NewSignal(v.group),
		limit:             ui.NewSignal(v.limit),
		status:            ui.NewSignal(v.status),
		pct:               ui.NewSignal(v.pct),
		speed:             ui.NewSignal(v.speed),
		eta:               ui.NewSignal(v.eta),
		startKindSig:      ui.NewSignal(v.startKind),
		showStart:         ui.NewSignal(v.showStart),
		showPause:         ui.NewSignal(v.showPause),
		showResumeSeeding: ui.NewSignal(v.showResumeSeeding),
		showStopSeeding:   ui.NewSignal(v.showStopSeeding),
		showRedownload:    ui.NewSignal(v.showRedownload),
		showFolder:        ui.NewSignal(v.showFolder),
		showFile:          ui.NewSignal(v.showFile),
		showSpeed:         ui.NewSignal(v.showSpeed),
	}
}

// bind 把行换成另一个任务的快照（ui.List 复用行时会发生）。
func (s *taskRowSignals) bind(t *api.Task, svc rpc.Client) {
	if t != nil && s.task != nil && s.task.ID != t.ID {
		// 行换了任务：乐观状态与准备中缓存都属于旧任务，必须清掉。
		s.optimisticStatus = nil
		s.preparingID = ""
		s.preparingAt = time.Time{}
		s.curSpeed = 0
	}
	s.task = t
	if svc != nil {
		s.svc = svc
	}
	s.refresh()
}

// onProgress 处理进度事件：任务快照与速度一起换掉再重绘。
func (s *taskRowSignals) onProgress(ev api.Event) {
	s.task = ev.Task
	// 进度事件带的就是当前速度，可能为 0（此刻没有数据到达）。
	// 不能因为 0 就跳过：下载停摆时界面会一直显示旧速度。
	s.curSpeed = ev.SpeedBPS
	s.refresh()
}

// setOptimistic 写入/清除乐观状态后立即重绘。
func (s *taskRowSignals) setOptimistic(st *api.Status) {
	s.optimisticStatus = st
	s.refresh()
}

// refresh 重新算值并写进信号。
//
// 只能在事件处理器或 Watch 的 apply 里调用——mygo 不允许在视图体、记忆值
// 或 effect 运行期间写信号。
func (s *taskRowSignals) refresh() {
	s.apply(s.computeValues())
}

// effectiveStatus 返回实际用于渲染的状态：乐观覆盖优先于后端快照。
//
// 准备阶段判定：store 中 Status 仍是 Pending，且 scheduler 已为该任务预留了
// slot（engine 尚未接管）。乐观覆盖为 Downloading 时不再视为「准备中」，
// 用户刚点完 Start 不应再看到「准备中」闪烁。
func (s *taskRowSignals) effectiveStatus(t *api.Task) (api.Status, bool) {
	eff := t.Status
	if s.optimisticStatus != nil {
		eff = *s.optimisticStatus
	}
	preparing := eff == api.StatusPending && s.svc != nil && s.isPreparingCached(t.ID)
	return eff, preparing
}

// preparingTTL 是「准备中」判定的缓存窗口。
const preparingTTL = 500 * time.Millisecond

// isPreparingCached 以短 TTL 缓存 IsPreparing 的结果。
//
// IsPreparing 是一次阻塞 RPC，而 effectiveStatus 在每次刷新里都会被调用。
// 队列里堆着几十个等待中的任务时，没有缓存就等于在渲染路径上排队做几十次
// 往返。准备阶段本身很短，500ms 的陈旧窗口不会让用户看到错误的状态。
func (s *taskRowSignals) isPreparingCached(id string) bool {
	if id == s.preparingID && !s.preparingAt.IsZero() && time.Since(s.preparingAt) < preparingTTL {
		return s.preparingVal
	}
	s.preparingVal = s.svc.IsPreparing(id)
	s.preparingID = id
	s.preparingAt = time.Now()
	return s.preparingVal
}

// rowValues 是一行要显示的全部值。
//
// 拆出来是为了满足 mygo 的写入约束：信号只能在事件处理器或 Watch 的 apply
// 里写，不能在视图体/effect 里写。所以「算值」与「写信号」分两步：
// 构造行时用算出来的初始值直接建信号（不需要写），之后由事件触发 apply。
type rowValues struct {
	name, priority, size, created, schedule, group, limit, status, speed, eta string
	pct                                                                       float64
	startKind                                                                 startKind
	showStart, showPause, showResumeSeeding, showStopSeeding                  bool
	showRedownload, showFolder, showFile, showSpeed                           bool
}

// computeValues 纯计算，不碰任何信号。
func (s *taskRowSignals) computeValues() rowValues {
	var v rowValues
	t := s.task
	if t == nil {
		return v
	}
	eff, preparing := s.effectiveStatus(t)

	v.name = displayName(t)
	switch {
	case t.Priority >= 2:
		v.priority = locales.AddTaskPriorityUrgent()
	case t.Priority == 1:
		v.priority = locales.AddTaskPriorityHigh()
	}
	v.created = locales.TaskRowCreatedAtPrefix() + formatTime(t.CreatedAt)
	var sched []string
	if !t.ScheduledStartAt.IsZero() {
		sched = append(sched, locales.TaskRowScheduledStart(formatTaskSchedule(t.ScheduledStartAt)))
	}
	if !t.ScheduledStopAt.IsZero() {
		sched = append(sched, locales.TaskRowScheduledStop(formatTaskSchedule(t.ScheduledStopAt)))
	}
	v.schedule = strings.Join(sched, " · ")
	if g := strings.TrimSpace(t.Group); g != "" {
		v.group = locales.TaskRowGroupPrefix() + g
	}
	var limits []string
	if t.DownloadLimitKiB > 0 {
		limits = append(limits, locales.TaskRowDownloadLimit(formatTaskLimitKiB(t.DownloadLimitKiB)))
	}
	if t.UploadLimitKiB > 0 {
		limits = append(limits, locales.TaskRowUploadLimit(formatTaskLimitKiB(t.UploadLimitKiB)))
	}
	v.limit = strings.Join(limits, " · ")
	v.size = taskRowSizeText(t)
	if t.TotalSize > 0 {
		v.pct = float64(t.Downloaded) / float64(t.TotalSize)
	}
	if v.pct > 1 {
		v.pct = 1
	}
	v.showSpeed = eff == api.StatusDownloading
	if v.showSpeed {
		v.speed = formatBPS(s.curSpeed)
		v.eta = etaText(t, s.curSpeed)
	}

	v.startKind = startPlay
	switch eff {
	case api.StatusPending:
		if preparing {
			v.status = locales.TaskRowStatusPreparing()
			v.showPause = true
		} else {
			v.status = locales.TaskRowStatusPending()
			v.showStart = true
		}
		if t.SavePath != "" {
			v.showFolder = true
			v.showFile = true
		}
	case api.StatusDownloading:
		v.status = locales.TaskRowStatusDownloading()
		v.showPause = true
		if t.SavePath != "" {
			v.showFolder = true
			v.showFile = true
		}
	case api.StatusPaused:
		v.status = locales.TaskRowStatusPaused()
		v.showStart = true
		if t.SavePath != "" {
			v.showFolder = true
			v.showFile = true
		}
	case api.StatusSeeding:
		v.status = locales.TaskRowStatusSeeding()
		v.showFolder = true
		v.showFile = true
		v.showStopSeeding = isBittorrentTask(t)
	case api.StatusCompleted:
		v.status = locales.TaskRowStatusCompleted()
		v.showFolder = true
		v.showFile = true
		v.showRedownload = true
		v.showResumeSeeding = isBittorrentTask(t)
	case api.StatusFileLost:
		v.status = locales.TaskRowStatusFilelost()
		v.startKind = startDownload
		v.showStart = true
	case api.StatusFailed:
		if reason := errorKindText(t.ErrorKind); reason == "" {
			v.status = locales.TaskRowStatusFailed()
		} else {
			v.status = locales.TaskRowStatusFailedWith(reason)
		}
		v.startKind = startReplay
		v.showStart = true
		// 失败的任务不该还留着「打开文件夹/打开文件」——文件可能根本没落盘。
	}
	return v
}

// apply 把算好的值写进信号。只能在事件处理器或 Watch 的 apply 里调用。
func (s *taskRowSignals) apply(v rowValues) {
	s.name.Set(v.name)
	s.priority.Set(v.priority)
	s.size.Set(v.size)
	s.created.Set(v.created)
	s.schedule.Set(v.schedule)
	s.group.Set(v.group)
	s.limit.Set(v.limit)
	s.status.Set(v.status)
	s.pct.Set(v.pct)
	s.speed.Set(v.speed)
	s.eta.Set(v.eta)
	s.startKindSig.Set(v.startKind)
	s.showStart.Set(v.showStart)
	s.showPause.Set(v.showPause)
	s.showResumeSeeding.Set(v.showResumeSeeding)
	s.showStopSeeding.Set(v.showStopSeeding)
	s.showRedownload.Set(v.showRedownload)
	s.showFolder.Set(v.showFolder)
	s.showFile.Set(v.showFile)
	s.showSpeed.Set(v.showSpeed)
}

// taskPriorityColWidth 是优先级列的固定宽度，表头与任务行共用，
// 保证两处列位置对应（空优先级也保留占位，避免后续列左右跳动）。
const taskPriorityColWidth = 64

// buildTaskRow 在 ui.List 的行回调里构建一行。
//
// 只在该行显示期间构建一次；之后的数据变化全部由信号驱动。
func buildTaskRow(s *taskRowSignals) {
	var muted = st.Of(st.FontSize(12), st.TextColor(st.Palette.TextMuted))
	actions := st.Of(
		st.Opacity(0),
		st.GroupHover(st.Opacity(1)),
		st.GroupFocusWithin(st.Opacity(1)),
	)
	ui.Column().Style(st.Of(st.Gap(6), st.Padding(st.Pad(10, 12)))).
		ContextMenu(func(m *ui.Menu) { s.buildContextMenu(m) }).
		Group().
		Children(func() {
			// 第一行：名称（占据剩余宽度）+ 大小 + 状态
			ui.Row().Style(st.Of(st.Gap(8), st.Align(st.Center))).Children(func() {
				if s.search != nil {
					ui.RichText(func() {
						ui.Spans(func() []ui.Span {
							return highlightSpans(s.name.Get(), s.search.Get())
						})
					}).Style(st.Of(st.Grow(1), st.FontWeight(st.Bold), st.SingleLine(true)))
				} else {
					ui.Text(func() string { return s.name.Get() }).
						Style(st.Grow(1), st.FontWeight(st.Bold), st.SingleLine(true))
				}
				ui.Text(func() string { return s.priority.Get() }).
					Style(muted, st.NoWrap(true), st.MinWidth(taskPriorityColWidth))
				ui.Text(func() string { return s.size.Get() }).Style(muted, st.NoWrap(true))
				ui.Text(func() string { return s.status.Get() }).Style(muted, st.NoWrap(true))
			})
			// 第二行：进度条
			ui.ProgressBar(func() float64 { return s.pct.Get() }).Style(st.Height(6))
			// 第三行：左侧操作按钮，右侧速度 + 剩余时间 + 添加时间
			ui.Row().Style(st.Of(st.Gap(6), st.Align(st.Center))).Children(func() {
				ui.Row().Style(st.Of(actions, st.Gap(6), st.Align(st.Center))).Children(func() {
					s.startButton()
					s.pauseButton()
					s.resumeSeedingButton()
					s.stopSeedingButton()
					s.redownloadButton()
					s.folderButton()
					s.fileButton()
					iconButton(iconInfo, locales.TaskRowActionDetails(),
						locales.TaskRowActionDetails(), func() { s.showDetails() })
					iconButton(iconTrash, locales.TaskRowActionDelete(),
						locales.TaskRowActionDelete(), func() { s.deleteSelf() })
				})
				ui.Spacer()
				ui.Show(func() bool { return s.showSpeed.Get() }, func() {
					ui.Text(func() string { return s.speed.Get() }).Style(muted)
					ui.Text(func() string { return s.eta.Get() }).Style(muted)
				})
				ui.Show(func() bool { return s.group.Get() != "" }, func() {
					ui.Text(func() string { return s.group.Get() }).Style(muted, st.NoWrap(true))
				})
				ui.Show(func() bool { return s.limit.Get() != "" }, func() {
					ui.Text(func() string { return s.limit.Get() }).Style(muted, st.NoWrap(true))
				})
				ui.Show(func() bool { return s.schedule.Get() != "" }, func() {
					ui.Text(func() string { return s.schedule.Get() }).Style(muted, st.NoWrap(true))
				})
				ui.Text(func() string { return s.created.Get() }).Style(muted)
			})
		})
}

func (s *taskRowSignals) startButton() {
	ui.Show(func() bool { return s.showStart.Get() }, func() {
		b := ui.Button("").Label(locales.TaskRowActionStart()).
			Tooltip(locales.TaskRowActionStart()).
			OnClick(func() { s.start() })
		b.Children(func() {
			// 同一位置按形态换图标：继续 / 重新下载 / 重试。
			ui.Show(func() bool { return s.startKindSig.Get() == startPlay },
				func() { ui.Icon(iconPlay).Style(st.Width(16), st.Height(16)) })
			ui.Show(func() bool { return s.startKindSig.Get() == startDownload },
				func() { ui.Icon(iconDownload).Style(st.Width(16), st.Height(16)) })
			ui.Show(func() bool { return s.startKindSig.Get() == startReplay },
				func() { ui.Icon(iconReplay).Style(st.Width(16), st.Height(16)) })
		})
	})
}

func (s *taskRowSignals) pauseButton() {
	ui.Show(func() bool { return s.showPause.Get() }, func() {
		iconButton(iconPause, locales.TaskRowActionPause(),
			locales.TaskRowActionPause(), func() { s.pause() })
	})
}

func (s *taskRowSignals) resumeSeedingButton() {
	ui.Show(func() bool { return s.showResumeSeeding.Get() }, func() {
		iconButton(iconPlay, locales.TaskRowActionResumeSeeding(),
			locales.TaskRowActionResumeSeeding(), func() { s.resumeSeeding() })
	})
}

func (s *taskRowSignals) stopSeedingButton() {
	ui.Show(func() bool { return s.showStopSeeding.Get() }, func() {
		iconButton(iconPause, locales.TaskRowActionStopSeeding(),
			locales.TaskRowActionStopSeeding(), func() { s.stopSeeding() })
	})
}

func (s *taskRowSignals) redownloadButton() {
	ui.Show(func() bool { return s.showRedownload.Get() }, func() {
		iconButton(iconReplay, locales.TaskRowActionRedownload(),
			locales.TaskRowActionRedownload(), func() { s.redownload() })
	})
}

func (s *taskRowSignals) folderButton() {
	ui.Show(func() bool { return s.showFolder.Get() }, func() {
		iconButton(iconFolder, locales.TaskRowActionOpenFolder(),
			locales.TaskRowActionOpenFolder(), func() {
				if t := s.task; t != nil && t.SavePath != "" {
					openFolder(taskFolder(t))
				}
			})
	})
}

func (s *taskRowSignals) fileButton() {
	ui.Show(func() bool { return s.showFile.Get() }, func() {
		iconButton(iconFile, locales.TaskRowActionOpenFile(),
			locales.TaskRowActionOpenFile(), func() {
				if t := s.task; t != nil && t.SavePath != "" {
					openFile(taskFile(t))
				}
			})
	})
}

// start 乐观地把状态改成「下载中」，RPC 失败时把乐观状态收回去。
func (s *taskRowSignals) start() {
	t := s.task
	if t == nil || s.svc == nil {
		return
	}
	taskID := t.ID
	down := api.StatusDownloading
	s.setOptimistic(&down)
	if err := s.svc.Start(taskID); err != nil {
		// 启动失败要把乐观状态收回去，否则界面会一直停在「下载中」。
		s.setOptimistic(nil)
		showError(globalWin, err)
	}
}

// pause 与 start 对称。
func (s *taskRowSignals) pause() {
	t := s.task
	if t == nil || s.svc == nil {
		return
	}
	taskID := t.ID
	paused := api.StatusPaused
	s.setOptimistic(&paused)
	if err := s.svc.Pause(taskID); err != nil {
		s.setOptimistic(nil)
		showError(globalWin, err)
	}
}

// resumeSeeding 手动恢复做种，乐观切到做种中；失败时回滚。
func (s *taskRowSignals) resumeSeeding() {
	t := s.task
	if t == nil || s.svc == nil {
		return
	}
	taskID := t.ID
	seeding := api.StatusSeeding
	s.setOptimistic(&seeding)
	if err := s.svc.ResumeSeeding(taskID); err != nil {
		s.setOptimistic(nil)
		showError(globalWin, err)
	}
}

// redownload 把已完成任务进度清零后重新启动下载。
func (s *taskRowSignals) redownload() {
	t := s.task
	if t == nil || s.svc == nil {
		return
	}
	taskID := t.ID
	pending := api.StatusPending
	s.setOptimistic(&pending)
	if err := s.svc.ResetTask(taskID); err != nil {
		s.setOptimistic(nil)
		showError(globalWin, err)
		return
	}
	if err := s.svc.Start(taskID); err != nil {
		s.setOptimistic(nil)
		showError(globalWin, err)
	}
}

// stopSeeding 手动停止做种，乐观切到已完成；失败时回滚。
func (s *taskRowSignals) stopSeeding() {
	t := s.task
	if t == nil || s.svc == nil {
		return
	}
	taskID := t.ID
	completed := api.StatusCompleted
	s.setOptimistic(&completed)
	if err := s.svc.StopSeeding(taskID); err != nil {
		s.setOptimistic(nil)
		showError(globalWin, err)
	}
}

// setPriorityLocal 只改本地快照并刷新，供乐观更新与批量操作复用。
func (s *taskRowSignals) setPriorityLocal(priority int) {
	t := s.task
	if t == nil || t.Priority == priority {
		return
	}
	clone := *t
	clone.Priority = priority
	s.task = &clone
	s.refresh()
}

// setPriority 设置任务优先级；失败时回滚本地快照。
func (s *taskRowSignals) setPriority(priority int) {
	t := s.task
	if t == nil || s.svc == nil {
		return
	}
	old := t
	s.setPriorityLocal(priority)
	if err := s.svc.SetPriority(old.ID, priority); err != nil {
		if s.task != nil && s.task.ID == old.ID {
			s.task = old
			s.refresh()
		}
		showError(globalWin, err)
	}
}

func (s *taskRowSignals) showDetails() {
	if t := s.task; t != nil {
		showChunkDetails(t, s.svc, globalWin)
	}
}

func (s *taskRowSignals) deleteSelf() {
	if t := s.task; t != nil {
		confirmDelete(t, s.svc)
	}
}

// saveFileDialog 是「导出 .torrent」使用的原生保存对话框，测试可替换。
var saveFileDialog = mygo.Dialog.Save

// torrentExportName 由任务目录名推导默认导出文件名。
func torrentExportName(t *api.Task) string {
	base := "download"
	if t != nil && t.SavePath != "" {
		if b := filepath.Base(filepath.Clean(t.SavePath)); b != "." && b != string(filepath.Separator) && b != "" {
			base = b
		}
	}
	if strings.HasSuffix(strings.ToLower(base), ".torrent") {
		return base
	}
	return base + ".torrent"
}

// defaultTorrentExportPath 给出保存对话框的默认路径：优先任务目录，
// 其次全局默认保存目录，都没有时只给文件名。
func defaultTorrentExportPath(t *api.Task) string {
	name := torrentExportName(t)
	if t != nil && t.SavePath != "" {
		if st, err := os.Stat(t.SavePath); err == nil && st.IsDir() {
			return filepath.Join(t.SavePath, name)
		}
	}
	if dir := strings.TrimSpace(GlobalSettings.DefaultSaveDir); dir != "" {
		return filepath.Join(dir, name)
	}
	return name
}

// exportTorrent 取回种子字节并通过保存对话框落盘；用户取消时返回 nil。
func exportTorrent(t *api.Task, svc rpc.Client, parent *mygo.Window) error {
	if t == nil || svc == nil {
		return nil
	}
	data, err := svc.ExportTorrent(t.ID)
	if err != nil {
		return err
	}
	path, err := saveFileDialog(mygo.SaveDialogOptions{
		Parent:      errorParent(parent),
		Title:       locales.TaskRowActionExportTorrent(),
		DefaultPath: defaultTorrentExportPath(t),
		Filters: []mygo.FileFilter{{
			Name:       locales.AddTaskTorrentFilter(),
			Extensions: []string{"torrent"},
			MIMETypes:  []string{"application/x-bittorrent"},
		}},
	})
	if err != nil {
		return err
	}
	if path == "" {
		return nil
	}
	if !strings.EqualFold(filepath.Ext(path), ".torrent") {
		path += ".torrent"
	}
	return os.WriteFile(path, data, 0o644)
}

// exportTorrentTask 在后台执行导出，避免阻塞 UI 线程或事件循环。
func exportTorrentTask(t *api.Task, svc rpc.Client, parent *mygo.Window) {
	if t == nil || svc == nil {
		return
	}
	cp := *t
	go func() {
		if err := exportTorrent(&cp, svc, parent); err != nil {
			showError(parent, err)
		}
	}()
}

// writeClipboardText 是写剪贴板的入口，抽成变量便于测试替换。
var writeClipboardText = func(text string) {
	rememberSelfClipboardWrite(text)
	mygo.Clipboard.WriteText(text)
}

// copyText 把文本写入系统剪贴板。
func copyText(text string) {
	if text == "" {
		return
	}
	writeClipboardText(text)
}

// buildContextMenu 填充任务行的右键菜单：复制链接/infohash、打开文件
// 位置、状态操作、详情与删除。菜单每次打开时重建，读取的是当前快照。
func (s *taskRowSignals) buildContextMenu(m *ui.Menu) {
	t := s.task
	if t == nil {
		return
	}
	if t.URL != "" {
		url := t.URL
		m.Item(locales.TaskRowActionCopyLink()).OnClick(func() { copyText(url) })
	}
	if ih := urlkind.MagnetInfoHash(t.URL); ih != "" {
		m.Item(locales.TaskRowActionCopyInfoHash()).OnClick(func() { copyText(ih) })
	}
	if isBittorrentTask(t) {
		m.Item(locales.TaskRowActionExportTorrent()).OnClick(func() { exportTorrentTask(t, s.svc, globalWin) })
	}
	if t.URL != "" || t.SavePath != "" {
		m.Separator()
	}
	if t.SavePath != "" {
		m.Item(locales.TaskRowActionOpenFolder()).OnClick(func() { openFolder(taskFolder(t)) })
		if t.Status != api.StatusFailed && t.Status != api.StatusFileLost {
			m.Item(locales.TaskRowActionOpenFile()).OnClick(func() { openFile(taskFile(t)) })
		}
	}
	m.Separator()
	eff := t.Status
	if s.optimisticStatus != nil {
		eff = *s.optimisticStatus
	}
	switch eff {
	case api.StatusDownloading, api.StatusPending:
		m.Item(locales.TaskRowActionPause()).OnClick(func() { s.pause() })
	case api.StatusPaused, api.StatusFailed, api.StatusFileLost:
		m.Item(locales.TaskRowActionStart()).OnClick(func() { s.start() })
	case api.StatusSeeding:
		m.Item(locales.TaskRowActionStopSeeding()).OnClick(func() { s.stopSeeding() })
	case api.StatusCompleted:
		m.Item(locales.TaskRowActionRedownload()).OnClick(func() { s.redownload() })
		if isBittorrentTask(t) {
			m.Item(locales.TaskRowActionResumeSeeding()).OnClick(func() { s.resumeSeeding() })
		}
	}
	m.Submenu(locales.TaskRowActionSetPriority(), func(sub *ui.Menu) {
		cur := t.Priority
		for _, opt := range []struct {
			value int
			label string
		}{
			{0, locales.AddTaskPriorityNormal()},
			{1, locales.AddTaskPriorityHigh()},
			{2, locales.AddTaskPriorityUrgent()},
		} {
			opt := opt
			sub.Item(opt.label).Checked(cur == opt.value).OnClick(func() { s.setPriority(opt.value) })
		}
	})
	m.Item(locales.TaskRowActionEdit()).OnClick(func() { showEditTaskDialog(t, s.svc, globalWin) })
	m.Item(locales.TaskRowActionDetails()).OnClick(func() { s.showDetails() })
	m.Separator()
	m.Item(locales.TaskRowActionDelete()).Danger().OnClick(func() { s.deleteSelf() })
}

// highlightSpans 把 text 中与 query 匹配（大小写不敏感）的片段拆成带
// 高亮样式的 Run；没有匹配或 query 为空时返回整段普通文本。
func highlightSpans(text, query string) []ui.Span {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" || text == "" {
		return []ui.Span{{Text: text}}
	}
	lower := strings.ToLower(text)
	// 少数 Unicode 字符转小写后字节长度会变，避免用错位索引；直接放弃高亮。
	if len(lower) != len(text) {
		return []ui.Span{{Text: text}}
	}
	mark := st.Of(st.TextBackground(st.Palette.Accent), st.TextColor(st.Palette.AccentText))
	var spans []ui.Span
	pos := 0
	for pos < len(text) {
		i := strings.Index(lower[pos:], query)
		if i < 0 {
			break
		}
		start := pos + i
		if start > pos {
			spans = append(spans, ui.Span{Text: text[pos:start]})
		}
		end := start + len(query)
		spans = append(spans, ui.Span{Text: text[start:end], Style: mark})
		pos = end
	}
	if len(spans) == 0 {
		return []ui.Span{{Text: text}}
	}
	if pos < len(text) {
		spans = append(spans, ui.Span{Text: text[pos:]})
	}
	return spans
}

// errorKindText 把失败原因代码翻成当前语言的文案；没有对应文案时返回空串。
func errorKindText(kind string) string {
	if kind == "" || kind == "unknown" {
		return ""
	}
	switch kind {
	case "disk_full":
		return locales.TaskRowErrorDiskFull()
	case "checksum_mismatch", "chunk_checksum_mismatch":
		return locales.TaskRowErrorChecksumMismatch()
	case "source_stalled":
		return locales.TaskRowErrorSourceStalled()
	case "timeout":
		return locales.TaskRowErrorTimeout()
	case "permission":
		return locales.TaskRowErrorPermission()
	case "resume_unsupported":
		return locales.TaskRowErrorResumeUnsupported()
	case "tls_certificate":
		return locales.TaskRowErrorTlsCertificate()
	case "tls_handshake":
		return locales.TaskRowErrorTlsHandshake()
	case "dns":
		return locales.TaskRowErrorDns()
	case "authentication":
		return locales.TaskRowErrorAuthentication()
	case "forbidden":
		return locales.TaskRowErrorForbidden()
	case "not_found":
		return locales.TaskRowErrorNotFound()
	case "rate_limited":
		return locales.TaskRowErrorRateLimited()
	case "server_error":
		return locales.TaskRowErrorServerError()
	case "connection_interrupted":
		return locales.TaskRowErrorConnectionInterrupted()
	case "network":
		return locales.TaskRowErrorNetwork()
	case "source_changed":
		return locales.TaskRowErrorSourceChanged()
	}
	// 未知代码不显示：宁可只写「失败」，也不给用户看一串内部代码。
	return ""
}

// confirmDelete 删除任务前先问一句，并让用户选择是否同时删除已下载文件。
func confirmDelete(t *api.Task, svc rpc.Client) {
	confirmDeleteWith(t, svc, nil)
}

// confirmDeleteWith 与 confirmDelete 相同，删除成功后再执行 onDeleted
// （详情窗口用它关闭自身）。
func confirmDeleteWith(t *api.Task, svc rpc.Client, onDeleted func()) {
	if t == nil {
		return
	}
	message := locales.TaskRowDeleteConfirm(displayName(t))
	showDeleteChoiceDialog(globalWin, locales.TaskRowDeleteTitle(), message,
		locales.TaskRowDeleteKeepFilesBtn(), locales.TaskRowDeleteWithFilesBtn(),
		func(deleteFiles bool) {
			if err := svc.Delete(t.ID, deleteFiles); err != nil {
				showError(globalWin, err)
				return
			}
			if onDeleted != nil {
				onDeleted()
			}
		})
}

// displayName 返回任务的人类可读文件名。
func displayName(t *api.Task) string {
	if t.SavePath != "" {
		return filepath.Base(t.SavePath)
	}
	return t.URL
}

// taskFolder 返回「打开文件夹」按钮应打开的目录。
// 普通任务的 SavePath 是一个文件，打开其所在目录；BT 任务的 SavePath
// 本身就是「任务目录」（种子内容与 .part 临时文件都在里面），直接打开它。
func taskFolder(t *api.Task) string {
	if isBittorrentTask(t) {
		return t.SavePath
	}
	return filepath.Dir(t.SavePath)
}

// taskFile 返回「打开文件」按钮应打开的文件。普通任务在下载中还只有
// .part 半成品时优先打开 .part；BT 单文件种子用元数据里记下的相对路径
// 定位，多文件种子没有单一文件可打开，退化为打开任务目录。
func taskFile(t *api.Task) string {
	if !isBittorrentTask(t) {
		switch t.Status {
		case api.StatusDownloading, api.StatusPaused, api.StatusPending:
			if _, err := os.Stat(t.SavePath + ".part"); err == nil {
				return t.SavePath + ".part"
			}
		}
		return t.SavePath
	}
	if t.BTFile == "" {
		return t.SavePath
	}
	return filepath.Join(t.SavePath, filepath.FromSlash(t.BTFile))
}

// formatTime 把 time.Time 渲染为本地时区的 YYYY-MM-DD HH:MM:SS 字符串。
// 零值返回 "-" 表示尚未发生。
func formatTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

// formatBPS 以字节/秒为单位格式化速度。
// 单位后缀 "/s" 与 formatBytes 一样是固定的英文缩写，数值部分才随语言
// 变化——所以这里直接拼接，不走模板。
func formatBPS(bps float64) string {
	if bps <= 0 {
		return locales.TaskRowSpeedNone()
	}
	return formatBytes(int64(bps)) + "/s"
}

// etaText 估算正在运行任务的剩余时间。优先使用引擎三层模型给出的
// ETASeconds（带置信区间），尚未算出时退回按当前速度的简单估算。
func etaText(t *api.Task, bps float64) string {
	if t.TotalSize <= 0 {
		return locales.TaskRowEtaUnknown()
	}
	remaining := t.TotalSize - t.Downloaded
	if remaining <= 0 {
		return locales.TaskRowEtaDone()
	}
	if t.ETASeconds > 0 {
		eta := formatRemainingTime(int(t.ETASeconds))
		if t.ETALow > 0 && t.ETAHigh > t.ETALow {
			return locales.TaskRowEtaRangeFormat(eta, formatRemainingTime(int(t.ETALow)), formatRemainingTime(int(t.ETAHigh)))
		}
		return locales.TaskRowEtaFormat(eta)
	}
	if bps <= 0 {
		return locales.TaskRowEtaUnknown()
	}
	secs := int(float64(remaining) / bps)
	if secs < 0 {
		secs = 0
	}
	// 「ETA」前缀也走翻译：中文界面里生拼英文前缀会读成「ETA 5 分钟」。
	return locales.TaskRowEtaFormat(formatRemainingTime(secs))
}

// globalSvc 由 NewMainWindow 设置，让不需要层层传 svc 的回调拿得到业务服务。
var globalSvc rpc.Client

func setGlobalSvc(svc rpc.Client) { globalSvc = svc }

// globalWin 是当前主窗口：对话框与详情窗口以它为父窗口。
var globalWin *mygo.Window

func setGlobalWindow(win *mygo.Window) { globalWin = win }
