// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"path/filepath"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/ilocale"
	"lgo_download_manager/internal/rpc"
)

type taskRow struct {
	widget.BaseWidget
	task *api.Task
	svc  rpc.Client

	// optimisticStatus 在用户点击 Start/Pause 后立即覆盖渲染,
	// 真实事件到达(status 与乐观值一致)时由 onEvent 清掉。
	// 用于消除按钮点击到后端事件回传之间肉眼可见的「卡顿」。
	optimisticStatus *api.Status

	// 第一行:名称 + 大小 + 状态
	name      *widget.Label
	size      *widget.Label
	statusLbl *widget.Label

	// 第二行:进度条
	progress *widget.ProgressBar

	// 第三行:左侧按钮,右侧速度+剩余时间+添加时间
	speed        *widget.Label
	remTime      *widget.Label
	createdAtLbl *widget.Label

	// 第三行:操作按钮
	startBtn      *widget.Button
	pauseBtn      *widget.Button
	cancelBtn     *widget.Button
	detailsBtn    *widget.Button
	openFolderBtn *widget.Button
	openFileBtn   *widget.Button

	// 在事件之间缓存的速度
	curSpeed float64

	// preparingID/preparingVal/preparingAt 缓存 IsPreparing 的结果
	// （见 preparingTTL）。Fyne 会复用行控件，缓存必须带上任务 ID，
	// 否则复用后可能把上一个任务的「准备中」显示到新任务上。
	preparingID  string
	preparingVal bool
	preparingAt  time.Time

	// st 缓存上一次写入控件的值：进度事件每个 tick 都会到达，无差异判断
	// 地重复 SetText/Show/Hide/SetIcon 会触发高开销的布局与重绘。
	st rowState

	inner *fyne.Container
}

// rowButtons 是操作按钮可见性位图（cancel/details 始终可见，不参与）。
type rowButtons uint8

const (
	showStart rowButtons = 1 << iota
	showPause
	showFolder
	showFile
)

// rowState 缓存上一次渲染写入控件的值，用于短路无变化的写入。
// valid 为 false 时表示尚未渲染过（或任务已被解绑），所有字段都要重写。
type rowState struct {
	valid bool

	// 进度部分
	name      string
	size      string
	createdAt string
	pct       float64
	speed     string
	eta       string

	// speedShown/buttons 记录的是「已经应用到控件上的可见性」，
	// 其零值与 build() 结束时的控件状态一致（相关控件均被隐藏）。
	speedShown bool
	buttons    rowButtons

	// 状态部分
	status    api.Status
	preparing bool
	errorKind string
}

func newTaskRow(_ *api.Task) *taskRow {
	r := &taskRow{}
	r.ExtendBaseWidget(r)
	r.build()
	return r
}

