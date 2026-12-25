// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package configcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/table"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/urlkind"
	"lgo_download_manager/locales"
)

type taskFilterOption struct {
	Filter api.StatusFilter
	Label  string
}

func tuiTaskFilters() []taskFilterOption {
	return []taskFilterOption{
		{Filter: api.FilterAll, Label: locales.MainFilterAll()},
		{Filter: api.FilterDownloading, Label: locales.MainFilterDownloading()},
		{Filter: api.FilterPending, Label: locales.MainFilterPending()},
		{Filter: api.FilterSeeding, Label: locales.MainFilterSeeding()},
		{Filter: api.FilterPaused, Label: locales.MainFilterPaused()},
		{Filter: api.FilterCompleted, Label: locales.MainFilterCompleted()},
		{Filter: api.FilterFailed, Label: locales.MainFilterFailed()},
		{Filter: api.FilterFileLost, Label: locales.MainFilterFilelost()},
	}
}

type taskSortOption struct {
	Sort  api.TaskSort
	Label string
}

func tuiTaskSorts() []taskSortOption {
	return []taskSortOption{
		{Sort: api.SortCreatedDesc, Label: locales.SettingsSortCreatedDesc()},
		{Sort: api.SortCreatedAsc, Label: locales.SettingsSortCreatedAsc()},
		{Sort: api.SortNameAsc, Label: locales.SettingsSortNameAsc()},
		{Sort: api.SortNameDesc, Label: locales.SettingsSortNameDesc()},
		{Sort: api.SortCompletedDesc, Label: locales.SettingsSortCompletedDesc()},
		{Sort: api.SortCompletedAsc, Label: locales.SettingsSortCompletedAsc()},
	}
}

type tasksMode int

const (
	tasksModeList tasksMode = iota
	tasksModeSearch
	tasksModeAdd
	tasksModeEdit
	tasksModeExport
	tasksModeConfirmDelete
	tasksModeConfirmRedownload
	tasksModeHelp
)

type tasksKeyMap struct {
	Add        key.Binding
	Smart      key.Binding
	Pause      key.Binding
	Start      key.Binding
	ResumeSeed key.Binding
	Edit       key.Binding
	Delete     key.Binding
	Redownload key.Binding
	Priority   key.Binding
	Export     key.Binding
	Filter     key.Binding
	Sort       key.Binding
	Search     key.Binding
	Reload     key.Binding
	Help       key.Binding
	Quit       key.Binding
	Up         key.Binding
	Down       key.Binding
	PageUp     key.Binding
	PageDown   key.Binding
}

func defaultTasksKeyMap() tasksKeyMap {
	return tasksKeyMap{
		Add:        key.NewBinding(key.WithKeys("a"), key.WithHelp("a", tuiT("tuiKeyAddTask"))),
		Smart:      key.NewBinding(key.WithKeys("enter", " "), key.WithHelp("enter/space", tuiT("tuiKeySmart"))),
		Pause:      key.NewBinding(key.WithKeys("p"), key.WithHelp("p", tuiT("tuiKeyPause"))),
		Start:      key.NewBinding(key.WithKeys("s"), key.WithHelp("s", tuiT("tuiKeyStart"))),
		ResumeSeed: key.NewBinding(key.WithKeys("u"), key.WithHelp("u", tuiT("tuiKeyResumeSeed"))),
		Edit:       key.NewBinding(key.WithKeys("e"), key.WithHelp("e", tuiT("tuiKeyEditTask"))),
		Delete:     key.NewBinding(key.WithKeys("d"), key.WithHelp("d", tuiT("tuiKeyDeleteTask"))),
		Redownload: key.NewBinding(key.WithKeys("R"), key.WithHelp("R", tuiT("tuiKeyRedownload"))),
		Priority:   key.NewBinding(key.WithKeys("P"), key.WithHelp("P", tuiT("tuiKeyPriority"))),
		Export:     key.NewBinding(key.WithKeys("x"), key.WithHelp("x", tuiT("tuiKeyExportTorrent"))),
		Filter:     key.NewBinding(key.WithKeys("f"), key.WithHelp("f", tuiT("tuiKeyFilterTask"))),
		Sort:       key.NewBinding(key.WithKeys("o"), key.WithHelp("o", tuiT("tuiKeySort"))),
		Search:     key.NewBinding(key.WithKeys("/"), key.WithHelp("/", tuiT("tuiKeySearch"))),
		Reload:     key.NewBinding(key.WithKeys("r"), key.WithHelp("r", tuiT("tuiKeyReload"))),
		Help:       key.NewBinding(key.WithKeys("?"), key.WithHelp("?", tuiT("tuiKeyHelp"))),
		Quit:       key.NewBinding(key.WithKeys("q"), key.WithHelp("q", tuiT("tuiKeyQuit"))),
		Up:         key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", tuiT("tuiKeyUp"))),
		Down:       key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", tuiT("tuiKeyDown"))),
		PageUp:     key.NewBinding(key.WithKeys("pgup"), key.WithHelp("pgup", tuiT("tuiKeyPageUp"))),
		PageDown:   key.NewBinding(key.WithKeys("pgdown"), key.WithHelp("pgdown", tuiT("tuiKeyPageDown"))),
	}
}

func (k tasksKeyMap) ShortHelp() []key.Binding {
	return []key.Binding{k.Add, k.Smart, k.Edit, k.Delete, k.Filter, k.Sort, k.Search, k.Help, k.Quit}
}

func (k tasksKeyMap) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Up, k.Down, k.PageUp, k.PageDown},
		{k.Add, k.Edit, k.Delete, k.Redownload},
		{k.Smart, k.Pause, k.Start, k.ResumeSeed, k.Priority, k.Export},
		{k.Filter, k.Sort, k.Search, k.Reload, k.Help, k.Quit},
	}
}

type tasksScreen struct {
	env *env

	width  int
	height int

	table   table.Model
	columns []table.Column
	help    help.Model
	keys    tasksKeyMap

	tasks      map[string]*api.Task
	speeds     map[string]float64
	visibleIDs []string

	filters   []taskFilterOption
	sorts     []taskSortOption
	filterIdx int
	sortIdx   int

	searchQuery string
	searchInput textinput.Model

	status    string
	statusErr bool

	mode tasksMode

	form          *tuiForm
	editTask      *api.Task
	exportTaskID  string
	confirmTaskID string
	confirmErr    string
}

func newTasksScreen(e *env) *tasksScreen {
	km := table.DefaultKeyMap()
	km.LineUp = key.NewBinding(key.WithKeys("up", "k"))
	km.LineDown = key.NewBinding(key.WithKeys("down", "j"))
	km.PageUp = key.NewBinding(key.WithKeys("pgup"))
	km.PageDown = key.NewBinding(key.WithKeys("pgdown"))
	km.HalfPageUp = key.NewBinding(key.WithKeys("ctrl+u"))
	km.HalfPageDown = key.NewBinding(key.WithKeys("ctrl+d"))
	km.GotoTop = key.NewBinding(key.WithKeys("home", "g"))
	km.GotoBottom = key.NewBinding(key.WithKeys("end", "G"))

	styles := table.DefaultStyles()
	styles.Header = tuiTableHeaderStyle
	styles.Cell = tuiTableCellStyle
	styles.Selected = tuiTableSelectedStyle

	tbl := table.New(
		table.WithColumns(nil),
		table.WithRows(nil),
		table.WithFocused(true),
		table.WithKeyMap(km),
		table.WithStyles(styles),
	)

	search := textinput.New()
	search.Prompt = "› "
	search.Placeholder = tuiT("tuiSearchPlaceholder")
	search.CharLimit = 0

	m := &tasksScreen{
		env:         e,
		table:       tbl,
		help:        help.New(),
		keys:        defaultTasksKeyMap(),
		tasks:       make(map[string]*api.Task),
		speeds:      make(map[string]float64),
		filters:     tuiTaskFilters(),
		sorts:       tuiTaskSorts(),
		searchInput: search,
		width:       tuiDefaultWidth,
		height:      tuiDefaultHeight - tuiHeaderHeight,
	}
	m.resize(m.width, m.height)
	return m
}

