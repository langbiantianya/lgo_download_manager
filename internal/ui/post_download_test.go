// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

func TestPostDownloadActionOptions(t *testing.T) {
	settingsTestLocale(t, "en")
	opts, mapping := postDownloadActionOptions()
	actions := api.AllPostDownloadActions()
	if len(opts) != len(actions) {
		t.Fatalf("options = %d, want %d", len(opts), len(actions))
	}
	for _, action := range actions {
		lbl := postDownloadActionLabel(action)
		if lbl == "" {
			t.Errorf("action %q has empty label", action)
		}
		if got := mapping[lbl]; got != action {
			t.Errorf("label %q maps to %q, want %q", lbl, got, action)
		}
	}
	if got := postDownloadActionLabel("bogus"); got != locales.SettingsPostDownloadActionNone() {
		t.Fatalf("unknown action label = %q, want none", got)
	}
}

func TestSettingsGeneralPaneShowsPostDownloadAction(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{
		DefaultSaveDir:     "/tmp",
		PostDownloadAction: api.PostDownloadActionRunScript,
		PostDownloadScript: "/tmp/hook.sh",
	})
	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil, nil) }, 1000, 2000)
	tt.Frame()
	if !tt.HasText(locales.SettingsLabelPostDownloadAction()) {
		t.Errorf("general pane is missing %q", locales.SettingsLabelPostDownloadAction())
	}
	if !tt.HasText(locales.SettingsLabelPostDownloadScript()) {
		t.Errorf("run_script action should show script path field %q", locales.SettingsLabelPostDownloadScript())
	}

	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp", PostDownloadAction: api.PostDownloadActionNone})
	tt = ui.NewTester(func() { buildSettingsContent(nil, nil, nil, nil) }, 1000, 2000)
	tt.Frame()
	if tt.HasText(locales.SettingsLabelPostDownloadScript()) {
		t.Errorf("none action should hide script path field")
	}
}
