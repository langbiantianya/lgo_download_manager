// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件已从 Fyne 迁移到 mygo。
//
// 删除的部分：
//   - TestShowErrorWithMainWindowDoesNotPanic 原样保留会变成「有窗口时真的
//     弹对话框」：mygo.Dialog.Message 要等 App 就绪并由原生后端渲染，单元
//     测试里没有可用的后端，调用会落到后台 goroutine 里失败。这条改为只
//     断言「没有窗口可挂」时不 panic、不执行回调，也就是 lgom:// 转发路径
//     曾经带走整个 UI 进程的那条崩溃路径。
//   - fyne.Window 相关的类型断言与 test.NewWindow：parent 现在是
//     *mygo.Window，纯逻辑用例用零值占位即可（不调用任何窗口方法）。
//
// 保留的行为意图：错误/确认对话框的父窗口归一化（显式 > 全局主窗口 >
// 无），以及「没有窗口就不弹、也不执行动作」。

package ui

import (
	"errors"
	"testing"

	"github.com/egoist/mygo"
)

// TestErrorParentPrefersExplicitWindow 校验错误对话框的宿主窗口选取：
// 显式传入的窗口优先，其次是全局主窗口，最后才是「没有」。
//
// lgom:// 转发路径（ShowAddTaskDialogForURL）没有主窗口可传，传进来的是
// nil——mygo 的对话框接受 nil 父窗口，但那会让对话框脱离主窗口独立摆放，
// 所以这里贴回全局主窗口；都没有时返回 nil，由调用方决定「只记日志」。
func TestErrorParentPrefersExplicitWindow(t *testing.T) {
	old := globalWin
	t.Cleanup(func() { globalWin = old })

	explicit := new(mygo.Window)
	main := new(mygo.Window)

	// 显式传入的窗口优先，哪怕全局主窗口也在。
	globalWin = main
	if got := errorParent(explicit); got != explicit {
		t.Errorf("errorParent(explicit) = %p, want 显式传入的窗口 %p", got, explicit)
	}

	// 没有显式窗口时退回全局主窗口。
	if got := errorParent(nil); got != main {
		t.Errorf("errorParent(nil) = %p, want 全局主窗口 %p", got, main)
	}

	// 两者都没有：返回 nil，不 panic。
	globalWin = nil
	if got := errorParent(nil); got != nil {
		t.Errorf("errorParent(nil) = %p, want nil", got)
	}
}

// TestShowErrorWithoutParentDoesNotPanic 校验「没有窗口可挂」时弹错误
// 不会 panic——这是 lgom:// 转发路径曾经把整个 UI 进程带走的崩溃点。
func TestShowErrorWithoutParentDoesNotPanic(t *testing.T) {
	old := globalWin
	t.Cleanup(func() { globalWin = old })
	globalWin = nil

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("showError without any window panicked: %v", r)
		}
	}()
	showError(nil, errors.New("boom"))
	// 没有错误可报时同样什么都不做。
	showError(nil, nil)
}

// TestShowErrorWithNilCauseDoesNothing 校验 cause 为 nil 时提前返回：
// 不选父窗口、不弹框——错误对话框不该为「没有错误」占用一次渲染。
func TestShowErrorWithNilCauseDoesNothing(t *testing.T) {
	old := globalWin
	t.Cleanup(func() { globalWin = old })
	// 故意留一个占位父窗口：若实现没有提前返回，就会去弹对话框。
	globalWin = new(mygo.Window)

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("showError with a nil cause panicked: %v", r)
		}
	}()
	showError(globalWin, nil)
}

// TestShowConfirmWithoutWindowSkipsCallback 校验没有窗口可挂时确认对话框
// 既不 panic 也不执行 onConfirm——「没法问」的时候直接动手比悄悄删掉
// 用户的任务更糟。
func TestShowConfirmWithoutWindowSkipsCallback(t *testing.T) {
	old := globalWin
	t.Cleanup(func() { globalWin = old })
	globalWin = nil

	called := false
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("showConfirm without any window panicked: %v", r)
		}
	}()
	showConfirm(nil, "删除任务", "确定删除？", "删除", func() { called = true })
	if called {
		t.Error("onConfirm 在没有对话框可弹的情况下被执行了")
	}
}
