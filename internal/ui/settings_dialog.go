// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/diskstat"
	"lgo_download_manager/internal/limitswitch"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/version"
	"lgo_download_manager/locales"
)

const mib = int64(1 << 20)

// aboutReleasesURL 是「检查更新」打开的项目发布页；抽成变量便于测试替换。
var aboutReleasesURL = "https://github.com/langbiantianya/lgo_download_manager/releases"

// openAboutURL 打开外部链接的入口，测试可替换。
var openAboutURL = openURL

// 设置项的取值上限。超出上限的输入一律不采纳(保留上一个有效值):
// 手滑填进来的数字(线程数 100000、分块 100000 MiB)没有实际意义,
// 却能把引擎压垮。
const (
	maxThreads     = 64
	maxChunkMiB    = 1024
	maxConcurrent  = 64
	maxBTSeeding   = 64
	maxBTPeers     = 1000
	maxDownloadKiB = 10 * 1024 * 1024
	// maxBTSeedTimeLimitMin 是 UI 输入框允许的最大做种时长（约一年）。
	maxBTSeedTimeLimitMin = 365 * 24 * 60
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
// lastPersistErr 记录上一次已经弹过的保存错误，同一条错误只弹一次，避免
// 用户连续输入时被同一个对话框反复打断。
var lastPersistErr string

func settingsPersist(svc rpc.Client, onChange func(), suppressPersist func() bool) {
	// applyLanguage 重建设置页期间,控件重建会重新注册 Watch/写回信号,
	// 由此产生的写入会再次调用 SaveSettings——业务侧 dispatch 又推送
	// language 控制消息,UI 再重建,形成无限循环。suppressPersist 在重建
	// 窗口内返回 true,这里 short-circuit。
	if suppressPersist != nil && suppressPersist() {
		return
	}
	if svc == nil {
		return
	}
	if err := svc.SaveSettings(GlobalSettings); err != nil {
		logging.Printf("ui: save settings: %v", err)
		// 远程监听端口占用、静态目录非法、TLS 证书无效等保存副作用错误要
		// 弹给用户看：只写日志的话，设置看起来保存了其实没生效。
		if msg := err.Error(); msg != lastPersistErr {
			lastPersistErr = msg
			showErrorDialog(globalWin, err)
		}
	} else {
		lastPersistErr = ""
	}
	if onChange != nil {
		onChange()
	}
}

// watchChange 把一个设置项的信号接到 apply 上。
//
// 视图建好时 Watch 会立刻跑一次(prev 为零值),那一次只是「把设置页摆成
// 当前设置」,不是用户操作,写回 svc 只会平白多推一条 SaveSettings——切
// 语言重建时正是它叠加成无限循环。所以第一次运行只登记、不写回,之后
// 用户每改一次才调用 apply。
func watchChange[T comparable](sig *ui.Signal[T], apply func(T)) {
	first := true
	ui.Watch(sig.Get, func(v, _ T) {
		if first {
			first = false
			return
		}
		apply(v)
	})
}

// bindIntSetting 把「十进制整数」输入信号接到设置字段:解析失败或越界的
// 输入不采纳(镜像与信号都保留上一个有效值),合法的值写进 set 并落盘。
func bindIntSetting(sig *ui.Signal[string], lo, hi int, set func(int), persist func()) {
	watchChange(sig, func(v string) {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < lo || n > hi {
			return
		}
		set(n)
		persist()
	})
}

// newMaxConcurrentSignal 构造「同时下载任务数」输入框的信号。
func newMaxConcurrentSignal(persist func()) *ui.Signal[string] {
	sig := ui.NewSignal(fmt.Sprintf("%d", effectiveMaxConcurrent(GlobalSettings)))
	bindIntSetting(sig, 1, maxConcurrent, func(n int) {
		GlobalSettings.MaxConcurrent = n
	}, persist)
	return sig
}

// newBTMaxConcurrentSignal 构造 BT 专用的同时下载任务数输入框信号。
func newBTMaxConcurrentSignal(persist func()) *ui.Signal[string] {
	sig := ui.NewSignal(fmt.Sprintf("%d", effectiveBTMaxConcurrent(GlobalSettings)))
	bindIntSetting(sig, 1, maxConcurrent, func(n int) {
		GlobalSettings.BTMaxConcurrent = n
	}, persist)
	return sig
}

// newDownloadLimitSignal 构造「全局下行限速」输入框信号。
//
// 全局下行限速由所有下行流量（HTTP/FTP/WebDAV 与 BT 下载）共享同一份
// 预算，业务侧以 DownloadLimitKiB 为权威字段；旧版本分开保存的
// BTDownloadLimitKiB / BTUploadLimitKiB 仅用于迁移读取，写入时清零，
// 避免旧字段在用户设为不限速（0）后又把旧限速兜底回来。
func newDownloadLimitSignal(persist func()) *ui.Signal[string] {
	sig := ui.NewSignal(fmt.Sprintf("%d", effectiveGlobalDownloadLimitKiB(GlobalSettings)))
	bindIntSetting(sig, 0, maxDownloadKiB, func(n int) {
		GlobalSettings.DownloadLimitKiB = n
		GlobalSettings.BTDownloadLimitKiB = 0
		GlobalSettings.BTUploadLimitKiB = 0
	}, persist)
	return sig
}

// newUploadLimitSignal 构造「全局上行限速」输入框信号。
//
// 全局上行限速与下行限速彼此独立，由业务侧 UploadLimitKiB 持有，覆盖
// 所有上行流量（BT 上传/做种）；写入时同样清零旧的 BT 独立限速字段，
// 避免用户设为不限速（0）时旧数据把它兜底回来。
func newUploadLimitSignal(persist func()) *ui.Signal[string] {
	sig := ui.NewSignal(fmt.Sprintf("%d", effectiveGlobalUploadLimitKiB(GlobalSettings)))
	bindIntSetting(sig, 0, maxDownloadKiB, func(n int) {
		GlobalSettings.UploadLimitKiB = n
		GlobalSettings.BTDownloadLimitKiB = 0
		GlobalSettings.BTUploadLimitKiB = 0
	}, persist)
	return sig
}

// newSaveDirEntry 构造「设置 → 下载 → 保存位置」的输入框,并返回它编辑的
// 信号(路径浏览按钮要用同一个信号写回选中目录)。
//
// 空目录会被拒绝并把文本弹回上一个有效值:目录为空会让 settings.Load
// 拿不到可用的落盘位置(旧版本还会把整份设置重置成默认值),所以这里
// 不接受空输入,只把用户改坏的这一次编辑挡在门外。
//
// last 记录最近一次被接受的目录值;弹回旧值时的写入会被 last 相等判定
// 吃掉,既不会重复落盘,也不会自己触发自己。
func newSaveDirEntry(persist func()) (*ui.TextInputElement, *ui.Signal[string]) {
	dir := ui.NewSignal(GlobalSettings.DefaultSaveDir)
	last := GlobalSettings.DefaultSaveDir
	entry := ui.TextInput(dir)
	watchChange(dir, func(v string) {
		if v == last {
			// 建视图时的初值,或刚刚弹回的旧值:不是用户的新输入。
			return
		}
		if strings.TrimSpace(v) == "" {
			dir.Set(last)
			return
		}
		last = v
		GlobalSettings.DefaultSaveDir = v
		persist()
	})
	return entry, dir
}

// browseSaveDir 打开系统的目录选择器,选中的目录写回 dir 信号。
//
// mygo 的 Open 会阻塞到用户应答,所以放到独立 goroutine;选中之后经
// postMain 切回主线程再写信号(signal 只能在主线程写)。
func browseSaveDir(dir *ui.Signal[string]) {
	parent := globalWin
	// 当前值必须在主线程读出来:信号只能在主线程访问,goroutine 里 Peek
	// 会和界面线程的写入抢同一块内存。
	cur := dir.Peek()
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:            parent,
			Title:             locales.SettingsLabelSaveDir(),
			DefaultPath:       cur,
			ButtonLabel:       locales.SettingsBrowse(),
			Directory:         true,
			CreateDirectories: true,
		})
		if err != nil {
			logging.Printf("ui: pick save dir: %v", err)
			return
		}
		if len(paths) == 0 {
			return
		}
		postMain(func() { dir.Set(paths[0]) })
	}()
}

