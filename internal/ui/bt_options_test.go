// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"testing"

	"lgo_download_manager/locales"
)

func TestBTOptionsLabelMapping(t *testing.T) {
	setTestLocale(t, "en")
	encOpts, encMap := btEncryptionOptions()
	if len(encOpts) != 3 || encMap[locales.SettingsBtEncryptionPreferred()] != "preferred" ||
		encMap[locales.SettingsBtEncryptionRequired()] != "required" ||
		encMap[locales.SettingsBtEncryptionDisabled()] != "disabled" {
		t.Fatalf("encryption options = %v / %v", encOpts, encMap)
	}
	if got := btEncryptionLabel("unknown"); got != locales.SettingsBtEncryptionPreferred() {
		t.Errorf("unknown encryption label = %q", got)
	}
	ipOpts, ipMap := btIPv6ModeOptions()
	if len(ipOpts) != 3 || ipMap[locales.SettingsBtIPv6Dual()] != "dual" ||
		ipMap[locales.SettingsBtIPv4Only()] != "ipv4" || ipMap[locales.SettingsBtIPv6Only()] != "ipv6" {
		t.Fatalf("ipv6 options = %v / %v", ipOpts, ipMap)
	}
	if got := btIPv6ModeLabel("unknown"); got != locales.SettingsBtIPv6Dual() {
		t.Errorf("unknown ipv6 label = %q", got)
	}
}
