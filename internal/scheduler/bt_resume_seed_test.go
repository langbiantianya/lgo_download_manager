// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"context"
	"crypto/sha1"
	"encoding/binary"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"lgo_download_manager/internal/bittorrent"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

type seedResumeTracker struct {
	mu    sync.Mutex
	peers map[string]int
}

func (tr *seedResumeTracker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	port, _ := strconv.Atoi(q.Get("port"))
	ip := q.Get("ip")
	if ip == "" {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			ip = host
		}
	}
	key := net.JoinHostPort(ip, strconv.Itoa(port))
	tr.mu.Lock()
	if tr.peers == nil {
		tr.peers = map[string]int{}
	}
	if q.Get("event") == "stopped" {
		delete(tr.peers, key)
	} else if port > 0 {
		tr.peers[key] = port
	}
	var peerBytes []byte
	for k, p := range tr.peers {
		if k == key {
			continue
		}
		host, _, err := net.SplitHostPort(k)
		if err != nil {
			continue
		}
		v4 := net.ParseIP(host).To4()
		if v4 == nil {
			continue
		}
		peerBytes = append(peerBytes, v4...)
		var pb [2]byte
		binary.BigEndian.PutUint16(pb[:], uint16(p))
		peerBytes = append(peerBytes, pb[:]...)
	}
	tr.mu.Unlock()
	data, _ := bencode.Marshal(struct {
		Interval int    `bencode:"interval"`
		Peers    string `bencode:"peers"`
	}{Interval: 1, Peers: string(peerBytes)})
	_, _ = w.Write(data)
}