func buildSettingsContent(svc rpc.Client, onChange func(), suppressPersist func() bool, onAfterReset func()) ui.Element {
	persist := func() {
		settingsPersist(svc, onChange, suppressPersist)
	}

	// 限速已拆分为「全局下行限速」与「全局上行限速」：旧数据里
	// HTTP/FTP、BT 下载、BT 上传可能各不相同，打开设置页时把有效值迁移
	// 到权威字段 DownloadLimitKiB / UploadLimitKiB，并清空旧的 BT 独立
	// 限速字段。
	downLimitKiB := effectiveGlobalDownloadLimitKiB(GlobalSettings)
	upLimitKiB := effectiveGlobalUploadLimitKiB(GlobalSettings)
	if GlobalSettings.DownloadLimitKiB != downLimitKiB || GlobalSettings.UploadLimitKiB != upLimitKiB ||
		GlobalSettings.BTDownloadLimitKiB != 0 || GlobalSettings.BTUploadLimitKiB != 0 {
		GlobalSettings.DownloadLimitKiB = downLimitKiB
		GlobalSettings.UploadLimitKiB = upLimitKiB
		GlobalSettings.BTDownloadLimitKiB = 0
		GlobalSettings.BTUploadLimitKiB = 0
		persist()
	}

	// ---- 下载 ----
	// 分块大小以 MiB 形式显示（十进制整数，例如“4”）。右侧静态的
	// “MB”标签仅为装饰——在传给引擎前，该值始终乘以 1<<20。
	chunk := ui.NewSignal(fmt.Sprintf("%d", GlobalSettings.MinChunkSize/mib))
	bindIntSetting(chunk, 1, maxChunkMiB, func(n int) {
		GlobalSettings.MinChunkSize = int64(n) * mib
	}, persist)

	threads := ui.NewSignal(fmt.Sprintf("%d", GlobalSettings.DefaultThreads))
	bindIntSetting(threads, 1, maxThreads, func(n int) {
		GlobalSettings.DefaultThreads = n
	}, persist)

	// 同时下载任务数上限。空值/非正数会被 settings.Load 套用默认值;
	// 这里仍接受用户输入并在持久化前做基本校验(正整数),
	// 以免 store 收到 0/负数(EffectiveMaxConcurrent 会兜底但 UX 不直观)。
	maxConc := newMaxConcurrentSignal(persist)
	btMaxConc := newBTMaxConcurrentSignal(persist)

	maxRetries := ui.NewSignal(fmt.Sprintf("%d", effectiveMaxRetries(GlobalSettings)))
	bindIntSetting(maxRetries, 1, maxRetriesLimit, func(n int) {
		GlobalSettings.MaxRetries = n
	}, persist)
	stallTimeout := ui.NewSignal(fmt.Sprintf("%d", effectiveStallTimeoutSec(GlobalSettings)))
	bindIntSetting(stallTimeout, minStallTimeoutSec, maxStallTimeoutSec, func(n int) {
		GlobalSettings.StallTimeoutSec = n
	}, persist)

	ftpPassive := ui.NewSignal(GlobalSettings.FTPPassive)
	watchChange(ftpPassive, func(on bool) {
		GlobalSettings.FTPPassive = on
		persist()
	})

	prealloc := ui.NewSignal(GlobalSettings.Prealloc)
	watchChange(prealloc, func(on bool) {
		GlobalSettings.Prealloc = on
		persist()
	})

	// ---- 网络 ----
	// 输入框里的前后空白对 URL/账号没有意义;UA 与 Cookie 原文保留。
	ua := ui.NewSignal(GlobalSettings.UserAgent)
	watchChange(ua, func(v string) {
		GlobalSettings.UserAgent = v
		persist()
	})

	cookies := ui.NewSignal(GlobalSettings.Cookies)
	watchChange(cookies, func(v string) {
		GlobalSettings.Cookies = v
		persist()
	})

	proxyURL := ui.NewSignal(GlobalSettings.ProxyURL)
	watchChange(proxyURL, func(v string) {
		GlobalSettings.ProxyURL = strings.TrimSpace(v)
		persist()
	})

	proxyBypass := ui.NewSignal(GlobalSettings.ProxyBypass)
	watchChange(proxyBypass, func(v string) {
		GlobalSettings.ProxyBypass = strings.TrimSpace(v)
		persist()
	})

	pacURL := ui.NewSignal(GlobalSettings.ProxyAutoConfigURL)
	watchChange(pacURL, func(v string) {
		GlobalSettings.ProxyAutoConfigURL = strings.TrimSpace(v)
		persist()
	})

	// 代理模式与排序选项的「显示标签」来自翻译;底层 enum 值不变。
	// 切换语言时 buildSettingsContent 会被重建(showSettingsPage →
	// buildSettingsContent),label ↔ enum 的双向映射每次重建时重新生成。
	proxyModeOpts := make([]string, 0, 3)
	labelToProxyMode := map[string]api.ProxyMode{}
	for _, m := range []api.ProxyMode{api.ProxyModeSystem, api.ProxyModeDisabled, api.ProxyModeManual} {
		lbl := proxyModeLabel(m)
		proxyModeOpts = append(proxyModeOpts, lbl)
		labelToProxyMode[lbl] = m
	}

	// 契约层的 ProxyMode 是字符串枚举：零值是 ""，等同于「未设置」。
	// 未设置时按 system 处理，与 store.Settings 把零值 iota 解释成
	// ProxyModeSystem 的历史语义一致；这里绝不能写成反向判定。
	initialMode := GlobalSettings.ProxyMode
	if initialMode == "" {
		initialMode = api.ProxyModeSystem
	}

	proxyModeLabelSig := ui.NewSignal(proxyModeLabel(initialMode))
	// 模式本身由下拉标签派生,不另存一份:标签 → enum 的映射只在渲染时用。
	proxyMode := ui.NewMemo(func() api.ProxyMode {
		if m, ok := labelToProxyMode[proxyModeLabelSig.Get()]; ok {
			return m
		}
		return initialMode
	})
	watchChange(proxyModeLabelSig, func(lbl string) {
		mode, ok := labelToProxyMode[lbl]
		if !ok {
			return
		}
		// 切换模式时仅控制代理地址/绕过列表的可见性。地址本身始终保留，
		// 这样用户在 Manual↔System 之间来回切换不会丢失已填写的 URL。
		// 代理缓存失效在业务进程保存设置时处理（settings.Save）。
		GlobalSettings.ProxyMode = mode
		persist()
	})

	// ---- 限速与带宽预算 ----
	// 全局下行限速与全局上行限速(KiB/s,0 = 不限速):两个方向彼此独立，
	// 分别约束下行（HTTP/FTP/WebDAV + BT 下载）与上行（BT 上传）。
	// 「启用限速」开关与托盘菜单同义：只切换是否应用这些持久化配置，
	// 不改动上下行限速数值。
	downLimit := newDownloadLimitSignal(persist)
	upLimit := newUploadLimitSignal(persist)
	limitSwitch := ui.NewSignal(limitswitch.Enabled(GlobalSettings))
	watchChange(limitSwitch, func(on bool) {
		if GlobalSettings.LimitEnabled == on {
			return
		}
		next := limitswitch.SetEnabled(GlobalSettings, on)
		GlobalSettings.LimitEnabled = next.LimitEnabled
		persist()
	})

	// ---- BitTorrent ----
	//
	// 这一组设置由 scheduler 映射成 bittorrent.Config:限速即刻生效,
	// 端口/DHT/PEX 等客户端构造期参数在 BT 客户端可安全重建时生效
	// (没有 BT 任务在跑时立即重建,否则等最后一个任务结束)。

	// 监听端口:首次运行由 settings.Load 选择并持久化;0 表示交给系统
	// 随机分配,其余按有效端口范围 1..65535 校验。
	//
	// 端口占用检查:被别的程序占着时 BT 客户端起不来,而这个故障在启动
	// 之前完全看不出来。检查放在后台 goroutine(监听端口是阻塞操作),
	// 结果只写信号,由 mygo 送回 UI。
	btPortHint := ui.NewSignal("")
	checkBTPort := func(port int) {
		go func() {
			busy := portBusy(port)
			postMain(func() {
				// GlobalSettings 由主线程维护,这个「还是不是当前端口」的判断
				// 必须在投递回来之后做,不能在后台 goroutine 上读。
				if GlobalSettings.BTPort != port {
					// 用户又改了端口,这次的结果作废。
					return
				}
				if busy {
					btPortHint.Set(locales.SettingsBtPortBusy(strconv.Itoa(port)))
				} else {
					btPortHint.Set("")
				}
			})
		}()
	}

	btPort := ui.NewSignal(fmt.Sprintf("%d", GlobalSettings.BTPort))
	watchChange(btPort, func(v string) {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 || n > 65535 {
			return
		}
		GlobalSettings.BTPort = n
		persist()
		checkBTPort(n)
	})

	// 并发/做种上限:BT 专用并发上限与同时做种任务数。
	btMaxSeeding := ui.NewSignal(fmt.Sprintf("%d", effectiveBTMaxSeeding(GlobalSettings)))
	bindIntSetting(btMaxSeeding, 1, maxBTSeeding, func(n int) {
		GlobalSettings.BTMaxSeeding = n
	}, persist)

	// 同时上传的做种任务数上限(含手动恢复做种的种子)。
	btMaxUploading := ui.NewSignal(fmt.Sprintf("%d", effectiveBTMaxUploading(GlobalSettings)))
	bindIntSetting(btMaxUploading, 1, maxBTMaxUploading, func(n int) {
		GlobalSettings.BTMaxUploading = n
	}, persist)

	// 做种上传名额的轮换间隔(分钟):0 表示关闭轮换,退回 FIFO。
	btSeedRotate := ui.NewSignal(fmt.Sprintf("%d", effectiveBTSeedRotateMin(GlobalSettings)))
	bindIntSetting(btSeedRotate, 0, maxBTSeedRotateMin, func(n int) {
		GlobalSettings.BTSeedRotateMin = n
	}, persist)

	// 做种最短驻留时间(分钟):0 表示不保护。
	btSeedDwell := ui.NewSignal(fmt.Sprintf("%d", effectiveBTSeedMinDwellMin(GlobalSettings)))
	bindIntSetting(btSeedDwell, 0, maxBTSeedMinDwellMin, func(n int) {
		GlobalSettings.BTSeedMinDwellMin = n
	}, persist)

	// 每任务最大连接数(留空/0 表示使用默认值)。
	btPeers := ui.NewSignal(fmt.Sprintf("%d", effectiveBTMaxPeers(GlobalSettings)))
	bindIntSetting(btPeers, 1, maxBTPeers, func(n int) {
		GlobalSettings.BTMaxPeers = n
	}, persist)

	// 内存相关参数:未校验数据上限(MiB)、每连接请求缓冲(KiB)、
	// 每种子候选 peer 地址上限。均属于客户端构造期参数,改动后等
	// BT 客户端可安全重建时生效(见 scheduler.BittorrentConfigFrom)。
	//
	// 上下限与 internal/store 的 Min/Max 一致:下限是硬要求(见
	// settings_effective.go 的说明),越界的输入直接不采纳,用户能立刻
	// 看到自己的输入没生效,而不是存进库后被业务侧静默夹取。
	btMaxUnverified := ui.NewSignal(fmt.Sprintf("%d", effectiveBTMaxUnverifiedMiB(GlobalSettings)))
	bindIntSetting(btMaxUnverified, minBTMaxUnverifiedMiB, maxBTMaxUnverifiedMiB, func(n int) {
		GlobalSettings.BTMaxUnverifiedMiB = n
	}, persist)

	btMaxPeerReq := ui.NewSignal(fmt.Sprintf("%d", effectiveBTMaxPeerReqKiB(GlobalSettings)))
	bindIntSetting(btMaxPeerReq, minBTMaxPeerReqKiB, maxBTMaxPeerReqKiB, func(n int) {
		GlobalSettings.BTMaxPeerReqKiB = n
	}, persist)

	btPeersHighWater := ui.NewSignal(fmt.Sprintf("%d", effectiveBTPeersHighWater(GlobalSettings)))
	bindIntSetting(btPeersHighWater, minBTPeersHighWater, maxBTPeersHighWater, func(n int) {
		GlobalSettings.BTPeersHighWater = n
	}, persist)

	btDHT := ui.NewSignal(GlobalSettings.BTDHT)
	watchChange(btDHT, func(on bool) {
		GlobalSettings.BTDHT = on
		persist()
	})

	btPEX := ui.NewSignal(GlobalSettings.BTPEX)
	watchChange(btPEX, func(on bool) {
		GlobalSettings.BTPEX = on
		persist()
	})

	btEncryptionOpts, btEncryptionLabelToVal := btEncryptionOptions()
	btEncryption := ui.NewSignal(btEncryptionLabel(GlobalSettings.BTEncryption))
	watchChange(btEncryption, func(lbl string) {
		if v, ok := btEncryptionLabelToVal[lbl]; ok {
			GlobalSettings.BTEncryption = v
			persist()
		}
	})
	btIPv6Opts, btIPv6LabelToVal := btIPv6ModeOptions()
	btIPv6Mode := ui.NewSignal(btIPv6ModeLabel(GlobalSettings.BTIPv6Mode))
	watchChange(btIPv6Mode, func(lbl string) {
		if v, ok := btIPv6LabelToVal[lbl]; ok {
			GlobalSettings.BTIPv6Mode = v
			persist()
		}
	})
	btHTTPTracker := ui.NewSignal(GlobalSettings.BTHTTPTracker)
	watchChange(btHTTPTracker, func(on bool) {
		GlobalSettings.BTHTTPTracker = on
		persist()
	})
	btUDPTracker := ui.NewSignal(GlobalSettings.BTUDPTracker)
	watchChange(btUDPTracker, func(on bool) {
		GlobalSettings.BTUDPTracker = on
		persist()
	})
	btLSD := ui.NewSignal(GlobalSettings.BTLocalDiscovery)
	watchChange(btLSD, func(on bool) {
		GlobalSettings.BTLocalDiscovery = on
		persist()
	})
	btUTP := ui.NewSignal(GlobalSettings.BTUTP)
	watchChange(btUTP, func(on bool) {
		GlobalSettings.BTUTP = on
		persist()
	})
	btUPnP := ui.NewSignal(GlobalSettings.BTUPnP)
	watchChange(btUPnP, func(on bool) {
		GlobalSettings.BTUPnP = on
		persist()
	})

	// 做种时间上限:自下载完成起算的分钟数;0 表示不限制。
	btSeedTimeLimit := ui.NewSignal(fmt.Sprintf("%d", GlobalSettings.BTSeedTimeLimitMin))
	bindIntSetting(btSeedTimeLimit, 0, maxBTSeedTimeLimitMin, func(n int) {
		GlobalSettings.BTSeedTimeLimitMin = n
	}, persist)

	// 分享率:上传量达到下载量的该倍数后停止做种;0 表示不做种。
	btSeeding := ui.NewSignal(formatSeedRatio(GlobalSettings.BTSeedRatio))
	watchChange(btSeeding, func(v string) {
		n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || n < 0 {
			return
		}
		GlobalSettings.BTSeedRatio = n
		persist()
	})

	// 附加 tracker 往往是多条(list 很方便粘贴),用多行输入框并留出
	// 三行可见高度。
	btTrackers := ui.NewSignal(GlobalSettings.BTTrackers)
	watchChange(btTrackers, func(v string) {
		GlobalSettings.BTTrackers = v
		persist()
	})

	// ---- 通用 ----
	lightMode := ui.NewSignal(GlobalSettings.LightMode)
	watchChange(lightMode, func(on bool) {
		GlobalSettings.LightMode = on
		persist()
	})
	resumeOnStartup := ui.NewSignal(GlobalSettings.ResumeOnStartup)
	watchChange(resumeOnStartup, func(on bool) {
		GlobalSettings.ResumeOnStartup = on
		persist()
	})
	confirmBeforeExit := ui.NewSignal(GlobalSettings.ConfirmBeforeExit)
	watchChange(confirmBeforeExit, func(on bool) {
		GlobalSettings.ConfirmBeforeExit = on
		persist()
	})
	desktopNotifications := ui.NewSignal(GlobalSettings.DesktopNotifications)
	watchChange(desktopNotifications, func(on bool) {
		GlobalSettings.DesktopNotifications = on
		persist()
	})
	clipboardWatch := ui.NewSignal(GlobalSettings.ClipboardWatch)
	watchChange(clipboardWatch, func(on bool) {
		GlobalSettings.ClipboardWatch = on
		persist()
	})
	postActionOpts, postActionLabelToValue := postDownloadActionOptions()
	postAction := ui.NewSignal(postDownloadActionLabel(GlobalSettings.PostDownloadAction))
	watchChange(postAction, func(lbl string) {
		if action, ok := postActionLabelToValue[lbl]; ok {
			GlobalSettings.PostDownloadAction = action
			persist()
		}
	})
	postScript := ui.NewSignal(GlobalSettings.PostDownloadScript)
	watchChange(postScript, func(v string) {
		GlobalSettings.PostDownloadScript = strings.TrimSpace(v)
		persist()
	})

	// ---- 自适应下载策略 ----
	adaptiveEnabled := ui.NewSignal(GlobalSettings.AdaptiveEnabled)
	watchChange(adaptiveEnabled, func(on bool) {
		GlobalSettings.AdaptiveEnabled = on
		persist()
	})
	adaptiveConcurrency := ui.NewSignal(GlobalSettings.AdaptiveConcurrency)
	watchChange(adaptiveConcurrency, func(on bool) {
		GlobalSettings.AdaptiveConcurrency = on
		persist()
	})
	adaptiveRetry := ui.NewSignal(GlobalSettings.AdaptiveRetry)
	watchChange(adaptiveRetry, func(on bool) {
		GlobalSettings.AdaptiveRetry = on
		persist()
	})
	multiSource := ui.NewSignal(GlobalSettings.MultiSource)
	watchChange(multiSource, func(on bool) {
		GlobalSettings.MultiSource = on
		persist()
	})
	bandwidthBroker := ui.NewSignal(GlobalSettings.BandwidthBroker)
	watchChange(bandwidthBroker, func(on bool) {
		GlobalSettings.BandwidthBroker = on
		persist()
	})
	adaptiveMin := ui.NewSignal(fmt.Sprintf("%d", effectiveAdaptiveMinConcurrency(GlobalSettings)))
	bindIntSetting(adaptiveMin, 1, maxAdaptiveConcurrency, func(n int) {
		GlobalSettings.AdaptiveMinConcurrency = n
	}, persist)
	adaptiveMax := ui.NewSignal(fmt.Sprintf("%d", effectiveAdaptiveMaxConcurrency(GlobalSettings)))
	bindIntSetting(adaptiveMax, 1, maxAdaptiveConcurrency, func(n int) {
		GlobalSettings.AdaptiveMaxConcurrency = n
	}, persist)
	bwBTDl := ui.NewSignal(fmt.Sprintf("%d", effectiveBandwidthBTDownloadWeight(GlobalSettings)))
	bindIntSetting(bwBTDl, minBandwidthWeight, maxBandwidthWeight, func(n int) {
		GlobalSettings.BandwidthBTDownloadWeight = n
	}, persist)
	bwScheduleEditor := newBandwidthScheduleEditor(GlobalSettings.BandwidthSchedule, func(raw string) {
		GlobalSettings.BandwidthSchedule = raw
		persist()
	})

	// ---- 远程 HTTP 服务 ----
	// 每一项改动都走同一条 SaveSettings 路径：引擎侧 settings.Save 成功后
	// 热重启监听；端口被占用时错误回传到日志，旧监听保持不动。
	remoteEnabled := ui.NewSignal(GlobalSettings.RemoteEnabled)
	watchChange(remoteEnabled, func(on bool) {
		GlobalSettings.RemoteEnabled = on
		persist()
	})
	remoteModeOpts := []string{locales.SettingsRemoteModeAPI(), locales.SettingsRemoteModeStatic()}
	remoteModeSig := ui.NewSignal(remoteModeLabel(GlobalSettings.RemoteMode))
	watchChange(remoteModeSig, func(lbl string) {
		if m, ok := remoteModeFromLabel(lbl); ok {
			GlobalSettings.RemoteMode = m
			persist()
		}
	})
	remoteHost := ui.NewSignal(GlobalSettings.RemoteHost)
	// 非回环绑定会把远程服务暴露到网络：写入设置前先弹一次确认，取消则把
	// 输入框改回原值。输入过程逐字符变化，先做短暂停顿再判定，避免每敲一个
	// 字符弹一次框；已确认过的同一个地址不再重复弹。
	var hostWarnedFor string
	hostCheckGen := 0
	var hostTimer *time.Timer
	applyRemoteHost := func(host string) {
		if host == "" || isLoopbackHostUI(host) || host == hostWarnedFor {
			GlobalSettings.RemoteHost = host
			persist()
			return
		}
		prev := GlobalSettings.RemoteHost
		showConfirmCancelDialog(globalWin,
			locales.SettingsRemoteNonLoopbackConfirmTitle(),
			locales.SettingsRemoteNonLoopbackConfirmMessage(),
			locales.CommonOk(),
			func() {
				hostWarnedFor = host
				GlobalSettings.RemoteHost = host
				persist()
			},
			func() {
				// 用户取消：把输入框改回原值；原值已写入设置，不触发保存。
				hostCheckGen++
				remoteHost.Set(prev)
			})
	}
	watchChange(remoteHost, func(v string) {
		host := strings.TrimSpace(v)
		if host == GlobalSettings.RemoteHost {
			return // 回退到原值，无需保存
		}
		hostCheckGen++
		gen := hostCheckGen
		if hostTimer != nil {
			hostTimer.Stop()
		}
		hostTimer = time.AfterFunc(500*time.Millisecond, func() {
			postMain(func() {
				if gen != hostCheckGen {
					return
				}
				applyRemoteHost(host)
			})
		})
	})
	remotePort := ui.NewSignal(fmt.Sprintf("%d", GlobalSettings.RemotePort))
	bindIntSetting(remotePort, 1, 65535, func(n int) {
		GlobalSettings.RemotePort = n
	}, persist)
	remotePortHint := ui.NewSignal("")
	checkRemotePort := func(port int) {
		go func() {
			busy := portBusy(port)
			postMain(func() {
				if GlobalSettings.RemotePort != port {
					return
				}
				if busy {
					remotePortHint.Set(locales.SettingsRemotePortBusy(strconv.Itoa(port)))
				} else {
					remotePortHint.Set("")
				}
			})
		}()
	}
	watchChange(remotePort, func(v string) {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err == nil && n >= 1 && n <= 65535 {
			checkRemotePort(n)
		}
	})
	remoteStaticDir := ui.NewSignal(GlobalSettings.RemoteStaticDir)
	watchChange(remoteStaticDir, func(v string) {
		GlobalSettings.RemoteStaticDir = strings.TrimSpace(v)
		persist()
	})
	remoteTLSCert := ui.NewSignal(GlobalSettings.RemoteTLSCert)
	watchChange(remoteTLSCert, func(v string) {
		GlobalSettings.RemoteTLSCert = strings.TrimSpace(v)
		persist()
	})
	remoteTLSKey := ui.NewSignal(GlobalSettings.RemoteTLSKey)
	watchChange(remoteTLSKey, func(v string) {
		GlobalSettings.RemoteTLSKey = strings.TrimSpace(v)
		persist()
	})
	// OAuth 表单：不随每次按键自动保存——输入到一半时 issuer/client_id 往往
	// 还没填全，逐键落库只会反复弹校验错误。改成点「保存 OAuth 配置」时统一校验落库。
	initOAuth := parseOAuthForm(GlobalSettings.RemoteOAuthConfig)
	oauthEnabled := ui.NewSignal(initOAuth.Enabled)
	oauthProvider := ui.NewSignal(initOAuth.Provider)
	oauthIssuer := ui.NewSignal(initOAuth.Issuer)
	oauthClientID := ui.NewSignal(initOAuth.ClientID)
	oauthClientSecret := ui.NewSignal(initOAuth.ClientSecret)
	oauthScopes := ui.NewSignal(initOAuth.Scopes)
	oauthUsernameClaim := ui.NewSignal(initOAuth.UsernameClaim)
	oauthAuthEP := ui.NewSignal(initOAuth.AuthEndpoint)
	oauthTokenEP := ui.NewSignal(initOAuth.TokenEndpoint)
	oauthUserinfoEP := ui.NewSignal(initOAuth.UserinfoEndpoint)
	oauthSavedMsg := ui.NewSignal("")
	saveOAuth := func() {
		raw, err := buildOAuthConfigJSON(oauthFormValues{
			Enabled:          oauthEnabled.Peek(),
			Provider:         oauthProvider.Peek(),
			Issuer:           oauthIssuer.Peek(),
			ClientID:         oauthClientID.Peek(),
			ClientSecret:     oauthClientSecret.Peek(),
			Scopes:           oauthScopes.Peek(),
			UsernameClaim:    oauthUsernameClaim.Peek(),
			AuthEndpoint:     oauthAuthEP.Peek(),
			TokenEndpoint:    oauthTokenEP.Peek(),
			UserinfoEndpoint: oauthUserinfoEP.Peek(),
		})
		if errors.Is(err, errOAuthClientIDRequired) {
			showError(globalWin, errors.New(locales.SettingsRemoteOAuthClientIDRequired()))
			return
		}
		if errors.Is(err, errOAuthIssuerRequired) {
			showError(globalWin, errors.New(locales.SettingsRemoteOAuthIssuerRequired()))
			return
		}
		if err != nil {
			showError(globalWin, err)
			return
		}
		GlobalSettings.RemoteOAuthConfig = raw
		persist()
		oauthSavedMsg.Set(locales.SettingsRemoteOAuthSaved())
	}

	// 内置用户面板：密码只上行，读取永远拿不到哈希。留空表示保留原密码，
	// 这样只改用户名时不会把已登录的会话全部踢掉。
	builtinStatus := ui.NewSignal(locales.SettingsRemoteUserMissing())
	builtinName := ui.NewSignal("")
	builtinPassword := ui.NewSignal("")
	// 当前禁用状态：面板本身不提供禁用开关，保存时必须原样回传，
	// 否则「改用户名/密码」这种无关操作会把被禁用的账号悄悄恢复启用。
	builtinDisabled := ui.NewSignal(false)
	refreshBuiltin := func() {
		if svc == nil {
			return
		}
		cfg, err := svc.RemoteBuiltinGet()
		if err != nil {
			logging.Printf("ui: load remote builtin user: %v", err)
			return
		}
		builtinName.Set(cfg.Username)
		builtinDisabled.Set(cfg.Disabled)
		if cfg.Username == "" {
			builtinStatus.Set(locales.SettingsRemoteUserMissing())
		} else {
			builtinStatus.Set(locales.SettingsRemoteUserConfigured(cfg.Username))
		}
	}
	refreshBuiltin()
	saveBuiltin := func() {
		if svc == nil {
			return
		}
		cfg := api.RemoteBuiltinConfig{
			Username: builtinName.Peek(),
			Password: builtinPassword.Peek(),
			Disabled: builtinDisabled.Peek(),
		}
		if err := svc.RemoteBuiltinConfigure(cfg); err != nil {
			showError(globalWin, err)
			return
		}
		builtinPassword.Set("")
		builtinStatus.Set(locales.SettingsRemoteUserSaved())
	}

	// OAuth 绑定列表：每行直接带解绑按钮，不必让用户手敲看不见的 subject。
	bindings := ui.NewSignalFunc([]api.OAuthBinding(nil), slices.Equal)
	refreshBindings := func() {
		if svc == nil {
			return
		}
		list, err := svc.OAuthBindingList()
		if err != nil {
			logging.Printf("ui: load oauth bindings: %v", err)
			return
		}
		bindings.Set(append([]api.OAuthBinding(nil), list.Bindings...))
	}
	refreshBindings()

	remoteStatus := ui.NewMemo(func() string {
		if !GlobalSettings.RemoteEnabled {
			return locales.SettingsRemoteStatusStopped()
		}
		return locales.SettingsRemoteStatusRunning(
			fmt.Sprintf("%s:%d", GlobalSettings.RemoteHost, GlobalSettings.RemotePort))
	})

	// 开机自启:启用后托盘主进程会在操作系统登录时自动启动。
	// 初始是否显示主窗口由独立的「启动时最小化到托盘」开关决定。
	// UI 只保存开关位;托盘主进程随设置变更调用 mygo.App.SetOpenAtLogin
	// 注册或撤销系统自启项,失败只记日志。
	autoStart := ui.NewSignal(GlobalSettings.AutoStart)
	watchChange(autoStart, func(on bool) {
		GlobalSettings.AutoStart = on
		persist()
	})
	startMinimized := ui.NewSignal(GlobalSettings.StartMinimized)
	watchChange(startMinimized, func(on bool) {
		GlobalSettings.StartMinimized = on
		persist()
	})

	// 语言选择:下拉显示每种语言的自描述名(由 i18n.Autonym 给出),
	// 选中的就是 BCP-47 tag。语言变更的传播路径:
	//   UI select → mygo.App.SetLocale(本进程先行切换)
	//   → 写 GlobalSettings.Language → svc.SaveSettings
	//   → 业务侧 settings.Save → uimgr.SetLanguage → UI 子进程收 language
	//     控制消息 → applyLanguage(settingsDialog 整体重建)
	//   → 重译所有元素。

	// 设置项按用途分页,避免所有配置堆在同一条长表单里。
	// 页签标题在切换语言后由 showSettingsPage 重建本页时重新翻译。
	tab := ui.NewSignal(0)

	// 自适应各阶段开关只在总开关开启时有意义;带宽预算的权重/时段
	// 表又只在预算开关开启时生效。用谓词随开关实时显隐,避免展示
	// 当前不会生效的配置。
	adaptiveOn := func() bool { return adaptiveEnabled.Get() }
	adaptiveConcurrencyOn := func() bool {
		return adaptiveEnabled.Get() && adaptiveConcurrency.Get()
	}
	budgetOn := func() bool {
		return adaptiveEnabled.Get() && bandwidthBroker.Get()
	}

	generalPane := func() {
		ui.Form(func() {
			ui.Field(locales.SettingsLabelLanguage(), func() {
				buildLanguageSelect(persist)
			})
			ui.Field(locales.SettingsLabelRpcTransport(), func() {
				buildRPCTransportSelect(svc, persist)
			})
			ui.Field(locales.SettingsLabelAutoStart(), func() {
				ui.Switch(autoStart, "")
			})
			ui.Field(locales.SettingsLabelStartMinimized(), func() {
				ui.Switch(startMinimized, "")
			})
			ui.Field(locales.SettingsLabelLightMode(), func() {
				ui.Switch(lightMode, "")
			})
			ui.Field(locales.SettingsLabelResumeOnStartup(), func() {
				ui.Switch(resumeOnStartup, "")
			})
			ui.Field(locales.SettingsLabelConfirmBeforeExit(), func() {
				ui.Switch(confirmBeforeExit, "")
			})
			ui.Field(locales.SettingsLabelDesktopNotifications(), func() {
				ui.Switch(desktopNotifications, "")
			})
			ui.Field(locales.SettingsLabelClipboardWatch(), func() {
				ui.Switch(clipboardWatch, "")
			}).Description(func() string {
				return locales.SettingsClipboardWatchDesc()
			})
			ui.Field(locales.SettingsLabelPostDownloadAction(), func() {
				ui.Select(postAction, postActionOpts)
			})
			ui.Show(func() bool {
				return postAction.Get() == locales.SettingsPostDownloadActionRunScript()
			}, func() {
				ui.Field(locales.SettingsLabelPostDownloadScript(), func() {
					ui.TextInput(postScript).Placeholder(locales.SettingsPostDownloadScriptPlaceholder())
				})
			})
			ui.Field(locales.SettingsLabelTaskBackup(), func() {
				ui.Row().Style(s.Gap(8)).Children(func() {
					ui.Button(locales.SettingsExportTasksBtn()).OnClick(func() {
						exportTasksBackup(svc, globalWin)
					})
					ui.Button(locales.SettingsImportTasksBtn()).OnClick(func() {
						importTasksBackup(svc, globalWin, onChange)
					})
				})
			})
			ui.Field(locales.SettingsLabelConfigBackup(), func() {
				ui.Row().Style(s.Gap(8)).Children(func() {
					ui.Button(locales.SettingsExportConfigBtn()).OnClick(func() {
						exportConfigBackup(globalWin)
					})
					ui.Button(locales.SettingsImportConfigBtn()).OnClick(func() {
						importConfigBackup(svc, globalWin, onChange, onAfterReset)
					})
				})
			})
			ui.Field(locales.SettingsLabelResetDefaults(), func() {
				ui.Button(locales.SettingsResetDefaultsBtn()).OnClick(func() {
					showConfirmDialog(globalWin,
						locales.SettingsResetDefaultsConfirmTitle(),
						locales.SettingsResetDefaultsConfirmMessage(),
						locales.SettingsResetDefaultsBtn(),
						func() {
							if svc == nil {
								return
							}
							next, err := svc.ResetSettings()
							if err != nil {
								showError(globalWin, err)
								return
							}
							GlobalSettings = next
							if onChange != nil {
								onChange()
							}
							if onAfterReset != nil {
								onAfterReset()
							}
						})
				})
			})
		})
	}

	downloadPane := func() {
		ui.Form(func() {
			ui.Field(locales.SettingsLabelSaveDir(), func() {
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					// 输入框必须在本行的 Children 里创建:mygo 的元素一创建
					// 就挂到当前父节点上,提前建好再塞进来会留在别的层。
					entry, dir := newSaveDirEntry(persist)
					entry.Style(s.Grow(1))
					ui.Button(locales.SettingsBrowse()).OnClick(func() {
						browseSaveDir(dir)
					})
				})
			})
			ui.Field(locales.SettingsLabelThreads(), func() {
				ui.TextInput(threads)
			})
			ui.Field(locales.SettingsLabelMaxConcurrent(), func() {
				ui.TextInput(maxConc)
			})
			ui.Field(locales.SettingsLabelMinChunk(), func() {
				unitRow(chunk, locales.SettingsLabelMinChunkUnit())
			})
			ui.Field(locales.SettingsLabelMaxRetries(), func() {
				ui.TextInput(maxRetries)
			}).Description(func() string {
				return locales.SettingsMaxRetriesDesc()
			})
			ui.Field(locales.SettingsLabelStallTimeout(), func() {
				ui.TextInput(stallTimeout)
			}).Description(func() string {
				return locales.SettingsStallTimeoutDesc()
			})
			ui.Field(locales.SettingsLabelFtp(), func() {
				ui.Switch(ftpPassive, "")
			})
			ui.Field(locales.SettingsLabelPrealloc(), func() {
				ui.Switch(prealloc, "")
			})
		})
	}

	limitPane := func() {
		ui.Form(func() {
			ui.Field(locales.TrayMenuLimit(), func() {
				ui.Switch(limitSwitch, "")
			}).Description(func() string {
				return locales.TrayMenuLimitTooltip()
			})
			ui.Field(locales.SettingsLabelDownloadLimit(), func() {
				unitRow(downLimit, locales.SettingsDownloadLimitUnit())
			})
			ui.Field(locales.SettingsLabelUploadLimit(), func() {
				unitRow(upLimit, locales.SettingsDownloadLimitUnit())
			})
			ui.Show(adaptiveOn, func() {
				ui.Field(locales.SettingsLabelBandwidthBroker(), func() {
					ui.Switch(bandwidthBroker, "")
				})
				ui.Show(budgetOn, func() {
					ui.Field(locales.SettingsLabelBandwidthBTDownloadWeight(), func() {
						ui.TextInput(bwBTDl)
					})
					// 「BT 上传权重」已随上下行预算拆分下线：上行预算独立后
					// 当前只有 BT 上传一类上行流量，不再需要权重分配。
					ui.Field(locales.SettingsLabelBandwidthSchedule(), func() {
						bwScheduleEditor.view()
					})
				})
			})
		})
	}

	networkPane := func() {
		ui.Form(func() {
			ui.Field(locales.SettingsLabelUa(), func() {
				ui.TextInput(ua).Placeholder(locales.SettingsUaPlaceholder())
			})
			ui.Field(locales.SettingsLabelCookies(), func() {
				ui.TextInput(cookies).Placeholder(locales.SettingsCookiesPlaceholder())
			})
			ui.Field(locales.SettingsLabelProxyMode(), func() {
				ui.Select(proxyModeLabelSig, proxyModeOpts)
			})
			ui.Show(func() bool { return proxyMode.Get() == api.ProxyModeSystem }, func() {
				ui.Field(locales.SettingsLabelProxyPAC(), func() {
					ui.TextInput(pacURL).Placeholder(locales.SettingsProxyPACPlaceholder())
				})
			})
			ui.Show(func() bool { return proxyMode.Get() == api.ProxyModeManual }, func() {
				ui.Field(locales.SettingsLabelProxyURL(), func() {
					ui.TextInput(proxyURL).Placeholder(locales.SettingsProxyURLPlaceholder())
				})
				ui.Field(locales.SettingsLabelProxyBypass(), func() {
					ui.TextInput(proxyBypass).Placeholder(locales.SettingsProxyBypassPlaceholder())
				})
			})
		})
	}

	bittorrentPane := func() {
		ui.Form(func() {
			ui.Field(locales.SettingsLabelBtPort(), func() {
				ui.Column().Style(s.Gap(2)).Children(func() {
					ui.TextInput(btPort).Placeholder(locales.SettingsBtPortPlaceholder())
					ui.Text(btPortHint).
						Style(s.FontSize(11), s.Italic(true), s.TextColor(s.Palette.TextMuted)).
						Hidden(func() bool { return btPortHint.Get() == "" })
				})
			})
			ui.Field(locales.SettingsLabelBtMaxConcurrent(), func() {
				ui.TextInput(btMaxConc).Placeholder(locales.SettingsBtMaxConcurrentPlaceholder())
			})
			ui.Field(locales.SettingsLabelBtMaxSeeding(), func() {
				ui.TextInput(btMaxSeeding).Placeholder(locales.SettingsBtMaxSeedingPlaceholder())
			})
			ui.Field(locales.SettingsLabelBtMaxUploading(), func() {
				ui.TextInput(btMaxUploading).Placeholder(locales.SettingsBtMaxUploadingPlaceholder())
			})
			ui.Field(locales.SettingsLabelBtSeedRotate(), func() {
				ui.TextInput(btSeedRotate).Placeholder(locales.SettingsBtSeedRotatePlaceholder())
			})
			ui.Field(locales.SettingsLabelBtSeedMinDwell(), func() {
				ui.TextInput(btSeedDwell).Placeholder(locales.SettingsBtSeedMinDwellPlaceholder())
			})
			ui.Field(locales.SettingsLabelBtPeers(), func() {
				ui.TextInput(btPeers).Placeholder(locales.SettingsBtPeersPlaceholder())
			})
			ui.Field(locales.SettingsLabelBtMaxUnverified(), func() {
				ui.TextInput(btMaxUnverified).Placeholder(locales.SettingsBtMaxUnverifiedPlaceholder())
			})
			ui.Field(locales.SettingsLabelBtMaxPeerReq(), func() {
				ui.TextInput(btMaxPeerReq).Placeholder(locales.SettingsBtMaxPeerReqPlaceholder())
			})
			ui.Field(locales.SettingsLabelBtPeersHighWater(), func() {
				ui.TextInput(btPeersHighWater).Placeholder(locales.SettingsBtPeersHighWaterPlaceholder())
			})
			ui.Field(locales.SettingsLabelBtDHT(), func() {
				ui.Switch(btDHT, "")
			})
			ui.Field(locales.SettingsLabelBtPEX(), func() {
				ui.Switch(btPEX, "")
			})
			ui.Field(locales.SettingsLabelBtEncryption(), func() {
				ui.Select(btEncryption, btEncryptionOpts)
			}).Description(func() string { return locales.SettingsBtNetworkRestartHint() })
			ui.Field(locales.SettingsLabelBtIPv6Mode(), func() {
				ui.Select(btIPv6Mode, btIPv6Opts)
			})
			ui.Field(locales.SettingsLabelBtHTTPTracker(), func() {
				ui.Switch(btHTTPTracker, "")
			})
			ui.Field(locales.SettingsLabelBtUDPTracker(), func() {
				ui.Switch(btUDPTracker, "")
			})
			ui.Field(locales.SettingsLabelBtLSD(), func() {
				ui.Switch(btLSD, "")
			})
			ui.Field(locales.SettingsLabelBtUTP(), func() {
				ui.Switch(btUTP, "")
			})
			ui.Field(locales.SettingsLabelBtUPnP(), func() {
				ui.Switch(btUPnP, "")
			})
			ui.Field(locales.SettingsLabelBtSeeding(), func() {
				ui.TextInput(btSeeding).Placeholder(locales.SettingsBtSeedingPlaceholder())
			})
			ui.Field(locales.SettingsLabelBtSeedTimeLimit(), func() {
				ui.TextInput(btSeedTimeLimit).Placeholder(locales.SettingsBtSeedTimeLimitPlaceholder())
			})
			ui.Field(locales.SettingsLabelBtTrackers(), func() {
				ui.TextArea(btTrackers).
					Placeholder(locales.SettingsBtTrackersPlaceholder()).
					Style(s.Height(72))
			})
		})
	}

	logLevelOpts := []string{
		locales.SettingsLogLevelDebug(),
		locales.SettingsLogLevelInfo(),
		locales.SettingsLogLevelWarn(),
		locales.SettingsLogLevelError(),
	}
	logLevelValues := []string{"debug", "info", "warn", "error"}
	labelToLogLevel := make(map[string]string, len(logLevelOpts))
	for i, lbl := range logLevelOpts {
		labelToLogLevel[lbl] = logLevelValues[i]
	}
	logLevelLabel := func(v string) string {
		v = logging.NormalizeLevel(v)
		for i, val := range logLevelValues {
			if val == v {
				return logLevelOpts[i]
			}
		}
		return logLevelOpts[1]
	}
	logLevelSig := ui.NewSignal(logLevelLabel(GlobalSettings.LogLevel))
	watchChange(logLevelSig, func(lbl string) {
		if v, ok := labelToLogLevel[lbl]; ok {
			GlobalSettings.LogLevel = v
			persist()
		}
	})

	aboutPane := func() {
		logDir := strings.TrimSpace(os.Getenv(logging.EnvLogDir))
		logTail := ui.NewSignal("")
		refreshLog := func() {
			if logDir == "" {
				logTail.Set("")
				return
			}
			logTail.Set(readLogTail(filepath.Join(logDir, "lgdm.log"), 200))
		}
		refreshLog()
		ui.Form(func() {
			ui.Field(locales.SettingsLogLevelLabel(), func() {
				ui.Select(logLevelSig, logLevelOpts)
			})
			ui.Field(locales.SettingsAboutVersionLabel(), func() {
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.Text(version.Version).Style(s.FontWeight(s.Bold))
					ui.Spacer()
					ui.Button(locales.SettingsAboutCopyVersionBtn()).OnClick(func() {
						copyText(version.String())
					})
				})
			})
			ui.Field(locales.SettingsAboutCommitLabel(), func() {
				ui.Text(version.Commit).Style(s.TextColor(s.Palette.TextMuted))
			})
			ui.Field(locales.SettingsAboutBuildDateLabel(), func() {
				ui.Text(version.Date).Style(s.TextColor(s.Palette.TextMuted))
			})
			ui.Field(locales.SettingsAboutUpdatesLabel(), func() {
				ui.Button(locales.SettingsAboutCheckUpdatesBtn()).OnClick(func() {
					openAboutURL(aboutReleasesURL)
				})
			})
			ui.Field(locales.SettingsAboutLogDirLabel(), func() {
				ui.Column().Style(s.Gap(6)).Children(func() {
					if logDir == "" {
						ui.Text(locales.SettingsAboutLogUnavailable()).
							Style(s.TextColor(s.Palette.TextMuted))
						return
					}
					ui.Text(logDir).
						Style(s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
					ui.Row().Style(s.Gap(8)).Children(func() {
						ui.Button(locales.SettingsAboutOpenLogDirBtn()).OnClick(func() {
							openFolder(logDir)
						})
						ui.Button(locales.SettingsAboutOpenLogFileBtn()).OnClick(func() {
							openFile(filepath.Join(logDir, "lgdm.log"))
						})
					})
				})
			})
			ui.Field(locales.SettingsLogViewerLabel(), func() {
				ui.Column().Style(s.Gap(6)).Children(func() {
					if logDir == "" {
						ui.Text(locales.SettingsAboutLogUnavailable()).
							Style(s.TextColor(s.Palette.TextMuted))
						return
					}
					ui.DynamicOn(logTail.Get, func(text string) {
						if text == "" {
							ui.Text(locales.SettingsLogViewerEmpty()).
								Style(s.TextColor(s.Palette.TextMuted))
							return
						}
						ui.TextArea(logTail).ReadOnly(true).Lines(10, 18)
					})
					ui.Row().Style(s.Gap(8)).Children(func() {
						ui.Button(locales.SettingsLogViewerRefreshBtn()).OnClick(refreshLog)
					})
				})
			})
			ui.Field(locales.SettingsLabelHandoff(), func() {
				ui.Column().Style(s.Gap(4)).Children(func() {
					ui.Text(handoffStatusText(logDir))
					ui.Text(locales.SettingsHandoffHint()).
						Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
				})
			})
		})
	}

	remotePane := func() {
		ui.Form(func() {
			ui.Field(locales.SettingsRemoteEnableLabel(), func() {
				ui.Switch(remoteEnabled, "")
			})
			ui.Field(locales.SettingsRemoteModeLabel(), func() {
				ui.Select(remoteModeSig, remoteModeOpts)
			})
			ui.Field(locales.SettingsRemoteHostLabel(), func() {
				ui.TextInput(remoteHost).Placeholder(api.DefaultRemoteHost)
			})
			ui.Field(locales.SettingsRemotePortLabel(), func() {
				ui.Column().Style(s.Gap(2)).Children(func() {
					ui.TextInput(remotePort).Placeholder(strconv.Itoa(api.DefaultRemotePort))
					ui.Text(remotePortHint).
						Style(s.FontSize(11), s.Italic(true), s.TextColor(s.Palette.TextMuted)).
						Hidden(func() bool { return remotePortHint.Get() == "" })
				})
			})
			ui.Show(func() bool { return remoteModeSig.Get() == locales.SettingsRemoteModeStatic() }, func() {
				ui.Field(locales.SettingsRemoteStaticDirLabel(), func() {
					ui.TextInput(remoteStaticDir)
				}).Description(func() string { return locales.SettingsRemoteStaticDirHint() })
			})
			ui.Field(locales.SettingsRemoteTLSCertLabel(), func() {
				ui.TextInput(remoteTLSCert).Placeholder("/path/to/fullchain.pem")
			}).Description(func() string { return locales.SettingsRemoteTLSHint() })
			ui.Field(locales.SettingsRemoteTLSKeyLabel(), func() {
				ui.TextInput(remoteTLSKey).Placeholder("/path/to/privkey.pem")
			})
			ui.Field(locales.SettingsRemoteStatusLabel(), func() {
				ui.DynamicOn(remoteStatus.Get, func(text string) {
					ui.Text(text).Style(s.TextColor(s.Palette.TextMuted))
				})
			}).Description(func() string { return locales.SettingsRemoteHint() })

			ui.Field(locales.SettingsRemoteUserGroup(), func() {
				ui.Column().Style(s.Gap(8)).Children(func() {
					ui.Text(builtinStatus).Style(s.TextColor(s.Palette.TextMuted))
					ui.Field(locales.SettingsRemoteUsernameLabel(), func() {
						ui.TextInput(builtinName)
					})
					ui.Field(locales.SettingsRemotePasswordLabel(), func() {
						ui.TextInput(builtinPassword).Password(true)
					})
					ui.Row().Style(s.Gap(8)).Children(func() {
						ui.Button(locales.SettingsRemoteSaveUserBtn()).OnClick(saveBuiltin)
						ui.Button(locales.SettingsLogViewerRefreshBtn()).OnClick(func() { refreshBuiltin(); refreshBindings() })
					})
				})
			})
			ui.Field(locales.SettingsRemoteOAuthConfigLabel(), func() {
				ui.Column().Style(s.Gap(8)).Children(func() {
					ui.Switch(oauthEnabled, locales.SettingsRemoteOAuthEnableLabel())
					ui.Show(oauthEnabled, func() {
						ui.Column().Style(s.Gap(8)).Children(func() {
							ui.Field(locales.SettingsRemoteOAuthProviderLabel(), func() {
								ui.TextInput(oauthProvider).Placeholder("oidc")
							})
							ui.Field(locales.SettingsRemoteOAuthIssuerLabel(), func() {
								ui.TextInput(oauthIssuer).Placeholder("https://idp.example.com")
							}).Description(func() string { return locales.SettingsRemoteOAuthIssuerHint() })
							ui.Field(locales.SettingsRemoteOAuthClientIDLabel(), func() {
								ui.TextInput(oauthClientID)
							})
							ui.Field(locales.SettingsRemoteOAuthClientSecretLabel(), func() {
								ui.TextInput(oauthClientSecret).Password(true)
							})
							ui.Field(locales.SettingsRemoteOAuthScopesLabel(), func() {
								ui.TextInput(oauthScopes).Placeholder("openid profile")
							})
							ui.Field(locales.SettingsRemoteOAuthUsernameClaimLabel(), func() {
								ui.TextInput(oauthUsernameClaim).Placeholder("preferred_username")
							})
							ui.Text(locales.SettingsRemoteOAuthEndpointsLabel()).
								Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
							ui.Field(locales.SettingsRemoteOAuthAuthEndpointLabel(), func() {
								ui.TextInput(oauthAuthEP)
							})
							ui.Field(locales.SettingsRemoteOAuthTokenEndpointLabel(), func() {
								ui.TextInput(oauthTokenEP)
							})
							ui.Field(locales.SettingsRemoteOAuthUserinfoEndpointLabel(), func() {
								ui.TextInput(oauthUserinfoEP)
							})
						})
					})
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Button(locales.SettingsRemoteSaveOAuthBtn()).OnClick(saveOAuth)
						ui.DynamicOn(oauthSavedMsg.Get, func(txt string) {
							if txt != "" {
								ui.Text(txt).Style(s.TextColor(s.Palette.TextMuted))
							}
						})
					})
					ui.DynamicOn(func() string {
						provider := strings.TrimSpace(oauthProvider.Get())
						if provider == "" {
							provider = "oidc"
						}
						scheme := "http"
						if strings.TrimSpace(remoteTLSCert.Get()) != "" && strings.TrimSpace(remoteTLSKey.Get()) != "" {
							scheme = "https"
						}
						host := strings.TrimSpace(remoteHost.Get())
						if host == "" {
							host = api.DefaultRemoteHost
						}
						port := strings.TrimSpace(remotePort.Get())
						if port == "" {
							port = strconv.Itoa(api.DefaultRemotePort)
						}
						return scheme + "://" + net.JoinHostPort(host, port) + "/auth/oauth/" + provider + "/callback"
					}, func(u string) {
						ui.Text(locales.SettingsRemoteOAuthCallbackHint(u)).
							Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
					})
				})
			})
			ui.Field(locales.SettingsRemoteBindingsLabel(), func() {
				ui.Column().Style(s.Gap(6)).Children(func() {
					ui.Show(func() bool { return len(bindings.Get()) == 0 }, func() {
						ui.Text(locales.SettingsRemoteBindingNone()).Style(s.TextColor(s.Palette.TextMuted))
					})
					ui.For(bindings, func(b api.OAuthBinding) string {
						return b.Provider + "\x00" + b.Subject
					}, func(b api.OAuthBinding) {
						ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
							ui.Text(b.Provider+" · "+b.Username+" ("+b.Subject+")").
								Style(s.Grow(1), s.TextColor(s.Palette.TextMuted))
							ui.Button(locales.SettingsRemoteUnbindBtn()).OnClick(func() {
								if svc == nil {
									return
								}
								if err := svc.OAuthBindingDelete(api.OAuthBindingDelete{
									Provider: b.Provider, Subject: b.Subject,
								}); err != nil {
									showError(globalWin, err)
									return
								}
								refreshBindings()
							})
						})
					})
				})
			})
			ui.Field("", func() {
				if os.Getenv(api.RemoteTrustProxyEnv) == "1" {
					ui.Text(locales.SettingsRemoteTrustProxyEnabled())
				} else {
					ui.Text(locales.SettingsRemoteTrustProxyDisabled())
				}
			})
		})
	}

	adaptivePane := func() {
		ui.Form(func() {
			ui.Field(locales.SettingsLabelAdaptiveEnabled(), func() {
				ui.Switch(adaptiveEnabled, "")
			})
			ui.Show(adaptiveOn, func() {
				ui.Field(locales.SettingsLabelAdaptiveConcurrency(), func() {
					ui.Switch(adaptiveConcurrency, "")
				})
				ui.Show(adaptiveConcurrencyOn, func() {
					ui.Field(locales.SettingsLabelAdaptiveMinConcurrency(), func() {
						ui.TextInput(adaptiveMin).Placeholder(locales.SettingsAdaptiveMinPlaceholder())
					})
					ui.Field(locales.SettingsLabelAdaptiveMaxConcurrency(), func() {
						ui.TextInput(adaptiveMax).Placeholder(locales.SettingsAdaptiveMaxPlaceholder())
					})
				})
				ui.Field(locales.SettingsLabelAdaptiveRetry(), func() {
					ui.Switch(adaptiveRetry, "")
				})
				ui.Field(locales.SettingsLabelMultiSource(), func() {
					ui.Switch(multiSource, "")
				})
				ui.Field(locales.SettingsLabelResetSourceProfiles(), func() {
					ui.Button(locales.SettingsResetSourceProfilesBtn()).OnClick(func() {
						showConfirmDialog(globalWin,
							locales.SettingsResetSourceProfilesConfirmTitle(),
							locales.SettingsResetSourceProfilesConfirmMessage(),
							locales.SettingsResetSourceProfilesBtn(),
							func() {
								if err := svc.ResetSourceProfiles(); err != nil {
									showError(globalWin, err)
								}
							})
					})
				})
			})
		})
	}

	return ui.Column().Style(s.Gap(12)).Children(func() {
		ui.Tabs(tab,
			locales.SettingsTabGeneral(),
			locales.SettingsTabDownload(),
			locales.SettingsTabLimit(),
			locales.SettingsTabNetwork(),
			locales.SettingsTabBittorrent(),
			locales.SettingsTabAdaptive(),
			locales.SettingsTabRemote(),
			locales.SettingsTabAbout(),
		)
		ui.ScrollView().Style(s.Grow(1), s.MinHeight(360)).Children(func() {
			ui.TabPanels(tab, generalPane, downloadPane, limitPane, networkPane, bittorrentPane,
				adaptivePane, remotePane, aboutPane)
		})
	})
}

