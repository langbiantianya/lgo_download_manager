// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"testing"

	"github.com/egoist/mygo/i18n"

	"lgo_download_manager/locales"
)

// setTestLocale 让 mygo i18n 在本次测试里按 tag 出文案。
//
// locales.* 生成函数走 i18n.Say → i18n.Locale(),而 i18n.Locale() 读的是
// 「当前进程显示哪门语言」。正式运行时这个值由 mygo.App(SetLocale) 提供,
// 无头测试里没有 App,所以用官方的 i18n.SetLocaleFunc 注入。
// 传空串表示回到源语言(zh-Hans)。
func setTestLocale(t *testing.T, tag string) {
	t.Helper()
	i18n.SetLocaleFunc(func() string { return tag })
	t.Cleanup(func() { i18n.SetLocaleFunc(nil) })
}

// 保证 locales 生成包在本包的测试里始终被链接:目录被删改会编译期报错,
// 而不是默默回落到空文案。
var _ = locales.MainWindowTitle
