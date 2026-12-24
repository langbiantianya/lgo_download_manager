// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import "lgo_download_manager/locales"

// btEncryptionLabel 返回 BT 协议混淆/加密策略的本地化标签。
func btEncryptionLabel(v string) string {
	switch v {
	case "required":
		return locales.SettingsBtEncryptionRequired()
	case "disabled":
		return locales.SettingsBtEncryptionDisabled()
	default:
		return locales.SettingsBtEncryptionPreferred()
	}
}

// btEncryptionOptions 返回加密策略下拉选项与「标签 → 取值」映射。
func btEncryptionOptions() ([]string, map[string]string) {
	values := []string{"preferred", "required", "disabled"}
	opts := make([]string, 0, len(values))
	byLabel := make(map[string]string, len(values))
	for _, v := range values {
		lbl := btEncryptionLabel(v)
		opts = append(opts, lbl)
		byLabel[lbl] = v
	}
	return opts, byLabel
}

// btIPv6ModeLabel 返回 IP 协议模式的本地化标签。
func btIPv6ModeLabel(v string) string {
	switch v {
	case "ipv4":
		return locales.SettingsBtIPv4Only()
	case "ipv6":
		return locales.SettingsBtIPv6Only()
	default:
		return locales.SettingsBtIPv6Dual()
	}
}

// btIPv6ModeOptions 返回 IP 协议模式下拉选项与「标签 → 取值」映射。
func btIPv6ModeOptions() ([]string, map[string]string) {
	values := []string{"dual", "ipv4", "ipv6"}
	opts := make([]string, 0, len(values))
	byLabel := make(map[string]string, len(values))
	for _, v := range values {
		lbl := btIPv6ModeLabel(v)
		opts = append(opts, lbl)
		byLabel[lbl] = v
	}
	return opts, byLabel
}
