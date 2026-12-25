// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// lgdm-tui 是独立终端界面（TUI）入口。
//
// 它和 lgdm-ui 一样单独编译：`lgdm tui` 会查找同目录的 lgdm-tui 并转交参数，
// 也可以直接运行 `lgdm-tui --config DIR`。TUI 通过发现文件连接运行中的引擎
// 使用本地 RPC；引擎未运行时回退离线 SQLite，仅允许编辑设置。
package main

import (
	"os"

	"lgo_download_manager/internal/configcli"
)

func main() {
	os.Exit(configcli.MainTUI(os.Args[1:]))
}
