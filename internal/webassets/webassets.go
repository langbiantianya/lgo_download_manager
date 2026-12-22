// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package webassets 承载随二进制一起分发的远程 Web 前端静态资源。
//
// 远程 HTTP 服务的 api_static 模式默认托管这里内嵌的资源：资源在构建期
// 打进二进制，运行期不读文件系统，也就没有「把静态目录指到系统目录」这条
// 匿名读文件的路径。前端产物替换时只需更新本目录下的 dist/。
package webassets

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embedded embed.FS

// FS 返回内嵌的前端资源，根目录即 dist 的内容。
func FS() fs.FS {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		return embedded
	}
	return sub
}

// Available 报告是否内嵌了前端资源。
func Available() bool {
	entries, err := fs.ReadDir(FS(), ".")
	return err == nil && len(entries) > 0
}
