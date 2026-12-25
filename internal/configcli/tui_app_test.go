// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package configcli

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/engineinfo"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/rpc/httpx"
)

const (
	tuiAppHelperEnv   = "LDM_TEST_TUI_APP_HELPER"
	tuiAppStopFileEnv = "LDM_TEST_TUI_APP_STOP_FILE"
)

func init() {
	if os.Getenv(tuiAppHelperEnv) == "1" {
		runTUIAppHelper()
		os.Exit(0)
	}
}

// runTUIAppHelper 用测试二进制自身充当完整的 lgdm 主程序：拉起最小引擎并
// 写入发现文件，随后常驻直到收到停止信号（停止文件）。
func runTUIAppHelper() {
	configDir := tuiAppHelperConfigDir(os.Args[1:])
	if configDir == "" {
		os.Exit(1)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(1)
	}
	token := fmt.Sprintf("test-tui-app-%d", os.Getpid())
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_ = httpx.ServeListener(ctx, ln, token, newFakeTUIHandler())
	}()
	info := engineinfo.Info{
		Version:   engineinfo.Version,
		Addr:      "tcp:" + ln.Addr().String(),
		Token:     token,
		Transport: rpc.TransportHTTP,
		PID:       os.Getpid(),
		ConfigDir: configDir,
	}
	if err := engineinfo.Write(configDir, info); err != nil {
		cancel()
		_ = ln.Close()
		os.Exit(1)
	}

	stopFile := os.Getenv(tuiAppStopFileEnv)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for range ticker.C {
		if stopFile != "" {
			if _, err := os.Stat(stopFile); err == nil {
				break
			}
		}
		if _, err := os.Stat(configDir); err != nil {
			break
		}
	}
	cancel()
	_ = ln.Close()
	_ = engineinfo.RemoveIfToken(configDir, token)
}

func tuiAppHelperConfigDir(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-config" || a == "--config":
			if i+1 < len(args) {
				return args[i+1]
			}
		case strings.HasPrefix(a, "-config="):
			return strings.TrimPrefix(a, "-config=")
		case strings.HasPrefix(a, "--config="):
			return strings.TrimPrefix(a, "--config=")
		}
	}
	return ""
}

