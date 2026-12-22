// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"fmt"
	"os"
	"path/filepath"
)

// verifySocketPrivate 校验 worker socket 文件的访问边界：
//
//   - socket 文件权限必须是 0600（只有属主可读写）；
//   - 所在目录权限必须是 0700（只有属主可进入、列出）；
//   - 属主 uid/gid 必须与 worker 的运行身份一致（wantUID/wantGID 为 -1 时跳过）。
//
// 三者合起来保证：这个 unix socket 文件只有对应的 worker 进程所属用户能
// 访问，其他用户进程既进不了目录、也读不到 socket。监督者以特权身份连接，
// 但绝不因为权限过宽而把通道暴露给旁人。
func verifySocketPrivate(sock string, wantUID, wantGID int) error {
	fi, err := os.Stat(sock)
	if err != nil {
		return fmt.Errorf("remotehttp: 检查 socket: %w", err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("remotehttp: %s 不是 socket 文件", sock)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		return fmt.Errorf("remotehttp: socket 权限过宽: %04o（应为 0600）", perm)
	}
	// 属主校验按平台实现：Unix 读 Stat_t，Windows 无属主概念返回 -1 跳过。
	uid, gid, err := socketOwner(fi)
	if err != nil {
		return fmt.Errorf("remotehttp: %w", err)
	}
	if wantUID >= 0 && uid >= 0 && uid != wantUID {
		return fmt.Errorf("remotehttp: socket 属主 uid=%d，期望 %d", uid, wantUID)
	}
	if wantGID >= 0 && gid >= 0 && gid != wantGID {
		return fmt.Errorf("remotehttp: socket 属主 gid=%d，期望 %d", gid, wantGID)
	}

	dir := filepath.Dir(sock)
	di, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("remotehttp: 检查 socket 目录: %w", err)
	}
	if perm := di.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("remotehttp: socket 目录权限过宽: %04o（应为 0700）", perm)
	}
	return nil
}
