// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// lgdm（lgo_download_manager）默认作为托盘主进程运行。整个应用拆成三个
// 进程：
//
//  1. 托盘主进程（本程序）：常驻系统托盘、单实例锁与 URL 转发、浏览器
//     handoff、UI 子进程管理与下载引擎子进程监督。主 goroutine 交给
//     mygo 的事件循环——托盘要在 mygo App 就绪后才能创建（见 internal/tray
//     的包注释）。
//  2. UI 子进程（同目录独立 lgdm-ui）：只包含窗口、设置与对话框，经
//     internal/rpc 连回托盘主进程。
//  3. 下载引擎子进程（同目录独立 lgdm-engine）：承载 SQLite store、
//     scheduler、协议/BitTorrent、设置与 appservice；由托盘按需拉起，
//     在没有 UI 会话且没有活动任务时释放。
//
// 另有同目录独立 lgdm-tui：仅在用户执行 `lgdm tui` / `lgdm config tui`
// 时由本程序转交启动，提供不依赖图形界面的终端任务与设置管理。
//
// 托盘进程刻意不链接 internal/ui、store、scheduler、engine、protocol、
// bittorrent 或 appservice：这些都在对应子进程里。托盘只保留 mygo 托盘
// 运行时、UI 进程管理与引擎 RPC 客户端，空闲释放引擎后常驻内存很小。
//
// 浏览器接力有两条通道，扩展侧按这个优先级尝试：
//
//  1. 本地端口（internal/handoff）：托盘主进程在 127.0.0.1 的候选端口
//     上收 JSON 请求，不弹确认框、不开标签页、不依赖额外安装；
//  2. URL scheme（本文件的最后手段）：lgom://download?url=<encoded>
//     [&name=<encoded>[&ua=<encoded>[&headers=<encoded>[&cookies=<encoded>]]]]
//     —— 能冷启动客户端，但浏览器会弹「打开 LGOM？」确认框。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/egoist/mygo"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/downloaddir"
	"lgo_download_manager/internal/enginemgr"
	"lgo_download_manager/internal/handoff"
	"lgo_download_manager/internal/limitswitch"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/postaction"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/tray"
	"lgo_download_manager/internal/uimgr"
	"lgo_download_manager/internal/urlkind"
	"lgo_download_manager/internal/urllauncher"
	"lgo_download_manager/internal/version"
	"lgo_download_manager/locales"
)

// memoryLimitBytes 是 Go 运行时的软内存上限（GOMEMLIMIT）。
//
// Go 默认不限制内存：GC 的触发目标是「活跃堆 × (1+GOGC/100)」，一个
// 正在做 BT + 多路分片下载的进程，这部分虚高可以轻松达到几十到上百 MB。
// SetMemoryLimit 是软上限——接近或超过时运行时会更积极地回收，不会像
// 硬限制那样直接 OOM。256 MiB 对下载管理器是很宽裕的常驻目标，
// 极端场景下只表现为 CPU 略增而不是失败。
const memoryLimitBytes = 256 << 20

// gcPercent 把 GC 触发阈值从默认 100% 压到 50%：每次回收后堆只允许
// 再涨到活跃堆的一半。代价是约 5-10% 的额外 CPU，换来显著更低的常驻堆。
const gcPercent = 50

// pprofAddr 是 --debug 时 pprof 端点的监听地址，只绑定回环地址，
// 不对外暴露进程内部状态。
const pprofAddr = "127.0.0.1:6060"

// handoffInfoFile 是本地端口通道的发现文件（落在 --config 目录）：
// 记录实际监听的端口,供排障与其它本机工具读取。浏览器扩展不读它,
// 扩展是探测 handoff.PortCandidates 那几个固定端口来发现业务进程的。
const handoffInfoFile = "handoff.json"

// startupMode 描述托盘进程的启动参数。autostart 标记旧版 --autostart
// 兼容参数；新版登录自启由 mygo 命令行标记识别。两者都只用于日志，
// 初始是否展示窗口由持久化的 StartMinimized 设置独立决定；只有显式
// noGUI 才改变后续 URL 请求的落地方式。
type startupMode struct {
	noGUI     bool
	autostart bool
}

// startUIOnLaunch 报告启动时是否应立即拉起 UI。初始窗口可见性只由
// StartMinimized 决定，不与登录自启标记绑定。
func (m startupMode) startUIOnLaunch(startMinimized bool) bool {
	return !m.noGUI && !startMinimized
}

// addURLDirectly 报告 URL 请求是否应跳过确认对话框直接 Add+Start。
func (m startupMode) addURLDirectly() bool {
	return m.noGUI
}

