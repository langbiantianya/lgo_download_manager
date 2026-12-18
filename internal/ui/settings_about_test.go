// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/handoff"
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
	if err := os.WriteFile(filepath.Join(logDir, "lgdm.log"),
		[]byte("recent-log-line\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	oldWrite := writeClipboardText
	var copied string
	writeClipboardText = func(text string) { copied = text }
	t.Cleanup(func() { writeClipboardText = oldWrite })

	oldOpen := openAboutURL
	var opened string
	openAboutURL = func(u string) { opened = u }
	t.Cleanup(func() { openAboutURL = oldOpen })

	svc := &recordingSvc{}
	tt := ui.NewTester(func() { buildSettingsContent(svc, nil, nil, nil) }, 1100, 900)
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
		locales.SettingsLabelHandoff(),
		locales.SettingsHandoffStopped(),
		locales.SettingsHandoffHint(),
		locales.SettingsLogLevelLabel(),
		locales.SettingsLogLevelInfo(),
		locales.SettingsLogViewerLabel(),
		locales.SettingsLogViewerRefreshBtn(),
	} {
		if !tt.HasText(text) {
			t.Errorf("about pane is missing %q; texts = %q", text, tt.Texts())
		}
	}

	if !aboutHasValue(tt, "recent-log-line") {
		t.Errorf("about log viewer missing recent log line; access = %+v", tt.AccessAll())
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

	if err := tt.Click(locales.SettingsLogLevelInfo()); err != nil {
		t.Fatalf("open log level select: %v", err)
	}
	if err := tt.Click(locales.SettingsLogLevelDebug()); err != nil {
		t.Fatalf("choose debug: %v", err)
	}
	tt.Frame()
	if GlobalSettings.LogLevel != "debug" {
		t.Fatalf("LogLevel = %q, want debug", GlobalSettings.LogLevel)
	}
	if got := svc.saved.Load(); got != 1 {
		t.Fatalf("SaveSettings called %d times, want 1", got)
	}
}

// TestSettingsLogViewerRefresh 验证日志查看区在没有日志时显示占位文案，
// 点击刷新后能读到新写入的日志内容。
func TestSettingsLogViewerRefresh(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp"})
	logDir := t.TempDir()
	t.Setenv(logging.EnvLogDir, logDir)

	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil, nil) }, 1100, 900)
	tt.Frame()
	if err := tt.Click(locales.SettingsTabAbout()); err != nil {
		t.Fatalf("click about tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText(locales.SettingsLogViewerEmpty()) {
		t.Errorf("empty log should show placeholder; texts = %q", tt.Texts())
	}
	if err := os.WriteFile(filepath.Join(logDir, "lgdm.log"),
		[]byte("fresh-log-entry\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click(locales.SettingsLogViewerRefreshBtn()); err != nil {
		t.Fatalf("click refresh: %v", err)
	}
	tt.Frame()
	if !aboutHasValue(tt, "fresh-log-entry") {
		t.Errorf("refreshed log content missing; access = %+v", tt.AccessAll())
	}
}

// aboutHasValue 在无障碍值里查找文本控件内容（TextArea 的值不出现在 Texts 中）。
func aboutHasValue(tt *ui.Tester, want string) bool {
	for _, a := range tt.AccessAll() {
		if len(a.Value) > 0 {
			for i := 0; i+len(want) <= len(a.Value); i++ {
				if a.Value[i:i+len(want)] == want {
					return true
				}
			}
		}
	}
	return false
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

func TestHandoffStatusText(t *testing.T) {
	settingsTestLocale(t, "en")
	dir := t.TempDir()
	if got, want := handoffStatusText(dir), locales.SettingsHandoffStopped(); got != want {
		t.Fatalf("missing handoff.json = %q, want %q", got, want)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := url.Parse("http://" + r.Host)
		port, _ := strconv.Atoi(u.Port())
		_ = json.NewEncoder(w).Encode(map[string]any{"app": "lgo_download_manager", "port": port})
	}))
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	data, _ := json.Marshal(handoff.Info{App: "lgo_download_manager", Port: port, PID: 4242})
	if err := os.WriteFile(filepath.Join(dir, handoffInfoFileName), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := handoffStatusText(dir), locales.SettingsHandoffRunning(strconv.Itoa(port), "4242"); got != want {
		t.Fatalf("running status = %q, want %q", got, want)
	}
	srv.Close()
	if got, want := handoffStatusText(dir), locales.SettingsHandoffStale(strconv.Itoa(port)); got != want {
		t.Fatalf("stale status = %q, want %q", got, want)
	}
}
