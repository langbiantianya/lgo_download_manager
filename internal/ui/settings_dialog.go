// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/autostart"
	"lgo_download_manager/internal/diskstat"
	"lgo_download_manager/internal/ilocale"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/rpc"
)

const mib = int64(1 << 20)

// 设置项的取值上限。超出上限的输入一律不采纳(保留上一个有效值):
// 手滑填进来的数字(线程数 100000、分块 100000 MiB)没有实际意义,
// 却能把引擎压垮。
const (
	maxThreads      = 64
	maxChunkMiB     = 1024
	maxConcurrent   = 64
	maxBTConcurrent = 64
	maxBTSeeding    = 64
	maxBTPeers      = 1000
	maxDownloadKiB  = 10 * 1024 * 1024
)

// GlobalSettings 是 UI 侧持有的设置镜像，供“新建任务”预填、状态栏
// 磁盘空间、任务排序等即时读取。权威设置在业务进程（appservice 持有的
// store.Settings 快照），UI 通过 svc.SaveSettings 持久化，业务进程负责
// 应用代理配置。每次修改镜像后都同步保存，因此两者保持一致。
var GlobalSettings api.Settings

// settingsPersist 把 GlobalSettings 写回 svc,触发刷新回调。可选的
// suppressPersist 在重建设置页期间返回 true,会让 persist 提前返回,
// 防止切语言后的 OnChanged 链把 SaveSettings 反复推回业务侧造成
// 无限循环。svc/onChange/suppressPersist 任一为 nil 时对应分支跳过,
// 老调用方可以继续用 nil 调用。
func settingsPersist(svc rpc.Client, onChange func(), suppressPersist func() bool) {
	// applyLanguage 重建设置页期间,widget 重建(SetSelected/SetText)
	// 会触发 OnChanged 并再次写回 SaveSettings——这会让业务侧 dispatch
	// 再次推送 language 控制消息,UI 又收到一条「切语言」,再次重建,无限循环。
	// suppressPersist 在重建窗口内返回 true,这里 short-circuit。
	if suppressPersist != nil && suppressPersist() {
		return
	}
	if svc == nil {
		return
	}
	if err := svc.SaveSettings(GlobalSettings); err != nil {
		logging.Printf("ui: save settings: %v", err)
	}
	if onChange != nil {
		onChange()
	}
}

// newSaveDirEntry 构造「设置 → 下载 → 保存位置」的输入框。
//
// 空目录会被拒绝并把文本弹回上一个有效值:目录为空会让 settings.Load
// 拿不到可用的落盘位置(旧版本还会把整份设置重置成默认值),所以这里
// 不接受空输入,只把用户改坏的这一次编辑挡在门外。
//
// last 记录最近一次被接受的目录值;restoring 用于抑制 SetText 触发的
// 那一次回调(Fyne 的 Entry.SetText 会同步调用 OnChanged)。
func newSaveDirEntry(persist func()) *widget.Entry {
	entry := widget.NewEntry()
	entry.SetText(GlobalSettings.DefaultSaveDir)
	last := GlobalSettings.DefaultSaveDir
	restoring := false
	entry.OnChanged = func(s string) {
		if restoring {
			// 这是弹回旧值时 SetText 触发的回调,忽略即可。
			restoring = false
			return
		}
		if strings.TrimSpace(s) == "" {
			// 空目录无效:弹回上一个有效值。
			if last != "" {
				restoring = true
				entry.SetText(last)
			}
			return
		}
		last = s
		GlobalSettings.DefaultSaveDir = s
		persist()
	}
	return entry
}

