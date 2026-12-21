// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"regexp"
	"strings"
	"sync"

	"github.com/egoist/mygo"

	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/urlkind"
)

// clipboardOnChanged 抽成变量便于测试替换，避免在无头环境启动原生监听。
var clipboardOnChanged = func(fn func()) func() {
	return mygo.Clipboard.OnChanged(fn)
}

// clipboardOpenAddTask 打开预填的新建任务窗口；抽成变量便于测试断言。
var clipboardOpenAddTask = func(parent *mygo.Window, svc rpc.Client, urls []string) {
	showAddTaskDialogWithPreset(parent, svc, addTaskPreset{URL: strings.Join(urls, "\n")})
}

// clipboardURLPattern 从任意文本中提取常见下载链接与磁力链接。
var clipboardURLPattern = regexp.MustCompile(`(?i)\b(?:magnet:\?[^\s<>"']+|(?:https?|ftp|webdav|dav)://[^\s<>"']+)`)

// 记录本应用自己写入剪贴板的文本，避免「复制任务链接」反过来触发
// 剪贴板监视。用互斥锁保护是因为写入可能来自后台回调。
var selfClipboardWrite struct {
	mu   sync.Mutex
	text string
}

func rememberSelfClipboardWrite(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	selfClipboardWrite.mu.Lock()
	selfClipboardWrite.text = text
	selfClipboardWrite.mu.Unlock()
}

// consumeSelfClipboardWrite 在读到本应用刚写入的内容时返回 true 并清空
// 记录；用户之后重新复制同一内容仍会正常触发监视。
func consumeSelfClipboardWrite(text string) bool {
	text = strings.TrimSpace(text)
	selfClipboardWrite.mu.Lock()
	defer selfClipboardWrite.mu.Unlock()
	if text != "" && selfClipboardWrite.text == text {
		selfClipboardWrite.text = ""
		return true
	}
	return false
}

// extractClipboardURLs 从剪贴板文本中提取受支持的下载地址并去重。
func extractClipboardURLs(text string) []string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	seen := make(map[string]struct{})
	out := make([]string, 0, 1)
	add := func(candidate string) bool {
		candidate = strings.TrimSpace(candidate)
		candidate = strings.TrimRight(candidate, ".,;:!?)]}>")
		if candidate == "" || strings.ContainsAny(candidate, " \t\r\n") {
			return false
		}
		if _, err := urlkind.DetectKind(candidate, ""); err != nil {
			return false
		}
		key := strings.ToLower(candidate)
		if _, ok := seen[key]; ok {
			return true
		}
		seen[key] = struct{}{}
		out = append(out, candidate)
		return true
	}
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if add(line) {
			continue
		}
		for _, match := range clipboardURLPattern.FindAllString(line, -1) {
			add(match)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// syncClipboardWatch 让剪贴板监听与当前设置保持一致。
func (m *MainWindow) syncClipboardWatch() {
	if m == nil {
		return
	}
	if !GlobalSettings.ClipboardWatch {
		m.stopClipboardWatch()
		return
	}
	if m.clipboardOff != nil {
		return
	}
	m.clipboardLast = ""
	m.clipboardOff = clipboardOnChanged(m.onClipboardChanged)
}

// stopClipboardWatch 取消剪贴板监听；重复调用安全。
func (m *MainWindow) stopClipboardWatch() {
	if m == nil || m.clipboardOff == nil {
		return
	}
	off := m.clipboardOff
	m.clipboardOff = nil
	off()
}

// onClipboardChanged 在系统剪贴板变化时读取文本，发现下载链接后自动
// 打开预填的新建任务窗口。
func (m *MainWindow) onClipboardChanged() {
	if !GlobalSettings.ClipboardWatch {
		m.stopClipboardWatch()
		return
	}
	text := strings.TrimSpace(readClipboardText())
	if text == "" {
		return
	}
	if consumeSelfClipboardWrite(text) {
		m.clipboardLast = text
		return
	}
	if text == m.clipboardLast {
		return
	}
	m.clipboardLast = text
	urls := extractClipboardURLs(text)
	if len(urls) == 0 {
		return
	}
	if m.win != nil {
		m.ShowFromTray()
	}
	clipboardOpenAddTask(m.win, m.svc, urls)
}
