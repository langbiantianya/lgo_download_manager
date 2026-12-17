// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package bittorrent

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestTorrentFile(t *testing.T, dir, name string) (string, []byte) {
	t.Helper()
	content := fakePayload(300 << 10)
	_, data := makeSingleFileTorrent(t, "local.bin", content, 64<<10)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write torrent file: %v", err)
	}
	return path, data
}

func fileURLForPath(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func TestFetchTorrentFileLocalPathAndFileURL(t *testing.T) {
	dir := t.TempDir()
	path, want := writeTestTorrentFile(t, dir, "My Seed#1.torrent")

	for _, source := range []string{path, fileURLForPath(path)} {
		got, err := FetchTorrentFile(context.Background(), source, nil)
		if err != nil {
			t.Fatalf("FetchTorrentFile(%q): %v", source, err)
		}
		if string(got) != string(want) {
			t.Fatalf("FetchTorrentFile(%q) content mismatch", source)
		}
	}
}

func TestFetchTorrentFileRejectsBadSources(t *testing.T) {
	dir := t.TempDir()

	missing := filepath.Join(dir, "missing.torrent")
	if _, err := FetchTorrentFile(context.Background(), missing, nil); err == nil {
		t.Error("missing file should fail")
	}
	if _, err := FetchTorrentFile(context.Background(), dir, nil); err == nil {
		t.Error("directory source should fail")
	}

	oversized := filepath.Join(dir, "oversized.torrent")
	f, err := os.Create(oversized)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxTorrentFileSize + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if _, err := FetchTorrentFile(context.Background(), oversized, nil); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("oversized file error = %v, want too large", err)
	}

	if _, err := FetchTorrentFile(context.Background(), "ftp://example.com/a.torrent", nil); err == nil {
		t.Error("unsupported scheme should fail")
	}
	if _, err := FetchTorrentFile(context.Background(), "  ", nil); err == nil {
		t.Error("empty source should fail")
	}
}