func buildSettingsContent(svc rpc.Client, onChange func(), suppressPersist func() bool) fyne.CanvasObject {
	persist := func() {
		settingsPersist(svc, onChange, suppressPersist)
	}
	dirEntry := newSaveDirEntry(persist)

	threadsEntry := widget.NewEntry()
	threadsEntry.SetText(fmt.Sprintf("%d", GlobalSettings.DefaultThreads))
	threadsEntry.OnChanged = func(s string) {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n > 0 && n <= maxThreads {
			GlobalSettings.DefaultThreads = n
			persist()
		}
	}

	// 分块大小以 MiB 形式显示（十进制整数，例如“4”）。右侧静态的
	// “MB”标签仅为装饰——在传给引擎前，该值始终乘以 1<<20。
	chunkSizeEntry := widget.NewEntry()
	chunkSizeEntry.SetText(fmt.Sprintf("%d", GlobalSettings.MinChunkSize/mib))
	chunkSizeEntry.OnChanged = func(s string) {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n > 0 && n <= maxChunkMiB {
			GlobalSettings.MinChunkSize = int64(n) * mib
			persist()
		}
	}
	chunkSizeRow := container.NewBorder(nil, nil, nil, widget.NewLabel(ilocale.T("settings.label.minChunkUnit")), chunkSizeEntry)

	uaEntry := widget.NewEntry()
	uaEntry.SetText(GlobalSettings.UserAgent)
	uaEntry.SetPlaceHolder(ilocale.T("settings.ua.placeholder"))
	uaEntry.OnChanged = func(s string) {
		GlobalSettings.UserAgent = s
		persist()
	}

	cookiesEntry := widget.NewEntry()
	cookiesEntry.SetText(GlobalSettings.Cookies)
	cookiesEntry.SetPlaceHolder(ilocale.T("settings.cookies.placeholder"))
	cookiesEntry.OnChanged = func(s string) {
		GlobalSettings.Cookies = s
		persist()
	}

	// 同时下载任务数上限。空值/非正数会被 settings.Load 套用默认值;
	// 这里仍接受用户输入并在持久化前做基本校验(正整数),
	// 以免 store 收到 0/负数(EffectiveMaxConcurrent 会兜底但 UX 不直观)。
	maxConcEntry := widget.NewEntry()
	maxConcEntry.SetText(fmt.Sprintf("%d", effectiveMaxConcurrent(GlobalSettings)))
	maxConcEntry.OnChanged = func(s string) {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n > 0 && n <= maxConcurrent {
			GlobalSettings.MaxConcurrent = n
			persist()
		}
	}

	httpLimitEntry := widget.NewEntry()
	httpLimitEntry.SetText(fmt.Sprintf("%d", GlobalSettings.DownloadLimitKiB))
	httpLimitEntry.SetPlaceHolder(ilocale.T("settings.downloadLimit.placeholder"))
	httpLimitEntry.OnChanged = func(s string) {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n >= 0 && n <= maxDownloadKiB {
			GlobalSettings.DownloadLimitKiB = n
			persist()
		}
	}
	httpLimitRow := container.NewBorder(nil, nil, nil,
		widget.NewLabel(ilocale.T("settings.downloadLimitUnit")), httpLimitEntry)

	// 代理相关控件
	proxyURLEntry := widget.NewEntry()
	proxyURLEntry.SetText(GlobalSettings.ProxyURL)
	proxyURLEntry.SetPlaceHolder(ilocale.T("settings.proxyURL.placeholder"))
	proxyURLEntry.OnChanged = func(s string) {
		GlobalSettings.ProxyURL = strings.TrimSpace(s)
		persist()
	}

	proxyBypassEntry := widget.NewEntry()
	proxyBypassEntry.SetText(GlobalSettings.ProxyBypass)
	proxyBypassEntry.SetPlaceHolder(ilocale.T("settings.proxyBypass.placeholder"))
	proxyBypassEntry.OnChanged = func(s string) {
		GlobalSettings.ProxyBypass = strings.TrimSpace(s)
		persist()
	}
	pacURLEntry := widget.NewEntry()
	pacURLEntry.SetText(GlobalSettings.ProxyAutoConfigURL)
	pacURLEntry.SetPlaceHolder(ilocale.T("settings.proxyPAC.placeholder"))
	pacURLEntry.OnChanged = func(s string) {
		GlobalSettings.ProxyAutoConfigURL = strings.TrimSpace(s)
		persist()
	}

	// 代理模式与排序选项的「显示标签」来自翻译;底层 enum 值不变。
	// 切换语言时 buildSettingsContent 会被重建(从 buildSettingsContent
	// 调用入口 → showSettingsPage),label ↔ enum 的双向映射每次重建
	// 时重新生成。
	proxyModeOpts := make([]string, 0, 3)
	labelToProxyMode := map[string]api.ProxyMode{}
	for _, m := range []api.ProxyMode{api.ProxyModeSystem, api.ProxyModeDisabled, api.ProxyModeManual} {
		lbl := proxyModeLabel(m)
		proxyModeOpts = append(proxyModeOpts, lbl)
		labelToProxyMode[lbl] = m
	}

	// 切换模式时仅控制代理地址/绕过列表的可见性。地址本身始终保留，
	// 这样用户在 Manual↔System 之间来回切换不会丢失已填写的 URL。
	// 代理缓存失效在业务进程保存设置时处理（settings.Save）。
	proxyModeSelect := widget.NewSelect(proxyModeOpts, func(s string) {
		mode, ok := labelToProxyMode[s]
		if !ok {
			return
		}
		GlobalSettings.ProxyMode = mode
		manual := mode == api.ProxyModeManual
		system := mode == api.ProxyModeSystem
		if manual {
			proxyURLEntry.Show()
			proxyBypassEntry.Show()
		} else {
			proxyURLEntry.Hide()
			proxyBypassEntry.Hide()
		}
		if system {
			pacURLEntry.Show()
		} else {
			pacURLEntry.Hide()
		}
		persist()
	})
	// 契约层的 ProxyMode 是字符串枚举：零值是 ""，等同于「未设置」。
	// 未设置时按 system 处理，与 store.Settings 把零值 iota 解释成
	// ProxyModeSystem 的历史语义一致；这里绝不能写成反向判定。
	initialMode := GlobalSettings.ProxyMode
	if initialMode == "" {
		initialMode = api.ProxyModeSystem
	}
	proxyModeSelect.SetSelected(proxyModeLabel(initialMode))
	if initialMode != api.ProxyModeManual {
		proxyURLEntry.Hide()
		proxyBypassEntry.Hide()
	}
	if initialMode != api.ProxyModeSystem {
		pacURLEntry.Hide()
	}

	ftpPassive := widget.NewCheck(ilocale.T("settings.ftp.pasv"), func(checked bool) {
		GlobalSettings.FTPPassive = checked
		persist()
	})
	ftpPassive.SetChecked(GlobalSettings.FTPPassive)

	prealloc := widget.NewCheck(ilocale.T("settings.prealloc.desc"), func(checked bool) {
		GlobalSettings.Prealloc = checked
		persist()
	})
	prealloc.SetChecked(GlobalSettings.Prealloc)

	// ---- BitTorrent ----
	//
	// 这一组设置由 scheduler 映射成 bittorrent.Config:限速即刻生效,
	// 端口/DHT/PEX 等客户端构造期参数在 BT 客户端可安全重建时生效
	// (没有 BT 任务在跑时立即重建,否则等最后一个任务结束)。

	// 监听端口:首次运行由 settings.Load 选择并持久化;0 表示交给系统
	// 随机分配,其余按有效端口范围 1..65535 校验。
	//
	// 端口占用检查:被别的程序占着时 BT 客户端起不来,而这个故障在启动
	// 之前完全看不出来。检查放在后台线程(监听端口是阻塞操作),结果回到
	// UI 线程再更新提示行。
	btPortHint := widget.NewLabel("")
	btPortHint.TextStyle.Italic = true
	btPortHint.Wrapping = fyne.TextWrapWord
	btPortHint.Hide()
	checkBTPort := func(port int) {
		go func() {
			busy := portBusy(port)
			fyne.Do(func() {
				if GlobalSettings.BTPort != port {
					// 用户又改了端口,这次的结果作废。
					return
				}
				if busy {
					btPortHint.SetText(ilocale.TF("settings.btPort.busy",
						fmt.Sprintf("端口 %d 已被占用,BT 客户端可能无法启动", port),
						map[string]any{"Port": port}))
					btPortHint.Show()
				} else {
					btPortHint.SetText("")
					btPortHint.Hide()
				}
			})
		}()
	}

	btPortEntry := widget.NewEntry()
	btPortEntry.SetText(fmt.Sprintf("%d", GlobalSettings.BTPort))
	btPortEntry.SetPlaceHolder(ilocale.T("settings.btPort.placeholder"))
	btPortEntry.OnChanged = func(s string) {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n < 0 || n > 65535 {
			return
		}
		GlobalSettings.BTPort = n
		persist()
		checkBTPort(n)
	}

	// BT 任务专用的同时下载上限,独立于“通用/下载”页里的全局并发数。
	btMaxConcurrentEntry := widget.NewEntry()
	btMaxConcurrentEntry.SetText(fmt.Sprintf("%d", effectiveBTMaxConcurrent(GlobalSettings)))
	btMaxConcurrentEntry.SetPlaceHolder(ilocale.T("settings.btMaxConcurrent.placeholder"))
	btMaxConcurrentEntry.OnChanged = func(s string) {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n > 0 && n <= maxBTConcurrent {
			GlobalSettings.BTMaxConcurrent = n
			persist()
		}
	}

	// 全局限速(KiB/s,0 = 不限速)。
	btDownEntry := widget.NewEntry()
	btDownEntry.SetText(fmt.Sprintf("%d", GlobalSettings.BTDownloadLimitKiB))
	btDownEntry.SetPlaceHolder(ilocale.T("settings.btLimit.placeholder"))
	btDownEntry.OnChanged = func(s string) {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n >= 0 {
			GlobalSettings.BTDownloadLimitKiB = n
			persist()
		}
	}
	btUpEntry := widget.NewEntry()
	btUpEntry.SetText(fmt.Sprintf("%d", GlobalSettings.BTUploadLimitKiB))
	btUpEntry.SetPlaceHolder(ilocale.T("settings.btLimit.placeholder"))
	btUpEntry.OnChanged = func(s string) {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n >= 0 {
			GlobalSettings.BTUploadLimitKiB = n
			persist()
		}
	}
	btRateUnit := widget.NewLabel(ilocale.T("settings.btLimitUnit"))
	btDownRow := container.NewBorder(nil, nil, nil, btRateUnit, btDownEntry)
	btUpRow := container.NewBorder(nil, nil, nil, btRateUnit, btUpEntry)

	// 每个种子的最大连接数(留空/0 表示使用默认值)。
	btPeersEntry := widget.NewEntry()
	btPeersEntry.SetText(fmt.Sprintf("%d", effectiveBTMaxPeers(GlobalSettings)))
	btPeersEntry.SetPlaceHolder(ilocale.T("settings.btPeers.placeholder"))
	btPeersEntry.OnChanged = func(s string) {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n > 0 && n <= maxBTPeers {
			GlobalSettings.BTMaxPeers = n
			persist()
		}
	}

	btDHT := widget.NewCheck(ilocale.T("settings.btDHT.desc"), func(checked bool) {
		GlobalSettings.BTDHT = checked
		persist()
	})
	btDHT.SetChecked(GlobalSettings.BTDHT)

	btPEX := widget.NewCheck(ilocale.T("settings.btPEX.desc"), func(checked bool) {
		GlobalSettings.BTPEX = checked
		persist()
	})
	btPEX.SetChecked(GlobalSettings.BTPEX)

	// 分享率:上传量达到下载量的该倍数后停止做种;0 表示不做种。
	btSeedingEntry := widget.NewEntry()
	btSeedingEntry.SetText(formatSeedRatio(GlobalSettings.BTSeedRatio))
	btSeedingEntry.SetPlaceHolder(ilocale.T("settings.btSeeding.placeholder"))
	btSeedingEntry.OnChanged = func(s string) {
		if n, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && n >= 0 {
			GlobalSettings.BTSeedRatio = n
			persist()
		}
	}
	btMaxSeedingEntry := widget.NewEntry()
	btMaxSeedingEntry.SetText(fmt.Sprintf("%d", effectiveBTMaxSeeding(GlobalSettings)))
	btMaxSeedingEntry.SetPlaceHolder(ilocale.T("settings.btMaxSeeding.placeholder"))
	btMaxSeedingEntry.OnChanged = func(s string) {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n > 0 && n <= maxBTSeeding {
			GlobalSettings.BTMaxSeeding = n
			persist()
		}
	}

	// 附加 tracker 往往是多条(list 很方便粘贴),用多行输入框并留出
	// 三行可见高度。
	btTrackersEntry := widget.NewMultiLineEntry()
	btTrackersEntry.SetMinRowsVisible(3)
	btTrackersEntry.SetText(GlobalSettings.BTTrackers)
	btTrackersEntry.SetPlaceHolder(ilocale.T("settings.btTrackers.placeholder"))
	btTrackersEntry.OnChanged = func(s string) {
		GlobalSettings.BTTrackers = s
		persist()
	}

	browseBtn := widget.NewButton(ilocale.T("settings.browse"), func() {
		dialog.ShowFolderOpen(func(uri fyne.ListableURI, err error) {
			if err != nil || uri == nil {
				return
			}
			dirEntry.SetText(uri.Path())
		}, globalWin)
	})

	// 任务列表排序方式（单选下拉框）
	sortOpts := make([]string, 0, 4)
	labelToSort := map[string]api.TaskSort{}
	for _, s := range api.AllTaskSorts() {
		lbl := sortLabel(s)
		sortOpts = append(sortOpts, lbl)
		labelToSort[lbl] = s
	}
	sortSelect := widget.NewSelect(sortOpts, func(s string) {
		if sort, ok := labelToSort[s]; ok {
			GlobalSettings.TaskSort = sort
			persist()
		}
	})
	sortSelect.SetSelected(sortLabel(GlobalSettings.TaskSort))

	lightModeCheck := widget.NewCheck(ilocale.T("settings.lightMode.desc"), func(checked bool) {
		GlobalSettings.LightMode = checked
		persist()
	})
	lightModeCheck.SetChecked(GlobalSettings.LightMode)

	// 开机自启:启用后业务进程会在操作系统登录时以静默方式自启——
	// 不显示主窗口,只保留调度器 + 系统托盘;用户在托盘菜单恢复 UI。
	// UI 提交后由 settings.Save → ApplyAutoStart 在业务侧把
	// 注册表/.desktop/LaunchAgent 调到与开关一致,失败只记日志。
	autoStartCheck := widget.NewCheck(ilocale.T("settings.autoStart.desc"), func(checked bool) {
		GlobalSettings.AutoStart = checked
		persist()
	})

	// 每次打开设置时重新对齐 DB 与 OS 真实状态:
	//   - 用户可能用第三方工具(任务管理器启动标签、GNOME Tweaks、
	//     系统设置)直接改过,DB 没跟上;
	//   - 安装/卸载残留也可能让两者漂移。
	// OS 状态通过 autostart.IsEnabled() 直接读 HKCU Run / XDG autostart /
	// LaunchAgent —— 这是纯 OS 状态查询,不依赖业务进程,UI 子进程
	// 与业务进程读到的结果一致;若与 DB 不一致,以 OS 为准更新镜像并
	// 持久化回去(settings.Save → ApplyAutoStart 顺势确保 OS 也跟着对齐)。
	// 查询/持久化失败只记日志,不阻塞对话框打开。
	if enabled, err := autostart.IsEnabled(); err != nil {
		logging.Printf("ui: query autostart state: %v", err)
	} else if enabled != GlobalSettings.AutoStart {
		GlobalSettings.AutoStart = enabled
		persist()
	}
	autoStartCheck.SetChecked(GlobalSettings.AutoStart)

	// 语言选择:下拉显示「友好显示名」(由 ilocale.T("lang.<tag>") 给出),
	// 选中的就是 BCP-47 tag。语言变更的传播路径:
	//   UI select.OnChanged → ilocale.Set(本进程先行切换)
	//   → 写 GlobalSettings.Language → svc.SaveSettings
	//   → 业务侧 settings.Save → uimgr.SetLanguage → UI 子进程收 language
	//     控制消息 → applyLanguage(本文件 → settingsDialog 整体重建)
	//   → 重译所有 widget。
	langSelect := buildLanguageSelect(persist)

	// 设置项按用途分页,避免所有配置堆在同一条长表单里。
	// 每个页签内部仍用 Form,保持标签与输入控件对齐;页签标题在
	// 切换语言后由 showSettingsPage 重建本页时重新翻译。
	generalForm := widget.NewForm(
		widget.NewFormItem(ilocale.T("settings.label.language"), langSelect),
		widget.NewFormItem(ilocale.T("settings.label.rpcTransport"), buildRPCTransportSelect(svc, persist)),
		widget.NewFormItem(ilocale.T("settings.label.autoStart"), autoStartCheck),
		widget.NewFormItem(ilocale.T("settings.label.lightMode"), lightModeCheck),
		widget.NewFormItem(ilocale.T("settings.label.sort"), sortSelect),
	)
	downloadForm := widget.NewForm(
		widget.NewFormItem(ilocale.T("settings.label.saveDir"), container.NewBorder(nil, nil, nil, browseBtn, dirEntry)),
		widget.NewFormItem(ilocale.T("settings.label.threads"), threadsEntry),
		widget.NewFormItem(ilocale.T("settings.label.maxConcurrent"), maxConcEntry),
		widget.NewFormItem(ilocale.T("settings.label.downloadLimit"), httpLimitRow),
		widget.NewFormItem(ilocale.T("settings.label.minChunk"), chunkSizeRow),
		widget.NewFormItem(ilocale.T("settings.label.ftp"), ftpPassive),
		widget.NewFormItem(ilocale.T("settings.label.prealloc"), prealloc),
	)
	networkForm := widget.NewForm(
		widget.NewFormItem(ilocale.T("settings.label.ua"), uaEntry),
		widget.NewFormItem(ilocale.T("settings.label.cookies"), cookiesEntry),
		widget.NewFormItem(ilocale.T("settings.label.proxyMode"), proxyModeSelect),
		widget.NewFormItem(ilocale.T("settings.label.proxyPAC"), pacURLEntry),
		widget.NewFormItem(ilocale.T("settings.label.proxyURL"), proxyURLEntry),
		widget.NewFormItem(ilocale.T("settings.label.proxyBypass"), proxyBypassEntry),
	)
	bittorrentForm := widget.NewForm(
		widget.NewFormItem(ilocale.T("settings.label.btPort"), container.NewVBox(btPortEntry, btPortHint)),
		widget.NewFormItem(ilocale.T("settings.label.btMaxConcurrent"), btMaxConcurrentEntry),
		widget.NewFormItem(ilocale.T("settings.label.btMaxSeeding"), btMaxSeedingEntry),
		widget.NewFormItem(ilocale.T("settings.label.btDownloadLimit"), btDownRow),
		widget.NewFormItem(ilocale.T("settings.label.btUploadLimit"), btUpRow),
		widget.NewFormItem(ilocale.T("settings.label.btPeers"), btPeersEntry),
		widget.NewFormItem(ilocale.T("settings.label.btDHT"), btDHT),
		widget.NewFormItem(ilocale.T("settings.label.btPEX"), btPEX),
		widget.NewFormItem(ilocale.T("settings.label.btSeeding"), btSeedingEntry),
		widget.NewFormItem(ilocale.T("settings.label.btTrackers"), btTrackersEntry),
	)

	tabItem := func(titleKey string, form *widget.Form) *container.TabItem {
		scroll := container.NewVScroll(form)
		scroll.SetMinSize(fyne.NewSize(500, 360))
		return container.NewTabItem(ilocale.T(titleKey), scroll)
	}
	tabs := container.NewAppTabs(
		tabItem("settings.tab.general", generalForm),
		tabItem("settings.tab.download", downloadForm),
		tabItem("settings.tab.network", networkForm),
		tabItem("settings.tab.bittorrent", bittorrentForm),
	)
	tabs.SetTabLocation(container.TabLocationTop)
	return tabs
}