func main() {
	if rest, configDir, ok := configSubcommand(os.Args[1:]); ok {
		if args, isTUI := tuiSubcommandArgs(rest, configDir); isTUI {
			os.Exit(runTUICommand(args))
		}
		os.Exit(runConfigSubcommand(rest, configDir))
	}
	configureOpenAtLogin()

	// GC 约束必须在任何大块分配之前设好，越早生效越稳。软上限 + 更低
	// 的 GOGC 组合：光设 GOGC 会随活跃堆线性放大，光设软上限则堆只会
	// 在逼近上限时才被收紧；两者一起做，常驻堆更小也更平稳。
	debug.SetMemoryLimit(memoryLimitBytes)
	debug.SetGCPercent(gcPercent)

	configPath := flag.String("config", defaultConfigPath(), "directory for lgdm runtime files (db + logs)")
	noGUI := flag.Bool("no-gui", false, "start without spawning the UI child")
	openURL := flag.String("open-url", "", "download URL or local .torrent path (lgom://... or file path)")
	light := flag.Bool("light", false, "force lightweight mode (destroy UI on close)")
	debugFlag := flag.Bool("debug", false, "log to stderr instead of rotating file (also enables pprof on 127.0.0.1:6060)")
	remoteTrustProxy := flag.Bool("remote-trust-proxy", false, "trust X-Forwarded-For/Proto headers for the remote HTTP service (only enable behind a trusted reverse proxy)")
	autostartSilent := flag.Bool("autostart", false, "legacy OS login autostart flag (initial visibility follows the start-minimized setting)")
	ensureEngineFlag := flag.Bool("ensure-engine", false, "ask the running primary instance to ensure the download engine is running, then exit")
	rpcListen := flag.String("rpc-listen", "", "UI channel listen address (unix:<path> or tcp:<host:port>)")
	flag.Usage = func() {
		name := filepath.Base(os.Args[0])
		fmt.Fprintf(flag.CommandLine.Output(), "用法: %s [选项] [URL...]\n       %s config <命令> [参数...]  管理设置（无需 GUI）\n       %s tui                      终端界面管理任务与设置（无需 GUI）\n\n选项:\n", name, name, name)
		flag.PrintDefaults()
	}
	flag.Parse()
	startup := startupMode{noGUI: *noGUI, autostart: *autostartSilent}

	// UI 通道的监听地址：命令行优先，其次环境变量 LDM_RPC_LISTEN，
	// 都没有时由 uimgr 自动生成 unix socket 路径。uimgr 在 Start() 时
	// 读取这个变量，并把最终地址透传给 UI 子进程。
	if *rpcListen != "" {
		os.Setenv(uimgr.EnvRPCListen, *rpcListen)
	}

	// 把 --debug 通过环境变量传给即将拉起的 UI / 引擎子进程,
	// 让子进程日志也走 stderr,而不是悄悄落到文件里。
	if *debugFlag {
		os.Setenv(logging.EnvDebug, "1")
	}

	childDebug := os.Getenv(logging.EnvDebug) == "1"
	debugEnabled := childDebug || *debugFlag
	// 日志与 db 落在同一目录:用户传 --config 时跟 --config,否则跟 defaultConfigPath()。
	// 这样运维上 db 与 log 总在同一处,便于打包收集。
	logDir := *configPath
	if logDir == "" {
		logDir = "."
	}
	// 独立 lgdm-ui / lgdm-engine 没有主程序命令行参数，靠这个环境变量
	// 找到同一份轮转日志。
	os.Setenv(logging.EnvLogDir, logDir)
	logLevel := slog.LevelInfo
	logToStderr := false
	if debugEnabled {
		logLevel = slog.LevelDebug
		if logging.AttachParentConsole() {
			logToStderr = true
		}
	}
	if err := logging.InitLevel(logLevel, pickLogTarget(logToStderr, logDir)); err != nil {
		fmt.Fprintf(os.Stderr, "logging init: %v\n", err)
		os.Exit(1)
	}
	defer logging.Close()

	logging.Printf("lgdm %s", version.String())

	// 角色边界：UI 与下载引擎各有独立入口，误用本程序扮演这些角色时
	// 必须明确失败，而不是继续按托盘逻辑启动。
	if os.Getenv(rpc.EnvUIChild) == "1" {
		fmt.Fprintln(os.Stderr, "lgdm: UI 角色已迁移到独立进程 lgdm-ui；请改用同目录的 lgdm-ui 可执行文件")
		os.Exit(2)
	}
	if os.Getenv(rpc.EnvEngineChild) == "1" {
		fmt.Fprintln(os.Stderr, "lgdm: 下载引擎角色已迁移到独立进程 lgdm-engine；请改用同目录的 lgdm-engine 可执行文件")
		os.Exit(2)
	}

	// 收集打开参数：--open-url 与位置参数两种来源都支持 lgom:// URL、
	// 本地 .torrent 路径与 file:// 形式的种子地址。
	var urls []string
	if *openURL != "" {
		urls = append(urls, normalizeOpenArg(*openURL))
	}
	for _, arg := range flag.Args() {
		if isOpenArg(arg) {
			urls = append(urls, normalizeOpenArg(arg))
		}
	}

	// 单实例锁：第二个实例只负责把 URL 转发给已运行实例。
	isPrimary, release, err := urllauncher.AcquireLock()
	if err != nil {
		logging.Fatalf("urllauncher: %v", err)
	}
	if !isPrimary {
		if *ensureEngineFlag {
			if err := urllauncher.SendEnsureEngine(); err != nil {
				logging.Printf("failed to forward ensure-engine request: %v", err)
				os.Exit(1)
			}
			logging.Println("forwarded ensure-engine request to primary instance")
			os.Exit(0)
		}
		if len(urls) > 0 {
			// 逐个转发并汇总:首个失败不应丢弃后续 URL。
			var failed int
			for _, u := range urls {
				if err := urllauncher.SendURL(u); err != nil {
					logging.Printf("failed to forward URL %q: %v", u, err)
					failed++
				}
			}
			if failed > 0 {
				logging.Printf("failed to forward %d of %d URL(s) to the primary instance", failed, len(urls))
				os.Exit(1)
			}
			logging.Printf("forwarded %d URL(s) to primary instance", len(urls))
		} else {
			logging.Println("another instance is already running")
		}
		os.Exit(0)
	}
	defer release()

	// --debug 时在主实例上顺手起 pprof：没有 profile 数据就只能凭感觉调
	// 内存参数。只绑 127.0.0.1，端口被占用时只记日志、不影响启动。
	if debugEnabled {
		startPprof()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// 远程服务启用时引擎必须常驻；只在主动退出流程里抑制「崩溃重拉」。
	var shuttingDown atomic.Bool

	// 下载引擎管理器：启动时拉起一次引擎拿到权威设置（语言、UI 连接协议
	// 等），之后由 WatchIdle 在无 UI 且无活动任务时释放子进程，有请求/打开
	// UI 时再按需拉起。
	eng := enginemgr.New(enginemgr.Config{
		ConfigDir:        *configPath,
		Light:            *light,
		RemoteTrustProxy: *remoteTrustProxy,
	})
	if *remoteTrustProxy {
		// 同理，设置页显示「反代信任已启用」；引擎侧的实现在 CLI 参数里。
		_ = os.Setenv(api.RemoteTrustProxyEnv, "1")
	}
	if err := eng.Ensure(ctx); err != nil {
		logging.Fatalf("engine: %v", err)
	}
	cur := eng.Settings()
	logging.SetLevel(logging.ParseLevel(cur.LogLevel))
	if startup.autostart {
		logging.Println("started by OS login autostart")
	}
	trayTracker := tray.NewTracker()

	ensureEngine := func() error {
		ensureCtx, ensureCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer ensureCancel()
		if err := eng.Ensure(ensureCtx); err != nil {
			return err
		}
		go syncTrayStatus(eng, trayTracker)
		return nil
	}

	// 引擎退出回调：远程服务开着时引擎是常驻进程，意外崩溃必须自动重拉，
	// 否则远程口一直闪断。主动退出（shutdown 已置位）时不重拉。
	eng.SetOnExit(func() {
		trayTracker.Reset()
		tray.UpdateStatus(tray.Status{})
		if !eng.Settings().RemoteEnabled || shuttingDown.Load() || ctx.Err() != nil {
			return
		}
		logging.Println("tray: engine exited while remote service enabled, restarting")
		time.AfterFunc(2*time.Second, func() {
			if shuttingDown.Load() || ctx.Err() != nil || !eng.Settings().RemoteEnabled {
				return
			}
			if err := ensureEngine(); err != nil {
				logging.Printf("tray: restart engine for remote service: %v", err)
			}
		})
	})

	// UI 管理器：在托盘进程内起 UI 通道服务并拉起独立 lgdm-ui；业务调用
	// 与事件流由 enginemgr 转发到下载引擎子进程。
	uim := uimgr.New(eng)
	uim.SetSettings(cur)
	// 引擎握手/保存设置后同步给 uimgr：下次启动 UI 会话时按新协议启动
	// 服务，语言变更同时触发托盘与 UI 的本地化刷新。
	eng.SetOnSettings(func(s api.Settings) {
		logging.SetLevel(logging.ParseLevel(s.LogLevel))
		uim.SetSettings(s)
		uim.SetLanguage(s.Language)
		syncOpenAtLogin(s.AutoStart)
		tray.SyncLimitEnabled(limitswitch.Enabled(s))
	})
	// 语言切到 mygo 官方 i18n:权威 Language 交给 mygo.App.SetLocale,本进程
	// 所有 locales.* 文案与原生控件都跟着 App.Locale() 走。UI 在「设置」里
	// 切语言时保存设置经引擎回调 updateSettings → uim.SetLanguage 触发这里;
	// 托盘菜单由 OnLocaleChanged 重建(SetLocale 是投递到主线程的,直接调
	// tray.Reload 可能还读到旧语言)。
	mygo.App.SetLocale(cur.Language)
	uim.OnLanguageChanged(func(lang string) {
		mygo.App.SetLocale(lang)
	})
	mygo.App.OnLocaleChanged(func(string) { tray.Reload() })
	// 同步 curLang 到 uimgr:冷启动场景握手时的 get_settings 快照会携带
	// Language,这里提前置好,避免 UI 起来后 SetLanguage 因 curLang 与
	// s.Language 相等而误判"无变更"。
	uim.SetLanguage(cur.Language)

	// 空闲回收：UI 关闭且没有活动任务连续达到宽限期后释放引擎子进程。
	go eng.WatchIdle(ctx, uim.Running)

	// handleRequest 是「本地端口」与「lgom:// URL」两条通道共用的落地逻辑:
	// 把一条下载请求的预填值交给 UI 子进程的「新建下载任务」对话框,任务
	// 提交由用户在该对话框中确认后触发;与 UI 内点「新建任务」按钮走的是
	// 同一条 IPC + 客户端 AddTask/Start 路径,只在是否预填
	// URL/Name/UA/Cookies 上不同。
	//
	// --no-gui 模式下没有 UI 实例:此时回退到原先的「直接 Add+Start」,
	// 由引擎子进程完成全部业务;登录自启标记不应改变之后交接请求的交互
	// 语义,否则登录自启实例会把扩展请求静默入队。
	//
	// 返回错误表示这条请求没有被业务进程接收(例如引擎或 UI 弹不出来),本地
	// 端口通道会把它作为 {"ok":false,…} 回给扩展,扩展据此退到下一个通道。
	handleRequest := func(req *urllauncher.DownloadRequest) error {
		logging.Printf("queueing download request: %s", req.URL)
		// 只有显式 --no-gui 才绕过 UI 直接 Add+Start。登录自启标记不影响
		// 后续扩展/URL 请求，仍应拉起 UI 并弹出确认对话框。
		if startup.addURLDirectly() {
			addAndStartFromURL(ctx, eng, eng.Settings(), req)
			return nil
		}
		if err := ensureEngine(); err != nil {
			return fmt.Errorf("cannot start download engine: %w", err)
		}
		if err := uim.SendShowAddTask(api.ShowAddTaskParams{
			URL:     req.URL,
			Name:    req.Name,
			UA:      req.UA,
			Headers: req.Headers,
			Cookies: req.Cookies,
		}); err != nil {
			return fmt.Errorf("cannot show add-task dialog: %w", err)
		}
		return nil
	}

	handleDownloadURL := func(raw string) {
		req, err := downloadRequestFromArg(raw)
		if err != nil {
			logging.Printf("invalid download source: %v", err)
			return
		}
		if err := handleRequest(req); err != nil {
			logging.Printf("hand-off for %s failed: %v", req.URL, err)
		}
	}

	// 启动单实例转发服务：供其他实例投递新下载请求，或由 TUI 转发的
	// `--ensure-engine` 请求按需拉起引擎。
	go func() {
		if err := urllauncher.ListenAndServeControl(handleDownloadURL, func() {
			go func() {
				if err := ensureEngine(); err != nil {
					logging.Printf("ensure-engine request: %v", err)
				}
			}()
		}); err != nil {
			logging.Printf("urllauncher server error: %v", err)
		}
	}()

	// 本地端口通道：浏览器扩展的首选交接方式（不弹确认框、不开标签页、
	// 也不需要用户在本地装任何组件），直接投递下载请求；扩展侧按
	// 「本地端口 → lgom:// URL」的顺序尝试，所以这里失败
	// 只降级、不致命（扩展会退到 URL 协议，那条路仍能冷启动业务进程）。
	//
	// 与 URL 通道的差别只在参数怎么送过来：端口通道是 JSON 正文，
	// URL 通道是 lgom:// 查询串，落地路径完全共用 handleRequest。
	if hs, err := handoff.Start(func(r handoff.Request) error {
		return handleRequest(&urllauncher.DownloadRequest{
			URL:     r.URL,
			Name:    r.Name,
			UA:      r.UA,
			Headers: r.Headers,
			Cookies: r.Cookies,
		})
	}); err != nil {
		logging.Printf("handoff: local port unavailable, extensions will fall back: %v", err)
	} else {
		logging.Printf("handoff: listening on 127.0.0.1:%d", hs.Port())
		// 发现文件只为排障与其它本机工具服务（扩展是探测固定候选端口的,
		// 不读这个文件）；写失败不影响通道本身。
		if err := hs.WriteInfo(filepath.Join(logDir, handoffInfoFile)); err != nil {
			logging.Printf("handoff: write %s: %v", handoffInfoFile, err)
		}
		defer hs.Close()
	}

	// 处理通过 --open-url / 位置参数传入的 URL（主进程本地触发）。
	for _, u := range urls {
		handleDownloadURL(u)
	}

	// 退出信号：托盘进程同时监听 SIGINT/SIGTERM 和托盘「退出」菜单。
	// 两者都只投递一次退出请求，走同一条优雅退出路径
	// （cancel → uim.Close → engine graceful stop → tray.Stop → mygo.App.Quit）。
	// 用关闭通道而不是发送值：主 goroutine（mygo 事件循环）与收尾
	// goroutine 都要在同一时刻被唤醒，发送只能叫醒其中一个。
	quit := make(chan struct{})
	var quitOnce sync.Once
	requestQuit := func() { quitOnce.Do(func() { close(quit) }) }

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigs
		requestQuit()
	}()

	// 托盘:常驻托盘进程;Open 拉起/显示 UI（先确保引擎可用）,
	// Quit 投递与 SIGINT/SIGTERM 等价的退出请求。
	// mygo 要求托盘在应用就绪之后创建（NewTray 会 panic），
	// 就绪回调在主线程上执行。
	mygo.App.WhenReady(func() {
		syncOpenAtLogin(cur.AutoStart)
		if !startup.autostart && mygo.App.WasOpenedAtLogin() {
			logging.Println("started by OS login autostart")
		}
		tray.Start(tray.Callbacks{
			Open: func() {
				go func() {
					if err := ensureEngine(); err != nil {
						logging.Printf("tray: cannot open UI, download engine unavailable: %v", err)
						return
					}
					uim.Open()
				}()
			},
			NewTask: func() {
				go func() {
					if err := ensureEngine(); err != nil {
						logging.Printf("tray: cannot open new-task dialog, download engine unavailable: %v", err)
						return
					}
					if err := uim.SendShowAddTask(api.ShowAddTaskParams{}); err != nil {
						logging.Printf("tray: cannot show new-task dialog: %v", err)
					}
				}()
			},
			PauseAll: func() {
				go pauseAllFromTray(eng)
			},
			ResumeAll: func() {
				go resumeAllFromTray(eng)
			},
			LimitEnabled: func() bool {
				return limitswitch.Enabled(eng.Settings())
			},
			ToggleLimit: func() {
				go func() {
					if err := toggleLimitFromTray(eng); err != nil {
						logging.Printf("tray: toggle speed limit: %v", err)
					}
					tray.Reload()
				}()
			},
			Settings: func() {
				go func() {
					if err := ensureEngine(); err != nil {
						logging.Printf("tray: cannot open settings, download engine unavailable: %v", err)
						return
					}
					if err := uim.SendShowSettings(); err != nil {
						logging.Printf("tray: cannot show settings: %v", err)
					}
				}()
			},
			Quit: func() {
				go requestQuitWithConfirm(eng, requestQuit)
			},
		})
		go watchTrayStatus(ctx, eng, trayTracker, requestQuit)
		go syncTrayStatus(eng, trayTracker)
	})

	// 默认拉起 UI(除非 -no-gui 或设置里开启了启动时最小化)。本进程的本地
	// --open-url / 位置参数 URL 在 uim 起来之前就已经被上面循环处理——
	// SendShowAddTask 会把消息放进控制通道的缓冲里，UI 连上来之后照常收到。
	//
	// 登录自启标记只影响日志，初始窗口可见性跟随 StartMinimized；隐藏时
	// 保留引擎监督与系统托盘，等用户点托盘「显示窗口」或由扩展/URL 请求
	// 按需打开 UI。
	if startup.startUIOnLaunch(cur.StartMinimized) {
		if err := uim.Start(); err != nil {
			logging.Printf("uimgr: cannot start UI child: %v", err)
		}
	}
	// 收尾只跑一次：mygo 事件循环结束与收到退出请求都会走到它。
	done := make(chan struct{})
	var stopOnce sync.Once
	shutdown := func() {
		stopOnce.Do(func() {
			defer close(done)
			shuttingDown.Store(true)
			logging.Println("shutting down...")
			// 先停掉空闲巡检与 UI 子进程，再优雅关闭引擎（引擎内部会
			// PauseAll 落盘 Paused 并 CloseBittorrent；若超时则强杀，
			// 残余 Downloading 由下次引擎启动的 ReclaimDownloadingTasks 回收）。
			cancel()
			uim.Close()
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
			if err := eng.Stop(stopCtx); err != nil {
				logging.Printf("enginemgr: stop engine: %v", err)
			}
			stopCancel()
			tray.Stop()
			// 让 mygo 的事件循环退出。App 根本没起来时（无显示会话）
			// IsReady 为 false，此时调用 Quit 会 panic，故先判断。
			if mygo.App.IsReady() {
				mygo.App.Quit()
			}
		})
	}

	// 主 goroutine 交给 mygo 的事件循环：托盘必须等 App 就绪才能创建，
	// 而 App.Run 只能在主 goroutine 上跑（见 internal/tray 的包注释）。
	// 收尾放在独立 goroutine：收到退出请求后先完成持久化，再让事件循环停下。
	go func() {
		<-quit
		shutdown()
	}()

	if err := mygo.App.Run(); err != nil {
		// 没有显示会话或缺 GTK4（例如 ssh / systemd 下直接跑业务进程）：
		// 托盘不可用，退化为「只有信号能退出」的无界面监督进程。
		logging.Printf("tray: mygo app unavailable, running without tray: %v", err)
		<-quit
		shutdown()
	}
	// 事件循环已经结束：等收尾真正跑完再返回。
	requestQuit()
	<-done
}