func (r *taskRow) build() {
	r.name = widget.NewLabel("")
	r.name.TextStyle.Bold = true
	r.name.Truncation = fyne.TextTruncateEllipsis

	r.createdAtLbl = widget.NewLabel("")
	r.createdAtLbl.Alignment = fyne.TextAlignTrailing

	r.size = widget.NewLabel("")

	r.statusLbl = widget.NewLabel("")
	r.statusLbl.Alignment = fyne.TextAlignCenter

	r.progress = widget.NewProgressBar()
	r.progress.TextFormatter = func() string { return "" }

	r.speed = widget.NewLabel("")
	r.speed.Alignment = fyne.TextAlignTrailing
	r.remTime = widget.NewLabel("")
	r.remTime.Alignment = fyne.TextAlignTrailing
	r.startBtn = widget.NewButtonWithIcon("", theme.MediaPlayIcon(), func() {})
	r.pauseBtn = widget.NewButtonWithIcon("", theme.MediaPauseIcon(), func() {})
	r.cancelBtn = widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {})
	r.detailsBtn = widget.NewButtonWithIcon("", theme.InfoIcon(), func() {})
	r.openFolderBtn = widget.NewButtonWithIcon("", theme.FolderIcon(), func() {})
	r.openFileBtn = widget.NewButtonWithIcon("", theme.FileIcon(), func() {})

	for _, b := range []*widget.Button{r.startBtn, r.pauseBtn, r.cancelBtn, r.detailsBtn, r.openFolderBtn, r.openFileBtn} {
		b.Importance = widget.LowImportance
	}
	// 控件默认可见，先按「无任务」隐藏状态相关的控件：这样 rowState 的
	// 零值就等于控件的实际状态，refresh 只需处理真正的差异。
	// 首次 refresh（bind 时会立即发生）会按状态重新显示。
	r.startBtn.Hide()
	r.pauseBtn.Hide()
	r.openFolderBtn.Hide()
	r.openFileBtn.Hide()
	r.speed.Hide()
	r.remTime.Hide()

	// 第一行：名称（可扩展）[大小][状态]
	row1 := container.NewBorder(
		nil, nil, nil,
		container.NewHBox(r.size, r.statusLbl),
		r.name,
	)
	// 第二行：进度条占满整行
	row2 := container.NewStack(r.progress)
	// 第三行：左侧按钮，右侧速度+剩余时间+添加时间
	row3 := container.NewBorder(
		nil, nil,
		container.NewHBox(r.startBtn, r.pauseBtn, r.openFolderBtn, r.openFileBtn, r.detailsBtn, r.cancelBtn),
		container.NewHBox(r.speed, r.remTime, r.createdAtLbl),
		layout.NewSpacer(),
	)

	r.inner = container.NewVBox(row1, row2, row3)
}

func (r *taskRow) onProgress(ev api.Event) {
	r.task = ev.Task
	// 进度事件带的就是当前速度，可能为 0（此刻没有数据到达）。
	// 旧实现用 `if ev.SpeedBPS > 0` 过滤，导致下载停摆时界面仍显示旧速度。
	r.curSpeed = ev.SpeedBPS
	r.refresh()
}

func (r *taskRow) bind(t *api.Task, svc rpc.Client) {
	//   - curSpeed：不在 Task 结构体中，仅由进度事件更新。
	r.task = t
	r.svc = svc
	r.refresh()
	r.bindButtons(t, svc)
}

func (r *taskRow) bindButtons(t *api.Task, svc rpc.Client) {
	if t == nil {
		return
	}
	taskID := t.ID
	// 复制一份供闭包读取当前快照;乐观覆盖则在 refresh 内根据 r.task 计算。
	startBtn := r.startBtn
	pauseBtn := r.pauseBtn
	startBtn.OnTapped = func() {
		// 乐观更新:让用户立即看到「下载中/准备中」,不等事件回环。
		down := api.StatusDownloading
		r.optimisticStatus = &down
		fyne.Do(func() { r.refresh() })
		if err := svc.Start(taskID); err != nil {
			// 启动失败要把乐观状态收回去,否则界面会一直停在「下载中」。
			r.optimisticStatus = nil
			fyne.Do(func() { r.refresh() })
			showError(globalWin, err)
		}
	}
	pauseBtn.OnTapped = func() {
		paused := api.StatusPaused
		r.optimisticStatus = &paused
		fyne.Do(func() { r.refresh() })
		if err := svc.Pause(taskID); err != nil {
			r.optimisticStatus = nil
			fyne.Do(func() { r.refresh() })
			showError(globalWin, err)
		}
	}
	r.cancelBtn.OnTapped = func() { confirmDelete(t, svc) }
	r.detailsBtn.OnTapped = func() { showChunkDetails(t, svc, globalWin) }
	r.openFolderBtn.OnTapped = func() {
		if t.SavePath == "" {
			return
		}
		openFolder(taskFolder(t))
	}
	r.openFileBtn.OnTapped = func() {
		if t.SavePath == "" {
			return
		}
		openFile(taskFile(t))
	}
}