// proxyModeLabel 返回代理模式在当前语言下的显示标签。
func proxyModeLabel(m api.ProxyMode) string {
	switch m {
	case api.ProxyModeSystem:
		return ilocale.T("settings.proxyMode.system")
	case api.ProxyModeDisabled:
		return ilocale.T("settings.proxyMode.disabled")
	case api.ProxyModeManual:
		return ilocale.T("settings.proxyMode.manual")
	}
	return ilocale.T("settings.proxyMode.system")
}

// formatSeedRatio 用最短十进制形式显示分享率,避免默认 2 显示成 "2.000000"。
func formatSeedRatio(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// sortLabel 返回任务排序方式在当前语言下的显示标签。
func sortLabel(s api.TaskSort) string {
	switch s {
	case api.SortCreatedDesc:
		return ilocale.T("settings.sort.createdDesc")
	case api.SortCreatedAsc:
		return ilocale.T("settings.sort.createdAsc")
	case api.SortNameAsc:
		return ilocale.T("settings.sort.nameAsc")
	case api.SortNameDesc:
		return ilocale.T("settings.sort.nameDesc")
	}
	return ilocale.T("settings.sort.createdDesc")
}

// buildLanguageSelect 构造「设置 → 语言」下拉框。选项按 ilocale.Supported
// 顺序排列,显示当前语言下的友好名称(自身语言的名字,例如对日文 UI
// 来说,英文条目显示 "English" 而不是 "英文")。变更通过 persist 写回
// svc.SaveSettings,业务进程随后推送 language 控制消息触发本进程 applyLanguage。
func buildLanguageSelect(persist func()) *widget.Select {
	opts := make([]string, 0, len(ilocale.Supported))
	labelToTag := map[string]string{}
	for _, tag := range ilocale.Supported {
		lbl := ilocale.T(ilocale.SupportedLabels[tag])
		opts = append(opts, lbl)
		labelToTag[lbl] = tag
	}
	// restoring 抑制「程序化 SetSelected」触发的那一次回调：Fyne 的
	// SetSelected 会同步调用 OnChanged，把初始语言的标签当成用户选择。
	// 那不是用户操作，整个回调都该空转——否则既会把 ilocale 改成另一门
	// 语言（例如设置里 Language 为空、当前界面是英文时，会把界面拽回默认
	// 语言），又会凭空多存一次设置：**每次打开设置页都会发一次
	// SaveSettings**。
	restoring := false
	sel := widget.NewSelect(opts, func(s string) {
		if restoring {
			return
		}
		tag, ok := labelToTag[s]
		if !ok {
			return
		}
		GlobalSettings.Language = tag
		// 本进程先切:契约层的语言控制消息不携带语言标签(见
		// api.Message),UI 只能靠自己知道切成了什么。SaveSettings 的
		// 应答与随后到达的控制消息谁先到不确定,不能等回调再切。
		ilocale.Set(tag)
		persist()
	})
	// 当前语言的标签:Normalize 后落到 Supported 中的一项,再用其自描述。
	cur := ilocale.Normalize(GlobalSettings.Language)
	curLbl := ilocale.T(ilocale.SupportedLabels[cur])
	if curLbl != "" {
		restoring = true
		sel.SetSelected(curLbl)
		restoring = false
	}
	return sel
}

// diskSpaceAt 返回 path 所在文件系统的剩余可用字节数。
func diskSpaceAt(path string) string {
	if path == "" {
		return ilocale.T("main.status.disk.unset")
	}
	dir := filepath.Dir(path)
	if dir == "" {
		dir = "."
	}
	free, total, err := diskstat.Usage(dir)
	if err != nil {
		return ilocale.TF("main.status.disk.error", fmt.Sprintf("不可用 (%v)", err), map[string]any{"Err": err.Error()})
	}
	return ilocale.TF("main.status.disk.format", fmt.Sprintf("可用 %s / 总计 %s", formatBytes(free), formatBytes(total)), map[string]any{
		"Free":  formatBytes(free),
		"Total": formatBytes(total),
	})
}

// formatRemainingTime 将剩余秒数渲染为简短的中文字符串。
func formatRemainingTime(secs int) string {
	if secs <= 0 {
		return "--"
	}
	if secs < 60 {
		return ilocale.TF("time.seconds", fmt.Sprintf("%d 秒", secs), map[string]any{"N": secs})
	}
	m := secs / 60
	s := secs % 60
	if m < 60 {
		// 中文/日文通常不需要精确到秒,这里直接用「分」为最小单位;
		// 其它语言也复用「分」模板,只输出整数分即可。
		_ = s
		return ilocale.TF("time.minutes", fmt.Sprintf("%dm", m), map[string]any{"N": m})
	}
	h := m / 60
	m = m % 60
	return ilocale.TF("time.hoursMinutes", fmt.Sprintf("%dh %dm", h, m), map[string]any{"H": h, "M": m})
}

// buildRPCTransportSelect 构造「设置 → 通用 → 连接协议」下拉框。
//
// 业务进程默认同时讲 gRPC 与 HTTP（见 internal/rpc/mux），所以这里选的是
// **首选**协议：切换会立刻用新协议重连，不需要重启界面；首选协议连不上时
// 会自动兜底到另一种，下方小字显示的是真实生效的那种——只显示下拉框里的
// 值会让「兜底了」看起来像「设置没生效」。
func buildRPCTransportSelect(svc rpc.Client, persist func()) fyne.CanvasObject {
	// 归一已经在业务侧做过，这里只防 UI 侧残留的空值。
	if GlobalSettings.RpcTransport != rpc.TransportHTTP {
		GlobalSettings.RpcTransport = rpc.TransportGRPC
	}

	switcher, hasSwitcher := svc.(rpc.TransportSwitcher)

	status := widget.NewLabel(rpcTransportStatus(switcher))
	status.TextStyle = fyne.TextStyle{Italic: true}

	optionLabel := rpcTransportOptionLabel
	tagOf := func(label string) string {
		if label == optionLabel(rpc.TransportHTTP) {
			return rpc.TransportHTTP
		}
		return rpc.TransportGRPC
	}

	// suppress 抑制 SetSelected 触发的那一次 OnChanged：程序化拨动下拉框
	// （初始化、切换失败后回摆）不该被当成用户操作，否则会递归重连。
	suppress := false
	// 先声明再赋值：OnChanged 闭包里要回摆下拉框本身，不能用 := 自引用。
	var sel *widget.Select
	sel = widget.NewSelect([]string{optionLabel(rpc.TransportGRPC), optionLabel(rpc.TransportHTTP)}, func(label string) {
		if suppress {
			return
		}
		tag := tagOf(label)
		if tag == GlobalSettings.RpcTransport {
			return
		}

		// 先切连接、再落设置：切换失败时库里不该留下一个连不上的选项。
		if hasSwitcher {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err := switcher.Switch(ctx, tag)
			cancel()
			if err != nil {
				logging.Printf("ui: switch rpc transport to %s: %v", tag, err)
				suppress = true
				sel.SetSelected(optionLabel(GlobalSettings.RpcTransport))
				suppress = false
				status.SetText(rpcTransportStatus(switcher))
				showError(nil, fmt.Errorf("%s: %w", ilocale.T("settings.rpc.switchFailed"), err))
				return
			}
		}

		GlobalSettings.RpcTransport = tag
		persist()
		status.SetText(rpcTransportStatus(switcher))
	})

	suppress = true
	sel.SetSelected(optionLabel(GlobalSettings.RpcTransport))
	suppress = false

	return container.NewVBox(sel, status)
}

// rpcTransportOptionLabel 是下拉框里某个协议对应的显示文案。
func rpcTransportOptionLabel(tag string) string {
	if tag == rpc.TransportHTTP {
		return ilocale.T("settings.rpc.http")
	}
	return ilocale.T("settings.rpc.grpc")
}

// rpcTransportStatus 返回「实际在用哪种协议」的说明文案。
func rpcTransportStatus(sw rpc.TransportSwitcher) string {
	if sw == nil {
		return ""
	}
	switch {
	case sw.Transport() == rpc.TransportHTTP && sw.Fallback():
		return ilocale.T("settings.rpc.usingHTTPFallback")
	case sw.Transport() == rpc.TransportHTTP:
		return ilocale.T("settings.rpc.usingHTTP")
	case sw.Fallback():
		return ilocale.T("settings.rpc.usingGrpcFallback")
	default:
		return ilocale.T("settings.rpc.usingGrpc")
	}
}
