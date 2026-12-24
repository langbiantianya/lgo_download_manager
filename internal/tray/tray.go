// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package tray 提供系统托盘（mygo 的 StatusNotifierItem / Win32 托盘）。
// 托盘运行在托盘主进程中：UI 子进程关闭/崩溃不影响托盘，
// 菜单可随时重新拉起 UI。
//
// Linux 上 mygo 把图标当作 org.kde.StatusNotifierItem 直接挂在会话总线上，
// 菜单是 com.canonical.dbusmenu，全程不经过 GTK 控件；但 mygo 的 App 仍要
// gtk_init_check 才能"就绪"，而 NewTray 只能在就绪后创建。因此托盘主进程
// 的主 goroutine 必须交给 mygo 的事件循环（见 main.go）。
package tray

import (
	_ "embed"
	"runtime"
	"sync"

	"github.com/egoist/mygo"

	"lgo_download_manager/internal/logging"

	"lgo_download_manager/locales"
)

// 嵌入托盘图标。mygo 的 TrayOptions.Icon 统一收 PNG 字节，
// Windows 不再需要 .ico 的临时文件（旧实现给 LoadImageW 落盘 .ico）。
//
//go:embed assets/tray-22.png
var trayIcon22 []byte

//go:embed assets/tray-32.png
var trayIcon32 []byte

//go:embed assets/tray.png
var trayIcon64 []byte

// Callbacks 描述托盘菜单触发的回调。
//
// mygo 在主线程上派发菜单点击，回调里不要做阻塞操作：
// Open 只负责拉起/显示 UI 子进程，Quit 只负责投递一次退出请求。
type Callbacks struct {
	// Open 在用户点击 "Open" 菜单项时调用。
	Open func()

	// NewTask 在用户点击 "新建任务" 时调用。
	NewTask func()

	// PauseAll 在用户点击 "暂停全部" 时调用。
	PauseAll func()

	// ResumeAll 在用户点击 "恢复全部" 时调用。
	ResumeAll func()

	// LimitEnabled 报告当前是否启用了全局限速（决定复选框状态）。
	LimitEnabled func() bool

	// ToggleLimit 在用户点击 "限速" 复选框时调用。
	ToggleLimit func()

	// Settings 在用户点击 "设置" 时调用。
	Settings func()

	// Quit 在用户点击 "退出" 菜单项时调用。
	// 调用方负责结束托盘进程（并回收 UI 与引擎子进程）。
	Quit func()
}

// state 是当前托盘的全局引用。
//
// mygo 的 MenuItem 支持 SetLabel 就地改文案，但 ToolTip 只能在构造时给，
// 所以 Reload 采用"用新语言的模板重建菜单再 SetMenu"的方式：
// 相比就地改字段，重建能同时刷新 label 与 tooltip，且不涉及任何
// 关闭通道语义（旧实现在 MenuItem.Remove() 关闭 ClickedCh 时误触发过 Quit）。
var (
	trayMu           sync.Mutex
	current          *mygo.Tray
	limitItem        *mygo.MenuItem
	cbRef            Callbacks
	currentStatus    Status
	appliedTooltip   string
	appliedIconState trayState
)

// Start 创建托盘图标。
//
// 必须在 mygo 应用就绪之后调用（即放在 mygo.App.WhenReady 里）：
// NewTray 在应用未就绪时会 panic。
func Start(cb Callbacks) {
	menu := newMenu(cb)
	limit := menu.ItemByID("toggle-limit")

	trayMu.Lock()
	st := currentStatus
	trayMu.Unlock()
	tooltip := statusTooltip(st)

	t, err := mygo.NewTray(mygo.TrayOptions{
		// ID 是面板记住图标的键（KDE Plasma 记"显示/隐藏"），
		// 固定成应用名，重装/重启后位置不变。
		ID:             "lgo_download_manager",
		Icon:           trayIconForStatus(st),
		IconIsTemplate: tintedByDesktop(),
		ToolTip:        tooltip,
		Menu:           menu,
	})
	if err != nil {
		logging.Printf("tray: create: %v", err)
		return
	}

	trayMu.Lock()
	current, limitItem, cbRef = t, limit, cb
	appliedTooltip = tooltip
	appliedIconState = st.state()
	trayMu.Unlock()
	logging.Println("tray: ready")
}

