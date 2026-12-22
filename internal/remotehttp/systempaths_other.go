// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

//go:build !linux

package remotehttp

import "path/filepath"

// DefaultWorkerStatePaths 在非 Linux 平台保持配置目录下的默认位置；
// 系统用户认证本身只在 Linux（/etc/shadow + setuid）可用。
func DefaultWorkerStatePaths(configPath string, systemAuth bool) (dataRoot, runtimeDir string) {
	return filepath.Join(configPath, "remote"), filepath.Join(configPath, "remote-runtime")
}
