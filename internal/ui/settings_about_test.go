// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/version"
	"lgo_download_manager/locales"
)

// TestSettingsAboutTab 锁定关于页：展示版本/提交/构建时间、复制版本信息、
// 检查更新打开发布页、以及日志目录与打开日志入口。
func TestSettingsAboutTab(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp"})
	logDir := t.TempDir()
	t.Setenv(logging.EnvLogDir, logDir)

	oldWrite := writeClipboardText
	var copied string
	writeClipboardText = func(text string) { copied = text }
	t.Cleanup(func() { writeClipboardText = oldWrite })

	oldOpen := openAboutURL
	var opened string
	openAboutURL = func(u string) { opened = u }
	t.Cleanup(func() { openAboutURL = oldOpen })

	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil, nil) }, 1100, 900)
	tt.Frame()
	if err := tt.Click(locales.SettingsTabAbout()); err != nil {
		t.Fatalf("click about tab: %v", err)
	}
	tt.Frame()

	for _, text := range []string{
		version.Version,
		version.Commit,
		version.Date,
		logDir,
		locales.SettingsAboutOpenLogDirBtn(),
		locales.SettingsAboutOpenLogFileBtn(),
		locales.SettingsAboutCopyVersionBtn(),
		locales.SettingsAboutCheckUpdatesBtn(),
	} {
		if !tt.HasText(text) {
			t.Errorf("about pane is missing %q; texts = %q", text, tt.Texts())
		}
	}

	if err := tt.Click(locales.SettingsAboutCopyVersionBtn()); err != nil {
		t.Fatalf("click copy version: %v", err)
	}
	if copied != version.String() {
		t.Fatalf("copied version = %q, want %q", copied, version.String())
	}
	if err := tt.Click(locales.SettingsAboutCheckUpdatesBtn()); err != nil {
		t.Fatalf("click check updates: %v", err)
	}
	if opened != aboutReleasesURL {
		t.Fatalf("opened URL = %q, want %q", opened, aboutReleasesURL)
	}
}

func TestSettingsAboutWithoutLogDir(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp"})
	t.Setenv(logging.EnvLogDir, "")

	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil, nil) }, 1100, 900)
	tt.Frame()
	if err := tt.Click(locales.SettingsTabAbout()); err != nil {
		t.Fatalf("click about tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText(locales.SettingsAboutLogUnavailable()) {
		t.Errorf("未配置日志目录时应提示; texts = %q", tt.Texts())
	}
	if tt.HasText(locales.SettingsAboutOpenLogDirBtn()) {
		t.Error("未配置日志目录时不应显示打开日志目录按钮")
	}
}
