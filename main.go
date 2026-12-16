// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// lgdm（lgo_download_manager）默认作为业务主进程运行：
//
//  1. 业务主进程（默认）：SQLite store + 下载 scheduler + 托盘 +
//     URL 转发 socket server + UI 管理器（拉起 UI 子进程）。
//     主 goroutine 交给 mygo 的事件循环——托盘要在 mygo App 就绪后才能
//     创建（见 internal/tray 的包注释）。
//  2. UI 子进程：固定使用同目录的独立 lgdm-ui，不存在自我复刻回退。
//     UI 与托盘都跑 mygo（原生控件，CGO_ENABLED=0 可构建）；迁移记录见
//     docs/superpowers/plans/2026-12-10-mygo-ui-migration.md。
//
// 业务进程刻意不链接 internal/ui：窗口、对话框、分片马赛克等 UI 代码
// 全部留在 lgdm-ui 里。业务进程只保留托盘（internal/tray）所需的 mygo
// 运行时，省掉整包 UI 的代码段与包级初始化。找不到同目录 lgdm-ui 时
// uimgr 明确报错，而不是回退到业务二进制自我复刻。
//
// UI 子进程通过 gRPC 或 net/http 连回业务进程，关闭即由操作系统回收其
// 内存。业务进程拉起子进程时会把 rpc.EnvUIChild=1 与监听地址/token/
// 传输协议名一并注入；本进程见到该变量会直接退出并提示改用 lgdm-ui。
//
// 浏览器接力有两条通道，扩展侧按这个优先级尝试：
//
//  1. 本地端口（internal/handoff）：业务进程在 127.0.0.1 的候选端口上
//     收 JSON 请求，不弹确认框、不开标签页、不依赖额外安装；
//  2. URL scheme（本文件的最后手段）：lgom://download?url=<encoded>
//     [&name=<encoded>[&ua=<encoded>[&headers=<encoded>[&cookies=<encoded>]]]]
//     —— 能冷启动客户端，但浏览器会弹「打开 LGOM？」确认框。
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"runtime/debug"

	"github.com/egoist/mygo"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/appservice"
	"lgo_download_manager/internal/downloaddir"
	"lgo_download_manager/internal/handoff"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/scheduler"
	"lgo_download_manager/internal/settings"
	"lgo_download_manager/internal/store"
	"lgo_download_manager/internal/tray"
	"lgo_download_manager/internal/uimgr"
	"lgo_download_manager/internal/urlkind"
	"lgo_download_manager/internal/urllauncher"
	"lgo_download_manager/internal/version"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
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

const defaultDBFile = "lgdm.sqlite"

// handoffInfoFile 是本地端口通道的发现文件（落在 --config 目录）：
// 记录实际监听的端口,供排障与其它本机工具读取。浏览器扩展不读它,
// 扩展是探测 handoff.PortCandidates 那几个固定端口来发现业务进程的。
const handoffInfoFile = "handoff.json"

// startupMode 描述业务进程的启动参数。autostart 决定登录启动时是否立即
// 展示窗口，不能参与后续 URL 请求的交互决策；只有显式 noGUI 才改变请求
// 的落地方式。
type startupMode struct {
	noGUI     bool
	autostart bool
}

// startUIOnLaunch 报告业务进程启动时是否应立即拉起 UI。
func (m startupMode) startUIOnLaunch() bool {
	return !m.noGUI && !m.autostart
}

// addURLDirectly 报告 URL 请求是否应跳过确认对话框直接 Add+Start。
func (m startupMode) addURLDirectly() bool {
	return m.noGUI
}

