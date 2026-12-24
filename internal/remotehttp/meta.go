// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/remoteauth"
	"lgo_download_manager/internal/version"
)

// logTailMaxBytes 是读取日志尾部时的字节上限：只从文件末尾往前取这么多
// 字节，避免长期运行的日志被整个读进内存。
const logTailMaxBytes = 128 << 10

// logTailLines 是返回给前端的日志行数上限（与桌面端设置页一致）。
const logTailLines = 200

// handleVersion 报告构建版本信息（版本号、提交号、构建时间）。
//
// 为什么单独开一个端点：桌面端设置页的「关于」直接读 internal/version
// 里的链接期变量，Web 前端拿不到它们——契约里没有任何版本方法，业务 API
// 也只代理契约方法。这里补一个只读端点，让两端的「关于」页显示同样的
// 内容。
//
// 只暴露版本号这类构建信息，不含任何机器状态，因此与 /disk 不同：不返回
// 路径之类的本机细节。
func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request, _ *remoteauth.User) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"version": version.Version,
		"commit":  version.Commit,
		"date":    version.Date,
	})
}

// handleLogs 返回日志文件末尾的若干行，供前端的「最近日志」视图使用。
//
// 与桌面端的 readLogTail 语义一致：日志写到标准错误时（--debug）没有
// 文件可读，此时回 unset，前端按桌面端同样的「未配置日志目录」文案显示。
//
// 日志内容属于本机运行信息，因此必须带会话才能读取。
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request, _ *remoteauth.User) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	dir := strings.TrimSpace(logging.LogDir())
	if dir == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unset": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"unset": false,
		"lines": readLogTail(filepath.Join(dir, "lgdm.log"), logTailLines),
	})
}

// readLogTail 返回日志文件末尾最多 maxLines 行；文件不存在或读取失败时
// 返回空串。最多从末尾读 logTailMaxBytes 字节，避免把长期运行的大日志
// 整个读进内存。
func readLogTail(path string, maxLines int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	truncated := info.Size() > logTailMaxBytes
	if truncated {
		if _, err := f.Seek(info.Size()-logTailMaxBytes, io.SeekStart); err != nil {
			return ""
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, logTailMaxBytes))
	if err != nil {
		return ""
	}
	text := strings.TrimRight(string(data), "\r\n")
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	if truncated && len(lines) > 1 {
		// 从中间截断时首行大概率不完整，直接丢弃。
		lines = lines[1:]
	}
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}
