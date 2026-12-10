// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件已从 Fyne 迁移到 mygo。
//
// 删除的部分：
//   - 「窗口数量 +1 / 回到基数」的断言（fyne.CurrentApp().Driver().AllWindows()）：
//     mygo 的窗口必须由 mygo.NewWindow 在 App 就绪后创建，单元测试里没有
//     可用的无头窗口后端，无法开真窗口，也就没法数窗口。
//   - 直接调用 showChunkDetails/showBTDetails 断言「返回 nil 表示复用」的断言：
//     同样要先建窗口。
//   - 「已登记 ⇒ focusExistingDetails 返回 true」这一段：该分支会调用
//     Show/Focus，在 App 未运行时 onMain 会一直等主线程，测试没法无窗口地
//     走通。这里退到它的前置条件——登记表的键与值（「详情」是否复用只由
//     这张表决定），并保留未登记时为 false 的分支。
//   - 「关闭窗口时自动摘除登记」的断言：摘除挂在 Window.OnClosed 上，而不
//     开真窗口就无法触发该回调；没有等价的对外行为可驱动，故删掉。
//
// 保留的行为意图：每个任务各自登记一个详情窗口、互不影响；同一任务重复
// 登记时以最后一次为准。窗口对象用零值 *mygo.Window 占位——这里只用到
// OnClosed 的登记（不会碰原生后端）。

package ui

import (
	"testing"

	"github.com/egoist/mygo"
)

// detailsWindowOf 取出某任务登记着的详情窗口。
func detailsWindowOf(taskID string) *mygo.Window {
	detailsWindows.mu.Lock()
	defer detailsWindows.mu.Unlock()
	return detailsWindows.m[taskID]
}

// clearDetailsWindow 清理某任务可能残留的登记（前一个用例没收尾时也不
// 至于让后面的用例误判成「窗口已存在」）。
func clearDetailsWindow(t *testing.T, taskID string) {
	t.Helper()
	detailsWindows.mu.Lock()
	delete(detailsWindows.m, taskID)
	detailsWindows.mu.Unlock()
}

// TestFocusExistingDetailsFalseWhenUnregistered 校验没有登记时「详情」
// 不得被当成已开窗口：focusExistingDetails 返回 false，调用方才会新建。
//
// 这是唯一能在无窗口环境里走通的分支（有登记时会 Show/Focus）。
func TestFocusExistingDetailsFalseWhenUnregistered(t *testing.T) {
	clearDetailsWindow(t, "http-absent")

	if focusExistingDetails("http-absent") {
		t.Fatal("未登记的任务被当成了已打开的详情窗口")
	}
	if detailsWindowOf("http-absent") != nil {
		t.Error("focusExistingDetails 不应写入登记表")
	}
}

// TestDetailsWindowPerTaskIsIndependent 校验限制是「每个任务一个」而不是
// 「全局只能开一个」：不同任务各自登记自己的窗口，互不覆盖。
func TestDetailsWindowPerTaskIsIndependent(t *testing.T) {
	clearDetailsWindow(t, "http-singleton")
	clearDetailsWindow(t, "http-other")
	t.Cleanup(func() {
		clearDetailsWindow(t, "http-singleton")
		clearDetailsWindow(t, "http-other")
	})

	first := new(mygo.Window)
	other := new(mygo.Window)
	registerDetailsWindow("http-singleton", first, nil)
	registerDetailsWindow("http-other", other, nil)

	if got := detailsWindowOf("http-singleton"); got != first {
		t.Errorf("http-singleton 登记的窗口 = %p, want %p", got, first)
	}
	if got := detailsWindowOf("http-other"); got != other {
		t.Errorf("http-other 登记的窗口 = %p, want %p", got, other)
	}

	// 一个任务在表里，不影响另一个任务的「是否已开」判断。
	clearDetailsWindow(t, "http-other")
	if detailsWindowOf("http-other") != nil {
		t.Fatal("http-other 的登记没有被摘掉")
	}
	if detailsWindowOf("http-singleton") != first {
		t.Error("摘掉 http-other 时误删了 http-singleton 的登记")
	}
}

// TestRegisterDetailsWindowReplacesEntry 校验同一任务重复登记时以最后一次
// 为准：登记表里一个任务只留一个可复用的窗口。
func TestRegisterDetailsWindowReplacesEntry(t *testing.T) {
	clearDetailsWindow(t, "bt-registered")
	t.Cleanup(func() { clearDetailsWindow(t, "bt-registered") })

	first := new(mygo.Window)
	registerDetailsWindow("bt-registered", first, nil)
	second := new(mygo.Window)
	registerDetailsWindow("bt-registered", second, nil)

	if got := detailsWindowOf("bt-registered"); got != second {
		t.Errorf("重复登记后保留的窗口 = %p, want 最后一次的 %p", got, second)
	}
}