func (r *taskRow) refresh() {
	t := r.task
	if t == nil {
		// 未绑定任务：清空显示并隐藏动作按钮；下一次 bind 全量重渲染。
		r.st.valid = false
		r.name.SetText("")
		r.progress.SetValue(0)
		r.setVis(r.startBtn, showStart, false)
		r.setVis(r.pauseBtn, showPause, false)
		r.setSpeedVisible(false)
		return
	}
	eff, preparing := r.effectiveStatus(t)
	// 进度部分逐值短路；状态部分只在 effective status / 准备中判定变化时执行。
	r.refreshProgress(t, eff)
	errKind := ""
	if t != nil {
		errKind = t.ErrorKind
	}
	r.refreshStatus(eff, preparing, errKind)
}

// effectiveStatus 返回实际用于渲染的状态：乐观覆盖优先于后端快照。
//
// 乐观状态：用户刚点完 Start/Pause，后端事件还没回环，先按用户意图渲染；
// 真实事件（status 与乐观值一致）由 taskList.onEvent 清掉覆盖，
// 中途收到的 progress 事件不清覆盖，直到 status 事件落地。
//
// 准备阶段判定：store 中 Status 仍是 Pending，且 scheduler 已为该任务预留了
// slot（engine 尚未接管）。乐观覆盖为 Downloading 时不再视为「准备中」，
// 用户刚点完 Start 不应再看到「准备中」闪烁。
func (r *taskRow) effectiveStatus(t *api.Task) (api.Status, bool) {
	eff := t.Status
	if r.optimisticStatus != nil {
		eff = *r.optimisticStatus
	}
	preparing := eff == api.StatusPending && r.svc != nil && r.isPreparingCached(t.ID)
	return eff, preparing
}

// preparingTTL 是「准备中」判定的缓存窗口。
const preparingTTL = 500 * time.Millisecond

// isPreparingCached 以短 TTL 缓存 IsPreparing 的结果。
//
// IsPreparing 是一次阻塞 RPC，而 effectiveStatus 在每次 refresh 里都会
// 被调用（每个可见行的 bind、每个事件）。队列里堆着几十个等待中的任务
// 时，没有缓存就等于在渲染路径上排队做几十次往返。准备阶段本身很短，
// 500ms 的陈旧窗口不会让用户看到错误的状态。
func (r *taskRow) isPreparingCached(id string) bool {
	// 命中条件包含任务 ID：行被复用给另一个任务时必须重新询问。
	if id == r.preparingID && !r.preparingAt.IsZero() && time.Since(r.preparingAt) < preparingTTL {
		return r.preparingVal
	}
	r.preparingVal = r.svc.IsPreparing(id)
	r.preparingID = id
	r.preparingAt = time.Now()
	return r.preparingVal
}

// refreshProgress 写入随进度变化的部分：名称、添加时间、大小、进度条，
// 以及下载中才显示的速度与剩余时间。每个值都先与上次渲染值比较。
func (r *taskRow) refreshProgress(t *api.Task, eff api.Status) {
	r.setText(r.name, &r.st.name, displayName(t))
	r.setText(r.createdAtLbl, &r.st.createdAt, ilocale.T("taskRow.createdAt.prefix")+formatTime(t.CreatedAt))
	r.setText(r.size, &r.st.size, taskSizeText(t.TotalSize))

	pct := 0.0
	if t.TotalSize > 0 {
		pct = float64(t.Downloaded) / float64(t.TotalSize)
	}
	if pct > 1 {
		pct = 1
	}
	if !r.st.valid || r.st.pct != pct {
		r.st.pct = pct
		r.progress.SetValue(pct)
	}

	downloading := eff == api.StatusDownloading
	r.setSpeedVisible(downloading)
	if downloading {
		r.setText(r.speed, &r.st.speed, formatBPS(r.curSpeed))
		r.setText(r.remTime, &r.st.eta, etaText(t, r.curSpeed))
	}
}

