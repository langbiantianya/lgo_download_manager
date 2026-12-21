// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"errors"
	"strconv"
	"strings"

	"lgo_download_manager/locales"
)

// maxTaskLimitKiB 与服务端保持一致的单任务限速上限（1 TiB/s）。
const maxTaskLimitKiB = 1 << 30

// parseTaskLimitKiB 解析表单里的单任务限速输入：留空或 0 表示不限速，
// 只接受非负整数（KiB/s）。
func parseTaskLimitKiB(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n > maxTaskLimitKiB {
		return 0, errors.New(locales.TaskLimitInvalid())
	}
	return n, nil
}

// formatTaskLimitKiB 把限速数值格式化成带单位的展示文本。
func formatTaskLimitKiB(kib int) string {
	return strconv.Itoa(kib) + " " + locales.SettingsDownloadLimitUnit()
}
