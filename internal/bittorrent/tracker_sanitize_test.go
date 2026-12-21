// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package bittorrent

import (
	"context"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

func TestSanitizeTrackerListAndTiers(t *testing.T) {
	list := sanitizeTrackerList([]string{
		"  udp://tracker1.example:6969/announce\r",
		"http://tracker2.example:80/announce\n",
		"\t \r\n",
		"http://tracker3.example/announce",
	})
	want := []string{
		"udp://tracker1.example:6969/announce",
		"http://tracker2.example:80/announce",
		"http://tracker3.example/announce",
	}
	if len(list) != len(want) {
		t.Fatalf("sanitizeTrackerList len = %d (%q), want %d", len(list), list, len(want))
	}
	for i := range want {
		if list[i] != want[i] {
			t.Fatalf("sanitizeTrackerList[%d] = %q, want %q", i, list[i], want[i])
		}
	}
	if got := sanitizeTrackerList([]string{"\r", " ", "\n"}); got != nil {
		t.Fatalf("all-blank list = %v, want nil", got)
	}
	tiers := sanitizeTrackerTiers([][]string{
		{"udp://a.example:80/announce\r", " ", "udp://b.example:80/announce\n"},
		{"\r\n"},
		nil,
	})
	if len(tiers) != 1 || len(tiers[0]) != 2 ||
		tiers[0][0] != "udp://a.example:80/announce" || tiers[0][1] != "udp://b.example:80/announce" {
		t.Fatalf("sanitizeTrackerTiers = %#v", tiers)
	}
	if got := sanitizeTrackerTiers(nil); got != nil {
		t.Fatalf("nil tiers = %v, want nil", got)
	}
}

func TestAddTorrentBytesSanitizesTrackers(t *testing.T) {
	requireLoopback(t)
	content := fakePayload(64 << 10)
	mi, data := makeSingleFileTorrent(t, "trackers.bin", content, 32<<10)
	mi.Announce = " http://127.0.0.1:1/announce\r"
	mi.AnnounceList = metainfo.AnnounceList{
		{"udp://tracker1.example:6969/announce\r", "  ", "http://127.0.0.1:1/announce\n"},
		{"\r\n"},
	}
	data, err := bencode.Marshal(mi)
	if err != nil {
		t.Fatal(err)
	}

	m, err := New(Config{MaxPeersPerTorrent: 4, EnableDHT: false, EnablePEX: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer m.Close()
	h, err := m.AddTorrentBytes(context.Background(), data, t.TempDir())
	if err != nil {
		t.Fatalf("AddTorrentBytes: %v", err)
	}
	defer h.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.WaitInfo(ctx); err != nil {
		t.Fatalf("WaitInfo: %v", err)
	}
	got := h.Trackers()
	if len(got) != 1 || len(got[0]) != 2 ||
		got[0][0] != "udp://tracker1.example:6969/announce" ||
		got[0][1] != "http://127.0.0.1:1/announce" {
		t.Fatalf("sanitized trackers = %#v", got)
	}
	d := h.Detail()
	if len(d.Trackers) != 2 ||
		d.Trackers[0] != "udp://tracker1.example:6969/announce" ||
		d.Trackers[1] != "http://127.0.0.1:1/announce" {
		t.Fatalf("detail trackers = %#v", d.Trackers)
	}
}

func TestAddInfoBytesSanitizesTrackers(t *testing.T) {
	requireLoopback(t)
	content := fakePayload(32 << 10)
	mi, _ := makeSingleFileTorrent(t, "info-trackers.bin", content, 32<<10)
	m, err := New(Config{MaxPeersPerTorrent: 4, EnableDHT: false, EnablePEX: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer m.Close()
	h, err := m.AddInfoBytes(context.Background(), mi.InfoBytes,
		[][]string{{"udp://tracker.example:6969/announce\r"}}, t.TempDir())
	if err != nil {
		t.Fatalf("AddInfoBytes: %v", err)
	}
	defer h.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.WaitInfo(ctx); err != nil {
		t.Fatalf("WaitInfo: %v", err)
	}
	got := h.Trackers()
	if len(got) != 1 || len(got[0]) != 1 || got[0][0] != "udp://tracker.example:6969/announce" {
		t.Fatalf("AddInfoBytes trackers = %#v", got)
	}
}

func TestParseStoredMetaSanitizesTrackers(t *testing.T) {
	content := fakePayload(32 << 10)
	mi, _ := makeSingleFileTorrent(t, "stored.bin", content, 32<<10)
	mi.AnnounceList = metainfo.AnnounceList{{"http://tracker.example:80/announce\r"}}
	full, err := bencode.Marshal(mi)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := ParseStoredMeta(full, nil)
	if err != nil {
		t.Fatalf("ParseStoredMeta: %v", err)
	}
	if len(meta.Trackers) != 1 || meta.Trackers[0] != "http://tracker.example:80/announce" {
		t.Fatalf("stored meta trackers = %#v", meta.Trackers)
	}
}
