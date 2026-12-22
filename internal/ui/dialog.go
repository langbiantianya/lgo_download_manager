// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"github.com/egoist/mygo"

	"lgo_download_manager/internal/logging"
	"lgo_download_manager/locales"
)

// errorParent 归一化对话框的父窗口。
//
// lgom:// 转发路径没有主窗口可传（parent 为 nil）。mygo 的对话框接受
// nil 父窗口，但那会让对话框脱离主窗口独立摆放；这里优先贴回全局主窗口，
// 主窗口还没建出来时返回 nil，由调用方决定「只记日志、不弹」。
func errorParent(parent *mygo.Window) *mygo.Window {
	if parent != nil {
		return parent
	}
	return globalWin
}

// showErrorDialog 弹出错误对话框；抽成变量便于测试断言「错误是否弹给用户」。
var showErrorDialog = showError

// showError 弹一个错误对话框。
//
// parent 可能为 nil（lgom:// 转发路径），此时退回全局主窗口；实在没有
// 窗口可挂就只记日志——绝不因为「没有窗口」而 panic。
//
// mygo 的 Dialog.Message 会阻塞调用它的 goroutine 直到用户应答，所以
// 这里放到独立 goroutine：调用方（RPC 读循环、事件回调）不能被对话框卡住。
func showError(parent *mygo.Window, cause error) {
	if cause == nil {
		return
	}
	p := errorParent(parent)
	if p == nil {
		logging.Printf("ui: no window to show the error dialog: %v", cause)
		return
	}
	go func() {
		if _, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent:  p,
			Type:    mygo.MessageError,
			Title:   locales.CommonError(),
			Message: cause.Error(),
			Buttons: []string{locales.CommonOk()},
		}); err != nil {
			logging.Printf("ui: show error dialog: %v", err)
		}
	}()
}

// showInfoDialog 弹出信息提示框。抽成变量便于测试替换原生对话框。
var showInfoDialog = showInfo

func showInfo(parent *mygo.Window, title, message string) {
	p := errorParent(parent)
	if p == nil {
		logging.Printf("ui: no window to show the info dialog: %q: %s", title, message)
		return
	}
	go func() {
		if _, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent:  p,
			Type:    mygo.MessageInfo,
			Title:   title,
			Message: message,
			Buttons: []string{locales.CommonOk()},
		}); err != nil {
			logging.Printf("ui: show info dialog: %v", err)
		}
	}()
}

// showConfirmDialog 是弹出确认对话框的入口。
//
// 抽成变量是为了让测试能替换它：确认框由 mygo 交给系统的原生对话框渲染，
// 测试里没必要去驱动那套 UI——替换掉之后可以直接断言「用户确认之前不执行动作」。
var showConfirmDialog = showConfirm

// showConfirm 弹出一个确认对话框，onConfirm 只在用户确认时调用。
//
// 按钮文案不写死：confirmText 由调用方按场景给出（「删除」「恢复」…），
// 取消走 common.cancel，跟着本应用的翻译走。
//
// 没有窗口可挂时不弹对话框、也不执行 onConfirm——「没法问」的时候直接
// 动手比悄悄删掉用户的任务更糟。
// showDeleteChoiceDialog 弹出删除任务的三选一确认框：仅删除任务、同时
// 删除文件、取消。onChoice 的布尔值表示是否同时删除磁盘文件；取消时不调用。
// 抽成变量便于测试替换原生对话框。
var showDeleteChoiceDialog = showDeleteChoice

func showDeleteChoice(parent *mygo.Window, title, message, keepText, deleteText string, onChoice func(deleteFiles bool)) {
	p := errorParent(parent)
	if p == nil {
		logging.Printf("ui: no window to show the delete dialog: %q", title)
		return
	}
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent:        p,
			Type:          mygo.MessageQuestion,
			Title:         title,
			Message:       message,
			Buttons:       []string{keepText, deleteText, locales.CommonCancel()},
			DefaultButton: -1,
			CancelButton:  2,
		})
		if err != nil {
			logging.Printf("ui: show delete dialog: %v", err)
			return
		}
		var deleteFiles bool
		switch res.Button {
		case 0:
			deleteFiles = false
		case 1:
			deleteFiles = true
		default:
			return
		}
		if onChoice != nil {
			postMain(func() { onChoice(deleteFiles) })
		}
	}()
}

func showConfirm(parent *mygo.Window, title, message, confirmText string, onConfirm func()) {
	p := errorParent(parent)
	if p == nil {
		logging.Printf("ui: no window to show the confirm dialog: %q", title)
		return
	}
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent:        p,
			Type:          mygo.MessageQuestion,
			Title:         title,
			Message:       message,
			Buttons:       []string{confirmText, locales.CommonCancel()},
			DefaultButton: -1,
			CancelButton:  1,
		})
		if err != nil {
			logging.Printf("ui: show confirm dialog: %v", err)
			return
		}
		if res.Button == 0 && onConfirm != nil {
			// 对话框阻塞在一个独立 goroutine 上，回来时不在主线程：动作里
			// 通常会写信号、改任务，必须切回主线程再执行。
			postMain(onConfirm)
		}
	}()
}

// showConfirmCancelDialog 与 showConfirmDialog 相同，但会区分用户取消：
// 取消时调用 onCancel（例如把输入框回退到原值）。抽成变量便于测试替换。
var showConfirmCancelDialog = showConfirmCancel

func showConfirmCancel(parent *mygo.Window, title, message, confirmText string, onConfirm, onCancel func()) {
	p := errorParent(parent)
	if p == nil {
		logging.Printf("ui: no window to show the confirm dialog: %q", title)
		// 没法问的时候按取消处理：调用方通常要把未确认的输入改回去。
		if onCancel != nil {
			onCancel()
		}
		return
	}
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent:        p,
			Type:          mygo.MessageQuestion,
			Title:         title,
			Message:       message,
			Buttons:       []string{confirmText, locales.CommonCancel()},
			DefaultButton: -1,
			CancelButton:  1,
		})
		if err != nil {
			logging.Printf("ui: show confirm dialog: %v", err)
			if onCancel != nil {
				postMain(onCancel)
			}
			return
		}
		if res.Button == 0 {
			if onConfirm != nil {
				postMain(onConfirm)
			}
			return
		}
		if onCancel != nil {
			postMain(onCancel)
		}
	}()
}

// showExitConfirmDialog 在仍有活动下载时弹出退出/关闭确认框，并附带
// 「不再提示」复选框。抽成变量便于测试替换原生对话框。
var showExitConfirmDialog = showExitConfirm

func showExitConfirm(parent *mygo.Window, title, message, confirmText string, onConfirm func(dontAsk bool)) {
	p := errorParent(parent)
	if p == nil {
		logging.Printf("ui: no window to show the exit confirm dialog: %q", title)
		return
	}
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent:             p,
			Type:               mygo.MessageQuestion,
			Title:              title,
			Message:            message,
			Buttons:            []string{confirmText, locales.CommonCancel()},
			DefaultButton:      -1,
			CancelButton:       1,
			DestructiveButtons: []int{0},
			CheckboxLabel:      locales.ExitConfirmDontAsk(),
		})
		if err != nil {
			logging.Printf("ui: show exit confirm dialog: %v", err)
			return
		}
		if res.Button == 0 && onConfirm != nil {
			postMain(func() { onConfirm(res.CheckboxChecked) })
		}
	}()
}
