// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

//go:build !windows

package remotehttp

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// setWorkerCredential 让 worker 子进程以指定 uid/gid 运行（setuid 降权）。
//
// 目标身份与当前进程一致时跳过 Credential：非 root 进程无法调用 setgroups，
// 而本来就无需降权（也便于在同一 uid 下做真实 worker 进程测试）。身份不同
// 时必须走 Credential；非 root 强行切换会在 Start 时被内核拒绝并报错。
func setWorkerCredential(cmd *exec.Cmd, uid, gid int) error {
	if uid == os.Geteuid() && gid == os.Getegid() {
		return nil
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)},
	}
	return nil
}

// socketOwner 返回 socket 文件的 uid/gid，供 verifySocketPrivate 校验属主。
func socketOwner(fi os.FileInfo) (int, int, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, -1, fmt.Errorf("无法读取 socket 属主")
	}
	return int(st.Uid), int(st.Gid), nil
}

// chownPrivateDir 把私有目录归属到 worker 的运行身份。
func chownPrivateDir(path string, uid, gid int) error {
	return os.Chown(path, uid, gid)
}