func waitEngineDiscoveryGone(dir string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := engineinfo.Read(dir); os.IsNotExist(err) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func stopTUIAppHelper(t *testing.T, dir, stopFile string) {
	t.Helper()
	if err := os.WriteFile(stopFile, []byte("stop"), 0o600); err != nil {
		t.Fatalf("写入停止文件: %v", err)
	}
	if !waitEngineDiscoveryGone(dir, 5*time.Second) {
		_ = os.Remove(stopFile)
		t.Fatalf("完整程序未停止并清理发现文件")
	}
	_ = os.Remove(stopFile)
}

func dialDiscoveredEngine(t *testing.T, dir string) rpc.Client {
	t.Helper()
	info, err := engineinfo.Read(dir)
	if err != nil {
		t.Fatalf("读取发现文件: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cli, err := rpc.Dial(ctx, info.Transport, info.Addr, info.Token)
	if err != nil {
		t.Fatalf("连接完整程序引擎: %v", err)
	}
	return cli
}

func TestTUIAutoStartsFullAppAndPersistsAfterExit(t *testing.T) {
	dir := t.TempDir()
	stopFile := filepath.Join(dir, "helper.stop")
	t.Setenv(tuiAppHelperEnv, "1")
	t.Setenv(tuiAppStopFileEnv, stopFile)

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	launches := 0
	prev := resolveTUIAppExecutable
	resolveTUIAppExecutable = func() (string, error) {
		launches++
		return exe, nil
	}
	t.Cleanup(func() { resolveTUIAppExecutable = prev })
	t.Cleanup(func() {
		_ = os.WriteFile(stopFile, []byte("stop"), 0o600)
		waitEngineDiscoveryGone(dir, 3*time.Second)
	})

	e := newTUIEnv(t, dir)
	app := newTUIApp(e)
	if e.liveCli == nil || !e.live || e.appStartErr != nil {
		t.Fatalf("TUI 应拉起完整程序并连接其引擎: liveCli=%v live=%v err=%v",
			e.liveCli != nil, e.live, e.appStartErr)
	}
	if !app.engineUp || !strings.Contains(app.headerView(), "● 实时 RPC") {
		t.Fatalf("自动拉起完整程序后应进入实时模式: up=%v header=%q", app.engineUp, app.headerView())
	}
	info1, err := engineinfo.Read(dir)
	if err != nil {
		t.Fatalf("完整程序应写入发现文件: %v", err)
	}

	tk, err := e.liveCli.AddTask(api.AddTaskInput{
		URL:        "https://example.com/auto.zip",
		SavePath:   "/tmp/auto.zip",
		Protocol:   api.ProtoHTTP,
		ChunkCount: 4,
	})
	if err != nil || tk == nil {
		t.Fatalf("完整程序的引擎应可正常添加任务: task=%+v err=%v", tk, err)
	}
	app.refreshTasks()
	if len(app.tasks.tasks) != 1 {
		t.Fatalf("任务列表应刷新到新增任务: %v", app.tasks.tasks)
	}

	// 退出 TUI 后完整程序与引擎必须继续运行，发现文件保持不变。
	app.stopSubscription()
	e.close()
	infoAfter, err := engineinfo.Read(dir)
	if err != nil {
		t.Fatalf("退出 TUI 后完整程序应继续运行并保留发现文件: %v", err)
	}
	if infoAfter.PID != info1.PID || infoAfter.Token != info1.Token {
		t.Fatalf("退出 TUI 后引擎会话不应变化: before=%+v after=%+v", info1, infoAfter)
	}
	cli := dialDiscoveredEngine(t, dir)
	if _, err := cli.GetSettings(); err != nil {
		_ = cli.Close()
		t.Fatalf("退出 TUI 后引擎仍应可响应 RPC: %v", err)
	}
	_ = cli.Close()

	// 停止完整程序后再次打开 TUI，应重新拉起新的完整程序实例。
	stopTUIAppHelper(t, dir, stopFile)
	e2 := newTUIEnv(t, dir)
	app2 := newTUIApp(e2)
	defer app2.stopSubscription()
	if e2.liveCli == nil || !e2.live {
		t.Fatalf("再次打开 TUI 应拉起完整程序: err=%v", e2.appStartErr)
	}
	info2, err := engineinfo.Read(dir)
	if err != nil {
		t.Fatalf("读取新发现文件: %v", err)
	}
	if info2.PID == info1.PID || info2.Token == info1.Token {
		t.Fatalf("应拉起新的完整程序会话: old=%+v new=%+v", info1, info2)
	}
	if launches != 2 {
		t.Fatalf("完整程序启动次数 = %d, want 2", launches)
	}

	// 引擎/完整程序退出后按 r 重连，应重新拉起完整程序。
	app2.stopSubscription()
	stopTUIAppHelper(t, dir, stopFile)
	cmd, err := app2.reconnect()
	if err != nil {
		t.Fatalf("重连应重新拉起完整程序: %v", err)
	}
	if cmd == nil || e2.liveCli == nil || !e2.live {
		t.Fatalf("重连后应回到实时模式: cmd=%v liveCli=%v", cmd != nil, e2.liveCli != nil)
	}
	info3, err := engineinfo.Read(dir)
	if err != nil {
		t.Fatalf("重连拉起后应重新写入发现文件: %v", err)
	}
	if launches != 3 {
		t.Fatalf("完整程序启动次数 = %d, want 3", launches)
	}

	// 再次退出 TUI 仍不应停止新拉起的完整程序。
	app2.stopSubscription()
	e2.close()
	infoFinal, err := engineinfo.Read(dir)
	if err != nil {
		t.Fatalf("退出 TUI 后完整程序应继续运行: %v", err)
	}
	if infoFinal.PID != info3.PID || infoFinal.Token != info3.Token {
		t.Fatalf("退出 TUI 不应改变引擎会话: %+v vs %+v", infoFinal, info3)
	}
}
