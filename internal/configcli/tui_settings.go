// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package configcli

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"lgo_download_manager/internal/settings"
)

type tuiCategory struct {
	Name  string
	Short string
}

func tuiCategories() []tuiCategory {
	cats := []tuiCategory{{Name: "全部", Short: "全部"}}
	seen := make(map[string]bool)
	for _, f := range allFields {
		if seen[f.Category] {
			continue
		}
		seen[f.Category] = true
		short := f.Category
		if short == catRemoteUser {
			short = "内置用户"
		}
		cats = append(cats, tuiCategory{Name: f.Category, Short: short})
	}
	return cats
}

type settingsMode int

const (
	settingsModeList settingsMode = iota
	settingsModeEdit
	settingsModePicker
	settingsModeConfirm
	settingsModeBindings
	settingsModeHelp
)

type settingsConfirmKind int

const (
	settingsConfirmReset settingsConfirmKind = iota
	settingsConfirmProfiles
)

type settingsKeyMap struct {
	Edit     key.Binding
	Toggle   key.Binding
	Filter   key.Binding
	NextCat  key.Binding
	PrevCat  key.Binding
	Reload   key.Binding
	Reset    key.Binding
	Secrets  key.Binding
	Bindings key.Binding
	Profiles key.Binding
	Help     key.Binding
	Quit     key.Binding
	Up       key.Binding
	Down     key.Binding
	PageUp   key.Binding
	PageDown key.Binding
}

func defaultSettingsKeyMap() settingsKeyMap {
	return settingsKeyMap{
		Edit:     key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "编辑/切换")),
		Toggle:   key.NewBinding(key.WithKeys(" "), key.WithHelp("space", "切换")),
		Filter:   key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "过滤")),
		NextCat:  key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "下一分类")),
		PrevCat:  key.NewBinding(key.WithKeys("shift+tab"), key.WithHelp("shift+tab", "上一分类")),
		Reload:   key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "刷新/重连")),
		Reset:    key.NewBinding(key.WithKeys("R"), key.WithHelp("R", "恢复默认")),
		Secrets:  key.NewBinding(key.WithKeys("S"), key.WithHelp("S", "显示/隐藏敏感值")),
		Bindings: key.NewBinding(key.WithKeys("b"), key.WithHelp("b", "OAuth 绑定")),
		Profiles: key.NewBinding(key.WithKeys("P"), key.WithHelp("P", "清空源画像")),
		Help:     key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "帮助")),
		Quit:     key.NewBinding(key.WithKeys("q"), key.WithHelp("q", "退出")),
		Up:       key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "上移")),
		Down:     key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "下移")),
		PageUp:   key.NewBinding(key.WithKeys("pgup"), key.WithHelp("pgup", "上一页")),
		PageDown: key.NewBinding(key.WithKeys("pgdown"), key.WithHelp("pgdown", "下一页")),
	}
}

func (k settingsKeyMap) ShortHelp() []key.Binding {
	return []key.Binding{k.Edit, k.Toggle, k.Filter, k.NextCat, k.Reload, k.Bindings, k.Help, k.Quit}
}

func (k settingsKeyMap) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Up, k.Down, k.PageUp, k.PageDown, k.NextCat, k.PrevCat},
		{k.Edit, k.Toggle, k.Filter},
		{k.Reload, k.Reset, k.Secrets, k.Bindings, k.Profiles},
		{k.Help, k.Quit},
	}
}

type tuiFieldItem struct {
	spec  *fieldSpec
	value string
}

func (i tuiFieldItem) FilterValue() string {
	return i.spec.Key + " " + i.spec.Category + " " + i.spec.Desc + " " + i.value
}

func (i tuiFieldItem) Title() string {
	return fmt.Sprintf("%-30s = %s", i.spec.Key, i.value)
}

func (i tuiFieldItem) Description() string { return i.spec.Desc }

type settingsScreen struct {
	env *env

	width  int
	height int

	list  list.Model
	input textinput.Model
	area  textarea.Model
	help  help.Model
	keys  settingsKeyMap

	categories []tuiCategory
	catIdx     int

	mode settingsMode

	current       *fieldSpec
	editMultiline bool
	editOriginal  string
	editErr       string

	pickerChoices []string
	pickerIdx     int
	pickerErr     string

	confirmKind settingsConfirmKind

	bindings    []oauthBindingView
	bindingIdx  int
	bindingErr  string
	bindingNote string

	status    string
	statusErr bool
}