func (m *tasksScreen) applyLanguage() {
	m.keys = defaultTasksKeyMap()
	m.filters = tuiTaskFilters()
	m.sorts = tuiTaskSorts()
	m.searchInput.Placeholder = tuiT("tuiSearchPlaceholder")
	if m.filterIdx >= len(m.filters) {
		m.filterIdx = 0
	}
	if m.sortIdx >= len(m.sorts) {
		m.sortIdx = 0
	}
	m.resize(m.width, m.height)
	m.rebuildRows(true)
}

func (m *tasksScreen) setStatus(msg string, isErr bool) {
	m.status = msg
	m.statusErr = isErr
}

func (m *tasksScreen) busy() bool {
	return m.mode != tasksModeList
}

func (m *tasksScreen) onDisconnected() {
	m.tasks = make(map[string]*api.Task)
	m.speeds = make(map[string]float64)
	m.visibleIDs = nil
	m.table.SetRows(nil)
	m.setStatus(tuiT("tuiStatusNotConnectedTasks"), true)
}

func (m *tasksScreen) resize(width, height int) {
	m.width = max(30, width)
	m.height = max(8, height)
	m.help.Width = m.width
	m.searchInput.Width = max(10, m.width-8)

	m.table.SetWidth(m.width)
	cols := m.buildColumns(m.width)
	if !taskColumnsEqual(cols, m.columns) {
		// SetColumns 会立即用旧行渲染新列，必须先清空旧行避免列数不匹配。
		oldSel := m.selectedTaskID()
		m.table.SetRows(nil)
		m.columns = cols
		m.table.SetColumns(cols)
		m.rebuildRows(false)
		if idx := slices.Index(m.visibleIDs, oldSel); oldSel != "" && idx >= 0 {
			m.table.SetCursor(idx)
		}
	}
	tableH := m.height - 8 // 工具栏 1 + 详情 5 + 状态 1 + 帮助 1
	if tableH < 2 {
		tableH = 2
	}
	m.table.SetHeight(tableH)
}

func taskColumnsEqual(a, b []table.Column) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (m *tasksScreen) buildColumns(width int) []table.Column {
	const (
		wStatus   = 8
		wProgress = 7
		wSize     = 14
		wSpeed    = 10
		wETA      = 8
		wGroup    = 12
	)
	addName := func(fixed []table.Column) []table.Column {
		sum := 0
		for _, c := range fixed {
			sum += c.Width
		}
		nameW := width - 2*(len(fixed)+1) - sum
		if nameW < 10 {
			nameW = 10
		}
		cols := make([]table.Column, 0, len(fixed)+1)
		cols = append(cols, table.Column{Title: tuiT("tuiColumnName"), Width: nameW})
		cols = append(cols, fixed...)
		return cols
	}
	switch {
	case width >= 110:
		return addName([]table.Column{
			{Title: locales.TaskListHeaderStatus(), Width: wStatus},
			{Title: locales.WebTaskProgress(), Width: wProgress},
			{Title: locales.TaskListHeaderSize(), Width: wSize},
			{Title: locales.WebTaskSpeed(), Width: wSpeed},
			{Title: locales.WebTaskEta(), Width: wETA},
			{Title: locales.MainSidebarGroups(), Width: wGroup},
		})
	case width >= 72:
		return addName([]table.Column{
			{Title: locales.TaskListHeaderStatus(), Width: wStatus},
			{Title: locales.WebTaskProgress(), Width: wProgress},
			{Title: locales.TaskListHeaderSize(), Width: wSize},
			{Title: locales.WebTaskSpeed(), Width: wSpeed},
			{Title: locales.WebTaskEta(), Width: wETA},
		})
	default:
		return addName([]table.Column{
			{Title: locales.TaskListHeaderStatus(), Width: wStatus},
			{Title: locales.WebTaskProgress(), Width: wProgress},
			{Title: locales.TaskListHeaderSize(), Width: wSize},
		})
	}
}

func (m *tasksScreen) setTasks(tasks []*api.Task) {
	next := make(map[string]*api.Task, len(tasks))
	for _, t := range tasks {
		if t != nil && t.ID != "" {
			next[t.ID] = t
		}
	}
	m.tasks = next
	for id := range m.speeds {
		if _, ok := next[id]; !ok {
			delete(m.speeds, id)
		}
	}
	m.rebuildRows(true)
}

// applyEvents 把事件合并进内存快照；返回 true 表示需要重新向后端拉取列表。
func (m *tasksScreen) applyEvents(events []api.Event) bool {
	changed := false
	needReload := false
	for _, ev := range events {
		if ev.Task != nil {
			id := ev.Task.ID
			if id == "" {
				continue
			}
			if ev.Why == "deleted" {
				delete(m.tasks, id)
				delete(m.speeds, id)
				changed = true
				continue
			}
			m.tasks[id] = ev.Task
			if ev.Why == "progress" {
				m.speeds[id] = ev.SpeedBPS
			} else if ev.Task.Status != api.StatusDownloading && ev.Task.Status != api.StatusSeeding {
				m.speeds[id] = 0
			}
			changed = true
		} else if ev.Why == "deleted" {
			needReload = true
		}
	}
	if changed {
		m.rebuildRows(true)
	}
	return needReload
}

func (m *tasksScreen) selectedTaskID() string {
	idx := m.table.Cursor()
	if idx < 0 || idx >= len(m.visibleIDs) {
		return ""
	}
	return m.visibleIDs[idx]
}

func (m *tasksScreen) selectedTask() *api.Task {
	id := m.selectedTaskID()
	if id == "" {
		return nil
	}
	return m.tasks[id]
}

func taskMatchesFilter(t *api.Task, filter api.StatusFilter) bool {
	if t == nil {
		return false
	}
	switch filter {
	case "", api.FilterAll:
		return true
	case api.FilterPending:
		return t.Status == api.StatusPending
	case api.FilterDownloading:
		return t.Status == api.StatusDownloading
	case api.FilterSeeding:
		return t.Status == api.StatusSeeding
	case api.FilterPaused:
		return t.Status == api.StatusPaused
	case api.FilterCompleted:
		return t.Status == api.StatusCompleted
	case api.FilterFailed:
		return t.Status == api.StatusFailed
	case api.FilterFileLost:
		return t.Status == api.StatusFileLost
	default:
		return true
	}
}

func taskMatchesQuery(t *api.Task, q string) bool {
	if q == "" {
		return true
	}
	for _, field := range []string{tuiTaskDisplayName(t), t.URL, t.SavePath, t.Group} {
		if strings.Contains(strings.ToLower(field), q) {
			return true
		}
	}
	return false
}

func (m *tasksScreen) sortTasks(tasks []*api.Task) {
	sortMode := api.SortCreatedDesc
	if m.sortIdx >= 0 && m.sortIdx < len(m.sorts) {
		sortMode = m.sorts[m.sortIdx].Sort
	}
	sort.SliceStable(tasks, func(i, j int) bool {
		a, b := tasks[i], tasks[j]
		switch sortMode {
		case api.SortCreatedAsc:
			if !a.CreatedAt.Equal(b.CreatedAt) {
				return a.CreatedAt.Before(b.CreatedAt)
			}
		case api.SortNameAsc:
			if a.SavePath != b.SavePath {
				return a.SavePath < b.SavePath
			}
		case api.SortNameDesc:
			if a.SavePath != b.SavePath {
				return a.SavePath > b.SavePath
			}
		case api.SortCompletedAsc:
			az, bz := a.CompletedAt.IsZero(), b.CompletedAt.IsZero()
			if az != bz {
				return !az
			}
			if !az && !a.CompletedAt.Equal(b.CompletedAt) {
				return a.CompletedAt.Before(b.CompletedAt)
			}
		case api.SortCompletedDesc:
			az, bz := a.CompletedAt.IsZero(), b.CompletedAt.IsZero()
			if az != bz {
				return !az
			}
			if !az && !a.CompletedAt.Equal(b.CompletedAt) {
				return a.CompletedAt.After(b.CompletedAt)
			}
		default:
			if !a.CreatedAt.Equal(b.CreatedAt) {
				return a.CreatedAt.After(b.CreatedAt)
			}
		}
		return a.ID < b.ID
	})
}

