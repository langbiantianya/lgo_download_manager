// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"context"
	"os"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/rpc"

	"lgo_download_manager/locales"
)

// applyHandshakeLanguage 把握手时拿到的权威语言同步到本进程显示的
// 语言（mygo 的 i18n）。
//
// 权威语言随 get_settings 的设置快照一起回来：运行时切语言由「设置 →
// 语言」在本进程先行切换，冷启动/重启后的语言只能靠这份快照，所以它
// 必须在主窗口构建之前生效。
//
// setAppLocale 是 mygo.App.SetLocale 的间接层：无头测试里没有可运行的
// mygo 事件循环，替换它才能观察到握手语言确实被交给了应用。
var setAppLocale = mygo.App.SetLocale

func applyHandshakeLanguage(c rpc.Client) {
	setAppLocale(c.Settings().Language)
}

// RunChild 是 UI 子进程角色的入口：
//  1. 读取启动环境变量（rpc.EnvUIChild/EnvUIListen/EnvUIToken/EnvUITransport）。
//  2. 用 rpc.DialResilient 按会话协议连上托盘主进程：握手（get_settings）与
//     消息流都在客户端内部完成，返回时就已经可用。
//  3. 启动 mygo app，在 WhenReady 里创建主窗口。
//  4. App.Run() 阻塞；窗口关闭（LightMode）或收到业务侧 close 控制消息时
//     退出。退出后操作系统回收整个进程内存，托盘与引擎不受影响。
//
// 仅在托盘主进程以正确环境变量拉起时调用；直接运行会因缺少环境变量而退出。
func RunChild() int {
	if os.Getenv(rpc.EnvUIChild) != "1" {
		logging.Println("ui.RunChild: not a UI child process (missing env); exiting")
		return 2
	}
	listen := strings.TrimSpace(os.Getenv(rpc.EnvUIListen))
	tok := strings.TrimSpace(os.Getenv(rpc.EnvUIToken))
	transport := strings.TrimSpace(os.Getenv(rpc.EnvUITransport))
	if listen == "" || tok == "" {
		logging.Println("ui.RunChild: missing listen/token env; exiting")
		return 2
	}

	// ctx 贯穿整个会话：握手的往返调用与读循环都挂在它上面。这里没有
	// 可用的取消源——UI 进程退出时由 Close 收尾。
	//
	// DialResilient 提供事件流断开后的自动重连与重连后的状态重拉。托盘主进程
	// 每个会话只启动一种协议服务，协议由 LDM_UI_TRANSPORT 指定；不存在协议
	// 兜底与运行中切换。
	c, err := rpc.DialResilient(context.Background(), listen, tok, transport)
	if err != nil {
		logging.Printf("ui.RunChild: dial failed: %v", err)
		return 1
	}

	// 必须在构造主窗口之前把权威语言落一次，否则首帧会用默认语言渲染；
	// 运行期的语言变更走 onLanguage 回调。
	applyHandshakeLanguage(c)

	m := NewMainWindow(c)

	// 控制消息的回调跑在 rpc.Client 的读循环里，不在主线程上。mygo 的约定是
	// package ui 的一切（视图、信号、Context）只在主线程访问，后台 goroutine
	// 直接写信号就是数据竞争，所以每个回调都先经 WhenReady 投递过去——应用
	// 已就绪时它就是"投递到主线程执行"。
	onMain := func(fn func()) { mygo.App.WhenReady(fn) }
	c.SetOnShow(func() {
		onMain(m.ShowFromTray)
	})
	// 业务侧收到 lgom:// 转发后 → 显示主窗口并弹出「新建下载任务」对话框。
	c.SetOnShowAddTask(func(p api.ShowAddTaskParams) {
		onMain(func() {
			m.ShowFromTray()
			ShowAddTaskDialogForURL(c, p)
		})
	})
	// 托盘「设置」→ 显示主窗口并切到设置页。
	c.SetOnShowSettings(func() {
		onMain(m.ShowSettingsFromTray)
	})
	// 语言变更：业务进程推 MessageKindLanguage 后重译当前界面的信号。
	c.SetOnLanguage(func() {
		onMain(m.applyLanguage)
	})
	// 业务侧退出 / 连接断开 → 结束 UI 进程。Quit 自己会投递到主线程。
	c.SetOnClose(func() {
		m.quitting.Store(true)
		quitUIApp()
	})
	// 连接重建（重连成功）后重拉一次状态：断线期间的事件都丢了。
	c.SetOnResync(func() {
		onMain(m.resync)
	})

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     locales.MainWindowTitle(),
			Width:     1000,
			Height:    640,
			MinWidth:  760,
			MinHeight: 480,
			Content:   ui.View(m.view),
		})
		m.attach(win)
		win.Show()
	})

	err = mygo.App.Run()

	// 事件循环已退出：停掉周期性的后台任务（磁盘空间刷新）并取消订阅。
	m.Close()
	_ = c.Close()
	if err != nil {
		logging.Printf("ui.RunChild: app run failed: %v", err)
		return 1
	}
	return 0
}
