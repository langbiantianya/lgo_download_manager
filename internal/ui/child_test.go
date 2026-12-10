// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

// 本文件仅测试用：允许 import store/scheduler/appservice 来构造真实业务侧，
// 生产代码不得引入。

import (
	"testing"

	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/store"

	"lgo_download_manager/locales"
)

// TestRunChildAppliesHandshakeLanguage 回归测试：握手拿到的权威语言必须
// 在构造主窗口之前交给应用显示的语言（mygo 的 i18n）。
//
// 权威语言随 get_settings 的设置快照一起回来：业务侧只推一次初始快照，
// 读循环随后阻塞在下一轮 Recv 上。不在构造主窗口之前落一次，界面就会一直
// 用默认语言渲染。这里用真实传输（握手 → appservice 的 get_settings）复现
// 同一条路径，只把 mygo.App.SetLocale 换成记录器——无头测试里没有可运行的
// mygo 事件循环。
func TestRunChildAppliesHandshakeLanguage(t *testing.T) {
	prev := setAppLocale
	var applied []string
	setAppLocale = func(tag string) { applied = append(applied, tag) }
	t.Cleanup(func() { setAppLocale = prev })

	for _, transport := range testTransports {
		t.Run(transport, func(t *testing.T) {
			st := openTestStore(t)
			if err := st.SaveSettings(store.Settings{Language: "en"}); err != nil {
				t.Fatalf("SaveSettings: %v", err)
			}
			env := startTestService(t, st, transport)

			applied = nil
			applyHandshakeLanguage(env.client)
			if len(applied) != 1 || applied[0] != "en" {
				t.Fatalf("握手语言未交给应用：%v，want [en]", applied)
			}
			// 该语言在 catalog 里有独立译文，locales.* 才会真正换一套文案。
			if locales.In("en").MainToolbarNew() == locales.MainToolbarNew() {
				t.Fatal("en 的译文与源语言相同，语言切换不会生效")
			}
		})
	}
}

// 编译期断言：测试替身必须满足 UI 依赖的接口。
var _ rpc.Client = nopClient{}