func (m *tasksScreen) displayedTasks() []*api.Task {
	all := make([]*api.Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		if t != nil {
			all = append(all, t)
		}
	}
	filter := api.FilterAll
	if m.filterIdx >= 0 && m.filterIdx < len(m.filters) {
		filter = m.filters[m.filterIdx].Filter
	}
	q := strings.ToLower(strings.TrimSpace(m.searchQuery))
	out := make([]*api.Task, 0, len(all))
	for _, t := range all {
		if !taskMatchesFilter(t, filter) {
			continue
		}
		if !taskMatchesQuery(t, q) {
			continue
		}
		out = append(out, t)
	}
	m.sortTasks(out)
	return out
}

func tuiTaskSizeText(t *api.Task) string {
	if t == nil {
		return ""
	}
	if t.TotalSize > 0 {
		total := tuiHumanBytes(t.TotalSize)
		if t.Downloaded > 0 && t.Downloaded < t.TotalSize {
			return tuiHumanBytes(t.Downloaded) + "/" + total
		}
		return total
	}
	if t.Downloaded > 0 {
		return tuiHumanBytes(t.Downloaded) + "/?"
	}
	return tuiT("tuiUnknown")
}

func tuiTaskETA(t *api.Task) string {
	if t == nil {
		return "-"
	}
	if t.Status == api.StatusCompleted {
		return tuiT("tuiEtaDone")
	}
	if t.Status == api.StatusSeeding {
		return "-"
	}
	if t.TotalSize <= 0 {
		return tuiT("tuiUnknown")
	}
	if t.Downloaded >= t.TotalSize {
		return tuiT("tuiEtaDone")
	}
	if t.ETASeconds > 0 {
		return tuiDurationShort(t.ETASeconds)
	}
	return "-"
}

func (m *tasksScreen) rowForTask(t *api.Task) table.Row {
	name := tuiTaskDisplayName(t)
	name = tuiOneLine(name, 120)
	switch t.Priority {
	case 2:
		name = "[" + tuiPriorityLabel(2) + "] " + name
	case 1:
		name = "[" + tuiPriorityLabel(1) + "] " + name
	}
	status := tuiStatusLabel(t.Status)
	progress := tuiPercent(t.Downloaded, t.TotalSize, t.Status)
	size := tuiTaskSizeText(t)
	speed := "-"
	if sp := m.speeds[t.ID]; sp > 0 {
		speed = tuiHumanRate(sp)
	}
	eta := tuiTaskETA(t)
	group := t.Group
	if group == "" {
		group = "-"
	}
	switch len(m.columns) {
	case 7:
		return table.Row{name, status, progress, size, speed, eta, group}
	case 6:
		return table.Row{name, status, progress, size, speed, eta}
	default:
		return table.Row{name, status, progress, size}
	}
}

func (m *tasksScreen) rebuildRows(preserveSelection bool) {
	oldSel := m.selectedTaskID()
	oldIDs := append([]string(nil), m.visibleIDs...)

	visible := m.displayedTasks()
	rows := make([]table.Row, len(visible))
	ids := make([]string, len(visible))
	for i, t := range visible {
		rows[i] = m.rowForTask(t)
		ids[i] = t.ID
	}
	same := slices.Equal(oldIDs, ids)
	m.visibleIDs = ids
	m.table.SetRows(rows)

	if preserveSelection {
		if same {
			return
		}
		if oldSel != "" {
			if idx := slices.Index(ids, oldSel); idx >= 0 {
				m.table.SetCursor(idx)
				return
			}
			if len(ids) > 0 {
				m.table.SetCursor(0)
				return
			}
			return
		}
		return
	}
	if len(ids) > 0 {
		m.table.SetCursor(0)
	}
}

func (m *tasksScreen) reloadTasks(cli rpc.Client) {
	if cli == nil {
		return
	}
	tasks, err := cli.List(api.FilterAll, api.SortCreatedDesc)
	if err != nil {
		m.setStatus(tuiTF("tuiStatusRefreshTasksFailed", map[string]any{"err": err.Error()}), true)
		return
	}
	m.setTasks(tasks)
}

func (m *tasksScreen) requireClient() (rpc.Client, bool) {
	cli := m.env.engineClient()
	if cli == nil {
		m.setStatus(tuiT("tuiStatusNotConnectedPrompt"), true)
		return nil, false
	}
	return cli, true
}

func (m *tasksScreen) toolbarView() string {
	if m.mode == tasksModeSearch {
		m.searchInput.Width = max(10, m.width-8)
		return tuiLabelStyle.Render(tuiT("tuiLabelSearch")+" ") + m.searchInput.View()
	}
	filterLabel := locales.MainFilterAll()
	if m.filterIdx >= 0 && m.filterIdx < len(m.filters) {
		filterLabel = m.filters[m.filterIdx].Label
	}
	sortLabel := locales.SettingsSortCreatedDesc()
	if m.sortIdx >= 0 && m.sortIdx < len(m.sorts) {
		sortLabel = m.sorts[m.sortIdx].Label
	}
	text := tuiTF("tuiToolbarSummary", map[string]any{
		"filter":  filterLabel,
		"sort":    sortLabel,
		"visible": len(m.visibleIDs),
		"total":   len(m.tasks),
	})
	if m.searchQuery != "" {
		text += tuiTF("tuiToolbarSearchSuffix", map[string]any{"query": m.searchQuery})
	}
	return tuiTruncate(text, m.width)
}

func (m *tasksScreen) detailLines() []string {
	lines := make([]string, 5)
	t := m.selectedTask()
	if t == nil {
		lines[0] = tuiDimStyle.Render(tuiT("tuiNoTaskSelected"))
		return lines
	}
	name := tuiTaskDisplayName(t)
	proto := t.Protocol
	if proto == "" {
		proto = "?"
	}
	group := t.Group
	if group == "" {
		group = "-"
	}
	lines[0] = tuiTF("tuiTaskDetailMain", map[string]any{
		"name": name, "protocol": proto, "priority": tuiPriorityLabel(t.Priority), "group": group,
	})
	lines[1] = tuiTF("tuiTaskDetailSave", map[string]any{"path": t.SavePath})
	lines[2] = tuiTF("tuiTaskDetailSource", map[string]any{"url": t.URL})

	totalText := tuiT("tuiUnknown")
	if t.TotalSize > 0 {
		totalText = tuiHumanBytes(t.TotalSize)
	}
	speed := "-"
	if sp := m.speeds[t.ID]; sp > 0 {
		speed = tuiHumanRate(sp)
	}
	lines[3] = tuiTF("tuiTaskDetailProgress", map[string]any{
		"downloaded": tuiHumanBytes(t.Downloaded),
		"total":      totalText,
		"percent":    tuiPercent(t.Downloaded, t.TotalSize, t.Status),
		"status":     tuiStatusLabel(t.Status),
		"speed":      speed,
		"eta":        tuiTaskETA(t),
	})

	var extras []string
	if t.ErrorMessage != "" {
		msg := t.ErrorMessage
		if t.ErrorKind != "" {
			msg = t.ErrorKind + ": " + msg
		}
		extras = append(extras, locales.DetailsError(msg))
	}
	if tuiIsBTTask(t) && t.Downloaded > 0 {
		ratio := float64(t.BTUploaded) / float64(t.Downloaded)
		extras = append(extras, tuiTF("tuiTaskExtraBT", map[string]any{
			"uploaded": tuiHumanBytes(t.BTUploaded), "ratio": fmt.Sprintf("%.2f", ratio),
		}))
	}
	if t.DownloadLimitKiB > 0 {
		extras = append(extras, tuiTF("tuiTaskExtraDownloadLimit", map[string]any{"limit": t.DownloadLimitKiB}))
	}
	if t.UploadLimitKiB > 0 {
		extras = append(extras, tuiTF("tuiTaskExtraUploadLimit", map[string]any{"limit": t.UploadLimitKiB}))
	}
	if !t.ScheduledStartAt.IsZero() {
		extras = append(extras, locales.TaskRowScheduledStart(t.ScheduledStartAt.Local().Format("01-02 15:04")))
	}
	if !t.ScheduledStopAt.IsZero() {
		extras = append(extras, locales.TaskRowScheduledStop(t.ScheduledStopAt.Local().Format("01-02 15:04")))
	}
	if len(extras) == 0 {
		extras = append(extras, "—")
	}
	lines[4] = tuiTF("tuiTaskDetailExtras", map[string]any{"extras": strings.Join(extras, " · ")})
	for i := range lines {
		lines[i] = tuiTruncate(lines[i], m.width)
	}
	return lines
}