func main() {
	// GC 约束必须在任何大块分配之前设好，越早生效越稳。软上限 + 更低
	// 的 GOGC 组合：光设 GOGC 会随活跃堆线性放大，光设软上限则堆只会
	// 在逼近上限时才被收紧；两者一起做，常驻堆更小也更平稳。
	debug.SetMemoryLimit(memoryLimitBytes)
	debug.SetGCPercent(gcPercent)

	configPath := flag.String("config", defaultConfigPath(), "directory for lgdm runtime files (db + logs)")
	noGUI := flag.Bool("no-gui", false, "start without spawning the Fyne UI child")
	openURL := flag.String("open-url", "", "download URL (lgom://... format)")
	light := flag.Bool("light", false, "force lightweight mode (destroy UI on close)")
	debugFlag := flag.Bool("debug", false, "log to stderr instead of rotating file (also enables pprof on 127.0.0.1:6060)")
	autostartSilent := flag.Bool("autostart", false, "invoked by OS login autostart: start hidden in tray and open the UI on demand")
	rpcListen := flag.String("rpc-listen", "", "UI channel listen address (unix:<path> or tcp:<host:port>)")
	flag.Parse()
	startup := startupMode{noGUI: *noGUI, autostart: *autostartSilent}

	// UI 通道的监听地址：命令行优先，其次环境变量 LDM_RPC_LISTEN，
	// 都没有时由 uimgr 自动生成 unix socket 路径。uimgr 在 Start() 时
	// 读取这个变量，并把最终地址透传给 UI 子进程。
	if *rpcListen != "" {
		os.Setenv(uimgr.EnvRPCListen, *rpcListen)
	}

	// 把 --debug 通过环境变量传给即将拉起的 UI 子进程,
	// 让子进程日志也走 stderr,而不是悄悄落到文件里。
	if *debugFlag {
		os.Setenv(logging.EnvDebug, "1")
	}

	// UI 子进程在 spawn 时也会走到这里(被业务进程自我复刻拉起),
	// 它没有自己的 --debug,但父进程已经把 LGDM_DEBUG 传过来。
	childDebug := os.Getenv(logging.EnvDebug) == "1"
	debugEnabled := childDebug || *debugFlag
	// 日志与 db 落在同一目录:用户传 --config 时跟 --config,否则跟 defaultConfigPath()。
	// 这样运维上 db 与 log 总在同一处,便于打包收集。
	logDir := *configPath
	if logDir == "" {
		logDir = "."
	}
	// 独立 lgdm-ui 没有业务命令行参数，靠这个环境变量找到同一份轮转日志。
	os.Setenv(logging.EnvLogDir, logDir)
	// Windows 上二进制是用 -H windowsgui 编译的——运行时没有 console。
	// 当用户从 cmd/PowerShell 加 --debug 启动时,我们要把进程挂回父
	// console,让日志直接落到终端而不是凭空消失;若 attach 失败
	// (从 Explorer/浏览器 URL 协议拉起),则回退到文件日志(同样开
	// Debug 级别),保证 debug 信息不丢。非 Windows 平台 AttachParentConsole
	// 永远返回 true,行为不变。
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

	// 业务进程不再链接 internal/ui：UI 只能由独立的 lgdm-ui 进程提供。
	// 自我复刻回退（业务二进制带 LDM_UI_CHILD 扮演 UI）已经移除，否则
	// 业务进程必须整包链接 mygo/UI 栈，常驻内存与运行时初始化都白付。
	//
	// 这里仍要识别 LDM_UI_CHILD：旧安装包或脚本可能仍以该环境变量拉起
	// 业务二进制当 UI 用，此时必须明确失败并提示，而不是继续解析业务
	// flag、拉起 store 后变成一个没有窗口的僵尸业务进程。
	if os.Getenv(rpc.EnvUIChild) == "1" {
		fmt.Fprintln(os.Stderr, "lgdm: UI 角色已迁移到独立进程 lgdm-ui；请改用同目录的 lgdm-ui 可执行文件")
		os.Exit(2)
	}

	// 收集 URL：--open-url 与位置参数两种来源都支持。
	var urls []string
	if *openURL != "" {
		urls = append(urls, *openURL)
	}
	for _, arg := range flag.Args() {
		if strings.HasPrefix(arg, "lgom://") {
			urls = append(urls, arg)
		}
	}

	// 单实例锁：第二个实例只负责把 URL 转发给已运行实例。
	isPrimary, release, err := urllauncher.AcquireLock()
	if err != nil {
		logging.Fatalf("urllauncher: %v", err)
	}
	if !isPrimary {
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

	// 拼接 db 实际路径:配置目录 + db 文件名。配置目录可能在 lgom://
	// 协议首次拉起时还不存在(冷启动),先建目录再开库。
	dbPath := filepath.Join(*configPath, defaultDBFile)
	if dir := *configPath; dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			logging.Fatalf("store: create database directory: %v", err)
		}
	}
	st, err := store.Open(dbPath)
	if err != nil {
		logging.Fatalf("store: %v", err)
	}
	defer st.Close()

	cur, err := settings.Load(st, *light)
	if err != nil {
		logging.Fatalf("settings: %v", err)
	}
	// 启动调和:用户开关位与 OS 真实注册状态可能漂移(第三方工具、
	// 安装/卸载残留),以持久化的 AutoStart 为准重新对齐。
	settings.ReconcileAutoStart(cur.AutoStart)

	// 调度器。
	sc := scheduler.New(st)
	sc.SetPrealloc(cur.Prealloc)
	sc.SetDownloadLimitKiB(scheduler.EffectiveGlobalDownloadLimitKiB(cur))
	sc.SetUploadLimitKiB(scheduler.EffectiveGlobalUploadLimitKiB(cur))
	sc.SetAdaptiveConfig(scheduler.AdaptiveConfigFrom(cur))

	// 把设置中的并发上限推到 scheduler。SetMaxConcurrent 还会触发一次
	// promotePending,确保上次进程残留的 Pending 任务在当前 cap 下被
	// 合理启动(老库可能没有 max_concurrent 列,EffectiveMaxConcurrent
	// 会回退到 DefaultMaxConcurrent)。
	sc.SetMaxConcurrent(cur.EffectiveMaxConcurrent())

	// BitTorrent 设置推到 scheduler。BT 客户端是懒创建的:没有 BT 任务
	// 时不会监听端口、不会建 DHT 路由表,因此这里只是登记配置。
	sc.SetBittorrentConfig(scheduler.BittorrentConfigFrom(cur))
	sc.SetBandwidthConfig(scheduler.BandwidthConfigFrom(cur))

	// 冷启动兜底：上次进程崩溃/被 kill -9 时,残留的 Downloading 任务
	// 没有 engine 在跑,必须在 Run 之前把它们回收成 Paused,否则 UI 会
	// 把这些任务显示为「下载中」却永远没有进度,用户无法恢复。
	if err := sc.ReclaimDownloadingTasks(); err != nil {
		logging.Printf("scheduler: reclaim downloading tasks: %v", err)
	}
	go sc.Run(ctx)

	// 业务侧应用服务：把 scheduler/store 的能力包装成契约层（api 包）。
	// 传输层（gRPC / net/http）只认这一层，不直接接触数据库与调度器。
	svc := appservice.New(st, sc)
	svc.SetSettings(cur)

	// UI 管理器：优先拉起独立 lgdm-ui（缺失时自我复刻），并对外提供
	// 业务接口服务。必须先于 handleDownloadURL 创建,后者把 URL 转发给
	// UI 弹弹对话框。
	uim := uimgr.New(svc)
	uim.SetSettings(cur)
	// 设置保存后同步给 uimgr：每次启动 UI 会话时按这份快照里的连接协议
	// 只启动一种传输服务（同步即更新，下次打开界面生效）。
	svc.OnSettingsChanged = uim.SetSettings
	// 语言切到 mygo 官方 i18n:权威 Language 交给 mygo.App.SetLocale,本进程
	// 所有 locales.* 文案与原生控件都跟着 App.Locale() 走。UI 在「设置」里
	// 切语言时 uim.SetLanguage 会回调这里,重新 SetLocale;托盘菜单由
	// OnLocaleChanged 重建(SetLocale 是投递到主线程的,直接调 tray.Reload
	// 可能还读到旧语言)。
	mygo.App.SetLocale(cur.Language)
	uim.OnLanguageChanged(func(lang string) {
		mygo.App.SetLocale(lang)
	})
	mygo.App.OnLocaleChanged(func(string) { tray.Reload() })
	// 同步 curLang 到 uimgr:冷启动场景握手时的 get_settings 快照会携带
	// Language,这里提前置好,避免 UI 起来后 SetLanguage 因 curLang 与
	// s.Language 相等而误判"无变更"。运行中切语言由 save_settings →
	// appservice → SetLanguage 处理,hook 同步刷新本进程本地化界面。
	uim.SetLanguage(cur.Language)

	// handleRequest 是「本地端口」与「lgom:// URL」两条通道共用的落地逻辑:
	// 把一条下载请求的预填值交给 UI 子进程的「新建下载任务」对话框,任务
	// 提交由用户在该对话框中确认后触发;与 UI 内点「新建任务」按钮走的是
	// 同一条 IPC + Service.AddTask/Start 路径,只在是否预填
	// URL/Name/UA/Cookies 上不同。
	//
	// --no-gui 模式下没有 UI 实例:此时回退到原先的「业务进程直接 Add+Start」,
	// 服务/CLI 形态仍可独立工作;--autostart 只控制首次启动是否展示主窗口,
	// 不应改变之后交接请求的交互语义,否则登录自启实例会把扩展请求静默入队。
	// 其它路径只要 UI 子进程拉起失败就只记录 warning,由用户从托盘或重新
	// 转发 URL 触发。
	//
	// 返回错误表示这条请求没有被业务进程接收(例如 UI 弹不出来),本地端口
	// 通道会把它作为 {"ok":false,…} 回给扩展,扩展据此退到下一个通道。
	handleRequest := func(req *urllauncher.DownloadRequest) error {
		logging.Printf("queueing download request: %s", req.URL)
		// 只有显式 --no-gui 才绕过 UI 直接 Add+Start。--autostart 只影响
		// 本次进程首次拉起的呈现方式;后续扩展/URL 请求仍应拉起 UI 并弹
		// 出确认对话框。
		if startup.addURLDirectly() {
			addAndStartFromURL(sc, cur, req)
			return nil
		}
		if err := uim.SendShowAddTask(api.ShowAddTaskParams{
			URL:     req.URL,
			Name:    req.Name,
			UA:      req.UA,
			Cookies: req.Cookies,
		}); err != nil {
			return fmt.Errorf("cannot show add-task dialog: %w", err)
		}
		return nil
	}

	handleDownloadURL := func(rawURL string) {
		req, err := urllauncher.HandleURL(rawURL)
		if err != nil {
			logging.Printf("invalid URL: %v", err)
			return
		}
		if err := handleRequest(req); err != nil {
			logging.Printf("hand-off for %s failed: %v", req.URL, err)
		}
	}

	// 启动 URL 转发 socket server：供其他实例通过 urllauncher.SendURL
	// 投递新下载请求。
	go func() {
		if err := urllauncher.ListenAndServe(handleDownloadURL); err != nil {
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

	// 退出信号：业务进程同时监听 SIGINT/SIGTERM 和托盘「退出」菜单。
	// 两者都只投递一次退出请求，走同一条优雅退出路径
	// （cancel → uim.Close → tray.Stop → mygo.App.Quit）。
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

	// 托盘:与 UI 子进程解耦,常驻业务进程;Open 拉起/显示 UI,
	// Quit 投递与 SIGINT/SIGTERM 等价的退出请求。
	// mygo 要求托盘在应用就绪之后创建（NewTray 会 panic），
	// 就绪回调在主线程上执行。
	mygo.App.WhenReady(func() {
		tray.Start(tray.Callbacks{
			Open: uim.Open,
			Quit: requestQuit,
		})
	})

	// 默认拉起 UI(除非 -no-gui 或 --autostart)。本进程的本地 --open-url / 位置参数
	// URL 在 uim 起来之前就已经被上面循环处理——SendShowAddTask 会把消息放进
	// 控制通道的缓冲里，UI 连上来之后照常收到（不再靠等待握手）。
	//
	// --autostart 是 OS 登录启动项触发的静默拉起:初始只保留调度器 +
	// 系统托盘,等用户点托盘「显示窗口」或由扩展/URL 请求按需打开 UI。
	// 与 Windows 资源管理器/HKCU Run 的「登录后立即拉起」、Linux XDG
	// autostart、macOS launchd RunAtLoad 的语义对齐。
	if startup.startUIOnLaunch() {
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
			logging.Println("shutting down...")
			// 先停掉所有正在下载的 engine job 并落盘 Paused, 再 cancel root ctx。
			// 顺序很重要:scheduler.Run 在 ctx.Done 上调用 flushAll, 会用
			// rj.status(=Downloading)覆盖 store;PauseAll 在 cancel 之前跑完,
			// 那些 job 都已从 s.jobs 删除、状态已是 Paused,flushAll 不会再写回。
			//
			// 阻塞上限 5s:任何 job 超过这个时间还没退出,就不再等,直接 log 后
			// os.Exit(1) 兜底结束进程(残余 Downloading 由下次冷启动的
			// ReclaimDownloadingTasks 回收)。
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
			pauseErr := sc.PauseAll(shutdownCtx)
			shutdownCancel()
			if pauseErr != nil {
				logging.Printf("scheduler: pause all timed out after 5s, forcing exit: %v", pauseErr)
				os.Exit(1)
			}
			// 关闭 BT 客户端:断开所有 peer 连接、停止做种(磁盘数据保留)。
			// 放在 PauseAll 之后,确保 BT 任务的 Paused 状态已经落盘。
			sc.CloseBittorrent()
			cancel()
			uim.Close()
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
		// 托盘不可用，退化为「只有信号能退出」的无界面业务进程。
		logging.Printf("tray: mygo app unavailable, running without tray: %v", err)
		<-quit
		shutdown()
	}
	// 事件循环已经结束：等收尾真正跑完再返回，否则 defer 里的 st.Close()
	// 会和收尾 goroutine 并发访问 store。
	requestQuit()
	<-done
}

// savePathFor 推导保存路径：URL 中指定的文件名 → 默认下载目录 + 推导名。
//
// BitTorrent 任务的保存路径是「任务目录」而不是单个文件:磁力链接按
// 链接里的 dn(没有则 infohash 前缀)、.torrent 按去掉后缀的文件名建目录,
// 种子内容随后下载到该目录之下。这与「新建任务」对话框里的推导规则
// 一致(见 urlkind.BittorrentDefaultDir)。
func savePathFor(s store.Settings, rawURL, name string) string {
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

// addAndStartFromURL 把一个 lgom:// 解析出的 DownloadRequest 直接
// 落地到 scheduler：探测协议、构造 AddTaskInput、Add + Start。
//
// 仅在 --no-gui 这条路径上调用——没有 UI 可弹,业务侧独立完成所有工作;
// 其它路径都走 uim.SendShowAddTask 让用户在对话框里确认。
//
// 行为/错误日志与原先 handleDownloadURL 内联实现保持一致,以便
// --no-gui 用户得到与历史版本兼容的行为。
func addAndStartFromURL(sc *scheduler.Scheduler, cur store.Settings, req *urllauncher.DownloadRequest) {
	kind, err := protocol.DetectKind(req.URL, "")
	if err != nil {
		logging.Printf("unsupported URL %s: %v", req.URL, err)
		return
	}
	logging.Printf("adding download: %s", req.URL)

	auth := protocol.AuthOptions{
		UserAgent: req.UA,
		Cookies:   req.Cookies,
	}

	tk, err := sc.Add(scheduler.AddTaskInput{
		URL:          req.URL,
		SavePath:     savePathFor(cur, req.URL, req.Name),
		Protocol:     kind,
		Auth:         auth,
		ChunkCount:   defaultChunks(cur.DefaultThreads),
		MinChunkSize: cur.MinChunkSize,
	})
	if err != nil {
		logging.Printf("failed to add task: %v", err)
		return
	}
	if err := sc.Start(tk.ID); err != nil {
		logging.Printf("failed to start task: %v", err)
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
