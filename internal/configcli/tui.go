// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package configcli

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// ---------------------------------------------------------------- 样式

var (
	tuiTitleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("229")).
			Background(lipgloss.Color("57")).
			Padding(0, 1)
	tuiActiveTabStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("229")).
				Background(lipgloss.Color("62")).
				Padding(0, 1)
	tuiInactiveTabStyle = lipgloss.NewStyle().
				Foreground(lipgloss.AdaptiveColor{Light: "#666666", Dark: "#9A9A9A"}).
				Padding(0, 1)
	tuiBadgeLiveStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("42"))
	tuiBadgeOfflineStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("214"))
	tuiBadgeErrStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("196"))
	tuiStatusOKStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("42"))
	tuiStatusErrStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("196"))
	tuiStatusWarnStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("214"))
	tuiDimStyle = lipgloss.NewStyle().
			Foreground(lipgloss.AdaptiveColor{Light: "#777777", Dark: "#8C8C8C"})
	tuiLabelStyle      = lipgloss.NewStyle().Bold(true)
	tuiErrorStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	tuiFocusLabelStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.AdaptiveColor{Light: "#146C2E", Dark: "#8FE3A2"})
	tuiTableHeaderStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.AdaptiveColor{Light: "#303030", Dark: "#D0D0D0"}).
				Padding(0, 1)
	tuiTableCellStyle     = lipgloss.NewStyle().Padding(0, 1)
	tuiTableSelectedStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("229")).
				Background(lipgloss.Color("57"))
)

const (
	tuiHeaderHeight  = 1
	tuiDefaultWidth  = 100
	tuiDefaultHeight = 30
)

// ---------------------------------------------------------------- 通用辅助

