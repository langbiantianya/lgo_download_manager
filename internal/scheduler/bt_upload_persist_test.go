// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"lgo_download_manager/internal/bittorrent"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

// TestPersistBTUploadedNeverGoesBackwards 验证累计上传量只增不减:读到
// 过期快照(比如恢复做种时读到的旧任务行)写回更小的值不会把计数拉低。
func TestPersistBTUploadedNeverGoesBackwards(t *testing.T) {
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
		Status: store.TaskStatus.Completed,
	}
	if err := st.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	sc.persistBTUploaded(tk.ID, 5000)
	sc.persistBTUploaded(tk.ID, 3000)
	cur, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.BTUploaded != 5000 {
		t.Fatalf("BTUploaded = %d, want 5000 (upload counter must not go backwards)", cur.BTUploaded)
	}
	sc.persistBTUploaded(tk.ID, 8000)
	cur, err = st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.BTUploaded != 8000 {
		t.Fatalf("BTUploaded = %d, want 8000", cur.BTUploaded)
	}
}

// TestBTUploadBaseTracksSessionBase 验证会话基数的记账:基数只增不减,
// 累计上传量 = 基数 + 本次会话的上传量。
func TestBTUploadBaseTracksSessionBase(t *testing.T) {
	sc := &Scheduler{}
	sc.setBTUploadBase("t1", 100)
	if got := sc.btUploadBaseOf("t1"); got != 100 {
		t.Fatalf("base = %d, want 100", got)
	}
	// 更小的基数不会覆盖较大的那个(过期的任务快照)。
	sc.setBTUploadBase("t1", 40)
	if got := sc.btUploadBaseOf("t1"); got != 100 {
		t.Fatalf("base after stale update = %d, want 100", got)
	}
	if got := sc.btCumulativeUploaded("t1", nil); got != 100 {
		t.Fatalf("cumulative without handle = %d, want 100", got)
	}
	sc.clearBTUploadState("t1")
	if got := sc.btUploadBaseOf("t1"); got != 0 {
		t.Fatalf("base after clear = %d, want 0", got)
	}
}

// TestBTDetailExposesPersistedUploaded 验证已完成(没有活动句柄)的 BT
// 任务,详情里的「已上传」来自落库的 bt_uploaded——重启后也还在。
func TestBTDetailExposesPersistedUploaded(t *testing.T) {
	content := make([]byte, 128<<10)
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
	defer sc.CloseBittorrent()

	tk := createCompletedBTTask(t, st, torrentPath, saveDir, infoBytes, torrentBytes, int64(len(content)), nil)
	const uploaded = 4096
	if err := st.UpdateTaskBTUploaded(tk.ID, uploaded); err != nil {
		t.Fatal(err)
	}
	d, err := sc.BTTaskDetail(tk.ID)
	if err != nil {
		t.Fatalf("BTTaskDetail: %v", err)
	}
	if d.Uploaded != uploaded {
		t.Fatalf("detail Uploaded = %d, want persisted %d", d.Uploaded, uploaded)
	}
	if d.Downloaded != int64(len(content)) {
		t.Fatalf("detail Downloaded = %d, want %d", d.Downloaded, len(content))
	}
}

