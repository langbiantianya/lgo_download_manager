// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

//go:build linux

package remotehttp

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
)

// systemStateBase 是根用户运行系统用户认证时，降权 worker 状态目录的根。
// 不能放在 /root 或用户家目录下：那些目录通常是 0700，setuid 后的 worker
// 即使拥有自己的数据叶子目录，也穿不过父目录。
const systemStateBase = "/var/lib"

// DefaultWorkerStatePaths 返回系统用户 worker 的数据根与 socket 运行目录。
//
// 默认复用引擎配置目录下的 remote / remote-runtime；但以 root 运行且配置
// 目录路径上有非 root 不可穿越的祖先（典型：默认 `/root/.config/...` 或
// 家目录下的自定义 --config）时，改放到 `/var/lib/lgo-download-manager-<hash>/`
// 下的实例专属目录：
//   - dataRoot = <base>，worker 数据目录是 <base>/system/<user>；
//   - runtimeDir = <base>/runtime，socket 是 .../u-<hash>/r-<nonce>.sock。
//
// base 本身由 prepareDataDir 设为 0711（只可穿越、不可列举）；除 /var/lib
// 外不依赖任何家目录祖先，系统用户之间仍通过各自 0700 的数据叶子目录与
// socket 目录隔离。
//
// 同样返回 configPath 下的默认路径用于非 root 或路径本身公开可穿越的场景。
func DefaultWorkerStatePaths(configPath string, systemAuth bool) (dataRoot, runtimeDir string) {
	return workerStatePaths(configPath, systemAuth, os.Geteuid())
}

// workerStatePaths 是 DefaultWorkerStatePaths 的可测试内核（euid 可注入）。
func workerStatePaths(configPath string, systemAuth bool, euid int) (dataRoot, runtimeDir string) {
	dataRoot = filepath.Join(configPath, "remote")
	runtimeDir = filepath.Join(configPath, "remote-runtime")
	if !systemAuth || euid != 0 {
		return dataRoot, runtimeDir
	}
	if pathTraversableByOther(configPath) && pathTraversableByOther(systemStateBase) {
		return dataRoot, runtimeDir
	}
	abs := configPath
	if p, err := filepath.Abs(configPath); err == nil {
		abs = p
	}
	sum := sha256.Sum256([]byte(abs))
	base := filepath.Join(systemStateBase, "lgo-download-manager-"+hex.EncodeToString(sum[:6]))
	return base, filepath.Join(base, "runtime")
}

// pathTraversableByOther 报告路径及其全部祖先目录是否对其他用户带 x 位
// （非 root 目标用户能否穿过这些目录）。路径尚不存在或不是目录返回 false。
func pathTraversableByOther(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	for {
		fi, err := os.Stat(abs)
		if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o001 == 0 {
			return false
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return true
		}
		abs = parent
	}
}
