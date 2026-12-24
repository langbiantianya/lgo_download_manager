// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package tray

import (
	"testing"

	"github.com/egoist/mygo"

	"lgo_download_manager/locales"
)

// TestNewMenu_OrderAndLabels 固定菜单结构：Open、NewTask、PauseAll、
// ResumeAll、限速复选框、分隔线、Settings、分隔线、Quit，且文案取自
// locales（切语言后 Reload 会用同一函数重建）。
func TestNewMenu_OrderAndLabels(t *testing.T) {
	menu := newMenu(Callbacks{})
	items := menu.Items()
	if len(items) != 9 {
		t.Fatalf("menu has %d items, want 9", len(items))
	}
	if items[0].Label != locales.TrayMenuOpen() {
		t.Errorf("open label = %q, want %q", items[0].Label, locales.TrayMenuOpen())
	}
	if items[1].Label != locales.TrayMenuNewTask() {
		t.Errorf("new-task label = %q, want %q", items[1].Label, locales.TrayMenuNewTask())
	}
	if items[2].Label != locales.TrayMenuPauseAll() {
		t.Errorf("pause-all label = %q, want %q", items[2].Label, locales.TrayMenuPauseAll())
	}
	if items[3].Label != locales.TrayMenuResumeAll() {
		t.Errorf("resume-all label = %q, want %q", items[3].Label, locales.TrayMenuResumeAll())
	}
	if items[4].Label != locales.TrayMenuLimit() || items[4].Type != mygo.MenuItemCheckbox {
		t.Errorf("limit item = label %q type %q, want checkbox %q", items[4].Label, items[4].Type, locales.TrayMenuLimit())
	}
	if items[5].Type != mygo.MenuItemSeparator {
		t.Errorf("item 5 type = %q, want separator", items[5].Type)
	}
	if items[6].Label != locales.TrayMenuSettings() {
		t.Errorf("settings label = %q, want %q", items[6].Label, locales.TrayMenuSettings())
	}
	if items[7].Type != mygo.MenuItemSeparator {
		t.Errorf("item 7 type = %q, want separator", items[7].Type)
	}
	if items[8].Label != locales.TrayMenuQuit() {
		t.Errorf("quit label = %q, want %q", items[8].Label, locales.TrayMenuQuit())
	}
}

// TestNewMenu_QuitItemKeepsTooltip 工具提示只能在构造时给，
// Reload 靠重建菜单来刷新它，因此模板里必须带上。
func TestNewMenu_QuitItemKeepsTooltip(t *testing.T) {
	items := newMenu(Callbacks{}).Items()
	if got, want := items[8].ToolTip, locales.TrayMenuQuitTooltip(); got != want {
		t.Errorf("quit tooltip = %q, want %q", got, want)
	}
}

// TestNewMenu_LimitCheckboxReflectsState 校验限速复选框读取 LimitEnabled。
func TestNewMenu_LimitCheckboxReflectsState(t *testing.T) {
	if got := newMenu(Callbacks{}).Items()[4].Checked; got {
		t.Fatal("默认（无限速）时复选框应为未勾选")
	}
	if got := newMenu(Callbacks{LimitEnabled: func() bool { return true }}).Items()[4].Checked; !got {
		t.Fatal("LimitEnabled 返回 true 时复选框应勾选")
	}
}

// TestNewMenu_ClicksReachCallbacks 保证 Click 闭包接到回调上。
func TestNewMenu_ClicksReachCallbacks(t *testing.T) {
	var opens, newTasks, pauses, resumes, limits, settings, quits int
	items := newMenu(Callbacks{
		Open:        func() { opens++ },
		NewTask:     func() { newTasks++ },
		PauseAll:    func() { pauses++ },
		ResumeAll:   func() { resumes++ },
		ToggleLimit: func() { limits++ },
		Settings:    func() { settings++ },
		Quit:        func() { quits++ },
	}).Items()

	for _, i := range []int{0, 1, 2, 3, 4, 6} {
		items[i].Click(items[i], nil)
	}
	if opens != 1 || newTasks != 1 || pauses != 1 || resumes != 1 || limits != 1 || settings != 1 || quits != 0 {
		t.Errorf("callbacks after menu clicks = %d/%d/%d/%d/%d/%d/%d, want 1/1/1/1/1/1/0",
			opens, newTasks, pauses, resumes, limits, settings, quits)
	}

	items[8].Click(items[8], nil)
	if quits != 1 {
		t.Errorf("quit callback invoked %d times, want 1", quits)
	}
}

// TestNewMenu_NilCallbacksDoNotPanic 回调可以为空（例如 Start 只用菜单
// 占位、业务侧关闭回调），点击不能因此崩掉主线程。
func TestNewMenu_NilCallbacksDoNotPanic(t *testing.T) {
	items := newMenu(Callbacks{}).Items()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("click with nil callbacks panicked: %v", r)
		}
	}()
	for _, i := range []int{0, 1, 2, 3, 4, 6, 8} {
		items[i].Click(items[i], nil)
	}
}

// TestSyncLimitEnabledUpdatesCheckbox 验证设置保存后能就地同步托盘
// 复选框状态，不必重建菜单。
func TestSyncLimitEnabledUpdatesCheckbox(t *testing.T) {
	saved := limitItem
	it := &mygo.MenuItem{ID: "toggle-limit", Type: mygo.MenuItemCheckbox}
	limitItem = it
	defer func() { limitItem = saved }()

	SyncLimitEnabled(true)
	if !it.IsChecked() {
		t.Fatal("SyncLimitEnabled(true) 后复选框应勾选")
	}
	SyncLimitEnabled(false)
	if it.IsChecked() {
		t.Fatal("SyncLimitEnabled(false) 后复选框应取消勾选")
	}
}

// TestReload_BeforeStartIsNoop 托盘就绪前 Reload 必须静默返回：
// 首启早期语言可能先于托盘设置好，此时没有可改的对象。
func TestReload_BeforeStartIsNoop(t *testing.T) {
	savedT, savedCB := current, cbRef
	current, cbRef = nil, Callbacks{}
	defer func() {
		current, cbRef = savedT, savedCB
	}()

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Reload before Start panicked: %v", r)
		}
	}()
	Reload()
}

// TestStop_BeforeStartIsNoop Stop 可重复调用，托盘未创建时也不能 panic。
func TestStop_BeforeStartIsNoop(t *testing.T) {
	savedT, savedCB := current, cbRef
	current, cbRef = nil, Callbacks{}
	defer func() {
		current, cbRef = savedT, savedCB
	}()

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Stop before Start panicked: %v", r)
		}
	}()
	Stop()
	Stop()
}

// TestTrayIconForPlatform 图标必须是可解码的非空 PNG 字节。
func TestTrayIconForPlatform(t *testing.T) {
	icon := trayIconForPlatform()
	if len(icon) == 0 {
		t.Fatal("tray icon is empty")
	}
	// PNG 魔数：托盘图标统一走 PNG，不再按平台分 .ico。
	if string(icon[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("tray icon is not a PNG (first bytes %q)", icon[:8])
	}
}