func (m *tasksScreen) statusLine() string {
	text := m.status
	style := tuiStatusOKStyle
	if m.statusErr {
		style = tuiStatusErrStyle
	}
	if text == "" {
		if m.env.live {
			text = tuiT("tuiStatusLiveTasks")
			style = tuiDimStyle
		} else {
			text = tuiT("tuiStatusOfflineTasks")
			style = tuiStatusWarnStyle
		}
	}
	return style.Render(tuiTruncate(text, m.width))
}

func (m *tasksScreen) helpLine() string {
	m.help.ShowAll = false
	return m.help.View(m.keys)
}

func (m *tasksScreen) view() string {
	switch m.mode {
	case tasksModeAdd, tasksModeEdit, tasksModeExport:
		if m.form != nil {
			return m.form.view(m.width, m.height)
		}
	case tasksModeConfirmDelete, tasksModeConfirmRedownload:
		return m.confirmView()
	case tasksModeHelp:
		return m.helpView()
	}
	return lipgloss.JoinVertical(lipgloss.Left,
		m.toolbarView(),
		m.table.View(),
		strings.Join(m.detailLines(), "\n"),
		m.statusLine(),
		m.helpLine(),
	)
}

func (m *tasksScreen) handleMsg(msg tea.Msg) tea.Cmd {
	switch m.mode {
	case tasksModeSearch:
		var cmd tea.Cmd
		m.searchInput, cmd = m.searchInput.Update(msg)
		return cmd
	case tasksModeAdd, tasksModeEdit, tasksModeExport:
		if m.form != nil {
			return m.form.HandleMsg(msg)
		}
	}
	return nil
}

func (m *tasksScreen) handleKey(msg tea.KeyMsg) tea.Cmd {
	switch m.mode {
	case tasksModeSearch:
		return m.updateSearchKey(msg)
	case tasksModeAdd:
		return m.updateFormKey(msg, m.submitAddForm, func() {
			m.mode = tasksModeList
			m.form = nil
		})
	case tasksModeEdit:
		return m.updateFormKey(msg, m.submitEditForm, func() {
			m.mode = tasksModeList
			m.form = nil
			m.editTask = nil
		})
	case tasksModeExport:
		return m.updateFormKey(msg, m.submitExportForm, func() {
			m.mode = tasksModeList
			m.form = nil
			m.exportTaskID = ""
		})
	case tasksModeConfirmDelete:
		return m.updateDeleteConfirm(msg)
	case tasksModeConfirmRedownload:
		return m.updateRedownloadConfirm(msg)
	case tasksModeHelp:
		return m.updateHelp(msg)
	}
	return m.handleListKey(msg)
}

func (m *tasksScreen) updateFormKey(msg tea.KeyMsg, submit, cancel func()) tea.Cmd {
	if m.form == nil {
		m.mode = tasksModeList
		return nil
	}
	action, cmd := m.form.HandleKey(msg)
	switch action {
	case tuiFormCancel:
		cancel()
		return nil
	case tuiFormSubmit:
		submit()
		return nil
	default:
		return cmd
	}
}

func (m *tasksScreen) openSearch() tea.Cmd {
	m.mode = tasksModeSearch
	m.searchInput.Width = max(10, m.width-8)
	m.searchInput.SetValue(m.searchQuery)
	m.searchInput.CursorEnd()
	return m.searchInput.Focus()
}

func (m *tasksScreen) updateSearchKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		m.searchQuery = ""
		m.searchInput.SetValue("")
		m.searchInput.Blur()
		m.mode = tasksModeList
		m.rebuildRows(false)
		return nil
	case "enter":
		m.searchQuery = strings.TrimSpace(m.searchInput.Value())
		m.searchInput.Blur()
		m.mode = tasksModeList
		m.rebuildRows(false)
		return nil
	}
	var cmd tea.Cmd
	m.searchInput, cmd = m.searchInput.Update(msg)
	m.searchQuery = strings.TrimSpace(m.searchInput.Value())
	m.rebuildRows(false)
	return cmd
}

func (m *tasksScreen) handleListKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "?":
		m.mode = tasksModeHelp
		m.help.ShowAll = true
		m.help.Width = max(10, m.width-8)
		return nil
	case "/":
		return m.openSearch()
	case "f":
		if len(m.filters) > 0 {
			m.filterIdx = (m.filterIdx + 1) % len(m.filters)
			m.rebuildRows(false)
			m.setStatus(tuiTF("tuiStatusFilterChanged", map[string]any{"label": m.filters[m.filterIdx].Label}), false)
		}
		return nil
	case "o":
		if len(m.sorts) > 0 {
			m.sortIdx = (m.sortIdx + 1) % len(m.sorts)
			m.rebuildRows(false)
			m.setStatus(tuiTF("tuiStatusSortChanged", map[string]any{"label": m.sorts[m.sortIdx].Label}), false)
		}
		return nil
	case "a":
		return m.openAddForm()
	case "e":
		t := m.selectedTask()
		if t == nil {
			m.setStatus(tuiT("tuiStatusNoSelectedTask"), true)
			return nil
		}
		return m.openEditForm(t)
	case "x":
		t := m.selectedTask()
		if t == nil {
			m.setStatus(tuiT("tuiStatusNoSelectedTask"), true)
			return nil
		}
		return m.openExportForm(t)
	case "d":
		t := m.selectedTask()
		if t == nil {
			m.setStatus(tuiT("tuiStatusNoSelectedTask"), true)
			return nil
		}
		m.confirmTaskID = t.ID
		m.confirmErr = ""
		m.mode = tasksModeConfirmDelete
		return nil
	case "R":
		t := m.selectedTask()
		if t == nil {
			m.setStatus(tuiT("tuiStatusNoSelectedTask"), true)
			return nil
		}
		m.confirmTaskID = t.ID
		m.confirmErr = ""
		m.mode = tasksModeConfirmRedownload
		return nil
	case " ", "enter":
		m.smartAction()
		return nil
	case "p":
		m.pauseAction()
		return nil
	case "s":
		m.startAction()
		return nil
	case "u":
		m.resumeSeedingAction()
		return nil
	case "P":
		m.cyclePriority()
		return nil
	case "esc":
		if m.searchQuery != "" {
			m.searchQuery = ""
			m.rebuildRows(false)
		}
		return nil
	}
	var cmd tea.Cmd
	m.table, cmd = m.table.Update(msg)
	return cmd
}

