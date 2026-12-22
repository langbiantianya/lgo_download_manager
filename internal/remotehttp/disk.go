// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"net/http"
	"path/filepath"
	"strings"

	"lgo_download_manager/internal/diskstat"
	"lgo_download_manager/internal/remoteauth"
)

// handleDisk 报告默认保存目录所在文件系统的可用空间与总容量。
//
// 为什么单独开一个端点：桌面端的状态栏有一格磁盘占用（internal/ui 里用
// diskstat.Usage 直接算），Web 前端拿不到——契约里没有任何磁盘信息的方法，
// 业务 API 也只代理契约方法。这里补一个只读端点，让两端的状态栏显示同样
// 的内容。
//
// 只报容量，不报路径：路径本身是服务端设置里的默认保存目录，属于本机配置，
// 没必要经由这个端点再泄一遍。目录没设置时回 unset，前端按桌面端的
// 「未设置」文案显示。
func (s *Server) handleDisk(w http.ResponseWriter, r *http.Request, _ *remoteauth.User) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}

	dir := ""
	if s.cfg.SaveDir != nil {
		dir = strings.TrimSpace(s.cfg.SaveDir())
	}
	if dir == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unset": true})
		return
	}

	// 与桌面端一致：默认保存目录是文件，取它的父目录看所在卷。
	base := filepath.Dir(dir)
	if base == "" {
		base = "."
	}
	free, total, err := diskstat.Usage(base)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取磁盘信息失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"unset": false,
		"free":  free,
		"total": total,
	})
}
