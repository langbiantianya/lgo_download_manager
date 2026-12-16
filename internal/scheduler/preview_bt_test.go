// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"lgo_download_manager/internal/bittorrent"
)

// makeMultiFileTorrent 构造一个多文件种子的 .torrent 文件,返回路径。
// 文件清单:docs/readme.txt(100B) 与 data.bin(300B)。
func makeMultiFileTorrent(t *testing.T) (path string, dir string) {
	t.Helper()
	dir = t.TempDir()
	info := metainfo.Info{
		Name:        "multi-seed",
		PieceLength: 16384,
		Files: []metainfo.FileInfo{
			{Length: 100, Path: []string{"docs", "readme.txt"}},
			{Length: 300, Path: []string{"data.bin"}},
		},
	}
	info.Pieces = make([]byte, 40) // 2 片的 SHA1,内容不影响列表预览。
	infob, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := &metainfo.MetaInfo{InfoBytes: infob}
	data, err := bencode.Marshal(mi)
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(dir, "multi.torrent")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path, dir
}

// TestPreviewBTFilesTorrent 校验本地 .torrent 的文件列表预览:返回种子
// 名与按字节加权算出的总大小,文件路径是种子内相对路径。
func TestPreviewBTFilesTorrent(t *testing.T) {
	path, _ := makeMultiFileTorrent(t)
	s := &Scheduler{}
	name, files, err := s.PreviewBTFiles(context.Background(), path)
	if err != nil {
		t.Fatalf("PreviewBTFiles: %v", err)
	}
	if name != "multi-seed" {
		t.Errorf("name = %q, want multi-seed", name)
	}
	want := []bittorrent.TorrentFileEntry{
		{Path: "docs/readme.txt", Length: 100},
		{Path: "data.bin", Length: 300},
	}
	if len(files) != len(want) {
		t.Fatalf("files = %+v, want %+v", files, want)
	}
	for i := range want {
		if files[i] != want[i] {
			t.Errorf("file %d = %+v, want %+v", i, files[i], want[i])
		}
	}
}

// TestPreviewBTFilesBadSource 校验无效来源报错:空链接与非种子文件
// 都无法预览,而不是返回空列表假装成功。
func TestPreviewBTFilesBadSource(t *testing.T) {
	s := &Scheduler{}
	if _, _, err := s.PreviewBTFiles(context.Background(), "  "); err == nil {
		t.Error("空来源应报错")
	}
	notTorrent := filepath.Join(t.TempDir(), "plain.txt")
	if err := os.WriteFile(notTorrent, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PreviewBTFiles(context.Background(), notTorrent); err == nil {
		t.Error("非种子文件应报错")
	}
}
