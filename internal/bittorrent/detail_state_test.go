// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package bittorrent

import (
	"errors"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
)

// TestDetailStateText 表驱动覆盖细化状态分支。
func TestDetailStateText(t *testing.T) {
	cases := []struct {
		name                    string
		hasInfo, complete, seed bool
		peers                   int
		speed                   float64
		idle                    time.Duration
		want                    string
	}{
		{"metadata", false, false, false, 3, 0, 0, btStateMetadata},
		{"seeding", true, true, true, 3, 0, 0, btStateSeeding},
		{"completed", true, true, false, 0, 0, 0, btStateCompleted},
		{"searching", true, false, false, 0, 0, 0, btStateSearching},
		{"stalled", true, false, false, 2, 0, btStallThreshold, btStateStalled},
		{"stalled over threshold", true, false, false, 2, 0, btStallThreshold + time.Second, btStateStalled},
		{"still progressing", true, false, false, 2, 1024, btStallThreshold, btStateDownloading},
		{"below threshold", true, false, false, 2, 0, btStallThreshold - time.Second, btStateDownloading},
	}
	for _, c := range cases {
		if got := detailStateText(c.hasInfo, c.complete, c.seed, c.peers, c.speed, c.idle); got != c.want {
			t.Errorf("%s: detailStateText = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestHandleDetailStateTracksProgressStall 验证进度增长会重置停滞计时，
// 长时间无增长且无速度时进入 stalled。
func TestHandleDetailStateTracksProgressStall(t *testing.T) {
	now := time.Now()
	h := &Handle{lastProgressAt: now.Add(-2 * btStallThreshold), lastProgressBytes: 100}
	d := &Detail{Downloaded: 100, Peers: 1}
	if got := h.detailState(d, true, now); got != btStateStalled {
		t.Fatalf("no progress for long = %q, want %q", got, btStateStalled)
	}
	d.Downloaded = 200
	if got := h.detailState(d, true, now); got != btStateDownloading {
		t.Fatalf("progress resumed = %q, want %q", got, btStateDownloading)
	}
	if got := h.detailState(d, true, now.Add(btStallThreshold-time.Second)); got != btStateDownloading {
		t.Fatalf("just under threshold = %q, want downloading", got)
	}
	if got := h.detailState(d, true, now.Add(btStallThreshold)); got != btStateStalled {
		t.Fatalf("idle at threshold = %q, want stalled", got)
	}
}

// TestHandleDetailStateWithoutInfoResetsClock 验证元数据未到时状态为 metadata，
// 并重置进度基准，避免元数据刚到就因启动等待时间被误判为停滞。
func TestHandleDetailStateWithoutInfoResetsClock(t *testing.T) {
	now := time.Now()
	h := &Handle{lastProgressAt: now.Add(-time.Hour), lastProgressBytes: 50}
	if got := h.detailState(&Detail{Peers: 2}, false, now); got != btStateMetadata {
		t.Fatalf("without info = %q, want %q", got, btStateMetadata)
	}
	if h.lastProgressBytes != 0 || !h.lastProgressAt.Equal(now) {
		t.Fatalf("progress baseline not reset: bytes=%d at=%v", h.lastProgressBytes, h.lastProgressAt)
	}
}

// TestTrackerStateBookTransitions 验证 tracker announce 状态机与成功/失败计数。
func TestTrackerStateBookTransitions(t *testing.T) {
	book := newTrackerStateBook()
	const ih = "ABCDEF0123456789"
	const url = "udp://tracker.example:6969/announce"
	snap := func() TrackerStatus {
		t.Helper()
		out := book.snapshot(ih, []string{url})
		if len(out) != 1 {
			t.Fatalf("snapshot len = %d, want 1", len(out))
		}
		return out[0]
	}
	if got := snap(); got.Status != "idle" {
		t.Fatalf("initial status = %q, want idle", got.Status)
	}
	book.handle(torrent.StatusUpdatedEvent{Event: torrent.TrackerConnected, InfoHash: ih, Url: url})
	if got := snap(); got.Status != "working" {
		t.Fatalf("connected status = %q, want working", got.Status)
	}
	book.handle(torrent.StatusUpdatedEvent{
		Event: torrent.TrackerAnnounceError, InfoHash: ih, Url: url, Error: errors.New("timeout"),
	})
	if got := snap(); got.Status != "error" || got.Message != "timeout" || got.Failures != 1 {
		t.Fatalf("error status = %+v", got)
	}
	book.handle(torrent.StatusUpdatedEvent{Event: torrent.TrackerAnnounceSuccessful, InfoHash: ih, Url: url})
	if got := snap(); got.Status != "working" || got.Message != "" || got.Successes != 1 || got.Failures != 1 {
		t.Fatalf("recovered status = %+v", got)
	}
	book.handle(torrent.StatusUpdatedEvent{Event: torrent.TrackerDisconnected, InfoHash: ih, Url: url})
	if got := snap(); got.Status != "idle" {
		t.Fatalf("disconnected status = %+v", got)
	}
	// 不同 infohash 的状态互不串扰。
	other := book.snapshot("other", []string{url})
	if len(other) != 1 || other[0].Status != "idle" {
		t.Fatalf("other infohash status = %+v", other)
	}
}