// configSubcommand 识别 `lgdm config ...`、`lgdm settings ...`、`lgdm tui ...`
// （以及前置 `-config DIR` 的写法），返回传给配置 CLI 的参数与可选的运行时目录。
// 未命中时 ok=false，按托盘主进程启动。
func configSubcommand(args []string) (rest []string, configDir string, ok bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-config" || a == "--config":
			if i+1 >= len(args) {
				return nil, "", false
			}
			configDir = args[i+1]
			i++
		case strings.HasPrefix(a, "-config="):
			configDir = strings.TrimPrefix(a, "-config=")
		case strings.HasPrefix(a, "--config="):
			configDir = strings.TrimPrefix(a, "--config=")
		case a == "config" || a == "settings" || a == "tui":
			return args[i:], configDir, true
		default:
			return nil, "", false
		}
	}
	return nil, "", false
}

// runConfigSubcommand 把配置子命令转交给同目录的 lgdm-engine 执行：托盘主进程
// 按架构边界不链接 store/settings，而引擎程序已经承载设置读写逻辑。
func runConfigSubcommand(rest []string, configDir string) int {
	// Windows 的 GUI 子系统程序从终端启动时先挂到父控制台，让子进程输出可见。
	_ = logging.AttachParentConsole()
	exe, err := enginemgr.ResolveExecutable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "lgdm config: %v\n", err)
		return 1
	}
	args := []string{"config"}
	if configDir != "" {
		args = append(args, "--config", configDir)
	}
	if len(rest) > 0 {
		switch rest[0] {
		case "config", "settings":
			args = append(args, rest[1:]...)
		default:
			// tui 已在上游转交 lgdm-tui，这里仅为兼容保留透传。
			args = append(args, rest...)
		}
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "lgdm config: 启动 %s 失败: %v\n", exe, err)
		return 1
	}
	return 0
}

