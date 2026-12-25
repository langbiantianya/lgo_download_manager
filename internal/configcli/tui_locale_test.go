// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package configcli

import (
	"strings"
	"testing"
)

func TestTUIResolveLocaleFollowsConfiguredAndSystem(t *testing.T) {
	for _, name := range []string{"MYGO_LOCALE", "LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG"} {
		t.Setenv(name, "")
	}
	if got := tuiResolveLocale(""); got != "zh-Hans" {
		t.Fatalf("无语言环境时应回落到源语言 zh-Hans，实际 %q", got)
	}
	t.Setenv("LANGUAGE", "ja_JP.UTF-8:en_US.UTF-8")
	if got := tuiResolveLocale(""); got != "ja" {
		t.Fatalf("应跟随 LANGUAGE 首选 ja，实际 %q", got)
	}
	if got := tuiResolveLocale("zh-TW"); got != "zh-Hant" {
		t.Fatalf("配置 zh-TW 应归一为 zh-Hant，实际 %q", got)
	}
	if got := tuiResolveLocale("de-DE"); got != "de" {
		t.Fatalf("配置 de-DE 应匹配 de，实际 %q", got)
	}
	t.Setenv("MYGO_LOCALE", "fr")
	if got := tuiResolveLocale(""); got != "ja" {
		t.Fatalf("MYGO_LOCALE 不支持时应继续匹配后续首选语言，实际 %q", got)
	}
}

func TestTUILanguageSwitchRefreshesScreens(t *testing.T) {
	dir := t.TempDir()
	h := newFakeTUIHandler()
	startFakeEngine(t, dir, h, "tui-locale")
	e := newTUIEnv(t, dir)
	app := newTUIApp(e)
	defer app.stopSubscription()

	if !strings.Contains(app.headerView(), "● 实时 RPC") {
		t.Fatalf("初始界面应为中文：%q", app.headerView())
	}

	sendKey(t, app, "2")
	s := app.settings
	selectSetting(t, s, "language")
	sendKey(t, app, "enter")
	if s.mode != settingsModePicker {
		t.Fatalf("language 应打开枚举选择器: mode=%v", s.mode)
	}
	enIdx := -1
	for i, c := range s.pickerChoices {
		if c == "en" {
			enIdx = i
			break
		}
	}
	if enIdx < 0 {
		t.Fatalf("语言选择器缺少 en: %v", s.pickerChoices)
	}
	s.pickerIdx = enIdx
	sendKey(t, app, "enter")
	if s.mode != settingsModeList {
		t.Fatalf("选择语言后应返回列表: mode=%v err=%s", s.mode, s.pickerErr)
	}
	if app.locale != "en" {
		t.Fatalf("app.locale = %q, want en", app.locale)
	}
	h.mu.Lock()
	persistedLang := h.settings.Language
	h.mu.Unlock()
	if persistedLang != "en" {
		t.Fatalf("引擎侧 language = %q, want en", persistedLang)
	}
	if !strings.Contains(s.status, "Updated language") {
		t.Errorf("状态提示应使用新语言: %q", s.status)
	}
	if header := app.headerView(); !strings.Contains(header, "● Live RPC") || strings.Contains(header, "实时") {
		t.Errorf("header 未切换到英文: %q", header)
	}
	if view := s.view(); !strings.Contains(view, "General") || !strings.Contains(view, "Language") {
		t.Errorf("设置界面未切换到英文:\n%s", view)
	}

	sendKey(t, app, "1")
	if view := app.View(); !strings.Contains(view, "Filter:") || !strings.Contains(view, "Name") {
		t.Errorf("任务界面未切换到英文:\n%s", view)
	}

	// 再切回简体中文，验证双向即时刷新。
	sendKey(t, app, "2")
	selectSetting(t, s, "language")
	sendKey(t, app, "enter")
	if s.mode != settingsModePicker {
		t.Fatalf("应再次打开语言选择器: %v", s.mode)
	}
	for i, c := range s.pickerChoices {
		if c == "zh-Hans" {
			s.pickerIdx = i
			break
		}
	}
	sendKey(t, app, "enter")
	if app.locale != "zh-Hans" {
		t.Fatalf("app.locale = %q, want zh-Hans", app.locale)
	}
	if header := app.headerView(); !strings.Contains(header, "● 实时 RPC") {
		t.Errorf("切回中文后 header 不对: %q", header)
	}
}
