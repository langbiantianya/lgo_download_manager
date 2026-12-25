// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package configcli

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"lgo_download_manager/internal/logging"
)

const tuiUsageText = `用法:
  lgdm-tui [选项]
  lgdm-tui tui [选项]

选项:
  -config DIR        运行时目录（默认与 lgdm 一致）
  --show-secrets     初始显示敏感字段明文（如 remote_oauth_config 的 client_secret）
  -h, --help         显示帮助

说明:
  lgdm tui 是 lgdm-tui 的转发入口，两者行为一致。引擎运行时通过发现文件 +
  本地 RPC 实时管理任务与设置；引擎未启动时会拉起同目录完整 lgdm 主程序，
  退出 TUI 后主程序与引擎继续运行；启动失败时仅设置可离线写入 SQLite。
`

// MainTUI 是独立 lgdm-tui 可执行文件的入口，返回进程退出码。
func MainTUI(args []string) int {
	logging.AttachParentConsole()
	return RunTUI(args, os.Stdin, os.Stdout, os.Stderr)
}

// RunTUI 执行一次独立 TUI 会话，便于测试注入输入输出。
func RunTUI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	opts, cmd, rest, err := parseArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "错误: %v\n\n%s", err, tuiUsageText)
		return 2
	}
	if opts.help {
		fmt.Fprint(stdout, tuiUsageText)
		return 0
	}
	switch cmd {
	case "", "tui":
		if len(rest) > 0 {
			fmt.Fprintln(stderr, "错误: tui 不接受参数")
			return 2
		}
	default:
		fmt.Fprintf(stderr, "错误: 未知命令 %q\n\n%s", cmd, tuiUsageText)
		return 2
	}
	if opts.configDir == "" {
		opts.configDir = defaultConfigPath()
	}
	e := &env{
		opts:      opts,
		stdin:     stdin,
		stdout:    stdout,
		stderr:    stderr,
		configDir: opts.configDir,
	}
	defer e.close()
	code, err := e.runTUI()
	if err != nil {
		fmt.Fprintf(stderr, "错误: %v\n", err)
		if code == 0 {
			code = 1
		}
		return code
	}
	return code
}

const (
	tuiAppStartTimeout = 20 * time.Second
	tuiAppPollInterval = 50 * time.Millisecond
	tuiAppKillWait     = 2 * time.Second
)

// resolveTUIAppExecutable 可在测试中替换为测试二进制自身。
var resolveTUIAppExecutable = resolveSiblingTUIApp

// startFullApp 拉起同目录完整 lgdm 主程序并等待其引擎发现文件就绪。
// 主程序以独立会话运行，退出 TUI 后仍继续监督下载引擎与后台服务；
// 已有主实例时由 --ensure-engine 请求其按需启动引擎。
func (e *env) startFullApp() error {
	exe, err := resolveTUIAppExecutable()
	if err != nil {
		return err
	}
	args := make([]string, 0, 4)
	if dir := e.dir(); dir != "" {
		args = append(args, "--config", dir)
	}
	args = append(args, "--ensure-engine")
	cmd := exec.Command(exe, args...)
	detachTUIApp(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动完整程序 %s: %w", exe, err)
	}

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	return e.waitFullAppEngine(cmd, waitCh)
}

func (e *env) waitFullAppEngine(cmd *exec.Cmd, waitCh <-chan error) error {
	timeout := time.NewTimer(tuiAppStartTimeout)
	defer timeout.Stop()
	ticker := time.NewTicker(tuiAppPollInterval)
	defer ticker.Stop()

	exited := false
	for {
		if e.connectDiscoveredEngine() != nil {
			return nil
		}
		select {
		case err := <-waitCh:
			exited = true
			waitCh = nil
			if err != nil {
				return fmt.Errorf("完整程序启动失败: %w", err)
			}
			// 退出码 0 表示请求已转交给已运行的主实例，继续等待其启动引擎。
		case <-ticker.C:
		case <-timeout.C:
			if !exited && cmd.Process != nil {
				_ = cmd.Process.Kill()
				select {
				case <-waitCh:
				case <-time.After(tuiAppKillWait):
				}
			}
			return fmt.Errorf("等待完整程序启动下载引擎超时（%s）", tuiAppStartTimeout)
		}
	}
}

func resolveSiblingTUIApp() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("解析当前可执行文件: %w", err)
	}
	return resolveTUIAppExecutableIn(filepath.Dir(self))
}

func resolveTUIAppExecutableIn(dir string) (string, error) {
	name := "lgdm"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	candidate := filepath.Join(dir, name)
	info, err := os.Stat(candidate)
	if err != nil {
		return "", fmt.Errorf("找不到完整程序 %s: %w", candidate, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s 不是普通文件", candidate)
	}
	return candidate, nil
}