// tuiSubcommandArgs 从 `lgdm tui ...` 或 `lgdm config tui ...` 中提取传给
// 独立 lgdm-tui 的参数；不是 TUI 调用时返回 false。
func tuiSubcommandArgs(rest []string, configDir string) ([]string, bool) {
	if len(rest) == 0 {
		return nil, false
	}
	var tail []string
	switch rest[0] {
	case "tui":
		tail = rest[1:]
	case "config", "settings":
		if configFirstPositional(rest[1:]) != "tui" {
			return nil, false
		}
		tail = rest[1:]
	default:
		return nil, false
	}
	args := make([]string, 0, len(tail)+2)
	if configDir != "" {
		args = append(args, "--config", configDir)
	}
	args = append(args, tail...)
	return args, true
}

// configFirstPositional 找出配置子命令的第一个位置参数（跳过 -config 的值）。
func configFirstPositional(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		case a == "-config" || a == "--config":
			i++
		case strings.HasPrefix(a, "-config=") || strings.HasPrefix(a, "--config="):
		case strings.HasPrefix(a, "-"):
		default:
			return a
		}
	}
	return ""
}

// runTUICommand 把 TUI 会话转交给同目录的独立 lgdm-tui 可执行文件。
func runTUICommand(args []string) int {
	_ = logging.AttachParentConsole()
	exe, err := resolveTUIExecutable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "lgdm tui: %v\n", err)
		return 1
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "lgdm tui: 启动 %s 失败: %v\n", exe, err)
		return 1
	}
	return 0
}