// refreshStatus 只在 effective status（或「准备中」判定）变化时更新状态标签、
// 按钮可见性与图标——这些操作会触发布局与图标绘制，是每个 tick 里最贵的部分。
func (r *taskRow) refreshStatus(eff api.Status, preparing bool, errorKind string) {
	s := &r.st
	if s.valid && s.status == eff && s.preparing == preparing && s.errorKind == errorKind {
		return
	}
	s.status = eff
	s.preparing = preparing
	s.errorKind = errorKind
	s.valid = true

	switch eff {
	case api.StatusPending:
		if preparing {
			r.statusLbl.SetText(ilocale.T("taskRow.status.preparing"))
			r.setVis(r.pauseBtn, showPause, true)
			r.setVis(r.startBtn, showStart, false)
		} else {
			r.statusLbl.SetText(ilocale.T("taskRow.status.pending"))
			r.startBtn.SetIcon(theme.MediaPlayIcon())
			r.startBtn.Importance = widget.LowImportance
			r.setVis(r.pauseBtn, showPause, false)
			r.setVis(r.startBtn, showStart, true)
		}
		r.setVis(r.openFolderBtn, showFolder, false)
		r.setVis(r.openFileBtn, showFile, false)
	case api.StatusDownloading:
		r.statusLbl.SetText(ilocale.T("taskRow.status.downloading"))
		r.setVis(r.startBtn, showStart, false)
		r.setVis(r.pauseBtn, showPause, true)
		r.setVis(r.openFolderBtn, showFolder, false)
		r.setVis(r.openFileBtn, showFile, false)
	case api.StatusPaused:
		r.statusLbl.SetText(ilocale.T("taskRow.status.paused"))
		r.startBtn.SetIcon(theme.MediaPlayIcon())
		r.startBtn.Importance = widget.LowImportance
		r.setVis(r.startBtn, showStart, true)
		r.setVis(r.pauseBtn, showPause, false)
		r.setVis(r.openFolderBtn, showFolder, false)
		r.setVis(r.openFileBtn, showFile, false)
	case api.StatusCompleted:
		r.statusLbl.SetText(ilocale.T("taskRow.status.completed"))
		r.setVis(r.pauseBtn, showPause, false)
		r.setVis(r.startBtn, showStart, false)
		r.setVis(r.openFolderBtn, showFolder, true)
		r.setVis(r.openFileBtn, showFile, true)
	case api.StatusFileLost:
		r.statusLbl.SetText(ilocale.T("taskRow.status.filelost"))
		r.startBtn.SetIcon(theme.DownloadIcon())
		r.startBtn.Importance = widget.HighImportance
		r.setVis(r.startBtn, showStart, true)
		r.setVis(r.pauseBtn, showPause, false)
		r.setVis(r.openFolderBtn, showFolder, false)
		r.setVis(r.openFileBtn, showFile, false)
	case api.StatusFailed:
		reason := errorKindText(errorKind)
		if reason == "" {
			r.statusLbl.SetText(ilocale.T("taskRow.status.failed"))
		} else {
			r.statusLbl.SetText(ilocale.TF("taskRow.status.failedWith",
				"失败：{{ .Reason }}", map[string]any{"Reason": reason}))
		}
		r.startBtn.SetIcon(theme.MediaReplayIcon())
		r.startBtn.Importance = widget.LowImportance
		r.setVis(r.startBtn, showStart, true)
		r.setVis(r.pauseBtn, showPause, false)
		// 失败的任务不该还留着「打开文件夹/打开文件」——文件可能根本没
		// 落盘。之前这个分支没重置,任务从「已完成」变成「失败」后按钮
		// 会一直亮着。
		r.setVis(r.openFolderBtn, showFolder, false)
		r.setVis(r.openFileBtn, showFile, false)
	}
}

func errorKindText(kind string) string {
	if kind == "" || kind == "unknown" {
		return ""
	}
	key := "taskRow.error." + kind
	text := ilocale.T(key)
	if text == key {
		return ""
	}
	return text
}

