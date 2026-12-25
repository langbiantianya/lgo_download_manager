// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package configcli

import (
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type tuiFormFieldKind int

const (
	tuiFormText tuiFormFieldKind = iota
	tuiFormTextArea
	tuiFormBool
	tuiFormChoice
)

type tuiFormField struct {
	key       string
	label     string
	desc      string
	kind      tuiFormFieldKind
	lines     int
	choices   []string
	choiceIdx int
	boolVal   bool

	input textinput.Model
	area  textarea.Model
}

// formTextField 构造单行文本字段。secret 为真时输入内容以星号显示。
func formTextField(key, label, desc, placeholder, value string, secret bool) *tuiFormField {
	in := textinput.New()
	in.Prompt = "› "
	in.Placeholder = placeholder
	in.CharLimit = 0
	if secret {
		in.EchoMode = textinput.EchoPassword
		in.EchoCharacter = '*'
	}
	in.SetValue(value)
	return &tuiFormField{
		key:   key,
		label: label,
		desc:  desc,
		kind:  tuiFormText,
		input: in,
	}
}

// formTextAreaField 构造多行文本字段。
func formTextAreaField(key, label, desc, placeholder, value string, lines int) *tuiFormField {
	if lines < 2 {
		lines = 2
	}
	ta := textarea.New()
	ta.Prompt = ""
	ta.ShowLineNumbers = false
	ta.CharLimit = 0
	ta.Placeholder = placeholder
	ta.SetValue(value)
	ta.SetHeight(lines)
	return &tuiFormField{
		key:   key,
		label: label,
		desc:  desc,
		kind:  tuiFormTextArea,
		lines: lines,
		area:  ta,
	}
}

func formBoolField(key, label, desc string, val bool) *tuiFormField {
	return &tuiFormField{
		key:     key,
		label:   label,
		desc:    desc,
		kind:    tuiFormBool,
		boolVal: val,
	}
}

func formChoiceField(key, label, desc string, choices []string, idx int) *tuiFormField {
	if len(choices) > 0 {
		idx = ((idx % len(choices)) + len(choices)) % len(choices)
	} else {
		idx = 0
	}
	return &tuiFormField{
		key:       key,
		label:     label,
		desc:      desc,
		kind:      tuiFormChoice,
		choices:   append([]string(nil), choices...),
		choiceIdx: idx,
	}
}

func (f *tuiFormField) focus() tea.Cmd {
	switch f.kind {
	case tuiFormText:
		return f.input.Focus()
	case tuiFormTextArea:
		return f.area.Focus()
	}
	return nil
}

func (f *tuiFormField) blur() {
	switch f.kind {
	case tuiFormText:
		f.input.Blur()
	case tuiFormTextArea:
		f.area.Blur()
	}
}

func (f *tuiFormField) cycle(delta int) {
	n := len(f.choices)
	if n == 0 {
		return
	}
	f.choiceIdx = ((f.choiceIdx+delta)%n + n) % n
}

type tuiFormAction int

const (
	tuiFormContinue tuiFormAction = iota
	tuiFormSubmit
	tuiFormCancel
)

type tuiForm struct {
	title  string
	fields []*tuiFormField
	focus  int
	err    string

	width    int
	height   int
	viewport viewport.Model
}

func newTUIForm(title string, fields []*tuiFormField) *tuiForm {
	f := &tuiForm{
		title:    title,
		fields:   fields,
		viewport: viewport.New(80, 10),
	}
	f.viewport.MouseWheelEnabled = false
	return f
}

func (f *tuiForm) field(key string) *tuiFormField {
	for _, ef := range f.fields {
		if ef.key == key {
			return ef
		}
	}
	return nil
}

func (f *tuiForm) value(key string) string {
	ef := f.field(key)
	if ef == nil {
		return ""
	}
	switch ef.kind {
	case tuiFormText:
		return ef.input.Value()
	case tuiFormTextArea:
		return ef.area.Value()
	}
	return ""
}

func (f *tuiForm) setValue(key, val string) {
	ef := f.field(key)
	if ef == nil {
		return
	}
	switch ef.kind {
	case tuiFormText:
		ef.input.SetValue(val)
	case tuiFormTextArea:
		ef.area.SetValue(val)
	}
	f.sync()
}

func (f *tuiForm) boolValue(key string) bool {
	ef := f.field(key)
	return ef != nil && ef.kind == tuiFormBool && ef.boolVal
}

func (f *tuiForm) choiceIndex(key string) int {
	ef := f.field(key)
	if ef == nil || ef.kind != tuiFormChoice {
		return 0
	}
	return ef.choiceIdx
}

func (f *tuiForm) setError(msg string) {
	f.err = msg
}

func (f *tuiForm) fit(width, height int) {
	_, _, innerW, innerH := tuiModalDimensions(width, height, 34)
	f.width = innerW
	f.height = innerH
	f.viewport.Width = innerW
	f.viewport.Height = innerH - 3
	if f.viewport.Height < 2 {
		f.viewport.Height = 2
	}
	for _, ef := range f.fields {
		switch ef.kind {
		case tuiFormText:
			ef.input.Width = max(8, innerW-2)
		case tuiFormTextArea:
			ef.area.SetWidth(max(8, innerW))
			ef.area.SetHeight(tuiClamp(ef.lines, 2, 6))
		}
	}
	f.sync()
}

func (f *tuiForm) renderField(i int) string {
	ef := f.fields[i]
	focused := i == f.focus
	marker := "  "
	labelStyle := tuiDimStyle
	if focused {
		marker = "▸ "
		labelStyle = tuiLabelStyle
	}
	lines := []string{labelStyle.Render(tuiTruncate(marker+ef.label, f.width))}
	if ef.desc != "" {
		lines = append(lines, tuiDimStyle.Render(tuiTruncate("  "+ef.desc, f.width)))
	}
	switch ef.kind {
	case tuiFormText:
		lines = append(lines, ef.input.View())
	case tuiFormTextArea:
		lines = append(lines, ef.area.View())
	case tuiFormBool:
		state := "[ ] " + tuiBoolLabel(false)
		if ef.boolVal {
			state = "[x] " + tuiBoolLabel(true)
		}
		line := "  " + state + "  " + tuiT("tuiFormToggleHint")
		if focused {
			line = tuiFocusLabelStyle.Render(line)
		}
		lines = append(lines, line)
	case tuiFormChoice:
		val := ""
		if ef.choiceIdx >= 0 && ef.choiceIdx < len(ef.choices) {
			val = ef.choices[ef.choiceIdx]
		}
		line := "  ‹ " + val + " ›  " + tuiT("tuiFormChoiceHint")
		if focused {
			line = tuiFocusLabelStyle.Render(line)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func (f *tuiForm) sync() {
	if len(f.fields) == 0 {
		return
	}
	f.focus = tuiClamp(f.focus, 0, len(f.fields)-1)
	blocks := make([]string, len(f.fields))
	starts := make([]int, len(f.fields))
	ends := make([]int, len(f.fields))
	line := 0
	for i := range f.fields {
		if i > 0 {
			line++
		}
		starts[i] = line
		block := f.renderField(i)
		blocks[i] = block
		h := strings.Count(block, "\n") + 1
		ends[i] = line + h - 1
		line = ends[i] + 1
	}
	f.viewport.SetContent(strings.Join(blocks, "\n\n"))
	top, bottom := starts[f.focus], ends[f.focus]
	if top < f.viewport.YOffset {
		f.viewport.SetYOffset(top)
	}
	if bottom >= f.viewport.YOffset+f.viewport.Height {
		y := bottom - f.viewport.Height + 1
		if y < 0 {
			y = 0
		}
		f.viewport.SetYOffset(y)
	}
}

func (f *tuiForm) focusCurrent() tea.Cmd {
	if len(f.fields) == 0 {
		return nil
	}
	f.focus = tuiClamp(f.focus, 0, len(f.fields)-1)
	f.sync()
	return f.fields[f.focus].focus()
}

func (f *tuiForm) moveFocus(delta int) tea.Cmd {
	if len(f.fields) == 0 {
		return nil
	}
	f.fields[f.focus].blur()
	f.focus = ((f.focus+delta)%len(f.fields) + len(f.fields)) % len(f.fields)
	f.sync()
	return f.fields[f.focus].focus()
}

func (f *tuiForm) HandleMsg(msg tea.Msg) tea.Cmd {
	if len(f.fields) == 0 {
		return nil
	}
	ef := f.fields[tuiClamp(f.focus, 0, len(f.fields)-1)]
	switch ef.kind {
	case tuiFormText:
		var cmd tea.Cmd
		ef.input, cmd = ef.input.Update(msg)
		return cmd
	case tuiFormTextArea:
		var cmd tea.Cmd
		ef.area, cmd = ef.area.Update(msg)
		return cmd
	}
	return nil
}

func (f *tuiForm) HandleKey(msg tea.KeyMsg) (tuiFormAction, tea.Cmd) {
	switch msg.String() {
	case "esc":
		return tuiFormCancel, nil
	case "ctrl+s":
		return tuiFormSubmit, nil
	case "tab":
		return tuiFormContinue, f.moveFocus(1)
	case "shift+tab":
		return tuiFormContinue, f.moveFocus(-1)
	}
	if len(f.fields) == 0 {
		return tuiFormContinue, nil
	}
	ef := f.fields[f.focus]
	switch ef.kind {
	case tuiFormText:
		if msg.String() == "enter" {
			if f.focus == len(f.fields)-1 {
				return tuiFormSubmit, nil
			}
			return tuiFormContinue, f.moveFocus(1)
		}
		var cmd tea.Cmd
		ef.input, cmd = ef.input.Update(msg)
		f.sync()
		return tuiFormContinue, cmd
	case tuiFormTextArea:
		var cmd tea.Cmd
		ef.area, cmd = ef.area.Update(msg)
		f.sync()
		return tuiFormContinue, cmd
	case tuiFormBool:
		switch msg.String() {
		case " ", "enter":
			ef.boolVal = !ef.boolVal
			f.sync()
		case "up":
			return tuiFormContinue, f.moveFocus(-1)
		case "down":
			return tuiFormContinue, f.moveFocus(1)
		}
		return tuiFormContinue, nil
	case tuiFormChoice:
		switch msg.String() {
		case "left", "h":
			ef.cycle(-1)
			f.sync()
		case "right", "l", " ", "enter":
			ef.cycle(1)
			f.sync()
		case "up":
			return tuiFormContinue, f.moveFocus(-1)
		case "down":
			return tuiFormContinue, f.moveFocus(1)
		}
		return tuiFormContinue, nil
	}
	return tuiFormContinue, nil
}

func (f *tuiForm) view(width, height int) string {
	f.fit(width, height)
	outerW, outerH, innerW, _ := tuiModalDimensions(width, height, 34)
	errLine := " "
	if f.err != "" {
		errLine = tuiErrorStyle.Render(tuiTruncate("✗ "+f.err, innerW))
	}
	hint := tuiDimStyle.Render(tuiTruncate(tuiT("tuiFormHint"), innerW))
	content := tuiLabelStyle.Render(tuiTruncate(f.title, innerW)) + "\n" +
		f.viewport.View() + "\n" + errLine + "\n" + hint
	box := tuiModalStyle(outerW, outerH)
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box.Render(content))
}
