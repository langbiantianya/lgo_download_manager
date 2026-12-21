// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egoist/mygo"

	"lgo_download_manager/internal/logging"
)

// appName 固定 mygo 的应用标识，使各平台自启项在升级后保持同名：
// Linux 的 lgo_download_manager.desktop、Windows 的 Run 值名都沿用它。
const appName = "lgo_download_manager"

// flatpakEnvID 是 Flatpak 沙箱注入的应用 ID。
const flatpakEnvID = "FLATPAK_ID"

// 抽成变量便于无头测试断言同步逻辑，不需要真正写系统自启项。
var (
	openAtLoginApp    = mygo.App.OpenAtLogin
	setOpenAtLoginApp = mygo.App.SetOpenAtLogin
)

var openAtLoginMu sync.Mutex

// configureOpenAtLogin 必须在 App.Run 之前调用，让 mygo 的自启标识与
// 历史自启文件名保持一致。
func configureOpenAtLogin() {
	mygo.App.SetName(appName)
}

// syncOpenAtLogin 把系统登录自启项调到与持久化设置 want 一致。
// UI 与引擎不直接操作系统自启项：它们只保存设置，由托盘主进程在启动和
// 设置变更时通过 mygo.App 注册/撤销，保证注册的是托盘主程序本身。
func syncOpenAtLogin(want bool) {
	openAtLoginMu.Lock()
	defer openAtLoginMu.Unlock()
	if currentOpenAtLogin() == want {
		return
	}
	if err := applyOpenAtLogin(want); err != nil {
		logging.Printf("open at login: %v", err)
	}
}

func currentOpenAtLogin() bool {
	if os.Getenv(flatpakEnvID) == "" {
		return openAtLoginApp()
	}
	var enabled bool
	withHostAutostartEnv(func() {
		enabled = openAtLoginApp()
	})
	return enabled
}

func applyOpenAtLogin(open bool) error {
	if os.Getenv(flatpakEnvID) == "" {
		return setOpenAtLoginApp(open)
	}
	var err error
	withHostAutostartEnv(func() {
		err = setOpenAtLoginApp(open)
	})
	if err != nil || !open {
		return err
	}
	return adaptFlatpakAutostartEntry()
}

// withHostAutostartEnv 在 Flatpak 沙箱里临时隐藏 XDG_CONFIG_HOME，让 mygo
// 把自启项落到 $HOME/.config/autostart（manifest 已把宿主该目录映射进
// 沙箱），而不是沙箱私有的 ~/.var/app/<id>/config/autostart。
func withHostAutostartEnv(fn func()) {
	old, had := os.LookupEnv("XDG_CONFIG_HOME")
	_ = os.Unsetenv("XDG_CONFIG_HOME")
	defer func() {
		if had {
			_ = os.Setenv("XDG_CONFIG_HOME", old)
		}
	}()
	fn()
}

// adaptFlatpakAutostartEntry 把 mygo 写入的沙箱可执行文件路径改成宿主可
// 执行的 `flatpak run <app-id>`，并补上桌面环境识别 Flatpak 自启项所需
// 的字段。
func adaptFlatpakAutostartEntry() error {
	appID := os.Getenv(flatpakEnvID)
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home: %w", err)
	}
	path := filepath.Join(home, ".config", "autostart", appName+".desktop")
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	execDone, iconDone, flatpakDone := false, false, false
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "Exec="):
			cmd := strings.TrimPrefix(line, "Exec=")
			sep := strings.LastIndex(cmd, " ")
			if sep < 0 || sep == len(cmd)-1 {
				return fmt.Errorf("unexpected Exec line %q", line)
			}
			lines[i] = "Exec=flatpak run " + appID + cmd[sep:]
			execDone = true
		case strings.HasPrefix(line, "Icon="):
			lines[i] = "Icon=" + appID
			iconDone = true
		case strings.HasPrefix(line, "X-Flatpak="):
			lines[i] = "X-Flatpak=" + appID
			flatpakDone = true
		}
	}
	if !execDone {
		return fmt.Errorf("autostart entry has no Exec line")
	}
	if !iconDone {
		lines = append(lines, "Icon="+appID)
	}
	if !flatpakDone {
		lines = append(lines, "X-Flatpak="+appID)
	}
	content := strings.Join(lines, "\n") + "\n"
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}
