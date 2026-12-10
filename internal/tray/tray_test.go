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

// TestNewMenu_OrderAndLabels 固定菜单结构：Open、分隔线、Quit，
// 且文案取自 locales（切语言后 Reload 会用同一函数重建）。
func TestNewMenu_OrderAndLabels(t *testing.T) {
	menu := newMenu(Callbacks{})
	items := menu.Items()
	if len(items) != 3 {
		t.Fatalf("menu has %d items, want 3 (open, separator, quit)", len(items))
	}
	if items[0].Label != locales.TrayMenuOpen() {
		t.Errorf("open label = %q, want %q", items[0].Label, locales.TrayMenuOpen())
	}
	if items[1].Type != mygo.MenuItemSeparator {
		t.Errorf("item 1 type = %q, want separator", items[1].Type)
	}
	if items[2].Label != locales.TrayMenuQuit() {
		t.Errorf("quit label = %q, want %q", items[2].Label, locales.TrayMenuQuit())
	}
}

// TestNewMenu_QuitItemKeepsTooltip 工具提示只能在构造时给，
// Reload 靠重建菜单来刷新它，因此模板里必须带上。
func TestNewMenu_QuitItemKeepsTooltip(t *testing.T) {
	items := newMenu(Callbacks{}).Items()
	if got, want := items[2].ToolTip, locales.TrayMenuQuitTooltip(); got != want {
		t.Errorf("quit tooltip = %q, want %q", got, want)
	}
}

// TestNewMenu_ClicksReachCallbacks 保证 Click 闭包接到回调上。
func TestNewMenu_ClicksReachCallbacks(t *testing.T) {
	var opens, quits int
	items := newMenu(Callbacks{
		Open: func() { opens++ },
		Quit: func() { quits++ },
	}).Items()

	items[0].Click(items[0], nil)
	if opens != 1 {
		t.Errorf("open callback invoked %d times, want 1", opens)
	}
	if quits != 0 {
		t.Errorf("quit callback invoked by open click: %d", quits)
	}

	items[2].Click(items[2], nil)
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
	items[0].Click(items[0], nil)
	items[2].Click(items[2], nil)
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
