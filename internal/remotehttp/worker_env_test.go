// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"strings"
	"testing"

	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/remoteauth"
	"lgo_download_manager/internal/rpc"
)

func TestWorkerEnvIsolated(t *testing.T) {
	// 监督者（常驻主引擎）可能以 root 运行，日志目录与环境变量不应泄漏给
	// 降权 worker：否则系统用户打不开 root-only 日志文件，worker 启动即失败。
	t.Setenv(logging.EnvLogDir, "/root/.config/lgo_download_manager")
	t.Setenv(logging.EnvDebug, "1")
	id := WorkerIdentity{
		UserID: "u1", Username: "sysuser", Kind: remoteauth.UserSystem,
		UID: 1000, GID: 1000, HomeDir: "/home/sysuser", DataDir: "/srv/remote/system/sysuser",
	}
	env := workerEnv(id, "/tmp/rpc.sock", "tok")
	joined := "\n" + strings.Join(env, "\n") + "\n"
	for _, want := range []string{
		"\n" + EnvRemoteWorker + "=1\n",
		"\n" + rpc.EnvEngineChild + "=1\n",
		"\n" + rpc.EnvEngineListen + "=unix:/tmp/rpc.sock\n",
		"\nHOME=/home/sysuser\n",
		"\nUSER=sysuser\n",
		"\nXDG_CONFIG_HOME=/home/sysuser/.config\n",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("worker 环境缺少 %q: %v", want, env)
		}
	}
	for _, banned := range []string{
		"\n" + logging.EnvLogDir + "=",
		"\n" + logging.EnvDebug + "=",
	} {
		if strings.Contains(joined, banned) {
			t.Fatalf("worker 不应继承监督者日志环境 %q: %v", banned, env)
		}
	}
}