func newSettingsScreen(e *env) *settingsScreen {
	delegate := list.NewDefaultDelegate()
	delegate.ShowDescription = true
	delegate.SetHeight(2)
	delegate.SetSpacing(0)

	l := list.New(nil, delegate, 80, 15)
	l.SetShowTitle(false)
	l.SetShowStatusBar(false)
	l.SetShowHelp(false)
	l.SetShowPagination(true)
	l.DisableQuitKeybindings()
	l.SetFilteringEnabled(true)

	s := &settingsScreen{
		env:        e,
		list:       l,
		input:      textinput.New(),
		help:       help.New(),
		keys:       defaultSettingsKeyMap(),
		categories: tuiCategories(),
	}
	s.area = textarea.New()
	s.area.Prompt = ""
	s.area.ShowLineNumbers = false
	s.area.CharLimit = 0
	s.width = tuiDefaultWidth
	s.height = tuiDefaultHeight - tuiHeaderHeight
	s.resize(s.width, s.height)
	s.reloadData()
	return s
}

func (s *settingsScreen) setStatus(msg string, isErr bool) {
	s.status = msg
	s.statusErr = isErr
}

func (s *settingsScreen) busy() bool {
	return s.mode != settingsModeList || s.list.FilterState() == list.Filtering
}

func (s *settingsScreen) resize(width, height int) {
	s.width = max(20, width)
	s.height = max(5, height)
	s.help.Width = s.width
	s.relayout()
}

func (s *settingsScreen) relayout() {
	if s.width <= 0 {
		s.width = tuiDefaultWidth
	}
	if s.height <= 0 {
		s.height = tuiDefaultHeight - tuiHeaderHeight
	}
	tabs := s.tabsView()
	tabsH := lipgloss.Height(tabs)
	listH := s.height - tabsH - 2
	if listH < 2 {
		listH = 2
	}
	s.list.SetSize(s.width, listH)
	s.help.Width = s.width
}

func (s *settingsScreen) visibleSpecs() []*fieldSpec {
	cat := "全部"
	if s.catIdx >= 0 && s.catIdx < len(s.categories) {
		cat = s.categories[s.catIdx].Name
	}
	out := make([]*fieldSpec, 0, len(allFields))
	for i := range allFields {
		if cat == "全部" || allFields[i].Category == cat {
			out = append(out, &allFields[i])
		}
	}
	return out
}

func (s *settingsScreen) buildItems() []list.Item {
	specs := s.visibleSpecs()
	items := make([]list.Item, 0, len(specs))
	for _, spec := range specs {
		val, err := spec.Get(s.env)
		text := ""
		if err != nil {
			text = "⚠ " + err.Error()
		} else {
			v := s.env.displayValue(spec.Key, val)
			text = tuiOneLine(formatValue(v), 80)
		}
		items = append(items, tuiFieldItem{spec: spec, value: text})
	}
	return items
}

func (s *settingsScreen) selectedKey() string {
	if item, ok := s.list.SelectedItem().(tuiFieldItem); ok && item.spec != nil {
		return item.spec.Key
	}
	return ""
}

func (s *settingsScreen) selectedSpec() *fieldSpec {
	if item, ok := s.list.SelectedItem().(tuiFieldItem); ok {
		return item.spec
	}
	return nil
}

func (s *settingsScreen) refreshItems(selectKey string, reset bool) tea.Cmd {
	items := s.buildItems()
	cmd := s.list.SetItems(items)
	if reset {
		s.list.ResetSelected()
		return cmd
	}
	if selectKey != "" && s.list.FilterState() == list.Unfiltered {
		for i, it := range items {
			if fi, ok := it.(tuiFieldItem); ok && fi.spec != nil && fi.spec.Key == selectKey {
				s.list.Select(i)
				break
			}
		}
	}
	return cmd
}

