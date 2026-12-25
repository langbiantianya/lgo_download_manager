// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package main

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/downloaddir"
	"lgo_download_manager/internal/postaction"
)

// TestBusinessProcessDoesNotLinkUI 守住「托盘主进程不链接 internal/ui」这条
// 边界——它是拆掉 UI 依赖省内存的收益所在，一旦被重新引入（比如为了
// 恢复自我复刻回退而加回 ui.RunChild），常驻内存会悄悄退回原样。
//
// 托盘（internal/tray）不在禁止之列：它按设计常驻托盘主进程。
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

// TestBusinessProcessStillLinksTray 守住另一半约束：托盘必须留在托盘主进程。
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

func TestConfigSubcommandRouting(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		wantOK   bool
		wantDir  string
		wantRest []string
	}{
		{name: "config 子命令", args: []string{"config", "list"}, wantOK: true, wantRest: []string{"config", "list"}},
		{name: "settings 别名", args: []string{"settings", "--json", "list"}, wantOK: true, wantRest: []string{"settings", "--json", "list"}},
		{name: "前置 -config", args: []string{"-config", "/tmp/x", "config", "get", "bt_port"}, wantOK: true, wantDir: "/tmp/x", wantRest: []string{"config", "get", "bt_port"}},
		{name: "前置 --config=", args: []string{"--config=/tmp/y", "config", "list"}, wantOK: true, wantDir: "/tmp/y", wantRest: []string{"config", "list"}},
		{name: "tui 子命令", args: []string{"tui", "--config", "/tmp/z"}, wantOK: true, wantRest: []string{"tui", "--config", "/tmp/z"}},
		{name: "前置 -config 加 tui", args: []string{"-config", "/tmp/t", "tui"}, wantOK: true, wantDir: "/tmp/t", wantRest: []string{"tui"}},
		{name: "普通启动", args: []string{"-no-gui"}, wantOK: false},
		{name: "缺参数值", args: []string{"-config"}, wantOK: false},
		{name: "URL 参数", args: []string{"https://example.com/a.zip"}, wantOK: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rest, dir, ok := configSubcommand(c.args)
			if ok != c.wantOK {
				t.Fatalf("ok = %v, want %v", ok, c.wantOK)
			}
			if !ok {
				return
			}
			if dir != c.wantDir {
				t.Errorf("configDir = %q, want %q", dir, c.wantDir)
			}
			if !reflect.DeepEqual(rest, c.wantRest) {
				t.Errorf("rest = %v, want %v", rest, c.wantRest)
			}
		})
	}
}

func TestTUISubcommandArgs(t *testing.T) {
	cases := []struct {
		name      string
		rest      []string
		configDir string
		wantOK    bool
		wantArgs  []string
	}{
		{name: "直接 tui", rest: []string{"tui"}, wantOK: true, wantArgs: []string{}},
		{name: "直接 tui 带配置", rest: []string{"tui", "--config", "/tmp/z"}, wantOK: true, wantArgs: []string{"--config", "/tmp/z"}},
		{name: "前置 -config 加 tui", rest: []string{"tui", "--show-secrets"}, configDir: "/tmp/t", wantOK: true, wantArgs: []string{"--config", "/tmp/t", "--show-secrets"}},
		{name: "config tui", rest: []string{"config", "tui"}, wantOK: true, wantArgs: []string{"tui"}},
		{name: "config 带前置选项", rest: []string{"config", "--config", "/tmp/z", "tui", "--show-secrets"}, wantOK: true, wantArgs: []string{"--config", "/tmp/z", "tui", "--show-secrets"}},
		{name: "settings tui", rest: []string{"settings", "--config=/x", "tui"}, wantOK: true, wantArgs: []string{"--config=/x", "tui"}},
		{name: "config list 不是 tui", rest: []string{"config", "--json", "list"}, wantOK: false},
		{name: "config help 不是 tui", rest: []string{"config", "--help"}, wantOK: false},
		{name: "settings 无子命令", rest: []string{"settings"}, wantOK: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := tuiSubcommandArgs(c.rest, c.configDir)
			if ok != c.wantOK {
				t.Fatalf("ok = %v, want %v (args=%v)", ok, c.wantOK, got)
			}
			if !ok {
				return
			}
			if !reflect.DeepEqual(got, c.wantArgs) {
				t.Errorf("args = %v, want %v", got, c.wantArgs)
			}
		})
	}
}