func resolveTUIExecutable() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve self executable: %w", err)
	}
	return resolveTUIExecutableIn(filepath.Dir(self))
}

func resolveTUIExecutableIn(dir string) (string, error) {
	name := "lgdm-tui"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	candidate := filepath.Join(dir, name)
	info, err := os.Stat(candidate)
	if err != nil {
		return "", fmt.Errorf("找不到独立 TUI 程序 %s: %w", candidate, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s 不是普通文件", candidate)
	}
	return candidate, nil
}

// syncTrayStatus 用全量任务列表刷新托盘状态（初始启动、删除事件或引擎重启后）。
func syncTrayStatus(eng *enginemgr.Manager, tr *tray.Tracker) {
	if eng == nil || tr == nil || !eng.Running() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var res api.ListResult
	if err := eng.Call(ctx, api.MethodList, &api.ListParams{Filter: api.FilterAll}, &res); err != nil {
		logging.Printf("tray: refresh status: %v", err)
		return
	}
	tray.UpdateStatus(tr.SetTasks(res.Tasks))
}

// watchTrayStatus 订阅引擎事件流并实时更新托盘工具提示与状态图标。
func watchTrayStatus(ctx context.Context, eng *enginemgr.Manager, tr *tray.Tracker, onExit func()) {
	if eng == nil || tr == nil {
		return
	}
	evCh, unsub := eng.Events()
	defer unsub()
	actionTracker := postaction.NewTracker()
	var terminalOnce sync.Once
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-evCh:
			if !ok {
				return
			}
			if tray.NeedsSync(ev) {
				go syncTrayStatus(eng, tr)
				continue
			}
			tray.UpdateStatus(tr.Apply(ev))
			cur := eng.Settings()
			if cur.DesktopNotifications {
				if content, ok := tray.TaskNotification(ev); ok {
					go tray.ShowTaskNotification(content)
				}
			}
			runPostDownloadAction(cur, ev, actionTracker,
				postaction.Hooks{OnExit: onExit}, &terminalOnce)
		}
	}
}