// reloadData 在引擎重连或恢复默认后重建列表，尽量保持当前选中的配置项。
func (s *settingsScreen) reloadData() {
	key := s.selectedKey()
	s.relayout()
	_ = s.refreshItems(key, false)
}

func (s *settingsScreen) tabsView() string {
	parts := make([]string, 0, len(s.categories))
	for i, c := range s.categories {
		style := tuiInactiveTabStyle.Padding(0, 0)
		if i == s.catIdx {
			style = tuiActiveTabStyle.Padding(0, 1)
		}
		parts = append(parts, style.Render(c.Short))
	}
	line := strings.Join(parts, " ")
	return lipgloss.NewStyle().Width(max(1, s.width)).Render(line)
}

func (s *settingsScreen) statusLine() string {
	text := s.status
	style := tuiStatusOKStyle
	if s.statusErr {
		style = tuiStatusErrStyle
	}
	if text == "" {
		if s.env.live {
			text = "实时模式：修改通过本地 RPC 立即生效"
			style = tuiDimStyle
		} else {
			text = "离线模式：修改写入配置数据库，将在下次启动 lgdm 时生效"
			style = tuiStatusWarnStyle
		}
	}
	return style.Render(tuiTruncate(text, s.width))
}

func (s *settingsScreen) helpLine() string {
	s.help.ShowAll = false
	return s.help.View(s.keys)
}

func (s *settingsScreen) savedNote() string {
	if s.env.live {
		return "实时生效"
	}
	return "下次启动生效"
}

func (s *settingsScreen) handleMsg(msg tea.Msg) tea.Cmd {
	switch s.mode {
	case settingsModeList:
		var cmd tea.Cmd
		s.list, cmd = s.list.Update(msg)
		return cmd
	case settingsModeEdit:
		if s.editMultiline {
			var cmd tea.Cmd
			s.area, cmd = s.area.Update(msg)
			return cmd
		}
		var cmd tea.Cmd
		s.input, cmd = s.input.Update(msg)
		return cmd
	}
	return nil
}

func (s *settingsScreen) handleKey(msg tea.KeyMsg) tea.Cmd {
	switch s.mode {
	case settingsModeEdit:
		return s.updateEdit(msg)
	case settingsModePicker:
		return s.updatePicker(msg)
	case settingsModeConfirm:
		return s.updateConfirm(msg)
	case settingsModeBindings:
		return s.updateBindings(msg)
	case settingsModeHelp:
		return s.updateHelp(msg)
	}

	if s.list.FilterState() == list.Filtering {
		var cmd tea.Cmd
		s.list, cmd = s.list.Update(msg)
		return cmd
	}

	switch msg.String() {
	case "?":
		s.mode = settingsModeHelp
		s.help.ShowAll = true
		s.help.Width = max(10, s.width-8)
		return nil
	case "S":
		key := s.selectedKey()
		s.env.opts.showSecrets = !s.env.opts.showSecrets
		cmd := s.refreshItems(key, false)
		if s.env.opts.showSecrets {
			s.setStatus("已显示敏感字段明文", false)
		} else {
			s.setStatus("已隐藏敏感字段", false)
		}
		return cmd
	case "b":
		return s.openBindings()
	case "R":
		s.mode = settingsModeConfirm
		s.confirmKind = settingsConfirmReset
		return nil
	case "P":
		s.mode = settingsModeConfirm
		s.confirmKind = settingsConfirmProfiles
		return nil
	case "tab":
		return s.switchCategory(1)
	case "shift+tab":
		return s.switchCategory(-1)
	case "enter", " ":
		return s.activateSelected()
	}

	var cmd tea.Cmd
	s.list, cmd = s.list.Update(msg)
	return cmd
}

func (s *settingsScreen) switchCategory(delta int) tea.Cmd {
	n := len(s.categories)
	if n == 0 {
		return nil
	}
	s.list.ResetFilter()
	s.catIdx = ((s.catIdx+delta)%n + n) % n
	s.setStatus("分类: "+s.categories[s.catIdx].Name, false)
	return s.refreshItems("", true)
}

