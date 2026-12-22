// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

//go:build linux

package remotehttp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWorkerStatePathsFallbackForPrivateConfig 验证 root 下配置目录路径对
// 普通用户不可穿越（典型 /root 或 0700 目录）时，系统用户 worker 的状态
// 目录回落到 /var/lib 下的实例专属目录，而不是让 setuid worker 卡在
// 无法穿过的父目录上。
func TestWorkerStatePathsFallbackForPrivateConfig(t *testing.T) {
	private := filepath.Join(t.TempDir(), "cfg")
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	dataRoot, runtimeDir := workerStatePaths(private, true, 0)
	if !strings.HasPrefix(dataRoot, systemStateBase+string(os.PathSeparator)) {
		t.Fatalf("私有配置路径应回落系统数据根，got %q", dataRoot)
	}
	if strings.HasPrefix(dataRoot, private) || strings.HasPrefix(runtimeDir, private) {
		t.Fatalf("回落路径不应继续位于私有配置目录下: data=%q runtime=%q", dataRoot, runtimeDir)
	}
	if runtimeDir != filepath.Join(dataRoot, "runtime") {
		t.Fatalf("runtimeDir 应在 dataRoot 下，got %q (dataRoot=%q)", runtimeDir, dataRoot)
	}
	// 同一配置路径结果稳定；不同路径隔离不同实例目录。
	dataRoot2, runtimeDir2 := workerStatePaths(private, true, 0)
	if dataRoot != dataRoot2 || runtimeDir != runtimeDir2 {
		t.Fatalf("相同配置路径应得到相同目录: %q/%q vs %q/%q", dataRoot, runtimeDir, dataRoot2, runtimeDir2)
	}
	other := filepath.Join(t.TempDir(), "cfg2")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if dataRootOther, _ := workerStatePaths(other, true, 0); dataRootOther == dataRoot {
		t.Fatalf("不同配置路径应落入不同实例目录: %q", dataRoot)
	}
}

// TestWorkerStatePathsKeepsConfigDirWhenTraversable 验证配置目录祖先都可穿越
// 时仍沿用配置目录下的 remote / remote-runtime（保持既有部署布局）。
func TestWorkerStatePathsKeepsConfigDirWhenTraversable(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "lgdm-public-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(base, "cfg")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	dataRoot, runtimeDir := workerStatePaths(cfg, true, 0)
	if dataRoot != filepath.Join(cfg, "remote") || runtimeDir != filepath.Join(cfg, "remote-runtime") {
		t.Fatalf("可穿越配置目录应沿用配置布局，got data=%q runtime=%q", dataRoot, runtimeDir)
	}
}

// TestWorkerStatePathsNonRootUnchanged 验证非 root 进程不做系统目录切换。
func TestWorkerStatePathsNonRootUnchanged(t *testing.T) {
	private := filepath.Join(t.TempDir(), "cfg")
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	dataRoot, runtimeDir := workerStatePaths(private, true, 1000)
	if dataRoot != filepath.Join(private, "remote") || runtimeDir != filepath.Join(private, "remote-runtime") {
		t.Fatalf("非 root 保持原路径，got data=%q runtime=%q", dataRoot, runtimeDir)
	}
	if d, r := workerStatePaths(private, false, 0); d != filepath.Join(private, "remote") || r != filepath.Join(private, "remote-runtime") {
		t.Fatalf("未启用系统认证保持原路径，got data=%q runtime=%q", d, r)
	}
}