// runPostDownloadAction 根据设置对完成事件执行完成后动作；退出/关机这类
// 终止性动作通过 terminalOnce 保证一个托盘会话内只触发一次。
func runPostDownloadAction(cur api.Settings, ev api.Event, tracker *postaction.Tracker, hooks postaction.Hooks, terminalOnce *sync.Once) {
	if !tracker.ShouldRun(ev) || ev.Task == nil {
		return
	}
	cfg := postaction.Config{
		Action: cur.PostDownloadAction,
		Script: cur.PostDownloadScript,
	}
	action := postaction.ParseAction(cfg.Action)
	if action == api.PostDownloadActionNone {
		return
	}
	task := *ev.Task
	run := func() {
		if err := postaction.Run(cfg, &task, hooks); err != nil {
			logging.Printf("post-download action %s failed for task %s: %v", action, task.ID, err)
		}
	}
	if action == api.PostDownloadActionExit || action == api.PostDownloadActionShutdown {
		if terminalOnce == nil {
			go run()
			return
		}
		terminalOnce.Do(func() { go run() })
		return
	}
	go run()
}

// activeTaskCountFromManager 统计托盘视角下的活动下载任务数。
func activeTaskCountFromManager(eng *enginemgr.Manager) (int, error) {
	if eng == nil || !eng.Running() {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	total := 0
	for _, filter := range []api.StatusFilter{api.FilterDownloading, api.FilterPending} {
		var res api.ListResult
		if err := eng.Call(ctx, api.MethodList, &api.ListParams{Filter: filter}, &res); err != nil {
			return 0, err
		}
		for _, tk := range res.Tasks {
			if tk != nil && (tk.Status == api.StatusDownloading || tk.Status == api.StatusPending) {
				total++
			}
		}
	}
	return total, nil
}

// requestQuitWithConfirm 在仍有活动下载且未关闭确认时弹框询问，确认后
// 才触发优雅退出。
func requestQuitWithConfirm(eng *enginemgr.Manager, quit func()) {
	if !eng.Settings().ConfirmBeforeExit {
		quit()
		return
	}
	count, err := activeTaskCountFromManager(eng)
	if err != nil {
		logging.Printf("tray: count active tasks before quit: %v", err)
		quit()
		return
	}
	if count == 0 {
		quit()
		return
	}
	res, err := mygo.Dialog.Message(mygo.MessageOptions{
		Type:               mygo.MessageQuestion,
		Title:              locales.ExitConfirmTitle(),
		Message:            locales.ExitConfirmTrayMessage(strconv.Itoa(count)),
		Buttons:            []string{locales.ExitConfirmQuitBtn(), locales.CommonCancel()},
		DefaultButton:      -1,
		CancelButton:       1,
		DestructiveButtons: []int{0},
		CheckboxLabel:      locales.ExitConfirmDontAsk(),
	})
	if err != nil {
		logging.Printf("tray: show exit confirm: %v", err)
		quit()
		return
	}
	if res.Button != 0 {
		return
	}
	if res.CheckboxChecked {
		s := eng.Settings()
		s.ConfirmBeforeExit = false
		saveCtx, saveCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := eng.Call(saveCtx, api.MethodSaveSettings, &s, &api.Empty{}); err != nil {
			logging.Printf("tray: persist confirm-before-exit: %v", err)
		}
		saveCancel()
	}
	quit()
}

// isOpenArg 判断命令行参数是否是程序接受的外部下载来源：lgom:// 协议 URL
// 或 BT 源（本地 .torrent 路径、file:// 种子地址、磁力链接、.torrent HTTP URL）。
func isOpenArg(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	return strings.HasPrefix(strings.ToLower(trimmed), "lgom://") || urlkind.IsBitTorrent(trimmed)
}

// normalizeOpenArg 把本地路径/ file:// 种子地址规范化成绝对路径，避免
// 第二实例转发时相对路径落在不同工作目录下，也让引擎子进程能直接读取。
func normalizeOpenArg(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if path, ok := urlkind.LocalPath(trimmed); ok {
		if abs, err := filepath.Abs(path); err == nil {
			return abs
		}
		return path
	}
	return trimmed
}

// downloadRequestFromArg 把命令行/单实例转发收到的参数解析成下载请求。
func downloadRequestFromArg(raw string) (*urllauncher.DownloadRequest, error) {
	normalized := normalizeOpenArg(raw)
	if strings.HasPrefix(strings.ToLower(normalized), "lgom://") {
		return urllauncher.HandleURL(normalized)
	}
	if urlkind.IsBitTorrent(normalized) {
		return &urllauncher.DownloadRequest{URL: normalized}, nil
	}
	return nil, fmt.Errorf("unsupported download source: %s", raw)
}

// savePathFor 推导保存路径：URL 中指定的文件名 → 默认下载目录 + 推导名。
//
// BitTorrent 任务的保存路径是「任务目录」而不是单个文件:磁力链接按
// 链接里的 dn(没有则 infohash 前缀)、.torrent 按去掉后缀的文件名建目录,
// 种子内容随后下载到该目录之下。这与「新建任务」对话框里的推导规则
// 一致(见 urlkind.BittorrentDefaultDir)。
func savePathFor(s api.Settings, rawURL, name string) string {
	saveDir := s.DefaultSaveDir
	if saveDir == "" {
		saveDir = downloaddir.Default()
	}
	if urlkind.IsBitTorrent(rawURL) {
		if name == "" {
			name = urlkind.BittorrentDefaultDir(rawURL)
		}
		return filepath.Join(saveDir, urlkind.SafeDirName(name, "bt-task"))
	}
	name = urlkind.SanitizeFilename(name)
	if name == "" {
		name = urlkind.Filename(rawURL)
	}
	if name == "" {
		name = "download.bin"
	}
	return filepath.Join(saveDir, name)
}

// addAndStartFromURL 把一个 lgom:// 解析出的 DownloadRequest 直接落地到
// 引擎：探测协议（由引擎在 AddTask 中完成）、Add + Start。
//
// 仅在 --no-gui 这条路径上调用——没有 UI 可弹,托盘完成所有转发工作;
// 其它路径都走 uim.SendShowAddTask 让用户在对话框里确认。
func addAndStartFromURL(ctx context.Context, eng *enginemgr.Manager, cur api.Settings, req *urllauncher.DownloadRequest) {
	logging.Printf("adding download: %s", req.URL)

	auth := api.AuthOptions{
		UserAgent: req.UA,
		Cookies:   req.Cookies,
		Headers:   req.Headers,
	}

	tk, err := eng.AddTask(ctx, api.AddTaskInput{
		URL:          req.URL,
		SavePath:     savePathFor(cur, req.URL, req.Name),
		Auth:         auth,
		ChunkCount:   defaultChunks(cur.DefaultThreads),
		MinChunkSize: cur.MinChunkSize,
	})
	if err != nil {
		logging.Printf("failed to add task: %v", err)
		return
	}
	if err := eng.StartTask(ctx, tk.ID); err != nil {
		logging.Printf("failed to start task: %v", err)
	}
}

// toggleLimitFromTray 切换全局限速并通过引擎 RPC 持久化。
//
// 切换前先向引擎拉取最新设置：远程 Web 端可能刚改过限速，托盘缓存
// 未必是最新，直接基于旧快照切换会把对方的修改覆盖掉。
func toggleLimitFromTray(eng *enginemgr.Manager) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var cur api.Settings
	if err := eng.Call(ctx, api.MethodGetSettings, &api.Empty{}, &cur); err != nil {
		return err
	}
	s := limitswitch.Toggle(cur)
	return eng.Call(ctx, api.MethodSaveSettings, &s, &api.Empty{})
}

