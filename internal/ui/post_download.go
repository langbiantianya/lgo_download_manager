// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// postDownloadActionLabel 把动作取值翻译成当前语言的显示标签。
func postDownloadActionLabel(action string) string {
	switch action {
	case api.PostDownloadActionOpenFile:
		return locales.SettingsPostDownloadActionOpenFile()
	case api.PostDownloadActionOpenFolder:
		return locales.SettingsPostDownloadActionOpenFolder()
	case api.PostDownloadActionRunScript:
		return locales.SettingsPostDownloadActionRunScript()
	case api.PostDownloadActionPlaySound:
		return locales.SettingsPostDownloadActionPlaySound()
	case api.PostDownloadActionExit:
		return locales.SettingsPostDownloadActionExit()
	case api.PostDownloadActionShutdown:
		return locales.SettingsPostDownloadActionShutdown()
	default:
		return locales.SettingsPostDownloadActionNone()
	}
}

// postDownloadActionOptions 返回下拉选项标签与「标签 → 动作取值」映射。
func postDownloadActionOptions() ([]string, map[string]string) {
	actions := api.AllPostDownloadActions()
	opts := make([]string, 0, len(actions))
	labelToAction := make(map[string]string, len(actions))
	for _, a := range actions {
		lbl := postDownloadActionLabel(a)
		opts = append(opts, lbl)
		labelToAction[lbl] = a
	}
	return opts, labelToAction
}