func (m *tasksScreen) smartAction() {
	t := m.selectedTask()
	if t == nil {
		m.setStatus(tuiT("tuiStatusNoSelectedTask"), true)
		return
	}
	cli, ok := m.requireClient()
	if !ok {
		return
	}
	var err error
	var state string
	switch t.Status {
	case api.StatusDownloading, api.StatusPending:
		err = cli.Pause(t.ID)
		state = locales.TaskRowStatusPaused()
	case api.StatusPaused, api.StatusFailed, api.StatusFileLost:
		err = cli.Start(t.ID)
		state = tuiT("tuiStateStarted")
	case api.StatusSeeding:
		err = cli.StopSeeding(t.ID)
		state = tuiT("tuiStateStoppedSeeding")
	case api.StatusCompleted:
		if tuiIsBTTask(t) {
			err = cli.ResumeSeeding(t.ID)
			state = tuiT("tuiStateResumedSeeding")
		} else {
			m.setStatus(tuiT("tuiStatusTaskCompletedHint"), false)
			return
		}
	default:
		m.setStatus(tuiT("tuiStatusUnsupportedAction"), false)
		return
	}
	if err != nil {
		m.setStatus(tuiTF("tuiStatusActionFailed", map[string]any{"err": err.Error()}), true)
		return
	}
	m.setStatus(tuiTF("tuiStatusTaskAction", map[string]any{"name": tuiTaskDisplayName(t), "state": state}), false)
	m.reloadTasks(cli)
}

func (m *tasksScreen) pauseAction() {
	t := m.selectedTask()
	if t == nil {
		m.setStatus(tuiT("tuiStatusNoSelectedTask"), true)
		return
	}
	cli, ok := m.requireClient()
	if !ok {
		return
	}
	var err error
	switch t.Status {
	case api.StatusDownloading, api.StatusPending:
		err = cli.Pause(t.ID)
	case api.StatusSeeding:
		err = cli.StopSeeding(t.ID)
	default:
		m.setStatus(tuiT("tuiStatusPauseUnsupported"), false)
		return
	}
	if err != nil {
		m.setStatus(tuiTF("tuiErrPauseFailed", map[string]any{"err": err.Error()}), true)
		return
	}
	m.setStatus(tuiTF("tuiStatusTaskAction", map[string]any{
		"name": tuiTaskDisplayName(t), "state": locales.TaskRowStatusPaused(),
	}), false)
	m.reloadTasks(cli)
}

func (m *tasksScreen) startAction() {
	t := m.selectedTask()
	if t == nil {
		m.setStatus(tuiT("tuiStatusNoSelectedTask"), true)
		return
	}
	cli, ok := m.requireClient()
	if !ok {
		return
	}
	switch t.Status {
	case api.StatusPaused, api.StatusFailed, api.StatusFileLost, api.StatusPending:
	default:
		m.setStatus(tuiT("tuiStatusStartUnsupported"), false)
		return
	}
	if err := cli.Start(t.ID); err != nil {
		m.setStatus(tuiTF("tuiErrStartFailed", map[string]any{"err": err.Error()}), true)
		return
	}
	m.setStatus(tuiTF("tuiStatusTaskAction", map[string]any{
		"name": tuiTaskDisplayName(t), "state": tuiT("tuiStateStarted"),
	}), false)
	m.reloadTasks(cli)
}

func (m *tasksScreen) resumeSeedingAction() {
	t := m.selectedTask()
	if t == nil {
		m.setStatus(tuiT("tuiStatusNoSelectedTask"), true)
		return
	}
	if !tuiIsBTTask(t) {
		m.setStatus(tuiT("tuiStatusBTOnlyResume"), false)
		return
	}
	cli, ok := m.requireClient()
	if !ok {
		return
	}
	if err := cli.ResumeSeeding(t.ID); err != nil {
		m.setStatus(tuiTF("tuiErrResumeSeedingFailed", map[string]any{"err": err.Error()}), true)
		return
	}
	m.setStatus(tuiTF("tuiStatusTaskAction", map[string]any{
		"name": tuiTaskDisplayName(t), "state": tuiT("tuiStateResumedSeeding"),
	}), false)
	m.reloadTasks(cli)
}

func (m *tasksScreen) cyclePriority() {
	t := m.selectedTask()
	if t == nil {
		m.setStatus(tuiT("tuiStatusNoSelectedTask"), true)
		return
	}
	cli, ok := m.requireClient()
	if !ok {
		return
	}
	next := (t.Priority + 1) % 3
	if err := cli.SetPriority(t.ID, next); err != nil {
		m.setStatus(tuiTF("tuiErrSetPriorityFailed", map[string]any{"err": err.Error()}), true)
		return
	}
	m.setStatus(tuiTF("tuiStatusPriorityChanged", map[string]any{
		"name": tuiTaskDisplayName(t), "priority": tuiPriorityLabel(next),
	}), false)
	m.reloadTasks(cli)
}

func (m *tasksScreen) updateHelp(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "?", "esc", "q":
		m.mode = tasksModeList
		m.help.ShowAll = false
		m.help.Width = m.width
	}
	return nil
}

func (m *tasksScreen) helpView() string {
	outerW, outerH, innerW, _ := tuiModalDimensions(m.width, m.height, 30)
	m.help.ShowAll = true
	m.help.Width = max(10, innerW)
	full := m.help.View(m.keys)
	extra := []string{
		tuiT("tuiHelpGlobal"),
		tuiT("tuiTasksHelpAdd"),
		tuiT("tuiTasksHelpPlay"),
		tuiT("tuiTasksHelpManage"),
		tuiT("tuiTasksHelpFilter"),
		tuiT("tuiTasksHelpDelete"),
	}
	lines := []string{
		tuiLabelStyle.Render(tuiT("tuiTasksHelpTitle")),
		"",
		full,
		"",
	}
	for _, line := range extra {
		lines = append(lines, tuiDimStyle.Render(tuiTruncate(line, innerW)))
	}
	lines = append(lines, "", tuiDimStyle.Render(tuiT("tuiHelpBack")))
	box := tuiModalStyle(outerW, outerH)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, box.Render(strings.Join(lines, "\n")))
}

func (m *tasksScreen) confirmView() string {
	outerW, outerH, innerW, _ := tuiModalDimensions(m.width, m.height, 18)
	title := locales.TaskRowDeleteTitle()
	body := ""
	hint := tuiT("tuiDeleteConfirmHint")
	if m.mode == tasksModeConfirmRedownload {
		title = tuiT("tuiRedownloadConfirmTitle")
		hint = tuiT("tuiRedownloadConfirmHint")
	}
	name := m.confirmTaskID
	if t := m.tasks[m.confirmTaskID]; t != nil {
		name = tuiTaskDisplayName(t)
	}
	if m.mode == tasksModeConfirmDelete {
		body = locales.TaskRowDeleteConfirm(name)
	} else {
		body = tuiTF("tuiRedownloadConfirmBody", map[string]any{"name": name})
	}
	lines := []string{
		tuiLabelStyle.Render(tuiTruncate(title, innerW)),
		"",
	}
	for _, l := range strings.Split(body, "\n") {
		lines = append(lines, tuiTruncate(l, innerW))
	}
	if m.confirmErr != "" {
		lines = append(lines, "", tuiErrorStyle.Render(tuiTruncate("✗ "+m.confirmErr, innerW)))
	}
	lines = append(lines, "", tuiDimStyle.Render(tuiTruncate(hint, innerW)))
	box := tuiModalStyle(outerW, outerH)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, box.Render(strings.Join(lines, "\n")))
}

func (m *tasksScreen) updateDeleteConfirm(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "esc", "n", "N":
		m.mode = tasksModeList
		m.confirmErr = ""
		m.confirmTaskID = ""
		return nil
	case "y", "Y":
		m.deleteConfirm(false)
		return nil
	case "f", "F":
		m.deleteConfirm(true)
		return nil
	}
	return nil
}

func (m *tasksScreen) deleteConfirm(deleteFiles bool) {
	if m.confirmTaskID == "" {
		m.mode = tasksModeList
		return
	}
	cli, ok := m.requireClient()
	if !ok {
		m.confirmErr = tuiT("tuiStatusNoEngine")
		return
	}
	if err := cli.Delete(m.confirmTaskID, deleteFiles); err != nil {
		m.confirmErr = tuiTF("tuiErrDeleteFailed", map[string]any{"err": err.Error()})
		return
	}
	m.mode = tasksModeList
	m.confirmErr = ""
	m.confirmTaskID = ""
	if deleteFiles {
		m.setStatus(tuiT("tuiStatusDeletedWithFiles"), false)
	} else {
		m.setStatus(tuiT("tuiStatusDeletedKeepFiles"), false)
	}
	m.reloadTasks(cli)
}

