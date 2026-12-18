// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"io"
	"os"
	"strings"
)

const logTailMaxBytes = 128 << 10

// readLogTail 返回日志文件末尾最多 maxLines 行；文件不存在或读取失败时返回空串。
// 最多从末尾读 logTailMaxBytes 字节，避免把长期运行的大日志整个读入内存。
func readLogTail(path string, maxLines int) string {
	if path == "" {
		return ""
	}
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
