// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"lgo_download_manager/internal/bittorrent"
	"lgo_download_manager/internal/store"
)

// TestBTTaskDetailRegistry 校验 BT 句柄登记表:注册后能查到详情,摘除后
// 查不到;「旧句柄的迟到摘除」不能把同一任务的新句柄误删——那是重启
// 任务时最典型的竞态(旧 goroutine 的 defer 与新 handle 的注册交错)。
func TestBTTaskDetailRegistry(t *testing.T) {
	sc := New(nil)

	if _, err := sc.BTTaskDetail("missing"); err == nil {
		t.Fatal("expected an error for a task that is not registered")
	}

	old := &bittorrent.Handle{}
	sc.registerBTHandle("t1", old)
	d, err := sc.BTTaskDetail("t1")
	if err != nil {
		t.Fatalf("BTTaskDetail after register: %v", err)
	}
	if d == nil {
		t.Fatal("BTTaskDetail returned a nil detail")
	}

	// 同一任务换了新句柄:旧句柄的摘除必须被忽略。
	fresh := &bittorrent.Handle{}
	sc.registerBTHandle("t1", fresh)
	sc.unregisterBTHandle("t1", old)
	if _, err := sc.BTTaskDetail("t1"); err != nil {
		t.Fatalf("a stale unregister removed the current handle: %v", err)
	}

	// 当前句柄的摘除要真的生效。
	sc.unregisterBTHandle("t1", fresh)
	if _, err := sc.BTTaskDetail("t1"); err == nil {
		t.Fatal("expected an error after the handle was unregistered")
	}
}

// TestRegisterBTHandleIgnoresEmptyArgs 校验登记函数的边界:空任务 ID 或
// 空句柄都不该进表(否则详情查询会命中一个永远查不到东西的条目)。
func TestRegisterBTHandleIgnoresEmptyArgs(t *testing.T) {
	sc := New(nil)
	sc.registerBTHandle("", &bittorrent.Handle{})
	sc.registerBTHandle("t1", nil)
	sc.btTasksMu.Lock()
	n := len(sc.btTasks)
	sc.btTasksMu.Unlock()
	if n != 0 {
		t.Fatalf("btTasks has %d entries, want 0", n)
	}
}

// TestCompletedBTDetailFallsBackToStoredMeta 是回归用例:下载完成后句柄会
// 因分享率达标/关闭做种而关闭,详情面板不能因此变空。没有活动句柄时,
// Completed 任务要按落库的种子元数据重建完整静态详情。
func TestCompletedBTDetailFallsBackToStoredMeta(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	payload := make([]byte, 16<<10)
	for i := range payload {
		payload[i] = byte((i*31 + 7) % 251)
	}
	torrentPath := makeTestTorrentFile(t, "fallback.bin", payload, 8<<10, nil)
	full, err := os.ReadFile(torrentPath)
	if err != nil {
		t.Fatal(err)
	}
	info, err := bittorrent.InfoBytesFromTorrentFile(full)
	if err != nil {
		t.Fatal(err)
	}

	tk := &store.Task{
		ID:         "bt-completed",
		URL:        torrentPath,
		SavePath:   filepath.Join(dir, "saved"),
		Protocol:   "BT",
		TotalSize:  int64(len(payload)),
		Downloaded: int64(len(payload)),
		Status:     store.TaskStatus.Completed,
	}
	if err := st.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTorrentMeta(tk.ID, info, full); err != nil {
		t.Fatal(err)
	}

	sc := New(st)
	d, err := sc.BTTaskDetail(tk.ID)
	if err != nil {
		t.Fatalf("BTTaskDetail for a completed task without a live handle: %v", err)
	}
	if d.Name != "fallback.bin" {
		t.Errorf("Name = %q, want fallback.bin", d.Name)
	}
	if d.InfoHash == "" {
		t.Error("InfoHash is empty, want the torrent infohash")
	}
	if d.Total != int64(len(payload)) || d.Downloaded != int64(len(payload)) {
		t.Errorf("Total/Downloaded = %d/%d, want %d/%d", d.Total, d.Downloaded, len(payload), len(payload))
	}
	if !d.Complete || d.Seeding {
		t.Errorf("Complete/Seeding = %v/%v, want true/false", d.Complete, d.Seeding)
	}
	if d.SpeedBPS != 0 || d.UploadBPS != 0 {
		t.Errorf("speeds = %v/%v, want 0/0 after the session ended", d.SpeedBPS, d.UploadBPS)
	}
	if len(d.Files) != 1 || d.Files[0].Path != "fallback.bin" || d.Files[0].Completed != int64(len(payload)) {
		t.Errorf("Files = %+v, want one completed entry for fallback.bin", d.Files)
	}
	if len(d.PieceBuckets) != d.Pieces || len(d.CompletePieceBuckets) != d.Pieces {
		t.Errorf("buckets = %d/%d, want %d", len(d.PieceBuckets), len(d.CompletePieceBuckets), d.Pieces)
	}
	for i, v := range d.PieceBuckets {
		if v != 255 {
			t.Errorf("PieceBuckets[%d] = %d, want 255", i, v)
		}
	}

	// 缓存了重建结果后再次查询仍一致(不再依赖额外句柄)。
	if d2, err := sc.BTTaskDetail(tk.ID); err != nil || d2 == nil || d2.InfoHash != d.InfoHash {
		t.Fatalf("second BTTaskDetail = %+v, %v; want the same detail", d2, err)
	}

	// 未完成/已暂停且没有活动句柄的任务仍应报错,让 UI 显示会话已结束。
	paused := &store.Task{
		ID: "bt-paused", URL: torrentPath, SavePath: filepath.Join(dir, "paused"),
		Protocol: "BT", TotalSize: int64(len(payload)), Status: store.TaskStatus.Paused,
	}
	if err := st.CreateTask(paused); err != nil {
		t.Fatal(err)
	}
	if _, err := sc.BTTaskDetail(paused.ID); err == nil {
		t.Error("a paused task without a live handle should not produce a detail")
	}
}

