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

// TestSettingsResetSourceProfilesRequiresConfirmation 锁定设置页的「重置
// 学习到的源画像」按钮：必须先在确认框里点头才真正调用业务侧，取消则调用
// 不落地。
func TestSettingsResetSourceProfilesRequiresConfirmation(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp", AdaptiveEnabled: true})
	svc := &resetProfileSvc{}

	tt := ui.NewTester(func() { buildSettingsContent(svc, nil, nil) }, 900, 1200)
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
