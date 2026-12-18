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
		locales.SettingsLabelHandoff(),
		locales.SettingsHandoffStopped(),
		locales.SettingsHandoffHint(),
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