// TestCompletedBTDetailPrefersCachedSnapshot 校验句柄关闭前保存的最后一份
// 实时快照优先于落库重建,并且会话结束后速度归零、不再显示做种中。
func TestCompletedBTDetailPrefersCachedSnapshot(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	tk := &store.Task{
		ID: "bt-cached", URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		SavePath: filepath.Join(dir, "cached"), Protocol: "BT",
		TotalSize: 100, Downloaded: 100, Status: store.TaskStatus.Completed,
	}
	if err := st.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	sc := New(st)
	sc.rememberBTDetail(tk.ID, &bittorrent.Detail{
		Name: "cached.iso", InfoHash: "cafe", Total: 100, Downloaded: 100,
		Pieces: 2, Complete: true, Seeding: true, SpeedBPS: 12, UploadBPS: 34,
		PieceBuckets: []uint8{255, 255},
	})

	d, err := sc.BTTaskDetail(tk.ID)
	if err != nil {
		t.Fatalf("BTTaskDetail cached: %v", err)
	}
	if d.Name != "cached.iso" || d.InfoHash != "cafe" {
		t.Errorf("detail = %+v, want the cached snapshot", d)
	}
	if d.SpeedBPS != 0 || d.UploadBPS != 0 || d.Seeding || !d.Complete {
		t.Errorf("detail flags = speed %v up %v seeding %v complete %v, want 0/0/false/true",
			d.SpeedBPS, d.UploadBPS, d.Seeding, d.Complete)
	}
}

// TestKeepSeedingIgnoresHandleSeeding 是回归用例:是否登记做种只能看
// 设置里的分享率,不能用上游 Handle.Seeding() 门控(下载中该值也为 true,
// 而完成瞬间句柄可能已不具备该状态)。
func TestKeepSeedingIgnoresHandleSeeding(t *testing.T) {
	oldStart := startSeedMonitor
	startSeedMonitor = func(*Scheduler, string, *bittorrent.Handle, int64) {}
	defer func() { startSeedMonitor = oldStart }()

	s := &Scheduler{
		btCfg:   bittorrent.Config{SeedRatio: 1.5, MaxSeeding: 2},
		btSeeds: map[string]*seedEntry{},
	}
	h := &bittorrent.Handle{}
	if h.Seeding() {
		t.Fatal("zero handle unexpectedly reports Seeding() = true")
	}
	if !s.keepSeeding("t1", h, 100) {
		t.Fatal("keepSeeding rejected a task although SeedRatio > 0")
	}
	s.seedsMu.Lock()
	_, registered := s.btSeeds["t1"]
	s.seedsMu.Unlock()
	if !registered {
		t.Fatal("task was not registered for seeding")
	}

	s.btMu.Lock()
	s.btCfg.SeedRatio = 0
	s.btMu.Unlock()
	if s.keepSeeding("t2", &bittorrent.Handle{}, 100) {
		t.Error("keepSeeding accepted a task although SeedRatio is 0")
	}
}