func (s *settingsScreen) activateSelected() tea.Cmd {
	spec := s.selectedSpec()
	if spec == nil {
		s.setStatus("没有选中的配置项", true)
		return nil
	}
	if spec.ReadOnly {
		s.setStatus("配置项 "+spec.Key+" 是只读的", true)
		return nil
	}
	val, err := spec.Get(s.env)
	if err != nil {
		s.setStatus("读取 "+spec.Key+" 失败: "+err.Error(), true)
		return nil
	}
	switch spec.Kind {
	case kindBool:
		b, ok := val.(bool)
		if !ok {
			s.setStatus("配置项 "+spec.Key+" 不是布尔值", true)
			return nil
		}
		if err := s.applyFieldValue(spec, strconv.FormatBool(!b)); err != nil {
			s.setStatus("保存 "+spec.Key+" 失败: "+err.Error(), true)
			return nil
		}
		cmd := s.refreshItems(spec.Key, false)
		s.setStatus(fmt.Sprintf("已更新 %s = %t（%s）", spec.Key, !b, s.savedNote()), false)
		return cmd
	case kindEnum:
		choices := append([]string(nil), spec.Choices...)
		if len(choices) == 0 {
			return s.startEdit(spec)
		}
		idx := 0
		if cur, ok := val.(string); ok {
			for i, c := range choices {
				if c == cur {
					idx = i
					break
				}
			}
		}
		s.current = spec
		s.pickerChoices = choices
		s.pickerIdx = idx
		s.pickerErr = ""
		s.mode = settingsModePicker
		return nil
	default:
		return s.startEdit(spec)
	}
}

func tuiChoiceDisplay(choice string) string {
	if choice == "" {
		return "（无 / 空）"
	}
	return choice
}

func editRawValue(spec *fieldSpec, v any) string {
	if spec.Kind == kindString || spec.Kind == kindEnum {
		if str, ok := v.(string); ok {
			return str
		}
	}
	return formatValue(v)
}

func isMultilineEdit(key, raw string) bool {
	switch key {
	case "bt_trackers", "bandwidth_schedule", "remote_oauth_config":
		return true
	}
	return strings.ContainsAny(raw, "\r\n")
}

func (s *settingsScreen) editModalMaxHeight() int {
	if s.editMultiline {
		return 30
	}
	return 16
}

func (s *settingsScreen) fitEdit() {
	outerW, outerH, innerW, innerH := tuiModalDimensions(s.width, s.height, s.editModalMaxHeight())
	_, _ = outerW, outerH
	if s.editMultiline {
		s.area.SetWidth(max(10, innerW))
		s.area.SetHeight(tuiClamp(innerH-9, 4, 12))
	} else {
		s.input.Width = max(10, innerW-2)
	}
}

func (s *settingsScreen) startEdit(spec *fieldSpec) tea.Cmd {
	val, err := spec.Get(s.env)
	if err != nil {
		s.setStatus("读取 "+spec.Key+" 失败: "+err.Error(), true)
		return nil
	}
	raw := editRawValue(spec, val)
	s.editOriginal = raw
	if spec.Key == "remote_password" {
		raw = ""
	} else if spec.Key == "remote_oauth_config" && !s.env.opts.showSecrets {
		raw = maskOAuthConfig(raw)
	}
	s.current = spec
	s.editErr = ""
	s.editMultiline = isMultilineEdit(spec.Key, raw)
	if s.editMultiline {
		ta := textarea.New()
		ta.Prompt = ""
		ta.ShowLineNumbers = false
		ta.CharLimit = 0
		ta.SetValue(raw)
		s.area = ta
		s.fitEdit()
		s.mode = settingsModeEdit
		return s.area.Focus()
	}
	in := textinput.New()
	in.Prompt = "› "
	in.CharLimit = 0
	if spec.Key == "remote_password" {
		in.EchoMode = textinput.EchoPassword
		in.EchoCharacter = '*'
		in.Placeholder = "输入新密码（留空取消）"
	} else {
		in.Placeholder = "输入新值（留空表示空串）"
	}
	in.SetValue(raw)
	s.input = in
	s.fitEdit()
	s.mode = settingsModeEdit
	return s.input.Focus()
}

