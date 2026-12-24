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

	"lgo_download_manager/internal/remoteauth"
)

// torrentMaxBytes 是上传的 .torrent 体积上限。与 internal/bittorrent 的
// MaxTorrentFileSize 一致：种子文件本身是元数据，几十 KB 已属超大。
const torrentMaxBytes = 16 << 20

// handleTorrentUpload 接收浏览器上传的 .torrent 文件并存到服务端磁盘，
// 返回它的本地路径。
//
// 为什么需要它：桌面端工具栏的「添加种子」按钮直接挑本机上的 .torrent
// 文件（internal/ui/main_window.go 的 pickTorrentTasks）。Web 端的浏览器
// 文件在**客户端**机器上，引擎读不到；只有把文件传到服务端、让引擎按
// 本地路径读取，两端的行为才真正一致（引擎支持本地 .torrent 路径作为
// BT 来源，见 internal/scheduler 的本地种子处理）。
//
// 存下来的文件放在配置目录下的 torrents/ 里：任务真正开始下载之前，种子
// 文件必须一直在（引擎在开始时读取它）。
func (s *Server) handleTorrentUpload(w http.ResponseWriter, r *http.Request, _ *remoteauth.User) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	dir := strings.TrimSpace(s.cfg.TorrentDir)
	if dir == "" {
		writeError(w, http.StatusServiceUnavailable, "服务端未配置种子上传目录")
		return
	}
	// 限制请求体大小：种子文件最多 torrentMaxBytes，multipart 本身还要
	// 一点开销，因此留出余量。
	r.Body = http.MaxBytesReader(w, r.Body, torrentMaxBytes+(1<<20))
	if err := r.ParseMultipartForm(torrentMaxBytes); err != nil {
		writeError(w, http.StatusBadRequest, "解析上传内容失败: "+err.Error())
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "缺少种子文件")
		return
	}
	defer file.Close()

	name := sanitizeTorrentName(header.Filename)
	if name == "" {
		writeError(w, http.StatusBadRequest, "种子文件名非法")
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "创建种子目录失败: "+err.Error())
		return
	}
	path := uniqueTorrentPath(dir, name)
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "写入种子文件失败: "+err.Error())
		return
	}
	written, err := io.Copy(dst, io.LimitReader(file, torrentMaxBytes))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
		writeError(w, http.StatusInternalServerError, "写入种子文件失败: "+err.Error())
		return
	}
	if written > torrentMaxBytes {
		_ = os.Remove(path)
		writeError(w, http.StatusRequestEntityTooLarge, "种子文件过大")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"path": path,
		"name": name,
	})
}

// sanitizeTorrentName 把上传文件名收拾成一个安全的单段文件名：去掉路径
// 分隔符与控制字符，保留 .torrent 后缀。空结果返回空串（调用方报错）。
func sanitizeTorrentName(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		return ""
	}
	// 只取最后一段：浏览器可能带上完整路径（IE/旧版）。
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		switch r {
		case ':', '*', '?', '"', '<', '>', '|':
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return ""
	}
	if !strings.HasSuffix(strings.ToLower(name), ".torrent") {
		name += ".torrent"
	}
	return name
}

// uniqueTorrentPath 避免覆盖同名文件：已存在时在扩展名前插入 (N)。
func uniqueTorrentPath(dir, name string) string {
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err != nil {
		return path
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	ext := filepath.Ext(name)
	for i := 1; i < 1000; i++ {
		candidate := filepath.Join(dir, stem+"("+itoa(i)+")"+ext)
		if _, err := os.Stat(candidate); err != nil {
			return candidate
		}
	}
	return path
}
