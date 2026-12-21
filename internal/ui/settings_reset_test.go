// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// resetProfileSvc 统计 ResetSourceProfiles 调用次数。其余 rpc.Client 方法
// 由 nopClient 给出无害默认值。
type resetProfileSvc struct {
	nopClient
	resets atomic.Int32
}

func (r *resetProfileSvc) ResetSourceProfiles() error {
	r.resets.Add(1)
	return nil
}

type resetSettingsSvc struct {
	nopClient
	resets atomic.Int32
	next   api.Settings
}

func (r *resetSettingsSvc) ResetSettings() (api.Settings, error) {
	r.resets.Add(1)
	return r.next, nil
}

// TestSettingsResetDefaultsRequiresConfirmation 锁定「恢复默认设置」：
// 需确认后才调用 ResetSettings，成功后用返回快照覆盖 GlobalSettings
// 并通知外层刷新界面。
func TestSettingsResetDefaultsRequiresConfirmation(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp", MaxConcurrent: 9, LightMode: false})
	svc := &resetSettingsSvc{next: api.Settings{
		DefaultSaveDir: "/default",
		MaxConcurrent:  3,
		LightMode:      true,
	}}

	afterReset := 0
	tt := ui.NewTester(func() { buildSettingsContent(svc, nil, nil, func() { afterReset++ }) }, 900, 900)
	tt.Frame()
	if !tt.HasText(locales.SettingsLabelResetDefaults()) {
		t.Fatalf("general pane is missing %q", locales.SettingsLabelResetDefaults())
	}

	stubConfirm(t, false, nil)
	if err := tt.Click(locales.SettingsResetDefaultsBtn()); err != nil {
		t.Fatalf("click reset defaults: %v", err)
	}
	if got := svc.resets.Load(); got != 0 {
		t.Fatalf("ResetSettings called %d times before confirmation", got)
	}
	if GlobalSettings.MaxConcurrent != 9 {
		t.Fatalf("cancelled reset changed GlobalSettings: %+v", GlobalSettings)
	}

	stubConfirm(t, true, nil)
	if err := tt.Click(locales.SettingsResetDefaultsBtn()); err != nil {
		t.Fatalf("click reset defaults after confirm: %v", err)
	}
	if got := svc.resets.Load(); got != 1 {
		t.Fatalf("ResetSettings calls = %d, want 1", got)
	}
	if GlobalSettings.DefaultSaveDir != "/default" || GlobalSettings.MaxConcurrent != 3 || !GlobalSettings.LightMode {
		t.Fatalf("GlobalSettings not updated from reset result: %+v", GlobalSettings)
	}
	if afterReset != 1 {
		t.Fatalf("afterReset calls = %d, want 1", afterReset)
	}
}

// TestSettingsResetDefaultsRefreshesPage 锁定「恢复默认设置」后当前设置
// 页立即刷新显示：重建不能依赖 settingsPage 同一次回调内的 false→true
// 切换，事件批处理会把两次写入合并掉。
func TestSettingsResetDefaultsRefreshesPage(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{
		Language:       "en",
		DefaultThreads: 37,
		MaxConcurrent:  19,
		LightMode:      false,
	})
	svc := &resetSettingsSvc{next: api.Settings{
		Language:       "en",
		DefaultThreads: 2,
		MaxConcurrent:  3,
		LightMode:      true,
	}}

	m := newShellOnlyMainWindow(t)
	m.svc = svc
	tt := ui.NewTester(func() { m.view() }, 1200, 900)
	tt.Frame()
	m.settingsPage.Set(true)
	tt.Frame()

	if info, ok := tt.AccessByRole(ui.RoleSwitch, locales.SettingsLabelLightMode()); !ok || info.Checked {
		t.Fatalf("before reset light mode switch = %+v, ok=%v; want unchecked", info, ok)
	}

	stubConfirm(t, true, nil)
	if err := tt.Click(locales.SettingsResetDefaultsBtn()); err != nil {
		t.Fatalf("click reset defaults: %v", err)
	}
	tt.Frame()

	if info, ok := tt.AccessByRole(ui.RoleSwitch, locales.SettingsLabelLightMode()); !ok || !info.Checked {
		t.Errorf("after reset light mode switch = %+v, ok=%v; want checked", info, ok)
	}

	if err := tt.Click(locales.SettingsTabDownload()); err != nil {
		t.Fatalf("click downloads tab: %v", err)
	}
	tt.Frame()
	if got := textFieldValue(t, tt, locales.SettingsLabelThreads()); got != "2" {
		t.Errorf("after reset threads field = %q, want 2", got)
	}
	if got := textFieldValue(t, tt, locales.SettingsLabelMaxConcurrent()); got != "3" {
		t.Errorf("after reset max concurrent field = %q, want 3", got)
	}
}

// textFieldValue 读取带指定无障碍名称的单行输入框当前文本。
func textFieldValue(t *testing.T, tt *ui.Tester, name string) string {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleTextField, name)
	if !ok {
		t.Fatalf("text field %q not found; access = %+v", name, tt.AccessAll())
	}
	return info.Value
}

// TestSettingsResetSourceProfilesRequiresConfirmation 锁定设置页的「重置
// 学习到的源画像」按钮：必须先在确认框里点头才真正调用业务侧，取消则调用
// 不落地。
func TestSettingsResetSourceProfilesRequiresConfirmation(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp", AdaptiveEnabled: true})
	svc := &resetProfileSvc{}

	tt := ui.NewTester(func() { buildSettingsContent(svc, nil, nil, nil) }, 900, 1200)
	tt.Frame()
	if err := tt.Click(locales.SettingsTabAdaptive()); err != nil {
		t.Fatalf("click adaptive tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText(locales.SettingsLabelResetSourceProfiles()) {
		t.Fatalf("adaptive pane is missing %q", locales.SettingsLabelResetSourceProfiles())
	}

	// 用户点「取消」：不得触发重置。
	stubConfirm(t, false, nil)
	if err := tt.Click(locales.SettingsResetSourceProfilesBtn()); err != nil {
		t.Fatalf("click reset button: %v", err)
	}
	if got := svc.resets.Load(); got != 0 {
		t.Fatalf("ResetSourceProfiles called %d times before confirmation", got)
	}

	// 用户确认后才调用。
	stubConfirm(t, true, nil)
	if err := tt.Click(locales.SettingsResetSourceProfilesBtn()); err != nil {
		t.Fatalf("click reset button: %v", err)
	}
	if got := svc.resets.Load(); got != 1 {
		t.Fatalf("ResetSourceProfiles calls = %d, want 1", got)
	}
}