// pauseAllFromTray 通过引擎 RPC 暂停所有下载中/等待中的任务。
// 托盘进程刻意不链接调度器，只能走契约层调用。
func pauseAllFromTray(eng *enginemgr.Manager) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var res api.ListResult
	if err := eng.Call(ctx, api.MethodList, &api.ListParams{Filter: api.FilterAll}, &res); err != nil {
		logging.Printf("tray: pause all: list: %v", err)
		return
	}
	for _, tk := range res.Tasks {
		if tk.Status != api.StatusDownloading && tk.Status != api.StatusPending {
			continue
		}
		if err := eng.Call(ctx, api.MethodPause, &api.TaskRef{ID: tk.ID}, &api.Empty{}); err != nil {
			logging.Printf("tray: pause %s: %v", tk.ID, err)
		}
	}
}

// resumeAllFromTray 通过引擎 RPC 恢复所有已暂停的任务。
func resumeAllFromTray(eng *enginemgr.Manager) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var res api.ListResult
	if err := eng.Call(ctx, api.MethodList, &api.ListParams{Filter: api.FilterPaused}, &res); err != nil {
		logging.Printf("tray: resume all: list: %v", err)
		return
	}
	for _, tk := range res.Tasks {
		if tk.Status != api.StatusPaused {
			continue
		}
		if err := eng.Call(ctx, api.MethodStart, &api.TaskRef{ID: tk.ID}, &api.Empty{}); err != nil {
			logging.Printf("tray: resume %s: %v", tk.ID, err)
		}
	}
}

