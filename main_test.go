// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"lgo_download_manager/internal/downloaddir"
	"lgo_download_manager/internal/store"
)

// TestBusinessProcessDoesNotLinkUI 守住「业务进程不链接 internal/ui」这条
// 边界——它是拆掉 UI 依赖省内存的收益所在，一旦被重新引入（比如为了
// 恢复自我复刻回退而加回 ui.RunChild），常驻内存会悄悄退回原样。
//
// 托盘（internal/tray）不在禁止之列：它按设计常驻业务进程。
func TestBusinessProcessDoesNotLinkUI(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps 失败: %v", err)
	}
	const uiPkg = "lgo_download_manager/internal/ui"
	for _, dep := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(dep) == uiPkg {
			t.Fatalf("业务进程不得依赖 %s（UI 只能由独立的 lgdm-ui 提供）", uiPkg)
		}
	}
}

// TestBusinessProcessStillLinksTray 守住另一半约束：托盘必须留在业务进程。
func TestBusinessProcessStillLinksTray(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps 失败: %v", err)
	}
	const trayPkg = "lgo_download_manager/internal/tray"
	for _, dep := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(dep) == trayPkg {
			return
		}
	}
	t.Fatalf("业务进程必须保留托盘依赖 %s", trayPkg)
}

func TestStartupModeAutostartOnlyHidesInitialWindow(t *testing.T) {
	mode := startupMode{autostart: true}
	if mode.startUIOnLaunch() {
		t.Fatal("autostart should keep the UI hidden at launch")
	}
	if mode.addURLDirectly() {
		t.Fatal("autostart must not turn later URL hand-offs into direct downloads")
	}
}

func TestStartupModeNoGUIDirectlyAddsURL(t *testing.T) {
	mode := startupMode{noGUI: true}
	if mode.startUIOnLaunch() {
		t.Fatal("no-gui should not start the UI")
	}
	if !mode.addURLDirectly() {
		t.Fatal("no-gui should add URL hand-offs without a dialog")
	}
}

func TestSavePathForUsesSystemDownloadDirWhenUnset(t *testing.T) {
	got := savePathFor(store.Settings{}, "https://example.com/archive.zip", "")
	want := filepath.Join(downloaddir.Default(), "archive.zip")
	if got != want {
		t.Fatalf("savePathFor = %q, want %q", got, want)
	}
}

func TestSavePathForUsesFilenameCarriedByQueryOrPreset(t *testing.T) {
	dir := t.TempDir()
	settings := store.Settings{DefaultSaveDir: dir}

	got := savePathFor(settings, "https://example.com/download?filename=%E5%8F%91%E5%B8%83.zip", "")
	if want := filepath.Join(dir, "发布.zip"); got != want {
		t.Fatalf("savePathFor query filename = %q, want %q", got, want)
	}

	got = savePathFor(settings, "https://example.com/download", "../../browser-name.zip")
	if want := filepath.Join(dir, "browser-name.zip"); got != want {
		t.Fatalf("savePathFor preset filename = %q, want %q", got, want)
	}
}