// TestListFilterSeeding 校验「做种中」是持久化状态：FilterSeeding 只返回
// 状态为 Seeding 的任务(含因同时做种上限排队等待上传的种子)，未进入
// 做种的 Completed 与下载中任务都不在其中；FilterCompleted 只返回真正
// 做种结束后的 Completed 任务。
func TestListFilterSeeding(t *testing.T) {
	oldStart := startSeedMonitor
	startSeedMonitor = func(*Scheduler, string, *bittorrent.Handle, int64) {}
	defer func() { startSeedMonitor = oldStart }()

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mk := func(id string, status store.Status) {
		tk := &store.Task{
			ID: id, URL: "magnet:?xt=urn:btih:" + id, SavePath: filepath.Join(dir, id),
			Protocol: "BT", TotalSize: 100, Status: status,
		}
		if err := st.CreateTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	mk("seed-a", store.TaskStatus.Seeding)
	mk("seed-queued", store.TaskStatus.Seeding)
	mk("done", store.TaskStatus.Completed)
	mk("downloading", store.TaskStatus.Downloading)

	s := New(st)
	s.btCfg = bittorrent.Config{SeedRatio: 2, MaxSeeding: 1}
	if !s.keepSeeding("seed-a", &bittorrent.Handle{}, 100) {
		t.Fatal("keepSeeding(seed-a) failed")
	}
	if !s.keepSeeding("seed-queued", &bittorrent.Handle{}, 100) {
		t.Fatal("keepSeeding(seed-queued) failed")
	}
	// 排队中的 seed-queued 未获准上传，但状态仍属于做种中。
	if active := s.activeSeedingTaskIDs(); len(active) != 1 {
		t.Fatalf("activeSeedingTaskIDs = %v, want only seed-a", active)
	}

	got, err := s.List(store.FilterSeeding, store.SortCreatedDesc)
	if err != nil {
		t.Fatal(err)
	}
	if ids := taskIDs(got); len(ids) != 2 || !ids["seed-a"] || !ids["seed-queued"] {
		t.Fatalf("FilterSeeding = %v, want seed-a and seed-queued", ids)
	}

	// 上限提高到 2:排队种子被提升为上传状态,筛选集合保持不变。
	s.btMu.Lock()
	s.btCfg.MaxSeeding = 2
	s.btMu.Unlock()
	s.rebalanceSeeds()

	got, err = s.List(store.FilterSeeding, store.SortCreatedDesc)
	if err != nil {
		t.Fatal(err)
	}
	if ids := taskIDs(got); len(ids) != 2 || !ids["seed-a"] || !ids["seed-queued"] {
		t.Fatalf("FilterSeeding after raise = %v, want seed-a and seed-queued", ids)
	}

	// Completed 只含真正完成做种/不做种的任务。
	done, err := s.List(store.FilterCompleted, store.SortCreatedDesc)
	if err != nil {
		t.Fatal(err)
	}
	if ids := taskIDs(done); len(ids) != 1 || !ids["done"] {
		t.Fatalf("FilterCompleted = %v, want only done", ids)
	}
}

// TestSeedingChangePublishesEvent 校验做种集合变化会发布 why="seeding"
// 事件,让 UI 重新取数确认「做种中」筛选。
func TestSeedingChangePublishesEvent(t *testing.T) {
	oldStart := startSeedMonitor
	startSeedMonitor = func(*Scheduler, string, *bittorrent.Handle, int64) {}
	defer func() { startSeedMonitor = oldStart }()

	s := &Scheduler{
		btCfg:   bittorrent.Config{SeedRatio: 2, MaxSeeding: 2},
		btSeeds: map[string]*seedEntry{},
	}
	ch, unsub := s.Subscribe()
	defer unsub()

	if !s.keepSeeding("t1", &bittorrent.Handle{}, 100) {
		t.Fatal("keepSeeding failed")
	}
	select {
	case ev := <-ch:
		if ev.Why != "seeding" {
			t.Fatalf("event why = %q, want seeding", ev.Why)
		}
	case <-time.After(time.Second):
		t.Fatal("keepSeeding did not publish a seeding event")
	}
}

func taskIDs(tasks []*store.Task) map[string]bool {
	ids := make(map[string]bool, len(tasks))
	for _, tk := range tasks {
		ids[tk.ID] = true
	}
	return ids
}