// defaultConfigPath 返回默认的配置目录(SQLite 与日志都落在它里面)。
//
// Windows 上默认值必须落在用户级数据目录,不能是相对路径:安装后
// 的 lgdm 会被 lgom:// 协议从任意工作目录拉起(资源管理器/浏览器的
// CWD 可能是 System32,普通用户不可写),相对路径会让冷启动直接
// 开库失败;即使能写,托盘实例与协议实例的工作目录不同也会落到两份
// 不同的库里,任务列表对不上。
//
// 其它平台沿用 XDG 风格的 ~/.config/lgo_download_manager:即便 CWD
// 是任意目录(例如 lgom:// 协议从 System32 拉起),也总能落在用户
// 自己的可写位置上。$HOME 不可用时回退到 ./,留给桌面环境/安装器决定。
func defaultConfigPath() string {
	if runtime.GOOS == "windows" {
		if dir := os.Getenv("LOCALAPPDATA"); dir != "" {
			return filepath.Join(dir, "lgo_download_manager")
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "lgo_download_manager")
	}
	return "."
}

// pickLogTarget 把 logging.InitLevel 的 dir 解析出来:
//   - stderr=true 时传 "",触发 InitLevel 走 stderr handler;
//   - 否则传 logDir,让日志落到配置目录里的 lgdm.log。
//
// 仅作为日志目标的归一化入口,本身没有副作用。
func pickLogTarget(stderr bool, logDir string) string {
	if stderr {
		return ""
	}
	return logDir
}

// startPprof 在 pprofAddr 上起一个独立的 pprof HTTP 服务（不污染
// http.DefaultServeMux），用于采集 heap/allocs/goroutine/profile 火焰图。
// 监听失败只记日志：profile 是排障能力，不该阻止主进程启动。
func startPprof() {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	ln, err := net.Listen("tcp", pprofAddr)
	if err != nil {
		logging.Printf("pprof: listen %s: %v", pprofAddr, err)
		return
	}
	logging.Printf("pprof: listening on http://%s/debug/pprof/", ln.Addr())
	go func() {
		if err := http.Serve(ln, mux); err != nil {
			logging.Printf("pprof: serve: %v", err)
		}
	}()
}

// defaultChunks 根据用户配置的默认线程数推导分块数；并发上下限与
// scheduler.AddTaskInput 默认对齐。
func defaultChunks(threads int) int {
	if threads <= 0 {
		return 4
	}
	if threads > 16 {
		return 16
	}
	return threads
}