// TestResumeSeedingContinuesUploadCounting 验证「做种完成后恢复做种」
// 不会把上传量清零:恢复后的会话基数就是库里已持久化的累计上传量,
// 详情里的已上传量也带着这个基数。
func TestResumeSeedingContinuesUploadCounting(t *testing.T) {
	content := make([]byte, 128<<10)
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
	// 模拟之前已经做种过一段时间:累计上传量已持久化。
	uploaded := 3 * int64(len(content))
	if err := st.UpdateTaskBTUploaded(tk.ID, uploaded); err != nil {
		t.Fatal(err)
	}
	if err := sc.ResumeSeeding(tk.ID); err != nil {
		t.Fatalf("ResumeSeeding: %v", err)
	}
	sc.seedsMu.Lock()
	entry := sc.btSeeds[tk.ID]
	sc.seedsMu.Unlock()
	if entry == nil {
		t.Fatal("resumed task is not registered as a seed")
	}
	if entry.baseUploaded != uploaded {
		t.Fatalf("seed baseUploaded = %d, want persisted %d (resume must not reset the counter)",
			entry.baseUploaded, uploaded)
	}
	if got := sc.btUploadBaseOf(tk.ID); got != uploaded {
		t.Fatalf("upload base = %d, want %d", got, uploaded)
	}
	// 详情里的已上传量必须带着基数,不能只剩本次会话的上传量。
	d, err := sc.BTTaskDetail(tk.ID)
	if err != nil {
		t.Fatalf("BTTaskDetail: %v", err)
	}
	if d.Uploaded < uploaded {
		t.Fatalf("detail Uploaded = %d, want at least persisted %d", d.Uploaded, uploaded)
	}
	// 落库的值不能被拉低。
	cur, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.BTUploaded < uploaded {
		t.Fatalf("persisted BTUploaded = %d, want at least %d", cur.BTUploaded, uploaded)
	}
}

// TestSeedingUploadAccountingContinuesAcrossResume 端到端验证:做种时
// 真的上传了数据 → 停止做种后累计上传量落库 → 恢复做种后上传量继续
// 往上累加(而不是从恢复那一刻重新计数)。
func TestSeedingUploadAccountingContinuesAcrossResume(t *testing.T) {
	content := make([]byte, 512<<10)
	for i := range content {
		content[i] = byte((i*37 + 13) % 251)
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
	// 之前会话已经上传过 1000 字节:恢复做种后必须从这个数继续。
	const base = 1000
	if err := st.UpdateTaskBTUploaded(tk.ID, base); err != nil {
		t.Fatal(err)
	}
	if err := sc.ResumeSeeding(tk.ID); err != nil {
		t.Fatalf("ResumeSeeding: %v", err)
	}
	// 起一个 leecher 从种子上取数据,让种子真的产生上传量。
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := h2.WaitInfo(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, func() bool {
		return h2.Snapshot().Complete
	})

	// 上传量落库:累计值必须大于基数(说明本次会话的上传被记在基数之上)。
	waitFor(t, 30*time.Second, func() bool {
		cur, err := st.GetTask(tk.ID)
		return err == nil && cur.BTUploaded > base
	})
	cur, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	afterFirst := cur.BTUploaded
	if afterFirst <= base {
		t.Fatalf("BTUploaded = %d, want > %d", afterFirst, base)
	}

	// 停止做种:累计上传量保留,并且不因停止而被清零。
	if err := sc.StopSeeding(tk.ID); err != nil {
		t.Fatalf("StopSeeding: %v", err)
	}
	cur, err = st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.BTUploaded < afterFirst {
		t.Fatalf("BTUploaded after stop = %d, want >= %d", cur.BTUploaded, afterFirst)
	}
	stopped := cur.BTUploaded

	// 再次恢复做种:会话基数 = 停止时落库的累计值,不会从零重数。
	if err := sc.ResumeSeeding(tk.ID); err != nil {
		t.Fatalf("second ResumeSeeding: %v", err)
	}
	sc.seedsMu.Lock()
	entry := sc.btSeeds[tk.ID]
	sc.seedsMu.Unlock()
	if entry == nil {
		t.Fatal("resumed task is not registered as a seed")
	}
	if entry.baseUploaded != stopped {
		t.Fatalf("seed baseUploaded = %d, want persisted %d", entry.baseUploaded, stopped)
	}
	d, err := sc.BTTaskDetail(tk.ID)
	if err != nil {
		t.Fatalf("BTTaskDetail: %v", err)
	}
	if d.Uploaded < stopped {
		t.Fatalf("detail Uploaded = %d, want >= %d", d.Uploaded, stopped)
	}
}
