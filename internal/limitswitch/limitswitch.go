// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package limitswitch 提供全局限速开关（托盘菜单「启用限速」与设置页
// 开关共用）的语义。
//
// 限速配置（全局上下行限速数值）是持久化设置，开关只决定是否应用这些
// 配置：开启/关闭仅切换 LimitEnabled 标志，不改动限速数值。
package limitswitch

import "lgo_download_manager/internal/api"

// Enabled 报告当前设置是否启用了全局限速。
func Enabled(s api.Settings) bool {
	return s.LimitEnabled
}

// SetEnabled 把设置快照切到指定的限速开关状态；限速数值保持不变。
func SetEnabled(s api.Settings, on bool) api.Settings {
	s.LimitEnabled = on
	return s
}

// Toggle 在「启用限速」与「关闭限速」之间切换，保留限速数值配置。
func Toggle(s api.Settings) api.Settings {
	return SetEnabled(s, !Enabled(s))
}