func restoreMaskedOAuthSecret(edited, original string) string {
	var editedMap map[string]json.RawMessage
	if err := json.Unmarshal([]byte(edited), &editedMap); err != nil {
		return edited
	}
	secRaw, ok := editedMap["client_secret"]
	if !ok {
		return edited
	}
	var sec string
	if err := json.Unmarshal(secRaw, &sec); err != nil || sec != "***" {
		return edited
	}
	var originalMap map[string]json.RawMessage
	if err := json.Unmarshal([]byte(original), &originalMap); err != nil {
		return edited
	}
	origSec, ok := originalMap["client_secret"]
	if !ok {
		return edited
	}
	var orig string
	if err := json.Unmarshal(origSec, &orig); err != nil || orig == "" {
		return edited
	}
	editedMap["client_secret"] = origSec
	out, err := json.Marshal(editedMap)
	if err != nil {
		return edited
	}
	return string(out)
}

func (s *settingsScreen) applyFieldValue(spec *fieldSpec, raw string) error {
	e := s.env
	prevCur := e.cur
	prevU, prevP, prevD := e.remoteUsername, e.remotePassword, e.remoteDisabled
	restore := func() {
		e.cur = prevCur
		e.remoteUsername, e.remotePassword, e.remoteDisabled = prevU, prevP, prevD
	}
	touched := map[string]bool{spec.Key: true}
	if err := spec.Set(e, raw); err != nil {
		restore()
		return err
	}
	if err := validateCrossFields(&e.cur, touched); err != nil {
		restore()
		return err
	}
	if err := e.validateRemoteChanges(); err != nil {
		restore()
		return err
	}
	if spec.FromSettings || !e.live {
		if err := e.saveSettings(); err != nil {
			restore()
			return err
		}
	}
	if err := e.applyRemoteChanges(); err != nil {
		e.remoteUsername, e.remotePassword, e.remoteDisabled = nil, nil, nil
		if rerr := e.loadSettings(); rerr != nil {
			restore()
		}
		return fmt.Errorf("保存远程服务内置用户: %w", err)
	}
	if err := e.loadSettings(); err != nil {
		restore()
		return err
	}
	return nil
}

func (s *settingsScreen) updateEdit(msg tea.KeyMsg) tea.Cmd {
	if msg.String() == "esc" {
		if s.editMultiline {
			s.area.Blur()
		} else {
			s.input.Blur()
		}
		s.mode = settingsModeList
		s.editErr = ""
		return nil
	}
	if s.editMultiline {
		if msg.String() == "ctrl+s" {
			return s.submitEdit()
		}
		var cmd tea.Cmd
		s.area, cmd = s.area.Update(msg)
		return cmd
	}
	if msg.String() == "enter" {
		return s.submitEdit()
	}
	var cmd tea.Cmd
	s.input, cmd = s.input.Update(msg)
	return cmd
}

func (s *settingsScreen) submitEdit() tea.Cmd {
	spec := s.current
	if spec == nil {
		s.mode = settingsModeList
		return nil
	}
	raw := s.input.Value()
	if s.editMultiline {
		raw = s.area.Value()
	}
	if spec.Key == "remote_oauth_config" && !s.env.opts.showSecrets {
		raw = restoreMaskedOAuthSecret(raw, s.editOriginal)
	}
	if err := s.applyFieldValue(spec, raw); err != nil {
		s.editErr = err.Error()
		return nil
	}
	if s.editMultiline {
		s.area.Blur()
	} else {
		s.input.Blur()
	}
	s.mode = settingsModeList
	s.editErr = ""
	s.current = nil
	cmd := s.refreshItems(spec.Key, false)
	s.setStatus("已更新 "+spec.Key+"（"+s.savedNote()+"）", false)
	return cmd
}

