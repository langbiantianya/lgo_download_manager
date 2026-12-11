// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

// postMain 把 fn 投递到 mygo 的主线程执行。
//
// mygo 的约定(package ui 的文档原话):「Everything in package ui runs on
// the main thread. Change signals from other goroutines through Context.Post
// or mygo's Window.Update.」它的 Signal 内部没有任何同步——Set 就是一次普通
// 的字段赋值——所以从定时器、探测、文件系统、RPC 读循环这类后台 goroutine
// 直接写信号就是数据竞争,`-race` 会抓到,改了很可能崩。
//
// 没有主窗口时(无头测试、窗口已关闭)直接执行:那时没有界面在读这些信号,
// 也没有主循环可以接单,投递只会让回调永远不落地。
func postMain(fn func()) {
	if win := globalWin; win != nil {
		win.Update(fn)
		return
	}
	fn()
}
