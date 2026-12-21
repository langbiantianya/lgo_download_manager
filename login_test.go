// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func stubOpenAtLoginHooks(t *testing.T) {
	t.Helper()
	oldOpen, oldSet := openAtLoginApp, setOpenAtLoginApp
	t.Cleanup(func() {
		openAtLoginApp, setOpenAtLoginApp = oldOpen, oldSet
	})
}

// TestSyncOpenAtLoginAppliesOnlyOnMismatch 锁定托盘只在系统状态与持久化
// 开关不一致时调用 mygo.App.SetOpenAtLogin，避免无关设置保存反复重写
// 系统自启项。
func TestSyncOpenAtLoginAppliesOnlyOnMismatch(t *testing.T) {
	t.Setenv(flatpakEnvID, "")
	stubOpenAtLoginHooks(t)

	current := false
	var calls []bool
	openAtLoginApp = func() bool { return current }
	setOpenAtLoginApp = func(open bool) error {
		calls = append(calls, open)
		current = open
		return nil
	}

	syncOpenAtLogin(false)
	if len(calls) != 0 {
		t.Fatalf("matching false still called SetOpenAtLogin: %v", calls)
	}

	syncOpenAtLogin(true)
	syncOpenAtLogin(true)
	if len(calls) != 1 || !calls[0] {
		t.Fatalf("SetOpenAtLogin calls = %v, want [true]", calls)
	}

	current = false
	syncOpenAtLogin(false)
	if len(calls) != 1 {
		t.Fatalf("matching false after external change called SetOpenAtLogin: %v", calls)
	}
}

// TestFlatpakOpenAtLoginUsesHostAutostartPath 锁定 Flatpak 里通过 mygo
// 读写自启项时会临时隐藏 XDG_CONFIG_HOME，落到宿主 ~/.config/autostart，
// 并把 mygo 写入的沙箱可执行路径改写成 flatpak run。
func TestFlatpakOpenAtLoginUsesHostAutostartPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	privateConfig := filepath.Join(home, ".var", "app", "org.langbiantianya.LGDM", "config")
	t.Setenv("XDG_CONFIG_HOME", privateConfig)
	t.Setenv(flatpakEnvID, "org.langbiantianya.LGDM")
	stubOpenAtLoginHooks(t)

	var sawXDG string
	openAtLoginApp = func() bool {
		sawXDG = os.Getenv("XDG_CONFIG_HOME")
		return true
	}
	setOpenAtLoginApp = func(open bool) error {
		if !open {
			return nil
		}
		dir := filepath.Join(home, ".config", "autostart")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		entry := "[Desktop Entry]\nType=Application\nName=lgo_download_manager\n" +
			"Exec=\"/app/bin/lgo_download_manager\" --mygo-opened-at-login\n" +
			"Terminal=false\nX-GNOME-Autostart-enabled=true\n"
		return os.WriteFile(filepath.Join(dir, appName+".desktop"), []byte(entry), 0o644)
	}

	if !currentOpenAtLogin() {
		t.Fatal("currentOpenAtLogin() = false, want true")
	}
	if sawXDG != "" {
		t.Fatalf("OpenAtLogin saw XDG_CONFIG_HOME=%q, want unset", sawXDG)
	}
	if got := os.Getenv("XDG_CONFIG_HOME"); got != privateConfig {
		t.Fatalf("XDG_CONFIG_HOME not restored: %q", got)
	}

	if err := applyOpenAtLogin(true); err != nil {
		t.Fatalf("applyOpenAtLogin(true): %v", err)
	}
	if got := os.Getenv("XDG_CONFIG_HOME"); got != privateConfig {
		t.Fatalf("XDG_CONFIG_HOME not restored after set: %q", got)
	}
	path := filepath.Join(home, ".config", "autostart", appName+".desktop")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read adapted entry: %v", err)
	}
	text := string(data)
	for _, want := range []string{
		"Exec=flatpak run org.langbiantianya.LGDM --mygo-opened-at-login",
		"Icon=org.langbiantianya.LGDM",
		"X-Flatpak=org.langbiantianya.LGDM",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("adapted entry missing %q:\n%s", want, text)
		}
	}
}

// TestAdaptFlatpakAutostartEntryRejectsMalformed 保证损坏的条目不会被
// 静默改写成不可执行的自启项。
func TestAdaptFlatpakAutostartEntryRejectsMalformed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	t.Setenv(flatpakEnvID, "org.langbiantianya.LGDM")
	dir := filepath.Join(home, ".config", "autostart")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, appName+".desktop"), []byte("[Desktop Entry]\nType=Application\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := adaptFlatpakAutostartEntry(); err == nil {
		t.Fatal("adaptFlatpakAutostartEntry accepted entry without Exec")
	}
}

func TestAdaptFlatpakAutostartEntryReportsMissingFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	if err := adaptFlatpakAutostartEntry(); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%s.desktop", appName)) {
		t.Fatalf("error = %v, want missing entry path", err)
	}
}
