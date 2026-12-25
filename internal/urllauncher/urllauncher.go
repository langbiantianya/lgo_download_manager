// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package urllauncher provides:
//
//   - Cross-platform lgom:// URL parsing (HandleURL, DownloadRequest).
//   - Cross-platform single-instance lock (AcquireLock).
//   - Forwarding from a secondary instance to the primary instance
//     (ListenAndServe / ListenAndServeControl, SendURL, SendEnsureEngine).
//     Linux/macOS 用 Unix domain socket，Windows 用 per-user 命名管道；两种
//     传输共用同一份线上格式（4 字节大端长度前缀 + JSON 负载），见
//     readFrame/writeFrame。
package urllauncher

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
)

const (
	socketName = "instance.sock"
	lockName   = "instance.lock"

	// maxFrameLen 是单帧负载上限。对端可以把长度前缀写成任意 32 位
	// 数字,不设上限就会让我们按它分配内存。
	maxFrameLen = 64 * 1024
)

// DownloadRequest holds parsed URL parameters.
type DownloadRequest struct {
	URL     string
	Name    string
	UA      string
	Headers string
	Cookies string
}

var (
	baseDir    = defaultBaseDir()
	socketPath = filepath.Join(baseDir, socketName)
	lockPath   = filepath.Join(baseDir, lockName)
)

// SetBaseDir overrides the base directory (useful for testing).
//
// Windows 上这个目录不落盘:它只被用来推导单实例互斥体与命名管道的名字
// (见 urllauncher_windows.go 的 instanceName)。
func SetBaseDir(dir string) {
	baseDir = dir
	socketPath = filepath.Join(baseDir, socketName)
	lockPath = filepath.Join(baseDir, lockName)
}

// HandleURL parses an lgom://download?... URL and returns a DownloadRequest.
func HandleURL(rawURL string) (*DownloadRequest, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse url: %w", err)
	}
	if u.Scheme != "lgom" || u.Host != "download" {
		return nil, fmt.Errorf("invalid scheme or host: %s", rawURL)
	}

	q := u.Query()
	return &DownloadRequest{
		URL:     q.Get("url"),
		Name:    q.Get("name"),
		UA:      q.Get("ua"),
		Headers: q.Get("headers"),
		Cookies: q.Get("cookies"),
	}, nil
}

// forwardFrame 是次级实例转发给主实例的线上负载。URL 用于下载交接，
// EnsureEngine 用于请求已在运行的主实例按需拉起下载引擎。
type forwardFrame struct {
	URL          string `json:"url,omitempty"`
	EnsureEngine bool   `json:"ensure_engine,omitempty"`
}

// readFrame 读取一帧转发负载。长度前缀非法、负载超限或 JSON 无法解析都返回错误。
func readFrame(r io.Reader) (forwardFrame, error) {
	var length uint32
	if err := binary.Read(r, binary.BigEndian, &length); err != nil {
		return forwardFrame{}, fmt.Errorf("read frame length: %w", err)
	}
	if length > maxFrameLen {
		return forwardFrame{}, fmt.Errorf("frame too large: %d bytes", length)
	}

	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		return forwardFrame{}, fmt.Errorf("read frame body: %w", err)
	}

	var f forwardFrame
	if err := json.Unmarshal(buf, &f); err != nil {
		return forwardFrame{}, fmt.Errorf("decode frame: %w", err)
	}
	return f, nil
}

// writeFrame 写出一帧:4 字节大端长度前缀 + JSON 负载。
func writeFrame(w io.Writer, f forwardFrame) error {
	data, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("encode frame: %w", err)
	}
	if err := binary.Write(w, binary.BigEndian, uint32(len(data))); err != nil {
		return fmt.Errorf("write frame length: %w", err)
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("write frame body: %w", err)
	}
	return nil
}

func dispatchForwardFrame(f forwardFrame, onURL func(url string), onEnsure func()) {
	if f.EnsureEngine {
		if onEnsure != nil {
			onEnsure()
		}
		return
	}
	if f.URL != "" && onURL != nil {
		onURL(f.URL)
	}
}
