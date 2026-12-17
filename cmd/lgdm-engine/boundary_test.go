// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package main

import (
	"os/exec"
	"strings"
	"testing"
)

// TestEngineProcessLinksBusinessPackages 守住引擎进程承载核心下载逻辑。
func TestEngineProcessLinksBusinessPackages(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "lgo_download_manager/cmd/lgdm-engine").Output()
	if err != nil {
		t.Fatalf("go list -deps 失败: %v", err)
	}
	deps := map[string]bool{}
	for _, dep := range strings.Split(string(out), "\n") {
		deps[strings.TrimSpace(dep)] = true
	}
	for _, want := range []string{
		"lgo_download_manager/internal/store",
		"lgo_download_manager/internal/scheduler",
		"lgo_download_manager/internal/appservice",
		"lgo_download_manager/internal/settings",
		"lgo_download_manager/internal/protocol",
		"lgo_download_manager/internal/bittorrent",
	} {
		if !deps[want] {
			t.Errorf("引擎进程缺少依赖 %s", want)
		}
	}
}

// TestEngineProcessDoesNotLinkTrayOrUI 守住引擎子进程保持无界面：不得
// 链接托盘、UI、UI 管理或 URL/handoff 等托盘职责。
func TestEngineProcessDoesNotLinkTrayOrUI(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "lgo_download_manager/cmd/lgdm-engine").Output()
	if err != nil {
		t.Fatalf("go list -deps 失败: %v", err)
	}
	forbidden := map[string]bool{
		"lgo_download_manager/internal/ui":          true,
		"lgo_download_manager/internal/tray":        true,
		"lgo_download_manager/internal/uimgr":       true,
		"lgo_download_manager/internal/enginemgr":   true,
		"lgo_download_manager/internal/urllauncher": true,
		"lgo_download_manager/internal/handoff":     true,
	}
	for _, dep := range strings.Split(string(out), "\n") {
		if forbidden[strings.TrimSpace(dep)] {
			t.Fatalf("下载引擎进程不得依赖 %s", strings.TrimSpace(dep))
		}
	}
}
