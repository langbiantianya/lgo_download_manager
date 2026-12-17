// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"lgo_download_manager/internal/bittorrent"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

// blockBTForTest 占用唯一的 BT 并发名额，使转换后的 Pending BT 任务不会
// 真正创建客户端开始网络下载，便于稳定断言转换结果。
func blockBTForTest(sc *Scheduler) {
	sc.mu.Lock()
	sc.btMaxConcurrent = 1
	sc.jobs["bt-occupier"] = &runningJob{bt: true}
	sc.mu.Unlock()
}

func torrentTestData(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	path := makeTestTorrentFile(t, name, content, 1<<10, nil)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestHTTPTorrentResponseConvertedAtProbe(t *testing.T) {
	content := bytes.Repeat([]byte("A"), 2048)
	torrentData := torrentTestData(t, "seed.iso", content)
	expectedInfo, err := bittorrent.InfoBytesFromTorrentFile(torrentData)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-bittorrent")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(torrentData))
	}))
	defer srv.Close()

	dir := t.TempDir()
	downloadDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(downloadDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldSavePath := filepath.Join(downloadDir, "download.bin")
	oldPart := oldSavePath + ".part"
	if err := os.WriteFile(oldPart, []byte("stale partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	sc, cleanup := newTestScheduler(t, st, 4)
	defer func() {
		cleanup()
		_ = st.Close()
	}()
	blockBTForTest(sc)
	events, unsubscribe := sc.Subscribe()
	defer unsubscribe()

	tk, err := sc.Add(AddTaskInput{
		URL: srv.URL + "/download?id=1", SavePath: oldSavePath,
		Protocol: protocol.ProtoHTTP, ChunkCount: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Start(tk.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	expectedDir := filepath.Join(downloadDir, "seed.iso")
	waitFor(t, 5*time.Second, func() bool {
		cur, err := st.GetTask(tk.ID)
		return err == nil && cur.Protocol == string(protocol.ProtoBT) &&
			cur.Status == store.TaskStatus.Pending && cur.SavePath == expectedDir &&
			!sc.running(tk.ID)
	})
	got, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.URL != tk.URL || got.TotalSize != 0 || got.Downloaded != 0 ||
		got.SupportRange || got.IsAllocated || len(got.ChunkProgress) != 0 || len(got.ChunkRanges) != 0 {
		t.Fatalf("converted row not reset: %+v", got)
	}
	if got.ETag != "" || got.LastModified != "" || got.DigestAlgorithm != "" || got.Digest != "" ||
		got.ErrorMessage != "" || got.ErrorKind != "" || !got.CompletedAt.IsZero() {
		t.Fatalf("converted row kept HTTP/terminal fields: %+v", got)
	}
	info, meta, err := st.LoadTorrentMeta(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(info, expectedInfo) || !bytes.Equal(meta, torrentData) {
		t.Fatalf("cached meta mismatch: info %d bytes meta %d bytes", len(info), len(meta))
	}
	if _, err := os.Stat(oldPart); !os.IsNotExist(err) {
		t.Fatalf("stale .part still exists: %v", err)
	}
	if _, err := os.Stat(oldSavePath); !os.IsNotExist(err) {
		t.Fatalf("unexpected file at old save path: %v", err)
	}
	sc.btMu.Lock()
	btClient := sc.bt
	sc.btMu.Unlock()
	if btClient != nil {
		t.Fatal("BT client should not be created while BT slot is occupied")
	}

	sawUpdated := false
	deadline := time.After(2 * time.Second)
	for !sawUpdated {
		select {
		case ev := <-events:
			if ev.Why == "updated" && ev.Task != nil && ev.Task.ID == tk.ID &&
				ev.Task.Protocol == string(protocol.ProtoBT) && ev.Task.Status == store.TaskStatus.Pending {
				sawUpdated = true
			}
		case <-deadline:
			t.Fatal("did not receive updated event for converted task")
		}
	}
}

func TestHTTPTorrentWithoutHeadersConvertedAfterDownload(t *testing.T) {
	content := bytes.Repeat([]byte("B"), 1536)
	torrentData := torrentTestData(t, "linked.iso", content)
	expectedInfo, err := bittorrent.InfoBytesFromTorrentFile(torrentData)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(torrentData)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(torrentData)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	downloadDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(downloadDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldSavePath := filepath.Join(downloadDir, "download.bin")
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	sc, cleanup := newTestScheduler(t, st, 4)
	defer func() {
		cleanup()
		_ = st.Close()
	}()
	blockBTForTest(sc)

	tk, err := sc.Add(AddTaskInput{
		URL: srv.URL + "/linked", SavePath: oldSavePath,
		Protocol: protocol.ProtoHTTP, ChunkCount: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Start(tk.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	expectedDir := filepath.Join(downloadDir, "linked.iso")
	waitFor(t, 10*time.Second, func() bool {
		cur, err := st.GetTask(tk.ID)
		return err == nil && cur.Protocol == string(protocol.ProtoBT) &&
			cur.Status == store.TaskStatus.Pending && cur.SavePath == expectedDir &&
			!sc.running(tk.ID)
	})
	got, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Downloaded != 0 || got.TotalSize != 0 || len(got.ChunkProgress) != 0 {
		t.Fatalf("converted row kept download progress: %+v", got)
	}
	if _, err := os.Stat(oldSavePath); !os.IsNotExist(err) {
		t.Fatalf("downloaded torrent file still exists at old path: %v", err)
	}
	if _, err := os.Stat(oldSavePath + ".part"); !os.IsNotExist(err) {
		t.Fatalf("partial file still exists: %v", err)
	}
	info, meta, err := st.LoadTorrentMeta(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(info, expectedInfo) || !bytes.Equal(meta, torrentData) {
		t.Fatalf("cached meta mismatch: info %d bytes meta %d bytes", len(info), len(meta))
	}
}

func TestHTTPTorrentHintButInvalidPayloadFallsBack(t *testing.T) {
	payload := []byte("this is definitely not a torrent file")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-bittorrent")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(payload))
	}))
	defer srv.Close()

	dir := t.TempDir()
	downloadDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(downloadDir, 0o755); err != nil {
		t.Fatal(err)
	}
	savePath := filepath.Join(downloadDir, "bad.torrent")
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	sc, cleanup := newTestScheduler(t, st, 4)
	defer func() {
		cleanup()
		_ = st.Close()
	}()
	blockBTForTest(sc)

	tk, err := sc.Add(AddTaskInput{
		URL: srv.URL + "/bad", SavePath: savePath,
		Protocol: protocol.ProtoHTTP, ChunkCount: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Start(tk.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitFor(t, 10*time.Second, func() bool {
		cur, err := st.GetTask(tk.ID)
		return err == nil && cur.Status == store.TaskStatus.Completed
	})
	got, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Protocol != string(protocol.ProtoHTTP) || got.SavePath != savePath {
		t.Fatalf("invalid torrent payload changed task identity: %+v", got)
	}
	if got.Downloaded != int64(len(payload)) {
		t.Fatalf("Downloaded = %d, want %d", got.Downloaded, len(payload))
	}
	onDisk, err := os.ReadFile(savePath)
	if err != nil {
		t.Fatalf("downloaded file missing: %v", err)
	}
	if !bytes.Equal(onDisk, payload) {
		t.Fatalf("downloaded content = %q, want %q", onDisk, payload)
	}
	info, meta, err := st.LoadTorrentMeta(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info != nil || meta != nil {
		t.Fatalf("invalid payload should not cache torrent meta: %v / %v", info, meta)
	}
}

func TestLooksLikeTorrentResponse(t *testing.T) {
	cases := []struct {
		name string
		caps *protocol.DriverCapabilities
		want bool
	}{
		{"nil", nil, false},
		{"content-type", &protocol.DriverCapabilities{ContentType: "application/x-bittorrent"}, true},
		{"content-type params", &protocol.DriverCapabilities{ContentType: "application/bittorrent; charset=binary"}, true},
		{"octet-stream", &protocol.DriverCapabilities{ContentType: "application/octet-stream"}, false},
		{"filename", &protocol.DriverCapabilities{Filename: "a.TORRENT"}, true},
		{"filename not torrent", &protocol.DriverCapabilities{Filename: "a.zip"}, false},
		{"final url query", &protocol.DriverCapabilities{FinalURL: "https://x/get/file.torrent?token=1"}, true},
		{"final url normal", &protocol.DriverCapabilities{FinalURL: "https://x/get/file.zip"}, false},
	}
	for _, c := range cases {
		if got := looksLikeTorrentResponse(c.caps); got != c.want {
			t.Errorf("%s: looksLikeTorrentResponse = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestConvertedTorrentDir(t *testing.T) {
	dir := t.TempDir()
	oldSavePath := filepath.Join(dir, "ubuntu.iso")
	if err := os.WriteFile(oldSavePath+".part", []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := convertedTorrentDir(oldSavePath, "ubuntu.iso"); got != oldSavePath {
		t.Fatalf("own partial should not trigger collision: got %q want %q", got, oldSavePath)
	}

	otherDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(otherDir, "seed.iso"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(otherDir, "download.bin")
	want := filepath.Join(otherDir, "seed(1).iso")
	if got := convertedTorrentDir(old, "seed.iso"); got != want {
		t.Fatalf("collision dir = %q, want %q", got, want)
	}
	if got := convertedTorrentDir(old, ""); got != filepath.Join(otherDir, "bt-task") {
		t.Fatalf("empty name dir = %q", got)
	}
	_ = io.Discard
}
