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
  本地 RPC 实时管理任务与设置；未运行时仅设置可离线写入 SQLite。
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