// confirmDelete 删除任务前先问一句。
//
// 删除会连同已下载的数据一起清掉(scheduler.Delete → removeTaskData 先删
// .part 文件),之前是零确认:手滑点一下,几个 GB 的进度就没了。
func confirmDelete(t *api.Task, svc rpc.Client) {
	name := displayName(t)
	message := ilocale.TF("taskRow.delete.confirm",
		"确定删除任务「{{ .Name }}」吗?已下载的内容也会一并删除。",
		map[string]any{"Name": name})
	showConfirmDialog(globalWin, ilocale.T("taskRow.delete.title"), message,
		ilocale.T("taskRow.delete.confirmBtn"), func() {
			if err := svc.Delete(t.ID); err != nil {
				showError(globalWin, err)
			}
		})
}

// setText 仅在文本与上次写入的不同（或尚未渲染过）时写标签。
func (r *taskRow) setText(l *widget.Label, cached *string, text string) {
	if r.st.valid && *cached == text {
		return
	}
	*cached = text
	l.SetText(text)
}

// setVis 仅在期望可见性与上次应用的不同的 Show/Hide 按钮。
func (r *taskRow) setVis(btn *widget.Button, bit rowButtons, want bool) {
	if (r.st.buttons&bit != 0) == want {
		return
	}
	if want {
		r.st.buttons |= bit
		btn.Show()
		return
	}
	r.st.buttons &^= bit
	btn.Hide()
}

// setSpeedVisible 统一控制速度与剩余时间两个标签的可见性。
func (r *taskRow) setSpeedVisible(show bool) {
	if r.st.speedShown == show {
		return
	}
	r.st.speedShown = show
	if show {
		r.speed.Show()
		r.remTime.Show()
		return
	}
	r.speed.Hide()
	r.remTime.Hide()
}
func (r *taskRow) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(r.inner)
}

// displayName 返回任务的人类可读文件名。
func displayName(t *api.Task) string {
	if t.SavePath != "" {
		return filepath.Base(t.SavePath)
	}
	return t.URL
}

// taskFolder 返回「打开文件夹」按钮应打开的目录。
// 普通任务的 SavePath 是一个文件,打开其所在目录;BT 任务的 SavePath
// 本身就是「任务目录」(种子内容与 .part 临时文件都在里面),直接打开它。
func taskFolder(t *api.Task) string {
	if isBittorrentTask(t) {
		return t.SavePath
	}
	return filepath.Dir(t.SavePath)
}

// taskFile 返回「打开文件」按钮应打开的文件。BT 单文件种子用元数据里
// 记下的相对路径定位;多文件种子没有单一文件可打开,退化为打开任务目录。
func taskFile(t *api.Task) string {
	if !isBittorrentTask(t) {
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
// 单位后缀 "/s" 与 formatBytes 一样是固定的英文缩写,数值部分才随
// 语言变化——所以这里直接拼接,不走模板。
func formatBPS(bps float64) string {
	if bps <= 0 {
		return ilocale.T("taskRow.speed.none")
	}
	return formatBytes(int64(bps)) + "/s"
}

// etaText 估算正在运行任务的剩余时间。
func etaText(t *api.Task, bps float64) string {
	if bps <= 0 || t.TotalSize <= 0 {
		return ilocale.T("taskRow.eta.unknown")
	}
	remaining := t.TotalSize - t.Downloaded
	if remaining <= 0 {
		return ilocale.T("taskRow.eta.done")
	}
	secs := int(float64(remaining) / bps)
	if secs < 0 {
		secs = 0
	}
	// 「ETA」前缀也走翻译：中文界面里生拼英文前缀会读成
	// 「ETA 5 分钟」，其余语言同理。
	return ilocale.TF("taskRow.eta.format", "ETA {{ .Time }}", map[string]any{
		"Time": formatRemainingTime(secs),
	})
}

// setGlobalSvc 由 NewMainWindow 调用，以便在不需要
// 在每个 widget 构造器中传递 svc 的情况下，使业务服务
// 可被任务行按钮回调访问。
var globalSvc rpc.Client

func setGlobalSvc(svc rpc.Client) { globalSvc = svc }

var globalWin fyne.Window

func setGlobalWindow(win fyne.Window) { globalWin = win }