func (m *tasksScreen) updateRedownloadConfirm(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "esc", "n", "N":
		m.mode = tasksModeList
		m.confirmErr = ""
		m.confirmTaskID = ""
		return nil
	case "y", "Y":
		if m.confirmTaskID == "" {
			m.mode = tasksModeList
			return nil
		}
		cli, ok := m.requireClient()
		if !ok {
			m.confirmErr = tuiT("tuiStatusNoEngine")
			return nil
		}
		if err := cli.ResetTask(m.confirmTaskID); err != nil {
			m.confirmErr = tuiTF("tuiErrResetFailed", map[string]any{"err": err.Error()})
			return nil
		}
		if err := cli.Start(m.confirmTaskID); err != nil {
			m.confirmErr = tuiTF("tuiErrStartFailedStatus", map[string]any{"err": err.Error()})
			return nil
		}
		m.mode = tasksModeList
		m.confirmErr = ""
		m.confirmTaskID = ""
		m.setStatus(tuiT("tuiStatusRedownloaded"), false)
		m.reloadTasks(cli)
		return nil
	}
	return nil
}

// ---------------------------------------------------------------- 添加/编辑/导出表单

func (m *tasksScreen) openAddForm() tea.Cmd {
	if _, ok := m.requireClient(); !ok {
		return nil
	}
	defaults := m.env.cur
	fields := []*tuiFormField{
		formTextAreaField("urls", tuiT("tuiFormUrlsLabel"), tuiT("tuiFormUrlsDesc"),
			"https://example.com/file.zip\nmagnet:?xt=...\n/path/to/file.torrent", "", 4),
		formTextField("save_path", locales.AddTaskSavePathLabel(), tuiT("tuiFormSavePathDesc"),
			tuiT("tuiFormSavePathPlaceholder"), "", false),
		formChoiceField("priority", locales.AddTaskPriorityLabel(), tuiT("tuiFormPriorityDesc"), tuiPriorityLabels(), 0),
		formBoolField("start_now", locales.AddTaskStartNowLabel(), tuiT("tuiFormStartNowDesc"), true),
		formTextField("group", locales.AddTaskGroupLabel(), tuiT("tuiFormGroupDesc"), locales.AddTaskGroupPlaceholder(), "", false),
		formTextField("download_limit_kib", locales.AddTaskDownloadLimitLabel(), tuiT("tuiFormDownloadLimitDesc"), locales.AddTaskLimitPlaceholder(), "", false),
		formTextField("upload_limit_kib", locales.AddTaskUploadLimitLabel(), tuiT("tuiFormUploadLimitDesc"), locales.AddTaskLimitPlaceholder(), "", false),
		formTextAreaField("mirrors", locales.AddTaskMirrorsLabel(), tuiT("tuiFormMirrorsDesc"), locales.AddTaskMirrorsPlaceholder(), "", 2),
		formBoolField("bt_sequential", locales.AddTaskBtSequentialLabel(), tuiT("tuiFormBtSequentialDesc"), false),
		formTextField("username", locales.TaskAuthUsernameLabel(), tuiT("tuiFormAuthUserDesc"), "", "", false),
		formTextField("password", locales.TaskAuthPasswordLabel(), tuiT("tuiFormAuthPassDesc"), "", "", true),
		formTextField("user_agent", locales.EditTaskUserAgentLabel(), tuiT("tuiFormAddUADesc"), "User-Agent", defaults.UserAgent, false),
		formTextAreaField("cookies", locales.EditTaskCookiesLabel(), tuiT("tuiFormAddCookiesDesc"), "", defaults.Cookies, 2),
		formTextField("referer", locales.TaskAuthRefererLabel(), tuiT("tuiFormRefererDesc"), "", "", false),
		formTextAreaField("headers", locales.TaskAuthHeadersLabel(), tuiT("tuiFormHeadersDesc"), locales.TaskAuthHeadersPlaceholder(), "", 3),
		formBoolField("insecure_skip_verify", locales.TaskAuthInsecureTLSLabel(), tuiT("tuiFormAddInsecureDesc"), false),
	}
	m.form = newTUIForm(locales.AddTaskWindowTitle(), fields)
	m.mode = tasksModeAdd
	m.form.fit(m.width, m.height)
	return m.form.focusCurrent()
}

func decodeTaskAuth(blob string) api.AuthOptions {
	if strings.TrimSpace(blob) == "" {
		return api.AuthOptions{}
	}
	var raw struct {
		Username           string          `json:"Username"`
		Password           string          `json:"Password"`
		UserAgent          string          `json:"UserAgent"`
		Cookies            string          `json:"Cookies"`
		Referer            string          `json:"Referer"`
		Headers            string          `json:"Headers"`
		FTPPassive         bool            `json:"FTPPassive"`
		InsecureSkipVerify bool            `json:"InsecureSkipVerify"`
		ProxyMode          json.RawMessage `json:"ProxyMode"`
		ProxyURL           string          `json:"ProxyURL"`
		ProxyBypass        string          `json:"ProxyBypass"`
		ProxyAutoConfigURL string          `json:"ProxyAutoConfigURL"`
	}
	if err := json.Unmarshal([]byte(blob), &raw); err != nil {
		return api.AuthOptions{}
	}
	mode := api.ProxyModeSystem
	if len(raw.ProxyMode) > 0 {
		var n int
		if err := json.Unmarshal(raw.ProxyMode, &n); err == nil {
			switch n {
			case 1:
				mode = api.ProxyModeDisabled
			case 2:
				mode = api.ProxyModeManual
			}
		} else {
			var modeText string
			if err := json.Unmarshal(raw.ProxyMode, &modeText); err == nil && modeText != "" {
				mode = api.ProxyMode(modeText)
			}
		}
	}
	return api.AuthOptions{
		Username:           raw.Username,
		Password:           raw.Password,
		UserAgent:          raw.UserAgent,
		Cookies:            raw.Cookies,
		Referer:            raw.Referer,
		Headers:            raw.Headers,
		FTPPassive:         raw.FTPPassive,
		InsecureSkipVerify: raw.InsecureSkipVerify,
		ProxyMode:          mode,
		ProxyURL:           raw.ProxyURL,
		ProxyBypass:        raw.ProxyBypass,
		ProxyAutoConfigURL: raw.ProxyAutoConfigURL,
	}
}

func (m *tasksScreen) openEditForm(t *api.Task) tea.Cmd {
	auth := decodeTaskAuth(t.AuthData)
	isBT := tuiIsBTTask(t)
	pathDesc := tuiT("tuiFormEditSavePathDesc")
	fields := []*tuiFormField{
		formTextField("save_path", locales.AddTaskSavePathLabel(), pathDesc, "", t.SavePath, false),
	}
	if !isBT {
		fields = append(fields, formTextField("threads", locales.EditTaskThreadsLabel(), tuiT("tuiFormThreadsDesc"), "4", strconv.Itoa(t.ChunkCount), false))
	}
	fields = append(fields,
		formChoiceField("priority", locales.AddTaskPriorityLabel(), tuiT("tuiFormPriorityDesc"), tuiPriorityLabels(), t.Priority),
		formTextField("group", locales.AddTaskGroupLabel(), tuiT("tuiFormGroupDesc"), "", t.Group, false),
		formTextField("download_limit_kib", locales.AddTaskDownloadLimitLabel(), tuiT("tuiFormDownloadLimitDesc"), "0", strconv.Itoa(t.DownloadLimitKiB), false),
		formTextField("upload_limit_kib", locales.AddTaskUploadLimitLabel(), tuiT("tuiFormUploadLimitDesc"), "0", strconv.Itoa(t.UploadLimitKiB), false),
	)
	if isBT {
		fields = append(fields, formTextAreaField("bt_trackers", locales.EditTaskTrackersLabel(), tuiT("tuiFormEditTrackersDesc"), "", strings.Join(t.BTTrackers, "\n"), 2))
	} else {
		fields = append(fields, formTextAreaField("mirrors", locales.AddTaskMirrorsLabel(), tuiT("tuiFormMirrorsSimple"), "", strings.Join(t.Mirrors, "\n"), 2))
	}
	fields = append(fields,
		formTextField("username", locales.TaskAuthUsernameLabel(), tuiT("tuiFormAuthUserShortDesc"), "", auth.Username, false),
		formTextField("password", locales.TaskAuthPasswordLabel(), tuiT("tuiFormAuthPassShortDesc"), "", auth.Password, true),
		formTextField("user_agent", locales.EditTaskUserAgentLabel(), tuiT("tuiFormEditUADesc"), "", auth.UserAgent, false),
		formTextAreaField("cookies", locales.EditTaskCookiesLabel(), tuiT("tuiFormCookiesDesc"), "", auth.Cookies, 2),
		formTextField("referer", locales.TaskAuthRefererLabel(), tuiT("tuiFormRefererDesc"), "", auth.Referer, false),
		formTextAreaField("headers", locales.TaskAuthHeadersLabel(), tuiT("tuiFormHeadersDesc"), locales.TaskAuthHeadersPlaceholder(), auth.Headers, 3),
		formBoolField("insecure_skip_verify", locales.TaskAuthInsecureTLSLabel(), tuiT("tuiFormInsecureDesc"), auth.InsecureSkipVerify),
	)
	m.editTask = t
	m.form = newTUIForm(tuiTF("tuiEditTaskTitleName", map[string]any{"name": tuiTaskDisplayName(t)}), fields)
	m.mode = tasksModeEdit
	m.form.fit(m.width, m.height)
	return m.form.focusCurrent()
}

