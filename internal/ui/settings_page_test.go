// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"image/png"
	"os"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// newShellOnlyMainWindow 造一个只够渲染外壳的 MainWindow(不连业务)。
func newShellOnlyMainWindow(t *testing.T) *MainWindow {
	t.Helper()
	m := &MainWindow{
		svc:              nopClient{},
		filter:           ui.NewSignal("all"),
		groupFilter:      ui.NewSignal(filterAll),
		searchDraft:      ui.NewSignal(""),
		searchApplied:    ui.NewSignal(""),
		settingsPage:     ui.NewSignal(false),
		settingsRevision: ui.NewSignal(uint64(0)),
		diskLabel:        ui.NewSignal(""),
		diskPct:          ui.NewSignal(0.0),
		speedDown:        ui.NewSignal(""),
		speedUp:          ui.NewSignal(""),
		totalDown:        ui.NewSignal(""),
		totalUp:          ui.NewSignal(""),
		taskStatuses:     map[string]api.Status{},
		taskGroups:       map[string]string{},
		groupList:        ui.NewSignalFunc([]string(nil), slices.Equal),
		searchDebounce:   &debouncer{delay: searchDebounceDelay},
	}
	m.taskList = newTaskList(m.svc, m.filter, m.groupFilter)
	t.Cleanup(m.searchDebounce.Stop)
	return m
}

// TestSettingsPageReplacesWholeWindow 锁定「进入设置页是整窗切换」。
//
// 回归:迁移到 mygo 时把设置页写成了只替换工具栏下面那块,工具栏(新建/
// 暂停全部/恢复全部/设置)继续显示在设置页上方,而且仍然可点——误点
// 「暂停全部」会真的把任务停掉。迁移前的 Fyne 版是 win.SetContent 整体换,
// 这里是数字孪生的断言:设置页里既没有工具栏按钮,也没有状态栏。
func TestSettingsPageReplacesWholeWindow(t *testing.T) {
	m := newShellOnlyMainWindow(t)
	tt := ui.NewTester(func() { m.view() }, 1000, 640)

	// 主视图:工具栏在。
	//
	// 不查「设置」这个按钮:它和设置页的标题文案相同(都是「设置」),
	// Find 按文本找会撞上。工具栏是同一个元素,下面这三个按钮在就够守住
	// 这条回归了。
	for _, label := range []string{
		locales.MainToolbarNew(),
		locales.MainToolbarAddTorrent(),
		locales.MainToolbarPauseAll(),
		locales.MainToolbarResumeAll(),
	} {
		if _, ok := tt.Find(label); !ok {
			t.Fatalf("主视图应显示工具栏按钮 %q", label)
		}
	}

	m.settingsPage.Set(true)
	tt.Frame()

	// 设置页:工具栏按钮一个都不该在。
	for _, label := range []string{
		locales.MainToolbarNew(),
		locales.MainToolbarAddTorrent(),
		locales.MainToolbarPauseAll(),
		locales.MainToolbarResumeAll(),
	} {
		if _, ok := tt.Find(label); ok {
			t.Errorf("设置页不该再出现工具栏按钮 %q(会盖不住且仍可点)", label)
		}
	}
	// 自己的标题栏在。
	if _, ok := tt.Find(locales.SettingsHeaderTitle()); !ok {
		t.Errorf("设置页应显示自己的标题 %q", locales.SettingsHeaderTitle())
	}
	if _, ok := tt.Find(locales.SettingsHeaderBack()); !ok {
		t.Errorf("设置页应显示返回按钮 %q", locales.SettingsHeaderBack())
	}

	// 退回主视图:工具栏回来。
	m.settingsPage.Set(false)
	tt.Frame()
	if _, ok := tt.Find(locales.MainToolbarNew()); !ok {
		t.Error("退回主视图后应重新显示工具栏")
	}
}

// TestSettingsPageVisualDump 不是断言,而是把两种状态各渲染成 PNG,便于
// 人工核对布局。设置 LGDM_DUMP_UI=<目录> 才生效,平时空跑。
func TestSettingsPageVisualDump(t *testing.T) {
	dir := os.Getenv("LDGM_DUMP_UI")
	if dir == "" {
		t.Skip("LDGM_DUMP_UI 未设置")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	m := newShellOnlyMainWindow(t)
	tt := ui.NewTester(func() { m.view() }, 1000, 640)
	tt.Frame()
	dump := func(name string) {
		f, err := os.Create(dir + "/" + name + ".png")
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		defer f.Close()
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatalf("encode: %v", err)
		}
	}
	dump("main")
	m.settingsPage.Set(true)
	tt.Frame()
	dump("settings")
}

type freshSettingsSvc struct {
	nopClient
	settings api.Settings
}

func (f freshSettingsSvc) GetSettings() (api.Settings, error) { return f.settings, nil }

// TestOpenSettingsRefreshesFromService 验证打开设置页前会重新拉取业务侧
// 设置：托盘菜单等外部入口改过的限速状态不能在设置页里显示旧值。
func TestOpenSettingsRefreshesFromService(t *testing.T) {
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp"})
	m := newShellOnlyMainWindow(t)
	m.svc = freshSettingsSvc{settings: api.Settings{
		DefaultSaveDir:   "/tmp",
		DownloadLimitKiB: 1024,
		UploadLimitKiB:   1024,
	}}
	m.openSettings()
	if !m.settingsPage.Peek() {
		t.Fatal("openSettings 应切到设置页")
	}
	if GlobalSettings.DownloadLimitKiB != 1024 || GlobalSettings.UploadLimitKiB != 1024 {
		t.Fatalf("GlobalSettings = %d/%d, want 1024/1024",
			GlobalSettings.DownloadLimitKiB, GlobalSettings.UploadLimitKiB)
	}
}

// TestShowSettingsFromTray 验证托盘「设置」入口会切到设置页。
func TestShowSettingsFromTray(t *testing.T) {
	m := newShellOnlyMainWindow(t)
	m.ShowSettingsFromTray()
	if !m.settingsPage.Peek() {
		t.Fatal("托盘设置入口应切到设置页")
	}
	m.settingsPage.Set(false)
	m.ShowSettingsFromTray()
	if !m.settingsPage.Peek() {
		t.Fatal("再次从托盘打开设置应切到设置页")
	}
}
