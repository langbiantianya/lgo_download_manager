// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"errors"
	"math"
	"path/filepath"
	"testing"

	"lgo_download_manager/internal/bittorrent"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

func TestCheckAvailableDiskSpace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "nested", "file.bin")
	if err := checkAvailableDiskSpace(path, 1); err != nil {
		t.Fatalf("small required space: %v", err)
	}
	err := checkAvailableDiskSpace(path, math.MaxInt64)
	if !errors.Is(err, protocol.ErrInsufficientDiskSpace) {
		t.Fatalf("huge required space err=%v, want ErrInsufficientDiskSpace", err)
	}
}

func TestPreflightBittorrentDisk(t *testing.T) {
	dir := t.TempDir()
	sc := New(nil)
	tk := &store.Task{SavePath: dir}

	// 已经落盘（或体积未知）时无需额外空间。
	if err := sc.preflightBittorrentDisk(tk, bittorrent.Snapshot{Total: 0, Downloaded: 0}); err != nil {
		t.Fatalf("unknown total preflight: %v", err)
	}
	if err := sc.preflightBittorrentDisk(tk, bittorrent.Snapshot{Total: 100, Downloaded: 100}); err != nil {
		t.Fatalf("fully downloaded preflight: %v", err)
	}
	// 少量剩余空间足够。
	if err := sc.preflightBittorrentDisk(tk, bittorrent.Snapshot{Total: 1024, Downloaded: 512}); err != nil {
		t.Fatalf("small required preflight: %v", err)
	}
	// 远超磁盘容量的剩余需求必须报 ErrInsufficientDiskSpace。
	if err := sc.preflightBittorrentDisk(tk, bittorrent.Snapshot{Total: math.MaxInt64, Downloaded: 0}); !errors.Is(err, protocol.ErrInsufficientDiskSpace) {
		t.Fatalf("huge required preflight err = %v, want ErrInsufficientDiskSpace", err)
	}
}
