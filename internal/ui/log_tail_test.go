// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadLogTail(t *testing.T) {
	dir := t.TempDir()
	if got := readLogTail(filepath.Join(dir, "missing.log"), 10); got != "" {
		t.Fatalf("缺失文件应返回空串，got %q", got)
	}

	path := filepath.Join(dir, "lgdm.log")
	var lines []string
	for i := 1; i <= 5; i++ {
		lines = append(lines, fmt.Sprintf("line-%d", i))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := readLogTail(path, 3), "line-3\nline-4\nline-5"; got != want {
		t.Fatalf("readLogTail(last 3) = %q, want %q", got, want)
	}
	if got, want := readLogTail(path, 10), strings.Join(lines, "\n"); got != want {
		t.Fatalf("readLogTail(all) = %q, want %q", got, want)
	}
}

func TestReadLogTailTruncatesLargeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lgdm.log")
	// 写超过上限的内容：前面的 huge-head 不应出现，末尾行必须保留。
	payload := "huge-head\n" + strings.Repeat("x\n", logTailMaxBytes) + "tail-line\n"
	if err := os.WriteFile(path, []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	got := readLogTail(path, 5)
	if strings.Contains(got, "huge-head") {
		t.Fatal("读取末尾时不应包含文件头部")
	}
	if !strings.HasSuffix(got, "tail-line") {
		t.Fatalf("末尾行丢失: %q", got)
	}
	if len(got) > logTailMaxBytes {
		t.Fatalf("返回内容超过读取上限: %d bytes", len(got))
	}
}