func (s *settingsScreen) updatePicker(msg tea.KeyMsg) tea.Cmd {
	n := len(s.pickerChoices)
	switch msg.String() {
	case "esc":
		s.mode = settingsModeList
		s.pickerErr = ""
		return nil
	case "up", "k":
		if n > 0 {
			s.pickerIdx = (s.pickerIdx - 1 + n) % n
		}
		return nil
	case "down", "j":
		if n > 0 {
			s.pickerIdx = (s.pickerIdx + 1) % n
		}
		return nil
	case "home", "g":
		s.pickerIdx = 0
		return nil
	case "end", "G":
		if n > 0 {
			s.pickerIdx = n - 1
		}
		return nil
	case "enter":
		if s.current == nil || n == 0 {
			s.mode = settingsModeList
			return nil
		}
		choice := s.pickerChoices[tuiClamp(s.pickerIdx, 0, n-1)]
		if err := s.applyFieldValue(s.current, choice); err != nil {
			s.pickerErr = err.Error()
			return nil
		}
		key := s.current.Key
		s.mode = settingsModeList
		s.pickerErr = ""
		s.current = nil
		cmd := s.refreshItems(key, false)
		s.setStatus(fmt.Sprintf("已更新 %s = %s（%s）", key, choice, s.savedNote()), false)
		return cmd
	}
	return nil
}

func (s *settingsScreen) updateConfirm(msg tea.KeyMsg) tea.Cmd {
	switch strings.ToLower(msg.String()) {
	case "y":
		kind := s.confirmKind
		s.mode = settingsModeList
		if kind == settingsConfirmReset {
			if err := s.resetDefaults(); err != nil {
				s.setStatus("恢复默认设置失败: "+err.Error(), true)
				return nil
			}
			s.reloadData()
			s.setStatus("已恢复默认设置（"+s.savedNote()+"）", false)
			return nil
		}
		if err := s.env.clearSourceProfiles(); err != nil {
			s.setStatus("清空源画像失败: "+err.Error(), true)
			return nil
		}
		s.setStatus("已清空源画像（"+s.savedNote()+"）", false)
		return nil
	case "n", "esc":
		s.mode = settingsModeList
		return nil
	}
	return nil
}

func (s *settingsScreen) resetDefaults() error {
	e := s.env
	if e.liveCli != nil {
		apiSet, err := e.liveCli.ResetSettings()
		if err != nil {
			return fmt.Errorf("恢复默认设置: %w", err)
		}
		e.cur = settings.FromAPISettings(apiSet)
		e.remoteUsername, e.remotePassword, e.remoteDisabled = nil, nil, nil
		return nil
	}
	if _, err := settings.ResetDefaults(e.st); err != nil {
		return fmt.Errorf("恢复默认设置: %w", err)
	}
	if err := e.loadSettings(); err != nil {
		return err
	}
	return nil
}

func (s *settingsScreen) updateHelp(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "?", "esc", "q":
		s.mode = settingsModeList
		s.help.ShowAll = false
		s.help.Width = s.width
	}
	return nil
}

func (s *settingsScreen) openBindings() tea.Cmd {
	views, err := s.env.oauthBindingViews()
	if err != nil {
		s.setStatus("读取 OAuth 绑定失败: "+err.Error(), true)
		return nil
	}
	s.bindings = views
	s.bindingIdx = 0
	s.bindingErr = ""
	s.bindingNote = ""
	s.mode = settingsModeBindings
	return nil
}

func (s *settingsScreen) refreshBindings() {
	views, err := s.env.oauthBindingViews()
	if err != nil {
		s.bindingErr = "刷新失败: " + err.Error()
		return
	}
	s.bindings = views
	if len(views) == 0 {
		s.bindingIdx = 0
	} else {
		s.bindingIdx = tuiClamp(s.bindingIdx, 0, len(views)-1)
	}
}

func (s *settingsScreen) updateBindings(msg tea.KeyMsg) tea.Cmd {
	n := len(s.bindings)
	switch msg.String() {
	case "esc":
		s.mode = settingsModeList
		return nil
	case "up", "k":
		if n > 0 {
			s.bindingIdx = (s.bindingIdx - 1 + n) % n
		}
		return nil
	case "down", "j":
		if n > 0 {
			s.bindingIdx = (s.bindingIdx + 1) % n
		}
		return nil
	case "r":
		s.refreshBindings()
		return nil
	case "d", "delete":
		if n == 0 {
			s.bindingErr = "暂无绑定可解绑"
			return nil
		}
		b := s.bindings[tuiClamp(s.bindingIdx, 0, n-1)]
		if err := s.env.deleteOAuthBinding(b.Provider, b.Subject); err != nil {
			s.bindingErr = "解绑失败: " + err.Error()
			s.bindingNote = ""
			return nil
		}
		s.bindingErr = ""
		s.bindingNote = fmt.Sprintf("已解绑 %s / %s", b.Provider, b.Subject)
		s.refreshBindings()
		return nil
	}
	return nil
}

