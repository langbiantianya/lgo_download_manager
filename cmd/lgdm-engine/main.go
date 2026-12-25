// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// lgdm-engine 是独立下载引擎子进程入口。
//
// 它承载 SQLite store、下载 scheduler、协议与 BitTorrent、文件系统
// 引擎、设置与 appservice，并通过 internal/rpc 对托盘进程暴露完整的
// DownloadService 契约。托盘进程负责拉起与监督它、转发 UI 的调用与
// 事件流，并在没有 UI 会话且没有活动任务时关闭它的 stdin 管道，让它
// 优雅退出并释放全部内存。
//
// 引擎进程只应由托盘进程以环境变量
// LDM_ENGINE_CHILD=1 / LDM_ENGINE_LISTEN / LDM_ENGINE_TOKEN /
// LDM_ENGINE_TRANSPORT 启动；直接运行会立刻退出，避免误起第二个引擎
// 实例并发操作同一份 SQLite 数据库。
//
// 例外是 `lgdm-engine config ...`（含 `lgdm tui` 转发的 `config tui`）：它只作为
// 配置 CLI/TUI 的内部实现直接读写设置库或连接运行中引擎，不启动调度器/引擎，
// 也不要求上述子进程环境变量。
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/appservice"
	"lgo_download_manager/internal/configcli"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/remoteauth"
	"lgo_download_manager/internal/remotehttp"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/scheduler"
	"lgo_download_manager/internal/settings"
	"lgo_download_manager/internal/store"
	"lgo_download_manager/internal/version"
)

