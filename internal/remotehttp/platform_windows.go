// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

//go:build windows

package remotehttp

import (
	"fmt"
	"os"
	"os/exec"
)

// Windows 没有 setuid / uid/gid 概念。系统用户认证本身只在 Linux 开启，
// 这里保留编译可通过的桩：一旦有人试图在 Windows 上启用降权 worker，明确
// 报错而不是静默以高权限运行。
func setWorkerCredential(_ *exec.Cmd, _, _ int) error {
	return fmt.Errorf("remotehttp: 当前平台不支持 setuid 降权 worker")
}

// socketOwner 返回 -1 表示平台无属主概念，verifySocketPrivate 据此跳过校验。
func socketOwner(_ os.FileInfo) (int, int, error) {
	return -1, -1, nil
}

func chownPrivateDir(_ string, _, _ int) error {
	return fmt.Errorf("remotehttp: 当前平台不支持修改目录属主")
}