func (s *settingsScreen) view() string {
	switch s.mode {
	case settingsModeEdit:
		return s.editView()
	case settingsModePicker:
		return s.pickerView()
	case settingsModeConfirm:
		return s.confirmView()
	case settingsModeBindings:
		return s.bindingsView()
	case settingsModeHelp:
		return s.helpView()
	}
	return lipgloss.JoinVertical(lipgloss.Left,
		s.tabsView(),
		s.list.View(),
		s.statusLine(),
		s.helpLine(),
	)
}

func (s *settingsScreen) editView() string {
	s.fitEdit()
	spec := s.current
	if spec == nil {
		s.mode = settingsModeList
		return s.view()
	}
	outerW, outerH, innerW, _ := tuiModalDimensions(s.width, s.height, s.editModalMaxHeight())
	lines := []string{
		tuiLabelStyle.Render(tuiTruncate("编辑 "+spec.Key, innerW)),
		tuiDimStyle.Render(tuiTruncate(spec.Key+"  ["+string(spec.Kind)+"]  "+spec.Category, innerW)),
		"",
		tuiTruncate(spec.Desc, innerW),
		"",
	}
	if s.editMultiline {
		lines = append(lines, s.area.View())
	} else {
		lines = append(lines, s.input.View())
	}
	if s.editErr != "" {
		lines = append(lines, "", tuiErrorStyle.Render(tuiTruncate("✗ "+s.editErr, innerW)))
	}
	hint := "Enter 保存 · Esc 取消"
	if s.editMultiline {
		hint = "Ctrl+S 保存 · Enter 换行 · Esc 取消"
	}
	if spec.Key == "remote_oauth_config" && !s.env.opts.showSecrets {
		hint = "client_secret 保持 *** 会保留原密钥 · " + hint
	}
	lines = append(lines, "", tuiDimStyle.Render(tuiTruncate(hint, innerW)))
	box := tuiModalStyle(outerW, outerH)
	return lipgloss.Place(s.width, s.height, lipgloss.Center, lipgloss.Center, box.Render(strings.Join(lines, "\n")))
}

func (s *settingsScreen) pickerView() string {
	outerW, outerH, innerW, _ := tuiModalDimensions(s.width, s.height, 26)
	spec := s.current
	title := "选择枚举值"
	desc := ""
	key := ""
	if spec != nil {
		title = "选择 " + spec.Key
		desc = spec.Desc
		key = spec.Key
	}
	lines := []string{
		tuiLabelStyle.Render(tuiTruncate(title, innerW)),
		tuiDimStyle.Render(tuiTruncate(desc, innerW)),
		"",
	}
	n := len(s.pickerChoices)
	start, end := 0, n
	if n > 12 {
		start = tuiClamp(s.pickerIdx-6, 0, n-12)
		end = start + 12
	}
	for i := start; i < end; i++ {
		prefix := "  "
		text := tuiChoiceDisplay(s.pickerChoices[i])
		if i == s.pickerIdx {
			prefix = "▸ "
			text = tuiFocusLabelStyle.Render(prefix + text)
		} else {
			text = prefix + text
		}
		lines = append(lines, text)
	}
	if n == 0 {
		lines = append(lines, tuiDimStyle.Render("（没有可选值）"))
	}
	if s.pickerErr != "" {
		lines = append(lines, "", tuiErrorStyle.Render(tuiTruncate("✗ "+s.pickerErr, innerW)))
	}
	lines = append(lines, "", tuiDimStyle.Render(tuiTruncate("↑/↓ 选择 · Enter 确认 · Esc 取消", innerW)))
	_ = key
	box := tuiModalStyle(outerW, outerH)
	return lipgloss.Place(s.width, s.height, lipgloss.Center, lipgloss.Center, box.Render(strings.Join(lines, "\n")))
}