// newMenu 按当前语言构造菜单。
//
// 与托盘状态无关，单独拆出来以便测试：它只碰 mygo 的菜单模板结构体，
// 不需要 mygo 应用就绪。
func newMenu(cb Callbacks) *mygo.Menu {
	open := &mygo.MenuItem{
		ID:      "open",
		Label:   locales.TrayMenuOpen(),
		ToolTip: locales.TrayMenuOpenTooltip(),
	}
	open.Click = func(*mygo.MenuItem, *mygo.Window) {
		if cb.Open != nil {
			cb.Open()
		}
	}

	newTask := &mygo.MenuItem{
		ID:      "new-task",
		Label:   locales.TrayMenuNewTask(),
		ToolTip: locales.TrayMenuNewTaskTooltip(),
	}
	newTask.Click = func(*mygo.MenuItem, *mygo.Window) {
		if cb.NewTask != nil {
			cb.NewTask()
		}
	}

	pauseAll := &mygo.MenuItem{
		ID:      "pause-all",
		Label:   locales.TrayMenuPauseAll(),
		ToolTip: locales.TrayMenuPauseAllTooltip(),
	}
	pauseAll.Click = func(*mygo.MenuItem, *mygo.Window) {
		if cb.PauseAll != nil {
			cb.PauseAll()
		}
	}

	resumeAll := &mygo.MenuItem{
		ID:      "resume-all",
		Label:   locales.TrayMenuResumeAll(),
		ToolTip: locales.TrayMenuResumeAllTooltip(),
	}
	resumeAll.Click = func(*mygo.MenuItem, *mygo.Window) {
		if cb.ResumeAll != nil {
			cb.ResumeAll()
		}
	}

	limit := &mygo.MenuItem{
		ID:      "toggle-limit",
		Type:    mygo.MenuItemCheckbox,
		Label:   locales.TrayMenuLimit(),
		ToolTip: locales.TrayMenuLimitTooltip(),
	}
	if cb.LimitEnabled != nil {
		limit.Checked = cb.LimitEnabled()
	}
	limit.Click = func(*mygo.MenuItem, *mygo.Window) {
		if cb.ToggleLimit != nil {
			cb.ToggleLimit()
		}
	}

	settings := &mygo.MenuItem{
		ID:      "settings",
		Label:   locales.TrayMenuSettings(),
		ToolTip: locales.TrayMenuSettingsTooltip(),
	}
	settings.Click = func(*mygo.MenuItem, *mygo.Window) {
		if cb.Settings != nil {
			cb.Settings()
		}
	}

	quit := &mygo.MenuItem{
		ID:      "quit",
		Label:   locales.TrayMenuQuit(),
		ToolTip: locales.TrayMenuQuitTooltip(),
	}
	quit.Click = func(*mygo.MenuItem, *mygo.Window) {
		if cb.Quit != nil {
			cb.Quit()
		}
	}

	return mygo.NewMenu([]*mygo.MenuItem{
		open, newTask, pauseAll, resumeAll, limit,
		mygo.Separator(), settings, mygo.Separator(), quit,
	})
}

// Reload 在语言变更后刷新托盘工具提示与菜单文案。
//
// 托盘尚未创建时静默返回：首启早期语言可能先于托盘设置好，
// 此时没有可改的对象，Start 会用当时最新的语言一次建好。
func Reload() {
	trayMu.Lock()
	t, cb := current, cbRef
	if t == nil {
		trayMu.Unlock()
		return
	}
	tooltip := statusTooltip(currentStatus)
	t.SetToolTip(tooltip)
	appliedTooltip = tooltip
	menu := newMenu(cb)
	limitItem = menu.ItemByID("toggle-limit")
	t.SetMenu(menu)
	trayMu.Unlock()
}

// SyncLimitEnabled 就地更新「启用限速」复选框，不重建整个菜单。
// 设置页或 Web 端改动限速后由业务侧调用，保证与托盘菜单状态一致；
// 托盘尚未创建时静默返回。
func SyncLimitEnabled(enabled bool) {
	trayMu.Lock()
	it := limitItem
	trayMu.Unlock()
	if it != nil {
		it.SetChecked(enabled)
	}
}

// UpdateStatus 更新托盘工具提示与状态图标，仅在文案或状态变化时下发更新。
func UpdateStatus(st Status) {
	trayMu.Lock()
	defer trayMu.Unlock()
	currentStatus = st
	if current == nil {
		return
	}
	tooltip := statusTooltip(st)
	if tooltip != appliedTooltip {
		current.SetToolTip(tooltip)
		appliedTooltip = tooltip
	}
	if st.state() != appliedIconState {
		_ = current.SetIcon(trayIconForStatus(st), tintedByDesktop())
		appliedIconState = st.state()
	}
}

// Stop 销毁托盘图标并释放其会话总线连接。可重复调用。
func Stop() {
	trayMu.Lock()
	t := current
	current, limitItem, cbRef = nil, nil, Callbacks{}
	appliedTooltip = ""
	appliedIconState = stateIdle
	trayMu.Unlock()
	if t != nil {
		t.Destroy()
	}
}

// tintedByDesktop 报告是否让桌面按明暗主题给图标上色。
//
// Linux / macOS 用模板图标（深色主题下自动反白），Windows 保持原始配色：
// 旧实现在 Windows 上走的是非模板 SetIconFromFilePath 路径，行为对齐。
func tintedByDesktop() bool {
	return runtime.GOOS != "windows"
}

// trayIconForPlatform 返回最适合当前平台的托盘图标字节。
func trayIconForPlatform() []byte {
	switch runtime.GOOS {
	case "darwin":
		return trayIcon64
	case "linux":
		return trayIcon22
	default:
		return trayIcon32
	}
}