// unitRow 是一条「输入框 + 右侧单位」的行(例如分块大小 "4 MB")。
func unitRow(sig *ui.Signal[string], unit string) {
	ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
		ui.TextInput(sig).Style(s.Grow(1))
		ui.Text(unit).Style(s.TextColor(s.Palette.TextMuted))
	})
}

// remoteModeLabel 把契约层模式映射成当前语言的显示标签。
func remoteModeLabel(mode string) string {
	if mode == api.RemoteModeAPIStatic {
		return locales.SettingsRemoteModeStatic()
	}
	return locales.SettingsRemoteModeAPI()
}

func remoteModeFromLabel(lbl string) (string, bool) {
	switch lbl {
	case locales.SettingsRemoteModeAPI():
		return api.RemoteModeAPI, true
	case locales.SettingsRemoteModeStatic():
		return api.RemoteModeAPIStatic, true
	}
	return "", false
}

// isLoopbackHostUI 判定监听地址是否回环，口径与引擎侧 remotehttp 一致：
// 空值、localhost、回环 IP 都是回环；其余（含域名）按非回环处理，需要确认。
func isLoopbackHostUI(host string) bool {
	if host == "" || host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// proxyModeLabel 返回代理模式在当前语言下的显示标签。
func proxyModeLabel(m api.ProxyMode) string {
	switch m {
	case api.ProxyModeSystem:
		return locales.SettingsProxyModeSystem()
	case api.ProxyModeDisabled:
		return locales.SettingsProxyModeDisabled()
	case api.ProxyModeManual:
		return locales.SettingsProxyModeManual()
	}
	return locales.SettingsProxyModeSystem()
}

// formatSeedRatio 用最短十进制形式显示分享率,避免默认 2 显示成 "2.000000"。
func formatSeedRatio(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// sortLabel 返回任务排序方式在当前语言下的显示标签。
func sortLabel(s api.TaskSort) string {
	switch s {
	case api.SortCreatedDesc:
		return locales.SettingsSortCreatedDesc()
	case api.SortCreatedAsc:
		return locales.SettingsSortCreatedAsc()
	case api.SortNameAsc:
		return locales.SettingsSortNameAsc()
	case api.SortNameDesc:
		return locales.SettingsSortNameDesc()
	case api.SortCompletedDesc:
		return locales.SettingsSortCompletedDesc()
	case api.SortCompletedAsc:
		return locales.SettingsSortCompletedAsc()
	}
	return locales.SettingsSortCreatedDesc()
}

// buildLanguageSelect 构造「设置 → 语言」下拉框。选项按 i18n.Languages()
// 顺序排列(第一个是源语言 zh-Hans),显示名用 i18n.Autonym——每种语言
// 用它自己的名字,例如对日文 UI 来说,英文条目显示 "English" 而不是
// "英文"。变更先让本进程 mygo.App 切换语言,再通过 persist 写回
// svc.SaveSettings,业务进程随后推送 language 控制消息触发本进程 applyLanguage。
func buildLanguageSelect(persist func()) ui.Element {
	tags := orderedLanguages()
	opts := make([]string, 0, len(tags))
	labelToTag := map[string]string{}
	for _, tag := range tags {
		lbl := languageLabel(tag)
		opts = append(opts, lbl)
		labelToTag[lbl] = tag
	}
	// 初始值就是当前语言的标签:建视图那一次 Watch 只登记不写回(见
	// watchChange),所以程序化摆位既不会把本进程的语言改成另一门
	// (例如设置里 Language 为空、当前界面是英文时的反向覆盖),也不会
	// 凭空多存一次设置。
	// 设置里的 Language 为空表示「跟随系统」,此时下拉框要显示当前实际
	// 显示的语言(mygo 已经按用户的系统语言挑好了),而不是列表第一项。
	cur := i18n.Match([]string{GlobalSettings.Language}, tags)
	if cur == "" && strings.TrimSpace(GlobalSettings.Language) == "" {
		cur = i18n.Match([]string{mygo.App.Locale()}, tags)
	}
	if cur == "" && len(tags) > 0 {
		cur = tags[0]
	}
	lang := ui.NewSignal(languageLabel(cur))
	watchChange(lang, func(lbl string) {
		tag, ok := labelToTag[lbl]
		if !ok {
			return
		}
		GlobalSettings.Language = tag
		// 本进程先切:契约层的语言控制消息不携带语言标签(见
		// api.Message),UI 只能靠自己知道切成了什么。SaveSettings 的
		// 应答与随后到达的控制消息谁先到不确定,不能等回调再切。
		mygo.App.SetLocale(tag)
		persist()
	})
	return ui.Select(lang, opts)
}

// languageOrder 是语言下拉框的展示顺序。
//
// i18n.Languages() 的顺序来自目录文件的嵌入顺序(源语言在前,其余按文件名
// 字母序),直接拿来当菜单顺序会变成「简体中文 / Deutsch / English / …」。
// 这里给一份固定次序,目录里新增的、不在这份清单里的语言按字母序补在后面。
var languageOrder = []string{"zh-Hans", "zh-Hant", "en", "ja", "de", "ru"}

// orderedLanguages 返回按 languageOrder 排好的语言列表。
func orderedLanguages() []string {
	langs := i18n.Languages()
	out := make([]string, 0, len(langs))
	seen := make(map[string]bool, len(langs))
	for _, want := range languageOrder {
		for _, tag := range langs {
			if tag == want && !seen[tag] {
				seen[tag] = true
				out = append(out, tag)
			}
		}
	}
	rest := make([]string, 0, len(langs))
	for _, tag := range langs {
		if !seen[tag] {
			rest = append(rest, tag)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// languageLabel 返回语言下拉框里某个 tag 的显示名。i18n.Autonym 对少数
// CLDR 没有数据的 tag 会返回空串,这里退回 tag 本身,避免出现空选项。
func languageLabel(tag string) string {
	if tag == "" {
		return ""
	}
	if lbl := i18n.Autonym(tag); lbl != "" {
		return lbl
	}
	return tag
}

// diskSpaceAt 返回 path 所在文件系统的剩余可用字节数。
func diskSpaceAt(path string) string {
	if path == "" {
		return locales.MainStatusDiskUnset()
	}
	dir := filepath.Dir(path)
	if dir == "" {
		dir = "."
	}
	free, total, err := diskstat.Usage(dir)
	if err != nil {
		return locales.MainStatusDiskError(err.Error())
	}
	return locales.MainStatusDiskFormat(formatBytes(free), formatBytes(total))
}

// formatRemainingTime 将剩余秒数渲染为简短的中文字符串。
func formatRemainingTime(secs int) string {
	if secs <= 0 {
		return "--"
	}
	if secs < 60 {
		return locales.TimeSeconds(strconv.Itoa(secs))
	}
	m := secs / 60
	s := secs % 60
	if m < 60 {
		// 中文/日文通常不需要精确到秒,这里直接用「分」为最小单位;
		// 其它语言也复用「分」模板,只输出整数分即可。
		_ = s
		return locales.TimeMinutes(strconv.Itoa(m))
	}
	h := m / 60
	m = m % 60
	return locales.TimeHoursMinutes(strconv.Itoa(h), strconv.Itoa(m))
}

// buildRPCTransportSelect 构造「设置 → 通用 → 连接协议」下拉框。
//
// 业务进程每个 UI 会话只启动一种传输服务（按保存的设置选择），不再同时
// 运行 gRPC 与 HTTP，因此这里只负责落盘选择：保存后当前连接保持原协议，
// 新协议在下次打开界面（新的 UI 会话）时生效。所选设置与当前实际连接的
// 协议不一致时，状态行提示需要重新打开界面。
func buildRPCTransportSelect(svc rpc.Client, persist func()) ui.Element {
	// 归一已经在业务侧做过，这里只防 UI 侧残留的空值。
	if GlobalSettings.RpcTransport != rpc.TransportHTTP {
		GlobalSettings.RpcTransport = rpc.TransportGRPC
	}

	reporter, hasReporter := svc.(rpc.TransportReporter)

	statusText := func() string {
		if !hasReporter {
			return ""
		}
		if reporter.Transport() != GlobalSettings.RpcTransport {
			return locales.SettingsRpcRestartHint()
		}
		return rpcTransportStatus(reporter)
	}

	status := ui.NewSignal(statusText())

	optionLabel := rpcTransportOptionLabel
	tagOf := func(label string) string {
		if label == optionLabel(rpc.TransportHTTP) {
			return rpc.TransportHTTP
		}
		return rpc.TransportGRPC
	}

	last := GlobalSettings.RpcTransport
	sel := ui.NewSignal(optionLabel(GlobalSettings.RpcTransport))
	watchChange(sel, func(label string) {
		tag := tagOf(label)
		if tag == last {
			return
		}
		// 协议切换不再需要确认新协议可连：业务侧下次会话才会按新设置启动
		// 对应服务，这里只把选择写回设置并刷新状态行提示。
		last = tag
		GlobalSettings.RpcTransport = tag
		persist()
		status.Set(statusText())
	})

	return ui.Column().Style(s.Gap(4)).Children(func() {
		ui.Select(sel, []string{optionLabel(rpc.TransportGRPC), optionLabel(rpc.TransportHTTP)})
		ui.Text(status).Style(s.FontSize(11), s.Italic(true), s.TextColor(s.Palette.TextMuted))
	})
}

// rpcTransportOptionLabel 是下拉框里某个协议对应的显示文案。
func rpcTransportOptionLabel(tag string) string {
	if tag == rpc.TransportHTTP {
		return locales.SettingsRpcHttp()
	}
	return locales.SettingsRpcGrpc()
}

// rpcTransportStatus 返回「当前实际在用哪种协议」的说明文案。
func rpcTransportStatus(tr rpc.TransportReporter) string {
	if tr == nil {
		return ""
	}
	if tr.Transport() == rpc.TransportHTTP {
		return locales.SettingsRpcUsingHTTP()
	}
	return locales.SettingsRpcUsingGrpc()
}