func (s *settingsScreen) confirmView() string {
	outerW, outerH, innerW, _ := tuiModalDimensions(s.width, s.height, 16)
	title := "确认恢复默认设置"
	body := "将把所有配置项恢复为默认值；远程服务内置用户与 OAuth 绑定不受影响。"
	if s.confirmKind == settingsConfirmProfiles {
		title = "确认清空源画像"
		body = "将清除自适应策略学习到的源画像与熔断冷却状态。"
	}
	lines := []string{
		tuiLabelStyle.Render(tuiTruncate(title, innerW)),
		"",
		tuiTruncate(body, innerW),
		"",
		tuiDimStyle.Render(tuiTruncate("y 确认 · n / Esc 取消", innerW)),
	}
	box := tuiModalStyle(outerW, outerH)
	return lipgloss.Place(s.width, s.height, lipgloss.Center, lipgloss.Center, box.Render(strings.Join(lines, "\n")))
}

func (s *settingsScreen) bindingsView() string {
	outerW, outerH, innerW, _ := tuiModalDimensions(s.width, s.height, 24)
	lines := []string{
		tuiLabelStyle.Render("OAuth 身份绑定"),
		tuiDimStyle.Render("已绑定到远程服务内置用户的 OAuth 身份"),
		"",
	}
	if len(s.bindings) == 0 {
		lines = append(lines, tuiDimStyle.Render("（暂无 OAuth 绑定）"))
	} else {
		n := len(s.bindings)
		start, end := 0, n
		if n > 12 {
			start = tuiClamp(s.bindingIdx-6, 0, n-12)
			end = start + 12
		}
		for i := start; i < end; i++ {
			b := s.bindings[i]
			row := fmt.Sprintf("%s\t%s\t%s", b.Provider, b.Subject, b.Username)
			if i == s.bindingIdx {
				lines = append(lines, tuiFocusLabelStyle.Render(tuiTruncate("▸ "+row, innerW)))
			} else {
				lines = append(lines, tuiTruncate("  "+row, innerW))
			}
		}
	}
	if s.bindingErr != "" {
		lines = append(lines, "", tuiErrorStyle.Render(tuiTruncate("✗ "+s.bindingErr, innerW)))
	} else if s.bindingNote != "" {
		lines = append(lines, "", tuiStatusOKStyle.Render(tuiTruncate(s.bindingNote, innerW)))
	}
	lines = append(lines, "", tuiDimStyle.Render(tuiTruncate("↑/↓ 选择 · d 解绑 · r 刷新 · Esc 关闭", innerW)))
	box := tuiModalStyle(outerW, outerH)
	return lipgloss.Place(s.width, s.height, lipgloss.Center, lipgloss.Center, box.Render(strings.Join(lines, "\n")))
}

func (s *settingsScreen) helpView() string {
	outerW, outerH, innerW, _ := tuiModalDimensions(s.width, s.height, 30)
	s.help.ShowAll = true
	s.help.Width = max(10, innerW)
	full := s.help.View(s.keys)
	extra := []string{
		"全局: 1 任务 · 2 设置 · r 刷新/重连 · q 退出 · Ctrl+C 任一界面退出",
		"列表: ↑/↓ 或 j/k 移动，/ 过滤当前分类，Enter 应用过滤，Esc 清除过滤",
		"编辑: 布尔项直接切换；枚举项列表选择；多行字段 Enter 换行、Ctrl+S 保存",
		"敏感值: 默认打码，S 切换显示；remote_oauth_config 保持 *** 会保留原密钥",
		"OAuth: b 查看绑定，d 解绑；P 清空源画像；R 恢复默认设置",
	}
	lines := []string{
		tuiLabelStyle.Render("配置界面帮助"),
		"",
		full,
		"",
	}
	for _, line := range extra {
		lines = append(lines, tuiDimStyle.Render(tuiTruncate(line, innerW)))
	}
	lines = append(lines, "", tuiDimStyle.Render("按 ? 或 Esc 返回"))
	box := tuiModalStyle(outerW, outerH)
	return lipgloss.Place(s.width, s.height, lipgloss.Center, lipgloss.Center, box.Render(strings.Join(lines, "\n")))
}