func tuiClamp(v, lo, hi int) int {
	if lo > hi {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func tuiTruncate(s string, width int) string {
	if width <= 0 {
		return ""
	}
	return ansi.Truncate(s, width, "…")
}

func tuiOneLine(s string, maxRunes int) string {
	s = strings.ReplaceAll(s, "\r\n", " ↵ ")
	s = strings.ReplaceAll(s, "\n", " ↵ ")
	s = strings.ReplaceAll(s, "\r", " ↵ ")
	s = strings.ReplaceAll(s, "\t", " ")
	if maxRunes <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	return string(r[:maxRunes-1]) + "…"
}

// tuiHumanBytes 与 internal/ui/format.go 的字节格式保持一致：1024 进制，
// TB/GB 保留两位小数，MB/KB 保留一位小数。
func tuiHumanBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	v := float64(n)
	switch {
	case v >= 1<<40:
		return fmt.Sprintf("%.2f TB", v/(1<<40))
	case v >= 1<<30:
		return fmt.Sprintf("%.2f GB", v/(1<<30))
	case v >= 1<<20:
		return fmt.Sprintf("%.1f MB", v/(1<<20))
	case v >= 1<<10:
		return fmt.Sprintf("%.1f KB", v/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func tuiHumanRate(bps float64) string {
	if bps <= 0 {
		return "0 B/s"
	}
	return tuiHumanBytes(int64(bps)) + "/s"
}

func tuiDurationShort(seconds int64) string {
	if seconds < 0 {
		return "-"
	}
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	minutes := seconds / 60
	if minutes < 60 {
		if rem := seconds % 60; rem > 0 {
			return fmt.Sprintf("%dm%02ds", minutes, rem)
		}
		return fmt.Sprintf("%dm", minutes)
	}
	hours := minutes / 60
	if hours < 24 {
		if rem := minutes % 60; rem > 0 {
			return fmt.Sprintf("%dh%02dm", hours, rem)
		}
		return fmt.Sprintf("%dh", hours)
	}
	days := hours / 24
	if rem := hours % 24; rem > 0 {
		return fmt.Sprintf("%dd%dh", days, rem)
	}
	return fmt.Sprintf("%dd", days)
}

func tuiPercent(downloaded, total int64, status api.Status) string {
	if total > 0 {
		p := float64(downloaded) / float64(total) * 100
		if math.IsNaN(p) || math.IsInf(p, 0) {
			return "--"
		}
		if p < 0 {
			p = 0
		}
		if p > 100 {
			p = 100
		}
		return fmt.Sprintf("%.1f%%", p)
	}
	if status == api.StatusCompleted || status == api.StatusSeeding {
		return "100.0%"
	}
	return "--"
}

func tuiPriorityLabel(p int) string {
	switch p {
	case 2:
		return locales.AddTaskPriorityUrgent()
	case 1:
		return locales.AddTaskPriorityHigh()
	default:
		return locales.AddTaskPriorityNormal()
	}
}

func tuiStatusLabel(s api.Status) string {
	switch s {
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
	case api.StatusFailed:
		return locales.TaskRowStatusFailed()
	case api.StatusFileLost:
		return locales.TaskRowStatusFilelost()
	default:
		return string(s)
	}
}

func tuiTaskDisplayName(t *api.Task) string {
	if t == nil {
		return ""
	}
	if t.SavePath != "" {
		base := t.SavePath
		if i := strings.LastIndexAny(base, `/\`); i >= 0 && i+1 < len(base) {
			base = base[i+1:]
		}
		if base != "" {
			return base
		}
	}
	return t.URL
}

// ---------------------------------------------------------------- 模态框辅助

func tuiModalDimensions(width, height, maxHeight int) (outerW, outerH, innerW, innerH int) {
	outerW = tuiClamp(width-4, 40, 104)
	if maxHeight > 0 {
		outerH = tuiClamp(height-2, 12, maxHeight)
	} else {
		outerH = tuiClamp(height-2, 12, 40)
	}
	// lipgloss 的 Width/Height 已包含 padding，边框额外占 2 行/列。
	innerW = outerW - 2 - 4
	innerH = outerH - 2 - 2
	if innerW < 10 {
		innerW = 10
	}
	if innerH < 3 {
		innerH = 3
	}
	return
}

func tuiModalStyle(outerW, outerH int) lipgloss.Style {
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.AdaptiveColor{Light: "#AD58B4", Dark: "#EE6FF8"}).
		Padding(1, 2).
		Width(outerW - 2).
		Height(outerH - 2)
}

func tuiBigModal(width, height int) (outerW, outerH, innerW, innerH int, style lipgloss.Style) {
	outerW, outerH, innerW, innerH = tuiModalDimensions(width, height, 34)
	return outerW, outerH, innerW, innerH, tuiModalStyle(outerW, outerH)
}

// ---------------------------------------------------------------- 根应用

type tuiScreenID int

const (
	screenTasks tuiScreenID = iota
	screenSettings
)

type tasksTickMsg struct{}

type engineEventsMsg struct {
	gen    int
	events []api.Event
}

type engineClosedMsg struct{ gen int }

type tuiApp struct {
	env    *env
	locale string

	width  int
	height int

	screen   tuiScreenID
	tasks    *tasksScreen
	settings *settingsScreen

	engineUp  bool
	downBPS   float64
	upBPS     float64
	totalDown int64
	totalUp   int64

	subGen int
	subCh  <-chan api.Event
	unsub  func()
}

func newTUIApp(e *env) *tuiApp {
	a := &tuiApp{
		env:      e,
		width:    tuiDefaultWidth,
		height:   tuiDefaultHeight,
		screen:   screenTasks,
		engineUp: false,
	}
	a.installInitialLocale()
	a.tasks = newTasksScreen(e)
	a.settings = newSettingsScreen(e)
	a.settings.localeChanged = a.syncLocale
	a.resize(tuiDefaultWidth, tuiDefaultHeight)
	_ = a.initialConnect()
	return a
}

func (a *tuiApp) installInitialLocale() {
	tag := tuiResolveLocale(a.env.cur.Language)
	tuiInstallLocale(tag)
	a.locale = tag
}

// syncLocale 在设置页保存语言或重连加载到新语言后，立即刷新两个界面的
// 缓存文案（表头、筛选、快捷键提示、设置分类与字段说明）。
func (a *tuiApp) syncLocale() {
	tag := tuiResolveLocale(a.env.cur.Language)
	if tag == a.locale {
		return
	}
	tuiInstallLocale(tag)
	a.locale = tag
	if a.tasks != nil {
		a.tasks.applyLanguage()
	}
	if a.settings != nil {
		a.settings.applyLanguage()
	}
}

func (a *tuiApp) initialConnect() error {
	a.settings.reloadData()
	if a.env.liveCli == nil {
		a.engineUp = false
		a.tasks.onDisconnected()
		if err := a.env.appStartErr; err != nil {
			a.tasks.setStatus(tuiTF("tuiAppStartFailedTasks", map[string]any{"err": err.Error()}), true)
			a.settings.setStatus(tuiTF("tuiAppStartFailedSettings", map[string]any{"err": err.Error()}), true)
		}
		return nil
	}
	cli := a.env.liveCli
	a.engineUp = true
	tasks, err := cli.List(api.FilterAll, api.SortCreatedDesc)
	if err != nil {
		a.engineUp = false
		a.tasks.setTasks(nil)
		a.tasks.setStatus(tuiTF("tuiStatusLoadTasksFailed", map[string]any{"err": err.Error()}), true)
		return err
	}
	a.tasks.setTasks(tasks)
	ch, unsub := cli.Subscribe()
	a.subGen++
	a.subCh = ch
	a.unsub = unsub
	return nil
}

func (a *tuiApp) Init() tea.Cmd {
	return tea.Batch(a.waitEventsCmd(), tuiTickCmd())
}

func tuiTickCmd() tea.Cmd {
	return tea.Tick(3*time.Second, func(time.Time) tea.Msg {
		return tasksTickMsg{}
	})
}

func (a *tuiApp) waitEventsCmd() tea.Cmd {
	if a.subCh == nil {
		return nil
	}
	return waitTaskEventsCmd(a.subGen, a.subCh)
}

func waitTaskEventsCmd(gen int, ch <-chan api.Event) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return engineClosedMsg{gen: gen}
		}
		events := make([]api.Event, 0, 1)
		events = append(events, ev)
		for len(events) < 64 {
			select {
			case ev2, ok := <-ch:
				if !ok {
					return engineEventsMsg{gen: gen, events: events}
				}
				events = append(events, ev2)
			default:
				return engineEventsMsg{gen: gen, events: events}
			}
		}
		return engineEventsMsg{gen: gen, events: events}
	}
}

func (a *tuiApp) stopSubscription() {
	if a.unsub != nil {
		a.unsub()
		a.unsub = nil
	}
	a.subCh = nil
}

func (a *tuiApp) resetTraffic() {
	a.downBPS, a.upBPS = 0, 0
	a.totalDown, a.totalUp = 0, 0
}

func (a *tuiApp) activeScreen() tuiStatusSetter {
	if a.screen == screenSettings {
		return a.settings
	}
	return a.tasks
}

func (a *tuiApp) activeBusy() bool {
	if a.screen == screenSettings {
		return a.settings.busy()
	}
	return a.tasks.busy()
}

func (a *tuiApp) activeScreenID() tuiScreenID { return a.screen }

func (a *tuiApp) resize(width, height int) {
	if width <= 0 {
		width = tuiDefaultWidth
	}
	if height <= 0 {
		height = tuiDefaultHeight
	}
	a.width = width
	a.height = height
	childH := height - tuiHeaderHeight
	if childH < 3 {
		childH = 3
	}
	a.tasks.resize(width, childH)
	a.settings.resize(width, childH)
}

func (a *tuiApp) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch m := msg.(type) {
	case tea.WindowSizeMsg:
		a.resize(m.Width, m.Height)
		return a, nil

	case engineEventsMsg:
		if m.gen != a.subGen {
			return a, nil
		}
		a.handleEvents(m.events)
		return a, a.waitEventsCmd()

	case engineClosedMsg:
		if m.gen != a.subGen {
			return a, nil
		}
		a.subCh = nil
		a.unsub = nil
		a.engineUp = false
		msg := tuiT("tuiEventStreamClosed")
		a.tasks.setStatus(msg, true)
		a.settings.setStatus(msg, true)
		return a, nil

	case tasksTickMsg:
		if a.engineUp && a.env.liveCli != nil {
			a.refreshTasks()
		}
		return a, tuiTickCmd()

	case tea.KeyMsg:
		cmd := a.handleKey(m)
		a.syncLocale()
		return a, cmd
	}

	// 其余消息（光标闪烁、列表过滤结果等）交给两个界面，避免切屏时丢失。
	settingsCmd := a.settings.handleMsg(msg)
	tasksCmd := a.tasks.handleMsg(msg)
	return a, tea.Batch(settingsCmd, tasksCmd)
}

func (a *tuiApp) handleKey(msg tea.KeyMsg) tea.Cmd {
	k := msg.String()
	if k == "ctrl+c" {
		return tea.Quit
	}
	if !a.activeBusy() {
		switch k {
		case "q":
			return tea.Quit
		case "1":
			a.screen = screenTasks
			return nil
		case "2":
			a.screen = screenSettings
			return nil
		case "r":
			return a.handleReconnect()
		}
	}
	if a.screen == screenSettings {
		return a.settings.handleKey(msg)
	}
	return a.tasks.handleKey(msg)
}

func (a *tuiApp) handleReconnect() tea.Cmd {
	cmd, err := a.reconnect()
	if err != nil {
		a.activeScreen().setStatus(tuiTF("tuiRefreshFailed", map[string]any{"err": err.Error()}), true)
		return cmd
	}
	if a.env.liveCli == nil {
		if err := a.env.appStartErr; err != nil {
			a.tasks.setStatus(tuiTF("tuiAppStartFailedTasks", map[string]any{"err": err.Error()}), true)
			a.settings.setStatus(tuiTF("tuiAppStartFailedSettings", map[string]any{"err": err.Error()}), true)
		} else {
			a.tasks.setStatus(tuiT("tuiNoEngineTasksOffline"), true)
			a.settings.setStatus(tuiT("tuiNoEngineSettingsOffline"), true)
		}
		return cmd
	}
	a.activeScreen().setStatus(tuiT("tuiReconnected"), false)
	return cmd
}

func (a *tuiApp) reconnect() (tea.Cmd, error) {
	a.stopSubscription()
	a.env.dropLiveClient()
	a.engineUp = false
	a.subCh = nil
	a.subGen++
	a.resetTraffic()

	if err := a.env.loadSettings(); err != nil {
		a.settings.reloadData()
		a.tasks.setTasks(nil)
		a.tasks.onDisconnected()
		return nil, err
	}
	a.syncLocale()
	a.settings.reloadData()
	if a.env.liveCli == nil {
		a.tasks.setTasks(nil)
		a.tasks.onDisconnected()
		return nil, nil
	}
	cli := a.env.liveCli
	tasks, err := cli.List(api.FilterAll, api.SortCreatedDesc)
	if err != nil {
		a.engineUp = false
		a.tasks.setTasks(nil)
		a.tasks.onDisconnected()
		return nil, fmt.Errorf("%s: %w", tuiT("tuiErrReadTasksPrefix"), err)
	}
	a.engineUp = true
	a.tasks.setTasks(tasks)
	ch, unsub := cli.Subscribe()
	a.subGen++
	a.subCh = ch
	a.unsub = unsub
	return waitTaskEventsCmd(a.subGen, ch), nil
}

func (a *tuiApp) refreshTasks() {
	cli := a.env.liveCli
	if cli == nil {
		return
	}
	tasks, err := cli.List(api.FilterAll, api.SortCreatedDesc)
	if err != nil {
		a.tasks.setStatus(tuiTF("tuiStatusRefreshTasksFailed", map[string]any{"err": err.Error()}), true)
		return
	}
	a.tasks.setTasks(tasks)
}

func (a *tuiApp) handleEvents(events []api.Event) {
	taskEvents := make([]api.Event, 0, len(events))
	for _, ev := range events {
		if ev.Why == "speed" {
			a.downBPS = ev.SpeedBPS
			a.upBPS = ev.UploadBPS
			a.totalDown = ev.TotalDownloaded
			a.totalUp = ev.TotalUploaded
			continue
		}
		taskEvents = append(taskEvents, ev)
	}
	if len(taskEvents) == 0 {
		return
	}
	if a.tasks.applyEvents(taskEvents) {
		a.refreshTasks()
	}
}

func (a *tuiApp) headerView() string {
	var b strings.Builder
	b.WriteString(tuiTitleStyle.Render("LGDM"))
	b.WriteString(" ")

	tasksTabText := "1 " + locales.TaskListHeaderName()
	settingsTabText := "2 " + locales.MainToolbarSettings()
	tasksTab := tuiInactiveTabStyle.Render(tasksTabText)
	settingsTab := tuiInactiveTabStyle.Render(settingsTabText)
	if a.screen == screenTasks {
		tasksTab = tuiActiveTabStyle.Render(tasksTabText)
	} else {
		settingsTab = tuiActiveTabStyle.Render(settingsTabText)
	}
	b.WriteString(tasksTab)
	b.WriteString(" ")
	b.WriteString(settingsTab)
	b.WriteString("  ")

	switch {
	case a.engineUp && a.env.liveCli != nil:
		b.WriteString(tuiBadgeLiveStyle.Render(tuiT("tuiBadgeLive")))
	case a.env.liveCli != nil:
		b.WriteString(tuiBadgeErrStyle.Render(tuiT("tuiBadgeDisconnected")))
	default:
		b.WriteString(tuiBadgeOfflineStyle.Render(tuiT("tuiBadgeOffline")))
	}

	if a.engineUp {
		b.WriteString("  ")
		b.WriteString(tuiDimStyle.Render(fmt.Sprintf("↓ %s  ↑ %s", tuiHumanRate(a.downBPS), tuiHumanRate(a.upBPS))))
	}
	if a.env.dir() != "" {
		used := ansi.StringWidth(b.String())
		remain := a.width - used - 3
		if remain >= 12 {
			dir := tuiTruncate(a.env.dir(), remain)
			b.WriteString("  ")
			b.WriteString(tuiDimStyle.Render(dir))
		}
	}
	return tuiTruncate(b.String(), a.width)
}

func (a *tuiApp) View() string {
	header := a.headerView()
	var body string
	if a.screen == screenSettings {
		body = a.settings.view()
	} else {
		body = a.tasks.view()
	}
	return lipgloss.JoinVertical(lipgloss.Left, header, body)
}

// tuiStatusSetter 是根应用向当前界面写入状态提示的最小接口。
type tuiStatusSetter interface {
	setStatus(msg string, isErr bool)
}

// ---------------------------------------------------------------- TUI 入口

func (e *env) cmdTUI(rest []string) (int, error) {
	if len(rest) > 0 {
		return 2, errors.New("tui 不接受参数")
	}
	return e.runTUI()
}

func (e *env) runTUI() (int, error) {
	e.autoStartApp = true
	if err := e.loadSettings(); err != nil {
		return 1, err
	}
	app := newTUIApp(e)
	p := tea.NewProgram(app, tea.WithAltScreen())
	if _, err := p.Run(); err != nil {
		return 1, errors.New(tuiTF("tuiErrStart", map[string]any{"err": err.Error()}))
	}
	return 0, nil
}