func TestResolveTUIExecutable(t *testing.T) {
	dir := t.TempDir()
	name := "lgdm-tui"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	exe := filepath.Join(dir, name)
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := resolveTUIExecutableIn(dir)
	if err != nil {
		t.Fatalf("resolveTUIExecutableIn() 意外报错: %v", err)
	}
	if got != exe {
		t.Fatalf("resolveTUIExecutableIn() = %q, want %q", got, exe)
	}
	if _, err := resolveTUIExecutableIn(t.TempDir()); err == nil || !strings.Contains(err.Error(), "lgdm-tui") {
		t.Fatalf("缺失 lgdm-tui 时应点名报错, got %v", err)
	}
	badDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(badDir, name), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveTUIExecutableIn(badDir); err == nil || !strings.Contains(err.Error(), "不是普通文件") {
		t.Fatalf("同名目录应被拒绝, got %v", err)
	}
}

func TestStartupModeMinimizedIsIndependentFromAutostart(t *testing.T) {
	// 旧 --autostart 兼容参数只标记登录自启，不单独决定初始窗口是否隐藏。
	mode := startupMode{autostart: true}
	if !mode.startUIOnLaunch(false) {
		t.Fatal("autostart without StartMinimized should still show the UI")
	}
	if mode.startUIOnLaunch(true) {
		t.Fatal("StartMinimized should keep the UI hidden at launch")
	}
	plain := startupMode{}
	if plain.startUIOnLaunch(true) {
		t.Fatal("StartMinimized should hide the initial window for normal launches too")
	}
	if mode.addURLDirectly() {
		t.Fatal("autostart must not turn later URL hand-offs into direct downloads")
	}
}

func TestStartupModeNoGUIDirectlyAddsURL(t *testing.T) {
	mode := startupMode{noGUI: true}
	if mode.startUIOnLaunch(false) {
		t.Fatal("no-gui should not start the UI")
	}
	if mode.startUIOnLaunch(true) {
		t.Fatal("no-gui should not start the UI even with StartMinimized")
	}
	if !mode.addURLDirectly() {
		t.Fatal("no-gui should add URL hand-offs without a dialog")
	}
}

func TestSavePathForUsesSystemDownloadDirWhenUnset(t *testing.T) {
	got := savePathFor(api.Settings{}, "https://example.com/archive.zip", "")
	want := filepath.Join(downloaddir.Default(), "archive.zip")
	if got != want {
		t.Fatalf("savePathFor = %q, want %q", got, want)
	}
}

func TestSavePathForUsesFilenameCarriedByQueryOrPreset(t *testing.T) {
	dir := t.TempDir()
	settings := api.Settings{DefaultSaveDir: dir}

	got := savePathFor(settings, "https://example.com/download?filename=%E5%8F%91%E5%B8%83.zip", "")
	if want := filepath.Join(dir, "发布.zip"); got != want {
		t.Fatalf("savePathFor query filename = %q, want %q", got, want)
	}

	got = savePathFor(settings, "https://example.com/download", "../../browser-name.zip")
	if want := filepath.Join(dir, "browser-name.zip"); got != want {
		t.Fatalf("savePathFor preset filename = %q, want %q", got, want)
	}
}

func TestIsOpenArgAcceptsLocalTorrentSources(t *testing.T) {
	trueCases := []string{
		"lgom://download?url=https%3A%2F%2Fexample.com%2Fa.zip",
		"/tmp/ubuntu.torrent",
		"relative/seed.torrent",
		"file:///tmp/ubuntu.torrent",
		"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		"https://example.com/a.torrent",
	}
	for _, raw := range trueCases {
		if !isOpenArg(raw) {
			t.Errorf("isOpenArg(%q) = false, want true", raw)
		}
	}
	for _, raw := range []string{"", "  ", "https://example.com/a.zip", "/tmp/a.txt"} {
		if isOpenArg(raw) {
			t.Errorf("isOpenArg(%q) = true, want false", raw)
		}
	}
}