func tuiDefaultTorrentPath(t *api.Task, defaultDir string) string {
	name := "download"
	if t != nil && t.SavePath != "" {
		base := filepath.Base(filepath.Clean(t.SavePath))
		if base != "." && base != string(filepath.Separator) && base != "" {
			name = base
		}
	}
	if !strings.HasSuffix(strings.ToLower(name), ".torrent") {
		name += ".torrent"
	}
	if t != nil && t.SavePath != "" {
		if fi, err := os.Stat(t.SavePath); err == nil && fi.IsDir() {
			return filepath.Join(t.SavePath, name)
		}
	}
	if defaultDir != "" {
		return filepath.Join(defaultDir, name)
	}
	return name
}

func (m *tasksScreen) openExportForm(t *api.Task) tea.Cmd {
	if !tuiIsBTTask(t) {
		m.setStatus(tuiT("tuiStatusBTOnlyExport"), false)
		return nil
	}
	path := tuiDefaultTorrentPath(t, m.env.cur.DefaultSaveDir)
	m.exportTaskID = t.ID
	m.form = newTUIForm(tuiTF("tuiExportTitle", map[string]any{"name": tuiTaskDisplayName(t)}), []*tuiFormField{
		formTextField("path", tuiT("tuiExportPathLabel"), tuiT("tuiExportPathDesc"), "/path/to/file.torrent", path, false),
	})
	m.mode = tasksModeExport
	m.form.fit(m.width, m.height)
	return m.form.focusCurrent()
}

func tuiIsBTTask(t *api.Task) bool {
	if t == nil {
		return false
	}
	if t.Protocol == string(api.ProtoBT) {
		return true
	}
	if t.Protocol != "" {
		return false
	}
	if t.BTFile != "" {
		return true
	}
	return urlkind.IsBitTorrent(t.URL)
}

func parseTaskURLs(raw string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || seen[line] {
			continue
		}
		seen[line] = true
		out = append(out, line)
	}
	return out
}

func parseTaskMirrors(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case '\n', '\r', '\t', ',', ' ', ';':
			return true
		}
		return false
	})
	seen := make(map[string]bool, len(fields))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return out
}

func parseTaskLimit(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, errors.New(tuiT("tuiErrLimitNonNeg"))
	}
	if n > cliMaxDownloadKiB {
		return 0, errors.New(tuiTF("tuiErrLimitTooLarge", map[string]any{"max": cliMaxDownloadKiB}))
	}
	return n, nil
}

func normalizeTaskSource(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !urlkind.IsBitTorrent(trimmed) {
		return trimmed
	}
	if local, ok := urlkind.LocalPath(trimmed); ok {
		if abs, err := filepath.Abs(local); err == nil {
			return abs
		}
		return local
	}
	return trimmed
}

func extractTaskURLAuth(rawURL string, auth api.AuthOptions) (string, api.AuthOptions) {
	u, err := url.Parse(rawURL)
	if err != nil || u.User == nil {
		return rawURL, auth
	}
	if auth.Username == "" && auth.Password == "" {
		auth.Username = u.User.Username()
		auth.Password, _ = u.User.Password()
	}
	u.User = nil
	return u.String(), auth
}

func tuiFindDuplicate(tasks map[string]*api.Task, rawURL string) *api.Task {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return nil
	}
	ih := strings.ToLower(urlkind.MagnetInfoHash(raw))
	for _, tk := range tasks {
		if tk == nil {
			continue
		}
		if strings.TrimSpace(tk.URL) == raw {
			return tk
		}
		if ih != "" && strings.ToLower(urlkind.MagnetInfoHash(tk.URL)) == ih {
			return tk
		}
	}
	return nil
}

func pathIsDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func uniqueTaskPath(p string, used map[string]struct{}) string {
	if _, ok := used[p]; !ok {
		return p
	}
	ext := filepath.Ext(p)
	base := strings.TrimSuffix(p, ext)
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d%s", base, i, ext)
		if _, ok := used[cand]; !ok {
			return cand
		}
	}
}

func defaultTaskName(raw string, kind api.ProtocolKind, cli rpc.Client, allowProbe bool) string {
	if kind == api.ProtoBT {
		if name := urlkind.BittorrentDefaultDir(raw); name != "" {
			return name
		}
		return "bt-task"
	}
	if name := urlkind.Filename(raw); name != "" {
		return name
	}
	if allowProbe {
		if info, err := cli.Probe(raw); err == nil && info != nil {
			if info.Filename != "" {
				return info.Filename
			}
			if info.BTName != "" {
				return info.BTName
			}
		}
	}
	return "download.bin"
}

func (m *tasksScreen) resolveAddSavePath(raw string, kind api.ProtocolKind, userPath, defaultDir string, batch bool, used map[string]struct{}, cli rpc.Client) (string, error) {
	isBT := kind == api.ProtoBT
	if defaultDir == "" {
		defaultDir = "."
	}
	if userPath != "" {
		if batch {
			name := defaultTaskName(raw, kind, cli, false)
			return uniqueTaskPath(filepath.Join(userPath, name), used), nil
		}
		if isBT {
			return userPath, nil
		}
		if strings.HasSuffix(userPath, string(filepath.Separator)) || strings.HasSuffix(userPath, "/") || pathIsDir(userPath) {
			name := defaultTaskName(raw, kind, cli, true)
			return filepath.Join(userPath, name), nil
		}
		return userPath, nil
	}
	name := defaultTaskName(raw, kind, cli, !isBT && !batch)
	if batch {
		return uniqueTaskPath(filepath.Join(defaultDir, name), used), nil
	}
	return filepath.Join(defaultDir, name), nil
}