func makeSingleFileTorrentBytes(t *testing.T, name string, content []byte, pieceLen int64, announce string) ([]byte, []byte) {
	t.Helper()
	info := metainfo.Info{Name: name, Length: int64(len(content)), PieceLength: pieceLen}
	for off := int64(0); off < int64(len(content)); off += pieceLen {
		end := off + pieceLen
		if end > int64(len(content)) {
			end = int64(len(content))
		}
		sum := sha1.Sum(content[off:end])
		info.Pieces = append(info.Pieces, sum[:]...)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := &metainfo.MetaInfo{InfoBytes: infoBytes}
	if announce != "" {
		mi.Announce = announce
	}
	full, err := bencode.Marshal(mi)
	if err != nil {
		t.Fatal(err)
	}
	return infoBytes, full
}

func createCompletedBTTask(t *testing.T, st *store.Store, torrentPath, savePath string, infoBytes, fullMeta []byte, total int64, btFiles []string) *store.Task {
	t.Helper()
	tk := &store.Task{
		ID:            newID(),
		URL:           torrentPath,
		SavePath:      savePath,
		Protocol:      string(protocol.ProtoBT),
		TotalSize:     total,
		Downloaded:    total,
		Status:        store.TaskStatus.Completed,
		ChunkProgress: []int64{total},
		ChunkRanges:   []int64{0, total},
		BTFiles:       btFiles,
	}
	if err := st.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTorrentMeta(tk.ID, infoBytes, fullMeta); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskMeta(tk.ID, total, true, false, 1); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskProgress(tk.ID, total, []int64{total}, store.TaskStatus.Completed, ""); err != nil {
		t.Fatal(err)
	}
	return tk
}

func hasActiveSeed(sc *Scheduler, taskID string) bool {
	_, ok := sc.activeSeedingTaskIDs()[taskID]
	return ok
}

func TestResumeCompletedSeedsUploadsToLeecher(t *testing.T) {
	content := make([]byte, 512<<10)
	for i := range content {
		content[i] = byte((i*31 + 7) % 251)
	}
	const pieceLen = 64 << 10
	tr := &seedResumeTracker{}
	trSrv := httptest.NewServer(tr)
	defer trSrv.Close()

	infoBytes, torrentBytes := makeSingleFileTorrentBytes(t, "s.bin", content, pieceLen, trSrv.URL+"/announce")
	torrentPath := filepath.Join(t.TempDir(), "s.torrent")
	if err := os.WriteFile(torrentPath, torrentBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	saveDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(saveDir, "s.bin"), content, 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc := New(st)
	sc.SetBittorrentConfig(bittorrent.Config{
		MaxPeersPerTorrent: 8, EnableDHT: false, EnablePEX: false,
		SeedRatio: 2, MaxSeeding: 2, MaxConcurrentTasks: 2,
	})
	defer sc.CloseBittorrent()

	tk := createCompletedBTTask(t, st, torrentPath, saveDir, infoBytes, torrentBytes, int64(len(content)), nil)
	sc.ResumeCompletedSeeds()
	if !hasActiveSeed(sc, tk.ID) {
		t.Fatalf("completed task was not resumed for seeding; active=%v", sc.activeSeedingTaskIDs())
	}
	marked, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if marked.Status != store.TaskStatus.Seeding {
		t.Fatalf("legacy completed seed status = %s, want Seeding", marked.Status)
	}

	leecher, err := bittorrent.New(bittorrent.Config{MaxPeersPerTorrent: 8, EnableDHT: false, EnablePEX: false})
	if err != nil {
		t.Fatal(err)
	}
	defer leecher.Close()
	h2, err := leecher.AddTorrentBytes(context.Background(), torrentBytes, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h2.StartDownloading()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := h2.WaitInfo(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, func() bool {
		return h2.Snapshot().Complete
	})
	if snap := h2.Snapshot(); !snap.Complete || snap.Downloaded != int64(len(content)) {
		t.Fatalf("leecher did not complete from resumed seed: %+v", snap)
	}

	sc.CloseBittorrent()
	cur, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Seeding {
		t.Fatalf("CloseBittorrent changed seeding status to %s", cur.Status)
	}
	if cur.BTUploaded <= 0 {
		t.Fatalf("uploaded bytes were not persisted on seed stop: %+v", cur)
	}
	persisted := cur.BTUploaded

	// 模拟再次启动引擎:恢复做种时应带入已持久化的累计上传量。
	sc2 := New(st)
	sc2.SetBittorrentConfig(bittorrent.Config{
		MaxPeersPerTorrent: 8, EnableDHT: false, EnablePEX: false,
		SeedRatio: 2, MaxSeeding: 2, MaxConcurrentTasks: 2,
	})
	defer sc2.CloseBittorrent()
	sc2.ResumeCompletedSeeds()
	if !hasActiveSeed(sc2, tk.ID) {
		t.Fatalf("task was not resumed on second startup; active=%v", sc2.activeSeedingTaskIDs())
	}
	sc2.seedsMu.Lock()
	base := sc2.btSeeds[tk.ID].baseUploaded
	sc2.seedsMu.Unlock()
	if base != persisted {
		t.Fatalf("resumed seed baseUploaded = %d, want persisted %d", base, persisted)
	}
}

func TestResetTaskClearsPersistedBTUploaded(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc := New(st)
	defer sc.CloseBittorrent()
	tk := &store.Task{
		ID: newID(), URL: "magnet:?xt=urn:btih:0000000000000000000000000000000000000000",
		SavePath: t.TempDir(), Protocol: string(protocol.ProtoBT),
		Status: store.TaskStatus.Completed, ChunkProgress: []int64{},
	}
	if err := st.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskBTUploaded(tk.ID, 12345); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskBTSeedingState(tk.ID, true, true); err != nil {
		t.Fatal(err)
	}
	if err := sc.ResetTask(tk.ID); err != nil {
		t.Fatal(err)
	}
	cur, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Pending || cur.BTUploaded != 0 || cur.BTForceSeeding || cur.BTSeedStopped {
		t.Fatalf("after reset status=%s uploaded=%d force=%v stopped=%v, want Pending/0/false/false",
			cur.Status, cur.BTUploaded, cur.BTForceSeeding, cur.BTSeedStopped)
	}
}

func TestResumeCompletedSeedsSkipsIneligibleTasks(t *testing.T) {
	content := make([]byte, 256<<10)
	for i := range content {
		content[i] = byte((i*17 + 3) % 251)
	}
	const pieceLen = 64 << 10
	infoBytes, torrentBytes := makeSingleFileTorrentBytes(t, "s.bin", content, pieceLen, "")
	torrentPath := filepath.Join(t.TempDir(), "s.torrent")
	if err := os.WriteFile(torrentPath, torrentBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("ratio_reached", func(t *testing.T) {
		saveDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(saveDir, "s.bin"), content, 0o644); err != nil {
			t.Fatal(err)
		}
		st, err := store.Open(filepath.Join(t.TempDir(), "lgdm.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		sc := New(st)
		sc.SetBittorrentConfig(bittorrent.Config{SeedRatio: 2, MaxSeeding: 2, EnableDHT: false, EnablePEX: false})
		defer sc.CloseBittorrent()
		tk := createCompletedBTTask(t, st, torrentPath, saveDir, infoBytes, torrentBytes, int64(len(content)), nil)
		if err := st.UpdateTaskBTUploaded(tk.ID, 2*int64(len(content))); err != nil {
			t.Fatal(err)
		}
		sc.ResumeCompletedSeeds()
		if hasActiveSeed(sc, tk.ID) {
			t.Fatal("task whose persisted ratio already reached should not resume seeding")
		}
		sc.btMu.Lock()
		bt := sc.bt
		sc.btMu.Unlock()
		if bt != nil {
			t.Fatal("resume should not initialize BT client when no task is eligible")
		}
	})

	t.Run("missing_file", func(t *testing.T) {
		saveDir := t.TempDir()
		st, err := store.Open(filepath.Join(t.TempDir(), "lgdm.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		sc := New(st)
		sc.SetBittorrentConfig(bittorrent.Config{SeedRatio: 2, MaxSeeding: 2, EnableDHT: false, EnablePEX: false})
		defer sc.CloseBittorrent()
		tk := createCompletedBTTask(t, st, torrentPath, saveDir, infoBytes, torrentBytes, int64(len(content)), nil)
		sc.ResumeCompletedSeeds()
		if hasActiveSeed(sc, tk.ID) {
			t.Fatal("task with missing data files should not resume seeding")
		}
		if _, err := os.Stat(filepath.Join(saveDir, "s.bin")); !os.IsNotExist(err) {
			t.Fatalf("resume must not recreate missing file: err=%v", err)
		}
	})

	t.Run("selective_files", func(t *testing.T) {
		const partSize = 64 << 10
		a := make([]byte, partSize)
		b := make([]byte, partSize)
		for i := 0; i < partSize; i++ {
			a[i] = byte((i*13 + 1) % 251)
			b[i] = byte((i*19 + 5) % 251)
		}
		info := metainfo.Info{
			Name:        "pkg",
			PieceLength: partSize,
			Files: []metainfo.FileInfo{
				{Path: []string{"a.bin"}, Length: int64(len(a))},
				{Path: []string{"b.bin"}, Length: int64(len(b))},
			},
		}
		for _, part := range [][]byte{a, b} {
			sum := sha1.Sum(part)
			info.Pieces = append(info.Pieces, sum[:]...)
		}
		selInfoBytes, err := bencode.Marshal(info)
		if err != nil {
			t.Fatal(err)
		}
		selMeta, err := bencode.Marshal(&metainfo.MetaInfo{InfoBytes: selInfoBytes})
		if err != nil {
			t.Fatal(err)
		}
		selPath := filepath.Join(t.TempDir(), "pkg.torrent")
		if err := os.WriteFile(selPath, selMeta, 0o644); err != nil {
			t.Fatal(err)
		}
		saveDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(saveDir, "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(saveDir, "pkg", "a.bin"), a, 0o644); err != nil {
			t.Fatal(err)
		}
		st, err := store.Open(filepath.Join(t.TempDir(), "lgdm.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		sc := New(st)
		sc.SetBittorrentConfig(bittorrent.Config{SeedRatio: 2, MaxSeeding: 2, EnableDHT: false, EnablePEX: false})
		defer sc.CloseBittorrent()
		tk := createCompletedBTTask(t, st, selPath, saveDir, selInfoBytes, selMeta, int64(len(a)), []string{"a.bin"})
		sc.ResumeCompletedSeeds()
		if !hasActiveSeed(sc, tk.ID) {
			t.Fatal("selective task should resume seeding when selected files are complete")
		}
	})
}

func TestKeepSeedingFromUsesPersistedUploadBase(t *testing.T) {
	oldStart := startSeedMonitor
	startSeedMonitor = func(*Scheduler, string, *bittorrent.Handle, int64) {}
	defer func() { startSeedMonitor = oldStart }()

	sc := &Scheduler{btCfg: bittorrent.Config{SeedRatio: 2, MaxSeeding: 2}, btSeeds: map[string]*seedEntry{}}
	h := &bittorrent.Handle{}
	if sc.keepSeedingFrom("done", h, 100, 200) {
		t.Fatal("keepSeedingFrom should reject task whose persisted upload already reached ratio")
	}
	if !sc.keepSeedingFrom("seeding", h, 100, 40) {
		t.Fatal("keepSeedingFrom rejected task below ratio")
	}
	sc.seedsMu.Lock()
	base := sc.btSeeds["seeding"].baseUploaded
	sc.seedsMu.Unlock()
	if base != 40 {
		t.Fatalf("seedEntry.baseUploaded = %d, want 40", base)
	}
	if got := sc.seedUploadedBytes("seeding", h); got != 40 {
		t.Fatalf("seedUploadedBytes = %d, want 40", got)
	}
}

func TestBTDownloadCompletionEntersSeedingUntilDisabled(t *testing.T) {
	const size = 1 << 20
	_, torrentPath, st, sch, dir, cleanup := newBTRestoreFixture(t, size, 64<<10, 512)
	defer cleanup()
	btCfg := bittorrent.Config{
		MaxPeersPerTorrent: 8, EnableDHT: false, EnablePEX: false,
		SeedRatio: 2, MaxSeeding: 2, MaxConcurrentTasks: 2,
	}
	sch.SetBittorrentConfig(btCfg)

	tk, err := sch.Add(AddTaskInput{
		URL:      torrentPath,
		SavePath: filepath.Join(dir, "task"),
		Protocol: protocol.ProtoBT,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sch.Start(tk.ID); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 20*time.Second, func() bool {
		cur, err := st.GetTask(tk.ID)
		return err == nil && cur.Status == store.TaskStatus.Seeding
	})
	seeding, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if seeding.Downloaded != size || seeding.TotalSize != size {
		t.Fatalf("seeding progress downloaded=%d total=%d, want %d", seeding.Downloaded, seeding.TotalSize, size)
	}
	if seeding.CompletedAt.IsZero() {
		t.Fatal("seeding task should record download completion time")
	}
	if !hasActiveSeed(sch, tk.ID) {
		t.Fatalf("seeding task is not registered for upload; active=%v", sch.activeSeedingTaskIDs())
	}
	seedingList, err := sch.List(store.FilterSeeding, store.SortCreatedAsc)
	if err != nil {
		t.Fatal(err)
	}
	if len(seedingList) != 1 || seedingList[0].ID != tk.ID {
		t.Fatalf("FilterSeeding = %+v, want task %s", seedingList, tk.ID)
	}
	completedList, err := sch.List(store.FilterCompleted, store.SortCreatedAsc)
	if err != nil {
		t.Fatal(err)
	}
	if len(completedList) != 0 {
		t.Fatalf("FilterCompleted must exclude Seeding, got %+v", completedList)
	}

	btCfg.SeedRatio = 0
	sch.SetBittorrentConfig(btCfg)
	waitFor(t, 5*time.Second, func() bool {
		cur, err := st.GetTask(tk.ID)
		return err == nil && cur.Status == store.TaskStatus.Completed
	})
	done, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !done.CompletedAt.Equal(seeding.CompletedAt) {
		t.Fatalf("CompletedAt changed from %v to %v", seeding.CompletedAt, done.CompletedAt)
	}
	if hasActiveSeed(sch, tk.ID) {
		t.Fatal("disabling seeding should stop active upload")
	}
}

func TestResumeSeedingStatusTransitions(t *testing.T) {
	content := make([]byte, 256<<10)
	for i := range content {
		content[i] = byte((i*23 + 9) % 251)
	}
	const pieceLen = 64 << 10
	infoBytes, torrentBytes := makeSingleFileTorrentBytes(t, "s.bin", content, pieceLen, "")
	torrentPath := filepath.Join(t.TempDir(), "s.torrent")
	if err := os.WriteFile(torrentPath, torrentBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	newTask := func(t *testing.T, status store.Status, uploaded int64) (*store.Store, *store.Task, string) {
		t.Helper()
		saveDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(saveDir, "s.bin"), content, 0o644); err != nil {
			t.Fatal(err)
		}
		st, err := store.Open(filepath.Join(t.TempDir(), "lgdm.db"))
		if err != nil {
			t.Fatal(err)
		}
		tk := createCompletedBTTask(t, st, torrentPath, saveDir, infoBytes, torrentBytes, int64(len(content)), nil)
		if status == store.TaskStatus.Seeding {
			if err := st.UpdateTaskProgress(tk.ID, int64(len(content)), []int64{int64(len(content))}, store.TaskStatus.Seeding, ""); err != nil {
				st.Close()
				t.Fatal(err)
			}
		}
		if uploaded > 0 {
			if err := st.UpdateTaskBTUploaded(tk.ID, uploaded); err != nil {
				st.Close()
				t.Fatal(err)
			}
		}
		return st, tk, saveDir
	}

	t.Run("seeding_disabled", func(t *testing.T) {
		st, tk, _ := newTask(t, store.TaskStatus.Seeding, 0)
		defer st.Close()
		sc := New(st)
		sc.SetBittorrentConfig(bittorrent.Config{SeedRatio: 0, MaxSeeding: 2, EnableDHT: false, EnablePEX: false})
		defer sc.CloseBittorrent()
		sc.ResumeCompletedSeeds()
		cur, err := st.GetTask(tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Status != store.TaskStatus.Completed {
			t.Fatalf("status with seeding disabled = %s, want Completed", cur.Status)
		}
		if len(sc.activeSeedingTaskIDs()) != 0 {
			t.Fatal("seeding must not start when SeedRatio is 0")
		}
	})

	t.Run("ratio_reached", func(t *testing.T) {
		st, tk, _ := newTask(t, store.TaskStatus.Seeding, 2*int64(len(content)))
		defer st.Close()
		sc := New(st)
		sc.SetBittorrentConfig(bittorrent.Config{SeedRatio: 2, MaxSeeding: 2, EnableDHT: false, EnablePEX: false})
		defer sc.CloseBittorrent()
		sc.ResumeCompletedSeeds()
		cur, err := st.GetTask(tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Status != store.TaskStatus.Completed {
			t.Fatalf("status after ratio reached = %s, want Completed", cur.Status)
		}
		if hasActiveSeed(sc, tk.ID) {
			t.Fatal("ratio-reached task must not resume seeding")
		}
	})

	t.Run("persisted_seeding_resumes", func(t *testing.T) {
		st, tk, _ := newTask(t, store.TaskStatus.Seeding, 0)
		defer st.Close()
		sc := New(st)
		sc.SetBittorrentConfig(bittorrent.Config{SeedRatio: 2, MaxSeeding: 2, EnableDHT: false, EnablePEX: false})
		defer sc.CloseBittorrent()
		sc.ResumeCompletedSeeds()
		if !hasActiveSeed(sc, tk.ID) {
			t.Fatalf("persisted Seeding task was not resumed; active=%v", sc.activeSeedingTaskIDs())
		}
		cur, err := st.GetTask(tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Status != store.TaskStatus.Seeding {
			t.Fatalf("resumed seeding status = %s, want Seeding", cur.Status)
		}
	})
}

func TestManualResumeSeedingBypassesRatioAndSurvivesRestart(t *testing.T) {
	content := make([]byte, 256<<10)
	for i := range content {
		content[i] = byte((i*29 + 11) % 251)
	}
	const pieceLen = 64 << 10
	infoBytes, torrentBytes := makeSingleFileTorrentBytes(t, "s.bin", content, pieceLen, "")
	torrentPath := filepath.Join(t.TempDir(), "s.torrent")
	if err := os.WriteFile(torrentPath, torrentBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	saveDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(saveDir, "s.bin"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := bittorrent.Config{
		MaxPeersPerTorrent: 8, EnableDHT: false, EnablePEX: false,
		SeedRatio: 0, MaxSeeding: 2, MaxConcurrentTasks: 2,
	}
	sc := New(st)
	sc.SetBittorrentConfig(cfg)
	tk := createCompletedBTTask(t, st, torrentPath, saveDir, infoBytes, torrentBytes, int64(len(content)), nil)
	if err := sc.ResumeSeeding(tk.ID); err != nil {
		t.Fatalf("ResumeSeeding: %v", err)
	}
	if !hasActiveSeed(sc, tk.ID) {
		t.Fatalf("manually resumed task not active; active=%v", sc.activeSeedingTaskIDs())
	}
	cur, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Seeding || !cur.BTForceSeeding || cur.BTSeedStopped {
		t.Fatalf("after manual resume: status=%s force=%v stopped=%v", cur.Status, cur.BTForceSeeding, cur.BTSeedStopped)
	}

	// 关闭做种设置变化不应停掉手动恢复的强制种子。
	sc.SetBittorrentConfig(cfg)
	if !hasActiveSeed(sc, tk.ID) {
		t.Fatal("forced seed stopped after disabling seeding in settings")
	}
	sc.CloseBittorrent()
	if cur, err = st.GetTask(tk.ID); err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Seeding || !cur.BTForceSeeding {
		t.Fatalf("CloseBittorrent lost forced seeding state: %+v", cur)
	}

	// 引擎重启后，手动恢复的做种在分享率设为 0 时仍继续。
	sc2 := New(st)
	sc2.SetBittorrentConfig(cfg)
	sc2.ResumeCompletedSeeds()
	if !hasActiveSeed(sc2, tk.ID) {
		t.Fatalf("forced seed was not resumed on restart; active=%v", sc2.activeSeedingTaskIDs())
	}
	cur, err = st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Seeding || !cur.BTForceSeeding || cur.BTSeedStopped {
		t.Fatalf("resumed forced seed state: status=%s force=%v stopped=%v", cur.Status, cur.BTForceSeeding, cur.BTSeedStopped)
	}

	if err := sc2.StopSeeding(tk.ID); err != nil {
		t.Fatalf("StopSeeding: %v", err)
	}
	cur, err = st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Completed || cur.BTForceSeeding || !cur.BTSeedStopped {
		t.Fatalf("after StopSeeding: status=%s force=%v stopped=%v", cur.Status, cur.BTForceSeeding, cur.BTSeedStopped)
	}
	if hasActiveSeed(sc2, tk.ID) {
		t.Fatal("task still active after StopSeeding")
	}
	sc2.CloseBittorrent()

	// 手动停止后即使重新打开做种设置，重启也不应把这个任务自动恢复。
	cfg2 := cfg
	cfg2.SeedRatio = 2
	sc3 := New(st)
	sc3.SetBittorrentConfig(cfg2)
	defer sc3.CloseBittorrent()
	sc3.ResumeCompletedSeeds()
	if hasActiveSeed(sc3, tk.ID) {
		t.Fatalf("manually stopped task was auto-resumed on restart; active=%v", sc3.activeSeedingTaskIDs())
	}
	cur, err = st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Completed {
		t.Fatalf("manually stopped status changed to %s on restart", cur.Status)
	}
}

func TestManualResumeSeedingBypassesReachedRatio(t *testing.T) {
	content := make([]byte, 256<<10)
	for i := range content {
		content[i] = byte((i*37 + 5) % 251)
	}
	const pieceLen = 64 << 10
	infoBytes, torrentBytes := makeSingleFileTorrentBytes(t, "s.bin", content, pieceLen, "")
	torrentPath := filepath.Join(t.TempDir(), "s.torrent")
	if err := os.WriteFile(torrentPath, torrentBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	saveDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(saveDir, "s.bin"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc := New(st)
	sc.SetBittorrentConfig(bittorrent.Config{
		MaxPeersPerTorrent: 8, EnableDHT: false, EnablePEX: false,
		SeedRatio: 2, MaxSeeding: 2, MaxConcurrentTasks: 2,
	})
	defer sc.CloseBittorrent()
	tk := createCompletedBTTask(t, st, torrentPath, saveDir, infoBytes, torrentBytes, int64(len(content)), nil)
	if err := st.UpdateTaskBTUploaded(tk.ID, 10*int64(len(content))); err != nil {
		t.Fatal(err)
	}
	if err := sc.ResumeSeeding(tk.ID); err != nil {
		t.Fatalf("ResumeSeeding with reached ratio: %v", err)
	}
	if !hasActiveSeed(sc, tk.ID) {
		t.Fatal("forced seed should bypass already reached ratio")
	}
	cur, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Seeding || !cur.BTForceSeeding {
		t.Fatalf("after forced resume: status=%s force=%v", cur.Status, cur.BTForceSeeding)
	}
}

func TestResumeCompletedSeedsResumesForcedCompletedWhenSeedingDisabled(t *testing.T) {
	content := make([]byte, 256<<10)
	for i := range content {
		content[i] = byte((i*41 + 7) % 251)
	}
	const pieceLen = 64 << 10
	infoBytes, torrentBytes := makeSingleFileTorrentBytes(t, "s.bin", content, pieceLen, "")
	torrentPath := filepath.Join(t.TempDir(), "s.torrent")
	if err := os.WriteFile(torrentPath, torrentBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	saveDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(saveDir, "s.bin"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tk := createCompletedBTTask(t, st, torrentPath, saveDir, infoBytes, torrentBytes, int64(len(content)), nil)
	if err := st.UpdateTaskBTSeedingState(tk.ID, true, false); err != nil {
		t.Fatal(err)
	}
	sc := New(st)
	sc.SetBittorrentConfig(bittorrent.Config{
		MaxPeersPerTorrent: 8, EnableDHT: false, EnablePEX: false,
		SeedRatio: 0, MaxSeeding: 2, MaxConcurrentTasks: 2,
	})
	defer sc.CloseBittorrent()
	sc.ResumeCompletedSeeds()
	if !hasActiveSeed(sc, tk.ID) {
		t.Fatalf("forced Completed task was not resumed; active=%v", sc.activeSeedingTaskIDs())
	}
	cur, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Seeding || !cur.BTForceSeeding {
		t.Fatalf("resumed forced completed: status=%s force=%v", cur.Status, cur.BTForceSeeding)
	}
}

func TestManualResumeSeedingRejectsMissingFiles(t *testing.T) {
	content := make([]byte, 256<<10)
	const pieceLen = 64 << 10
	infoBytes, torrentBytes := makeSingleFileTorrentBytes(t, "s.bin", content, pieceLen, "")
	torrentPath := filepath.Join(t.TempDir(), "s.torrent")
	if err := os.WriteFile(torrentPath, torrentBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc := New(st)
	sc.SetBittorrentConfig(bittorrent.Config{
		MaxPeersPerTorrent: 8, EnableDHT: false, EnablePEX: false,
		SeedRatio: 0, MaxSeeding: 2, MaxConcurrentTasks: 2,
	})
	defer sc.CloseBittorrent()
	tk := createCompletedBTTask(t, st, torrentPath, t.TempDir(), infoBytes, torrentBytes, int64(len(content)), nil)
	if err := sc.ResumeSeeding(tk.ID); err == nil {
		t.Fatal("ResumeSeeding should fail when data files are missing")
	}
	cur, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Completed || cur.BTForceSeeding {
		t.Fatalf("missing-file resume changed task: status=%s force=%v", cur.Status, cur.BTForceSeeding)
	}
	if hasActiveSeed(sc, tk.ID) {
		t.Fatal("missing-file task must not be active")
	}
}