func mainTestFileURL(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func TestDownloadRequestFromArg(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	localPath := filepath.Join(dir, "sub", "My Seed#1.torrent")
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localPath, []byte("torrent"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "relative local path", raw: filepath.Join("sub", "My Seed#1.torrent"), want: localPath},
		{name: "absolute local path", raw: localPath, want: localPath},
		{name: "file URL", raw: mainTestFileURL(localPath), want: localPath},
		{name: "magnet", raw: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", want: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"},
		{name: "http torrent", raw: "https://example.com/a.torrent?token=1", want: "https://example.com/a.torrent?token=1"},
	}
	for _, c := range cases {
		req, err := downloadRequestFromArg(c.raw)
		if err != nil {
			t.Errorf("%s: downloadRequestFromArg(%q): %v", c.name, c.raw, err)
			continue
		}
		if req.URL != c.want {
			t.Errorf("%s: URL = %q, want %q", c.name, req.URL, c.want)
		}
	}

	req, err := downloadRequestFromArg("lgom://download?url=https%3A%2F%2Fexample.com%2Fa.zip")
	if err != nil {
		t.Fatalf("lgom URL: %v", err)
	}
	if req.URL != "https://example.com/a.zip" {
		t.Errorf("lgom URL parsed = %q, want https://example.com/a.zip", req.URL)
	}

	if _, err := downloadRequestFromArg("https://example.com/a.zip"); err == nil {
		t.Error("plain HTTP URL should be rejected")
	}
}

func TestSavePathForLocalTorrentUsesTaskDirectory(t *testing.T) {
	dir := t.TempDir()
	settings := api.Settings{DefaultSaveDir: dir}
	for _, raw := range []string{"/tmp/My Seed.torrent", "file:///tmp/My%20Seed.torrent"} {
		if got, want := savePathFor(settings, raw, ""), filepath.Join(dir, "My Seed"); got != want {
			t.Errorf("savePathFor(%q) = %q, want %q", raw, got, want)
		}
	}
}

// TestTrayProcessDoesNotLinkBusinessPackages 守住三进程拆分的核心边界：
// 托盘子进程不得链接下载引擎相关的存储、调度、协议、BT、设置与服务包，
// 否则空闲释放引擎子进程也省不掉这些包的常驻内存与初始化成本。
func TestTrayProcessDoesNotLinkBusinessPackages(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps 失败: %v", err)
	}
	forbidden := map[string]bool{
		"lgo_download_manager/internal/store":      true,
		"lgo_download_manager/internal/scheduler":  true,
		"lgo_download_manager/internal/engine":     true,
		"lgo_download_manager/internal/protocol":   true,
		"lgo_download_manager/internal/bittorrent": true,
		"lgo_download_manager/internal/appservice": true,
		"lgo_download_manager/internal/settings":   true,
		"lgo_download_manager/internal/ui":         true,
	}
	for _, dep := range strings.Split(string(out), "\n") {
		if forbidden[strings.TrimSpace(dep)] {
			t.Fatalf("托盘进程不得依赖 %s（该职责属于下载引擎或 UI 子进程）", strings.TrimSpace(dep))
		}
	}
}

// TestTrayProcessLinksEngineManager 守住托盘必须持有引擎管理器依赖，
// 由它按需拉起与释放 lgdm-engine。
func TestTrayProcessLinksEngineManager(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps 失败: %v", err)
	}
	const pkg = "lgo_download_manager/internal/enginemgr"
	for _, dep := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(dep) == pkg {
			return
		}
	}
	t.Fatalf("托盘进程必须依赖 %s", pkg)
}

// TestTrayLimitStateToggle 校验托盘限速开关：开启时用默认双向限速，
// 关闭后可在同进程内恢复用户原先的自定义限速，旧 BT 独立限速字段清零。
func TestRunPostDownloadActionTerminalOnce(t *testing.T) {
	tracker := postaction.NewTracker()
	var once sync.Once
	exits := make(chan struct{}, 2)
	hooks := postaction.Hooks{OnExit: func() { exits <- struct{}{} }}
	cur := api.Settings{PostDownloadAction: api.PostDownloadActionExit}
	first := &api.Task{ID: "t1"}
	second := &api.Task{ID: "t2"}

	runPostDownloadAction(cur, api.Event{Why: "started", Task: first}, tracker, hooks, &once)
	runPostDownloadAction(cur, api.Event{Why: "completed", Task: first}, tracker, hooks, &once)
	runPostDownloadAction(cur, api.Event{Why: "completed", Task: first}, tracker, hooks, &once)
	runPostDownloadAction(cur, api.Event{Why: "completed", Task: second}, tracker, hooks, &once)
	select {
	case <-exits:
	case <-time.After(2 * time.Second):
		t.Fatal("post download exit action did not run")
	}
	time.Sleep(30 * time.Millisecond)
	select {
	case <-exits:
		t.Fatal("terminal post download action ran more than once")
	default:
	}
}
