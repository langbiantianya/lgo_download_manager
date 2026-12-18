// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"embed"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 图标资源来自 Lucide（ISC 许可），原样取自 lucide-static v1.89.0，
// 每个文件顶部保留 @license 注释。
//
// 为什么不是 "自造"：mygo 没有跨平台内置图标集——plugins/sfsymbols 只在
// macOS 由系统绘制，其它平台只有虚线方块占位。官方文档给的做法就是用
// Lucide / Heroicons / Tabler / Material Symbols 这类现成 SVG，交给
// ui.Icon 按文字颜色着色。所以这里的角色是"把图标集的资产搬进来"，
// 不是画图标。
//
//go:embed assets/icons/*.svg
var iconFiles embed.FS

// mustIcon 解析一个图标。
//
// 解析只做一次（在包初始化期），ui.MustParseSVG 的代价不进入任何视图函数。
func mustIcon(name string) *ui.SVG {
	data, err := iconFiles.ReadFile("assets/icons/" + name + ".svg")
	if err != nil {
		// 资源随二进制打包：读不到只可能是 embed 指令写错了，属于构建期错误。
		panic("ui: missing icon asset " + name + ": " + err.Error())
	}
	return ui.MustParseSVG(data)
}

var (
	iconPlay     = mustIcon("play")
	iconPause    = mustIcon("pause")
	iconTrash    = mustIcon("trash-2")
	iconInfo     = mustIcon("info")
	iconFolder   = mustIcon("folder")
	iconFile     = mustIcon("file")
	iconDownload = mustIcon("download")
	iconReplay   = mustIcon("rotate-ccw")
	iconPlus     = mustIcon("plus")
	iconSettings = mustIcon("settings")
	iconBack     = mustIcon("arrow-left")
	iconClose    = mustIcon("x")
)

// iconButton 是 ui.Button 的官方"纯图标按钮"写法：
// 空标签 + Children 里放 ui.Icon + 必须给 Label/Tooltip 供辅助技术。
// 这里只是把那四行收成一个助手，没有替换任何原生组件。
func iconButton(icon *ui.SVG, label, tooltip string, onClick func()) ui.Element {
	b := ui.Button("").Label(label).Tooltip(tooltip).OnClick(onClick)
	b.Children(func() {
		ui.Icon(icon).Style(s.Width(16), s.Height(16))
	})
	return b
}