const (
	memoryLimitBytes  = 256 << 20
	gcPercent         = 50
	defaultDBFile     = "lgdm.sqlite"
	defaultAuthDBFile = "auth.sqlite"
	validateEvery     = 10 * time.Second
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "config" {
		os.Exit(configcli.Main(os.Args[2:]))
	}

	debug.SetMemoryLimit(memoryLimitBytes)
	debug.SetGCPercent(gcPercent)

	configPath := flag.String("config", defaultConfigPath(), "directory for lgdm runtime files (db + logs)")
	light := flag.Bool("light", false, "force lightweight mode (destroy UI on close)")
	debugFlag := flag.Bool("debug", false, "log to stderr instead of rotating file")
	remoteTrustProxy := flag.Bool("remote-trust-proxy", false, "trust X-Forwarded-For/Proto headers for the remote HTTP service (only behind a trusted reverse proxy)")
	flag.Parse()

	if *debugFlag {
		os.Setenv(logging.EnvDebug, "1")
	}
	childDebug := os.Getenv(logging.EnvDebug) == "1"
	debugEnabled := childDebug || *debugFlag

	if os.Getenv(rpc.EnvEngineChild) != "1" {
		fmt.Fprintln(os.Stderr, "lgdm-engine: 只能由托盘主进程（lgdm）作为子进程拉起；缺少 LDM_ENGINE_CHILD")
		os.Exit(2)
	}
	listen := strings.TrimSpace(os.Getenv(rpc.EnvEngineListen))
	token := strings.TrimSpace(os.Getenv(rpc.EnvEngineToken))
	transport := strings.TrimSpace(os.Getenv(rpc.EnvEngineTransport))
	if listen == "" || token == "" {
		fmt.Fprintln(os.Stderr, "lgdm-engine: 缺少 LDM_ENGINE_LISTEN 或 LDM_ENGINE_TOKEN")
		os.Exit(2)
	}

	logDir := strings.TrimSpace(os.Getenv(logging.EnvLogDir))
	if logDir == "" {
		logDir = *configPath
	}
	if logDir == "" {
		logDir = "."
	}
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

	logging.Printf("lgdm-engine %s pid=%d", version.String(), os.Getpid())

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

	sc := scheduler.New(st)
	sc.SetPrealloc(cur.Prealloc)
	sc.SetDownloadTuning(scheduler.DownloadTuningFrom(cur))
	sc.SetDownloadLimitKiB(scheduler.EffectiveGlobalDownloadLimitKiB(cur))
	sc.SetUploadLimitKiB(scheduler.EffectiveGlobalUploadLimitKiB(cur))
	sc.SetAdaptiveConfig(scheduler.AdaptiveConfigFrom(cur))
	sc.SetMaxConcurrent(cur.EffectiveMaxConcurrent())
	sc.SetBittorrentConfig(scheduler.BittorrentConfigFrom(cur))
	sc.SetBandwidthConfig(scheduler.BandwidthConfigFrom(cur))

	// 冷启动兜底：上次引擎被强杀时残留的 Downloading 任务必须在 Run
	// 之前回收成 Paused。返回的 ID 会在启用自动恢复时重新启动。
	reclaimed, err := sc.ReclaimDownloadingTasks()
	if err != nil {
		logging.Printf("scheduler: reclaim downloading tasks: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go sc.Run(ctx)

	if cur.ResumeOnStartup {
		resumeIDs, err := sc.StartupResumeTaskIDs(reclaimed)
		if err != nil {
			logging.Printf("scheduler: list unfinished tasks for auto resume: %v", err)
		}
		for _, id := range resumeIDs {
			if err := sc.Start(id); err != nil {
				logging.Printf("scheduler: auto resume %s: %v", id, err)
			}
		}
	}

	svc := appservice.New(st, sc)
	svc.SetSettings(cur)

	// 远程 HTTP 服务直接跑在主引擎进程里：唯一内置用户鉴权后进程内直连
	// appservice，与本地桌面用户共用主 lgdm.sqlite。
	authDB, err := remoteauth.Open(filepath.Join(*configPath, defaultAuthDBFile))
	if err != nil {
		logging.Fatalf("remoteauth: %v", err)
	}
	defer authDB.Close()
	svc.SetRemoteAuth(authDB)

	remoteMgr := remotehttp.NewManager(remotehttp.Config{
		AuthDB:       authDB,
		LocalHandler: svc,
		Limiter:      remoteauth.NewLoginLimiter(),
		TrustProxy:   *remoteTrustProxy,
		// /disk 用它定位默认保存目录所在卷，好让 Web 端状态栏
		// 显示与桌面端一样的磁盘占用。设置改了这里立刻跟着变。
		SaveDir: func() string { return svc.Settings().DefaultSaveDir },
		// Web 端工具栏的「添加种子」按钮把浏览器里的 .torrent 传到这里，
		// 引擎再按本地路径读取——与桌面端挑本机种子文件的行为一致。
		TorrentDir: filepath.Join(*configPath, "torrents"),
	})
	settings.SetRemoteApplier(func(st store.Settings) error { return remoteMgr.Apply(st) })
	defer settings.SetRemoteApplier(nil)
	defer remoteMgr.Close()
	// 首次启动按库里的设置拉起监听；端口被占用只记日志，不阻断
	// 本地下载业务。设置页保存时会再次 Apply，并把错误回传给 UI。
	if err := remoteMgr.Apply(cur); err != nil {
		logging.Printf("remotehttp: 启动远程服务失败: %v", err)
	}

	// 恢复已完成 BT 任务在本次引擎会话中的做种上传(受分享率与同时
	// 做种上限约束;缺失数据的任务会被跳过)。
	sc.ResumeCompletedSeeds()
	svc.OnLanguageChanged = func(lang string) {
		svc.PushControl(api.Message{Kind: api.MessageKindLanguage, Language: lang})
	}

	// 文件存在性周期校验：原实现挂在 UI 会话上，拆进程后由引擎自己
	// 在存活期间持续做，不依赖 UI 是否打开。
	validateCtx, cancelValidate := context.WithCancel(context.Background())
	defer cancelValidate()
	go func() {
		t := time.NewTicker(validateEvery)
		defer t.Stop()
		for {
			select {
			case <-validateCtx.Done():
				return
			case <-t.C:
				svc.ValidateFileExistence()
			}
		}
	}()

	quit := make(chan struct{})
	var quitOnce sync.Once
	requestQuit := func() { quitOnce.Do(func() { close(quit) }) }

	// 托盘进程关闭引擎 stdin 管道（EOF）或托盘崩溃导致管道关闭时，
	// 引擎自行走优雅退出路径，不会留下孤儿进程。
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		requestQuit()
	}()

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigs
		requestQuit()
	}()

	serveErr := make(chan error, 1)
	serveDone := make(chan struct{})
	go func() {
		err := rpc.Serve(ctx, rpc.ServerOptions{
			Transport: transport,
			Addr:      listen,
			Token:     token,
		}, svc)
		serveErr <- err
		close(serveDone)
	}()

	select {
	case <-quit:
		logging.Println("lgdm-engine: shutdown requested")
	case err := <-serveErr:
		if err != nil {
			logging.Printf("lgdm-engine: rpc serve failed: %v", err)
		} else {
			logging.Println("lgdm-engine: rpc serve stopped")
		}
	}

	// 先停文件校验，再 PauseAll：与旧主进程退出顺序一致，PauseAll 在
	// cancel root ctx 之前完成，避免 scheduler.Run 的 flushAll 用旧的
	// Downloading 状态覆盖落盘结果。
	cancelValidate()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	pauseErr := sc.PauseAll(shutdownCtx)
	shutdownCancel()
	if pauseErr != nil {
		logging.Printf("scheduler: pause all timed out after 5s, forcing exit: %v", pauseErr)
		os.Exit(1)
	}
	sc.CloseBittorrent()
	cancel()
	select {
	case <-serveDone:
	case <-time.After(2 * time.Second):
	}
	logging.Println("lgdm-engine: stopped")
}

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

func pickLogTarget(stderr bool, logDir string) string {
	if stderr {
		return ""
	}
	return logDir
}
