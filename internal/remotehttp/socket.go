// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// socketReadyTimeout 是等待 worker 建立 socket 文件的最长时间。
const socketReadyTimeout = 5 * time.Second

// errSocketNotReady 表示 socket 文件存在但权限还没收紧（worker 建好 socket
// 到 chmod 0600 之间有一个很短的窗口）。等待阶段把它当「还没好」处理。
var errSocketNotReady = errors.New("remotehttp: socket 尚未就绪")

// verifySocketPrivate 校验 worker socket 文件的访问边界：
//
//   - socket 文件权限必须是 0600（只有属主可读写）；
//   - 所在目录权限必须是 0700（只有属主可进入、列出），且属主与 worker 一致；
//   - 属主 uid/gid 必须与 worker 的运行身份一致（wantUID/wantGID 为 -1 时跳过）。
//
// 三者合起来保证：这个 unix socket 文件只有对应的 worker 进程所属用户能
// 访问，其他用户进程既进不了目录、也读不到 socket。监督者以特权身份连接，
// 但绝不因为权限过宽而把通道暴露给旁人。
//
// 用 Lstat 而不是 Stat：socket 路径若被换成软链接，Stat 会跟到链接目标上
// 去，校验的就不是那个文件本身了。
func verifySocketPrivate(sock string, wantUID, wantGID int) error {
	fi, err := os.Lstat(sock)
	if err != nil {
		return fmt.Errorf("remotehttp: 检查 socket: %w", err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("remotehttp: %s 不是 socket 文件", sock)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		return fmt.Errorf("%w: socket 权限过宽: %04o（应为 0600）", errSocketNotReady, perm)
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
	di, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("remotehttp: 检查 socket 目录: %w", err)
	}
	if !di.IsDir() {
		return fmt.Errorf("remotehttp: socket 目录不是目录: %s", dir)
	}
	if perm := di.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("%w: socket 目录权限过宽: %04o（应为 0700）", errSocketNotReady, perm)
	}
	// 目录属主同样要核对：目录权限是 0700 但属主是别人的话，worker 身份
	// 进不去，等于通道不可用。
	if wantUID >= 0 {
		duid, dgid, err := socketOwner(di)
		if err != nil {
			return fmt.Errorf("remotehttp: %w", err)
		}
		if duid >= 0 && duid != wantUID {
			return fmt.Errorf("remotehttp: socket 目录属主 uid=%d，期望 %d", duid, wantUID)
		}
		if wantGID >= 0 && dgid >= 0 && dgid != wantGID {
			return fmt.Errorf("remotehttp: socket 目录属主 gid=%d，期望 %d", dgid, wantGID)
		}
	}
	return nil
}

// waitSocketReady 等 worker 把 socket 文件建出来，并立刻校验它的权限与
// 属主。必须在把 worker token 发出去之前完成校验：socket 的访问边界没
// 确认之前就握手，等于先把凭据递给了还不知道是谁的通道。
func waitSocketReady(sock string, wantUID, wantGID int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		err := verifySocketPrivate(sock, wantUID, wantGID)
		if err == nil {
			return nil
		}
		lastErr = err
		// 文件还不存在、权限还没收紧，都是「worker 还在起」：继续等。
		// 其余问题（不是 socket、属主不对）立即失败。
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errSocketNotReady) {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("remotehttp: 等待 worker socket 就绪超时: %w", lastErr)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