func (m *tasksScreen) submitAddForm() {
	f := m.form
	if f == nil {
		return
	}
	cli, ok := m.requireClient()
	if !ok {
		f.setError(tuiT("tuiErrNotConnectedAdd"))
		return
	}
	urls := parseTaskURLs(f.value("urls"))
	if len(urls) == 0 {
		f.setError(tuiT("tuiErrNoURLs"))
		return
	}
	dlim, err := parseTaskLimit(f.value("download_limit_kib"))
	if err != nil {
		f.setError(tuiTF("tuiErrField", map[string]any{"field": locales.AddTaskDownloadLimitLabel(), "err": err.Error()}))
		return
	}
	ulim, err := parseTaskLimit(f.value("upload_limit_kib"))
	if err != nil {
		f.setError(tuiTF("tuiErrField", map[string]any{"field": locales.AddTaskUploadLimitLabel(), "err": err.Error()}))
		return
	}
	priority := tuiClamp(f.choiceIndex("priority"), 0, 2)
	startNow := f.boolValue("start_now")
	group := strings.TrimSpace(f.value("group"))
	mirrors := parseTaskMirrors(f.value("mirrors"))
	btSequential := f.boolValue("bt_sequential")
	auth := api.AuthOptions{
		Username:           strings.TrimSpace(f.value("username")),
		Password:           f.value("password"),
		UserAgent:          strings.TrimSpace(f.value("user_agent")),
		Cookies:            strings.TrimSpace(f.value("cookies")),
		Referer:            strings.TrimSpace(f.value("referer")),
		Headers:            f.value("headers"),
		InsecureSkipVerify: f.boolValue("insecure_skip_verify"),
	}
	explicitPath := strings.TrimSpace(f.value("save_path"))
	defaultDir := m.env.cur.DefaultSaveDir
	existing := make(map[string]*api.Task, len(m.tasks)+len(urls))
	for id, t := range m.tasks {
		existing[id] = t
	}
	used := make(map[string]struct{}, len(urls))
	var failures, failedURLs, startFailures []string
	added := 0

	for _, raw := range urls {
		raw = normalizeTaskSource(raw)
		urlAuth := auth
		raw, urlAuth = extractTaskURLAuth(raw, urlAuth)
		if dup := tuiFindDuplicate(existing, raw); dup != nil {
			failures = append(failures, fmt.Sprintf("%s: %s", raw, tuiTF("tuiErrTaskExists", map[string]any{"name": tuiTaskDisplayName(dup)})))
			failedURLs = append(failedURLs, raw)
			continue
		}
		kind, kerr := urlkind.DetectKind(raw, "")
		if kerr != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", raw, kerr))
			failedURLs = append(failedURLs, raw)
			continue
		}
		savePath, perr := m.resolveAddSavePath(raw, kind, explicitPath, defaultDir, len(urls) > 1, used, cli)
		if perr != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", raw, perr))
			failedURLs = append(failedURLs, raw)
			continue
		}
		used[savePath] = struct{}{}
		input := api.AddTaskInput{
			URL:              raw,
			SavePath:         savePath,
			Protocol:         kind,
			Auth:             urlAuth,
			ChunkCount:       m.env.cur.DefaultThreads,
			MinChunkSize:     m.env.cur.MinChunkSize,
			Priority:         priority,
			Group:            group,
			DownloadLimitKiB: dlim,
			UploadLimitKiB:   ulim,
		}
		if len(urls) == 1 && kind != api.ProtoBT {
			input.Mirrors = mirrors
		}
		if len(urls) == 1 && kind == api.ProtoBT {
			input.BTSequential = btSequential
		}
		tk, aerr := cli.AddTask(input)
		if aerr != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", raw, aerr))
			failedURLs = append(failedURLs, raw)
			continue
		}
		if tk != nil {
			existing[tk.ID] = tk
		}
		if startNow && tk != nil {
			if serr := cli.Start(tk.ID); serr != nil {
				startFailures = append(startFailures, fmt.Sprintf("%s: %s", raw, tuiTF("tuiErrAddedStartFailed", map[string]any{"err": serr.Error()})))
			}
		}
		added++
	}
	if len(failures) > 0 {
		if len(failedURLs) > 0 {
			f.setValue("urls", strings.Join(failedURLs, "\n"))
		}
		f.setError(strings.Join(failures, "; "))
		if added > 0 {
			m.reloadTasks(cli)
		}
		return
	}
	m.mode = tasksModeList
	m.form = nil
	if len(startFailures) > 0 {
		m.setStatus(tuiTF("tuiStatusAddedTasksStartFailed", map[string]any{
			"count": added, "errors": strings.Join(startFailures, "; "),
		}), true)
	} else {
		m.setStatus(tuiTF("tuiStatusAddedTasks", map[string]any{"count": added}), false)
	}
	m.reloadTasks(cli)
}

func (m *tasksScreen) submitEditForm() {
	f := m.form
	t := m.editTask
	if f == nil || t == nil {
		m.mode = tasksModeList
		m.form = nil
		m.editTask = nil
		return
	}
	cli, ok := m.requireClient()
	if !ok {
		f.setError(tuiT("tuiErrNotConnectedSave"))
		return
	}
	savePath := strings.TrimSpace(f.value("save_path"))
	if savePath == "" {
		f.setError(locales.EditTaskEmptyPath())
		return
	}
	isBT := tuiIsBTTask(t)
	chunkCount := t.ChunkCount
	if !isBT {
		v := strings.TrimSpace(f.value("threads"))
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > cliMaxThreads {
			f.setError(tuiTF("tuiErrThreadsRange", map[string]any{"max": cliMaxThreads}))
			return
		}
		chunkCount = n
	}
	priority := tuiClamp(f.choiceIndex("priority"), 0, 2)
	dlim, err := parseTaskLimit(f.value("download_limit_kib"))
	if err != nil {
		f.setError(tuiTF("tuiErrField", map[string]any{"field": locales.AddTaskDownloadLimitLabel(), "err": err.Error()}))
		return
	}
	ulim, err := parseTaskLimit(f.value("upload_limit_kib"))
	if err != nil {
		f.setError(tuiTF("tuiErrField", map[string]any{"field": locales.AddTaskUploadLimitLabel(), "err": err.Error()}))
		return
	}
	auth := decodeTaskAuth(t.AuthData)
	auth.Username = strings.TrimSpace(f.value("username"))
	auth.Password = f.value("password")
	auth.UserAgent = strings.TrimSpace(f.value("user_agent"))
	auth.Cookies = strings.TrimSpace(f.value("cookies"))
	auth.Referer = strings.TrimSpace(f.value("referer"))
	auth.Headers = f.value("headers")
	auth.InsecureSkipVerify = f.boolValue("insecure_skip_verify")

	params := api.EditTaskParams{
		ID:               t.ID,
		SavePath:         savePath,
		ChunkCount:       chunkCount,
		Priority:         priority,
		Auth:             auth,
		ScheduledStartAt: t.ScheduledStartAt,
		ScheduledStopAt:  t.ScheduledStopAt,
		Group:            strings.TrimSpace(f.value("group")),
		DownloadLimitKiB: dlim,
		UploadLimitKiB:   ulim,
	}
	if isBT {
		params.BTTrackers = parseTaskMirrors(f.value("bt_trackers"))
	} else {
		params.Mirrors = parseTaskMirrors(f.value("mirrors"))
	}
	if err := cli.EditTask(params); err != nil {
		f.setError(err.Error())
		return
	}
	m.mode = tasksModeList
	m.form = nil
	m.editTask = nil
	m.setStatus(tuiT("tuiStatusTaskEdited"), false)
	m.reloadTasks(cli)
}

func (m *tasksScreen) submitExportForm() {
	f := m.form
	if f == nil || m.exportTaskID == "" {
		m.mode = tasksModeList
		m.form = nil
		m.exportTaskID = ""
		return
	}
	cli, ok := m.requireClient()
	if !ok {
		f.setError(tuiT("tuiErrNotConnectedExport"))
		return
	}
	path := strings.TrimSpace(f.value("path"))
	if path == "" {
		f.setError(tuiT("tuiErrEmptyOutputPath"))
		return
	}
	if !strings.HasSuffix(strings.ToLower(path), ".torrent") {
		path += ".torrent"
	}
	data, err := cli.ExportTorrent(m.exportTaskID)
	if err != nil {
		f.setError(tuiTF("tuiErrExportFailed", map[string]any{"err": err.Error()}))
		return
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		f.setError(tuiTF("tuiErrWriteFailed", map[string]any{"err": err.Error()}))
		return
	}
	m.mode = tasksModeList
	m.form = nil
	m.exportTaskID = ""
	m.setStatus(tuiTF("tuiStatusExported", map[string]any{"path": path}), false)
}
