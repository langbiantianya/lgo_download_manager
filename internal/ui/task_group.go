// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"strings"

	"lgo_download_manager/internal/api"
)

// groupFilterPrefix 是侧边栏「分组」条目的筛选值前缀；空组名（"group:"）
// 表示「未分组」。
const groupFilterPrefix = "group:"

func groupFilterID(name string) string {
	return groupFilterPrefix + name
}

// groupFilterName 判断筛选值是不是分组筛选，并返回组名（空串表示未分组）。
func groupFilterName(fv string) (string, bool) {
	if strings.HasPrefix(fv, groupFilterPrefix) {
		return strings.TrimSpace(strings.TrimPrefix(fv, groupFilterPrefix)), true
	}
	return "", false
}

// isGroupFilter 报告筛选值是否为分组筛选。
func isGroupFilter(fv string) bool {
	_, ok := groupFilterName(fv)
	return ok
}

// filterByGroup 只保留属于指定分组的任务。
func filterByGroup(tasks []*api.Task, group string) []*api.Task {
	group = strings.TrimSpace(group)
	out := make([]*api.Task, 0, len(tasks))
	for _, t := range tasks {
		if t == nil {
			continue
		}
		if strings.TrimSpace(t.Group) == group {
			out = append(out, t)
		}
	}
	return out
}
