// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreRoundtrip(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	tk := &Task{
		ID:           "task-1",
		URL:          "https://example.com/a.bin",
		SavePath:     filepath.Join(dir, "a.bin"),
		Protocol:     "HTTPS",
		TotalSize:    1234,
		ChunkCount:   4,
		SupportRange: true,
		ETag:         `"v1"`,
		LastModified: "Thu, 29 Oct 2026 04:00:00 GMT",
		IsAllocated:  true,
		Status:       TaskStatus.Pending,
		AuthData:     `{"username":""}`,
	}
	if err := s.CreateTask(tk); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	if err := s.UpdateTaskProgress("task-1", 512, []int64{128, 128, 128, 128}, TaskStatus.Downloading, ""); err != nil {
		t.Fatalf("UpdateTaskProgress: %v", err)
	}

	got, err := s.GetTask("task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.URL != tk.URL || got.Status != TaskStatus.Downloading || got.Downloaded != 512 {
		t.Fatalf("unexpected row: %+v", got)
	}
	if got.ETag != tk.ETag || got.LastModified != tk.LastModified {
		t.Fatalf("validators = %q / %q, want %q / %q", got.ETag, got.LastModified, tk.ETag, tk.LastModified)
	}
	if len(got.ChunkProgress) != 4 || got.ChunkProgress[0] != 128 {
		t.Fatalf("chunk progress mismatch: %v", got.ChunkProgress)
	}
	if err := s.UpdateTaskValidators("task-1", `"v2"`, "Fri, 30 Oct 2026 04:00:00 GMT"); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetTask("task-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ETag != `"v2"` || got.LastModified != "Fri, 30 Oct 2026 04:00:00 GMT" {
		t.Fatalf("updated validators = %q / %q", got.ETag, got.LastModified)
	}
	if got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
		t.Fatal("timestamps should be set")
	}
	if !got.UpdatedAt.After(got.CreatedAt.Add(-1 * time.Second)) {
		t.Fatal("updated_at should be >= created_at")
	}

	// ListTasks 应该返回我们插入的那一行。
	list, err := s.ListTasks(FilterAll, SortCreatedDesc)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("ListTasks len=%d", len(list))
	}

	// 删除并验证。
	if err := s.DeleteTask("task-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetTask("task-1"); err == nil {
		t.Fatal("expected error after Delete")
	}
}

func TestListPendingTasksLimitAndFIFO(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	base := time.Now().UTC()
	for i, id := range []string{"old", "middle", "new"} {
		if err := s.CreateTask(&Task{
			ID: id, URL: "https://example.com/" + id, SavePath: "/tmp/" + id,
			Protocol: "HTTPS", Status: TaskStatus.Pending,
			ChunkProgress: []int64{}, CreatedAt: base.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.UpdateTaskProgress("middle", 0, nil, TaskStatus.Downloading, ""); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListPendingTasks(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "old" {
		t.Fatalf("ListPendingTasks(1) = %v, want oldest pending task", got)
	}
}

func TestListPendingTasksByProtocolKeepsHTTPVisibleBehindBT(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	base := time.Now().UTC()
	for i, tk := range []*Task{
		{ID: "bt-old", URL: "magnet:?xt=urn:btih:old", SavePath: "/tmp/bt", Protocol: "BT", Status: TaskStatus.Pending, CreatedAt: base},
		{ID: "http-new", URL: "https://example.com/file", SavePath: "/tmp/file", Protocol: "HTTPS", Status: TaskStatus.Pending, CreatedAt: base.Add(time.Second)},
	} {
		tk.ChunkProgress = []int64{}
		if err := s.CreateTask(tk); err != nil {
			t.Fatalf("CreateTask %d: %v", i, err)
		}
	}
	got, err := s.ListPendingTasksByProtocol(1, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "http-new" {
		t.Fatalf("non-BT pending = %v, want http-new", got)
	}
}

func TestSettingsRoundtripPACAndDownloadLimit(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want := Settings{
		DefaultSaveDir:     "/tmp/downloads",
		ProxyAutoConfigURL: "http://config.example/proxy.pac",
		LimitEnabled:       true,
		DownloadLimitKiB:   4096,
		UploadLimitKiB:     1024,
	}
	if err := s.SaveSettings(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.ProxyAutoConfigURL != want.ProxyAutoConfigURL ||
		got.LimitEnabled != want.LimitEnabled ||
		got.DownloadLimitKiB != want.DownloadLimitKiB ||
		got.UploadLimitKiB != want.UploadLimitKiB {
		t.Fatalf("advanced settings = %q / %d / %d",
			got.ProxyAutoConfigURL, got.DownloadLimitKiB, got.UploadLimitKiB)
	}
}

func TestStoreReopen(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(&Task{
		ID: "x", URL: "u", SavePath: "/tmp/x", Protocol: "HTTP",
		ChunkProgress: []int64{}, Status: TaskStatus.Pending,
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	// 重新打开并读取。
	s2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, err := s2.GetTask("x")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "x" {
		t.Fatalf("ID mismatch: %s", got.ID)
	}
}
func TestListTasksFilter(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 插入 3 个不同状态的任务。
	mkTask := func(id string, status Status) {
		if err := s.CreateTask(&Task{
			ID: id, URL: "u", SavePath: "/tmp/" + id, Protocol: "HTTP",
			ChunkProgress: []int64{}, Status: status,
		}); err != nil {
			t.Fatal(err)
		}
	}
	mkTask("a", TaskStatus.Pending)
	mkTask("b", TaskStatus.Downloading)
	mkTask("c", TaskStatus.Completed)

	// FilterAll 返回全部 3 行。
	all, err := s.ListTasks(FilterAll, SortCreatedDesc)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("FilterAll len=%d want 3", len(all))
	}

	// FilterDownloading 只返回 Downloading 状态的 1 行。
	dl, err := s.ListTasks(FilterDownloading, SortCreatedDesc)
	if err != nil {
		t.Fatal(err)
	}
	if len(dl) != 1 || dl[0].ID != "b" {
		t.Fatalf("FilterDownloading=%v want only task b", dl)
	}

	// FilterCompleted 只返回 1 行。
	done, err := s.ListTasks(FilterCompleted, SortCreatedDesc)
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 1 || done[0].ID != "c" {
		t.Fatalf("FilterCompleted=%v want only task c", done)
	}
}
func TestCompletedAt(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 新建任务，CompletedAt 应为零值。
	if err := s.CreateTask(&Task{
		ID: "x", URL: "u", SavePath: "/tmp/x", Protocol: "HTTP",
		ChunkProgress: []int64{}, Status: TaskStatus.Pending,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTask("x")
	if err != nil {
		t.Fatal(err)
	}
	if !got.CompletedAt.IsZero() {
		t.Fatalf("CompletedAt should be zero initially, got %v", got.CompletedAt)
	}

	// 状态变为 Completed 时，CompletedAt 应被自动写入。
	if err := s.UpdateTaskProgress("x", 0, nil, TaskStatus.Completed, ""); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetTask("x")
	if err != nil {
		t.Fatal(err)
	}
	if got.CompletedAt.IsZero() {
		t.Fatal("CompletedAt should be set after Completed transition")
	}
	if !got.CompletedAt.After(time.Now().Add(-time.Hour)) {
		t.Fatalf("CompletedAt should be recent, got %v", got.CompletedAt)
	}

	// 多次 UpdateTaskProgress 不应覆盖原 CompletedAt（用 COALESCE 保留）。
	first := got.CompletedAt
	time.Sleep(10 * time.Millisecond)
	if err := s.UpdateTaskProgress("x", 0, nil, TaskStatus.Completed, ""); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetTask("x")
	if !got.CompletedAt.Equal(first) {
		t.Fatalf("CompletedAt should not be overwritten; was %v, now %v", first, got.CompletedAt)
	}
}
func TestListTasksSort(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 插入 3 个任务，通过 SetCreatedAt 控制时间先后。
	mk := func(id, path string, created time.Time) {
		if err := s.CreateTask(&Task{
			ID: id, URL: "u", SavePath: path, Protocol: "HTTP",
			ChunkProgress: []int64{}, Status: TaskStatus.Pending,
		}); err != nil {
			t.Fatal(err)
		}
		// 直接更新 created_at 绕过 CreateTask 默认值。
		if _, err := s.db.Exec(`UPDATE tasks SET created_at=? WHERE id=?`, created.UTC(), id); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Now().UTC()
	mk("a", "/tmp/banana.bin", base.Add(-2*time.Hour))
	mk("b", "/tmp/apple.bin", base.Add(-1*time.Hour))
	mk("c", "/tmp/cherry.bin", base)

	// SortCreatedDesc: c, b, a（最新的在前）
	got, err := s.ListTasks(FilterAll, SortCreatedDesc)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != "c" || got[1].ID != "b" || got[2].ID != "a" {
		t.Fatalf("SortCreatedDesc order: %v", gotIDs(got))
	}

	// SortCreatedAsc: a, b, c
	got, err = s.ListTasks(FilterAll, SortCreatedAsc)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].ID != "a" || got[1].ID != "b" || got[2].ID != "c" {
		t.Fatalf("SortCreatedAsc order: %v", gotIDs(got))
	}

	// SortNameAsc: apple, banana, cherry
	got, err = s.ListTasks(FilterAll, SortNameAsc)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].ID != "b" || got[1].ID != "a" || got[2].ID != "c" {
		t.Fatalf("SortNameAsc order: %v", gotIDs(got))
	}

	// SortNameDesc: cherry, banana, apple
	got, err = s.ListTasks(FilterAll, SortNameDesc)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].ID != "c" || got[1].ID != "a" || got[2].ID != "b" {
		t.Fatalf("SortNameDesc order: %v", gotIDs(got))
	}
}

func gotIDs(ts []*Task) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	return out
}
func TestSettingsRoundtrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 首次加载返回零值。
	got, err := s.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.TaskSort != "" {
		t.Fatalf("initial TaskSort should be empty, got %q", got.TaskSort)
	}

	// 保存完整 settings 后重新打开 DB。
	want := Settings{
		DefaultSaveDir:     "/tmp/dl",
		DefaultThreads:     8,
		MinChunkSize:       4 * (1 << 20),
		UserAgent:          "curl/8.0",
		Cookies:            "k=v",
		FTPPassive:         false,
		Prealloc:           true,
		TaskSort:           SortNameAsc,
		MaxConcurrent:      5,
		MaxRetries:         5,
		StallTimeoutSec:    120,
		PostDownloadAction: "run_script",
		PostDownloadScript: "/tmp/hook.sh",
	}
	if err := s.SaveSettings(want); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, err = s2.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.TaskSort != want.TaskSort {
		t.Fatalf("TaskSort: got %q want %q", got.TaskSort, want.TaskSort)
	}
	if got.DefaultSaveDir != want.DefaultSaveDir {
		t.Fatalf("DefaultSaveDir: got %q want %q", got.DefaultSaveDir, want.DefaultSaveDir)
	}
	if got.DefaultThreads != want.DefaultThreads {
		t.Fatalf("DefaultThreads: got %d want %d", got.DefaultThreads, want.DefaultThreads)
	}
	if got.FTPPassive != want.FTPPassive {
		t.Fatalf("FTPPassive: got %v want %v", got.FTPPassive, want.FTPPassive)
	}
	if got.MaxConcurrent != want.MaxConcurrent {
		t.Fatalf("MaxConcurrent: got %d want %d", got.MaxConcurrent, want.MaxConcurrent)
	}
	if got.MaxRetries != want.MaxRetries || got.StallTimeoutSec != want.StallTimeoutSec {
		t.Fatalf("tuning: got %d/%d want %d/%d",
			got.MaxRetries, got.StallTimeoutSec, want.MaxRetries, want.StallTimeoutSec)
	}
	if got.PostDownloadAction != want.PostDownloadAction || got.PostDownloadScript != want.PostDownloadScript {
		t.Fatalf("post action: got %q/%q want %q/%q",
			got.PostDownloadAction, got.PostDownloadScript, want.PostDownloadAction, want.PostDownloadScript)
	}
}

// TestSettingsBittorrentRoundtrip 覆盖 BT 设置列的往返:新增列在旧库上
// 由迁移补齐缺省值(DHT/PEX 开、端口随机、不限速),写入后再读必须原样
// 返回——「设置」页的每个开关都依赖这条路径。
func TestSettingsBittorrentRoundtrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 全新库上 LoadSettings 返回零值行——业务默认值由 settings.Load 的
	// 首次运行分支套用(见 internal/settings)。这里只锁住「0 表示未配置」
	// 这一约定,以及 EffectiveBTMaxPeers 的兜底。
	got, err := s.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.BTPort != 0 || got.BTMaxPeers != 0 {
		t.Errorf("default BTPort/BTMaxPeers = %d/%d, want 0/0", got.BTPort, got.BTMaxPeers)
	}
	if got.BTDownloadLimitKiB != 0 || got.BTUploadLimitKiB != 0 {
		t.Errorf("default limits = %d/%d, want 0/0", got.BTDownloadLimitKiB, got.BTUploadLimitKiB)
	}
	if got.EffectiveBTMaxPeers() != DefaultBTMaxPeers {
		t.Errorf("EffectiveBTMaxPeers() = %d, want %d", got.EffectiveBTMaxPeers(), DefaultBTMaxPeers)
	}
	// 新增的内存参数列缺省 0 → 有效值落到默认值(32 MiB / 256 KiB / 200)。
	if got.EffectiveBTMaxUnverifiedMiB() != DefaultBTMaxUnverifiedMiB ||
		got.EffectiveBTMaxPeerReqKiB() != DefaultBTMaxPeerReqKiB ||
		got.EffectiveBTPeersHighWater() != DefaultBTPeersHighWater {
		t.Errorf("effective bt memory defaults = %d/%d/%d, want %d/%d/%d",
			got.EffectiveBTMaxUnverifiedMiB(), got.EffectiveBTMaxPeerReqKiB(), got.EffectiveBTPeersHighWater(),
			DefaultBTMaxUnverifiedMiB, DefaultBTMaxPeerReqKiB, DefaultBTPeersHighWater)
	}
	// 列级缺省值必须对「迁移后已存在的行」同样生效:老库升级上来时,
	// settings 行早就存在,只有 ALTER 的 DEFAULT 能给它补上 DHT/PEX 开启。
	var dht, pex int
	if err := s.db.QueryRow(`SELECT bt_dht, bt_pex FROM settings WHERE id=1`).Scan(&dht, &pex); err != nil {
		t.Fatal(err)
	}
	if dht != 1 || pex != 1 {
		t.Errorf("migrated column defaults = dht %d / pex %d, want 1/1", dht, pex)
	}

	want := got
	want.BTPort = 51413
	want.BTMaxPeers = 64
	want.BTDownloadLimitKiB = 2048
	want.BTUploadLimitKiB = 128
	want.BTDHT = false
	want.BTPEX = false
	want.BTSeedRatio = 2.5
	want.BTMaxSeeding = 3
	want.BTMaxConcurrent = 4
	want.BTTrackers = "udp://tracker.example.com:6969/announce\nhttp://t.example.org/announce"
	// 内存参数取合法区间内的值(每连接请求缓冲的下限是 256 KiB,
	// 越界值会被夹取——见 TestSettingsBittorrentMemoryParamsClamp)。
	want.BTMaxUnverifiedMiB = 48
	want.BTMaxPeerReqKiB = 512
	want.BTPeersHighWater = 300
	if err := s.SaveSettings(want); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, err = s2.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.BTPort != want.BTPort || got.BTMaxPeers != want.BTMaxPeers {
		t.Errorf("BTPort/BTMaxPeers = %d/%d, want %d/%d", got.BTPort, got.BTMaxPeers, want.BTPort, want.BTMaxPeers)
	}
	if got.BTDownloadLimitKiB != want.BTDownloadLimitKiB || got.BTUploadLimitKiB != want.BTUploadLimitKiB {
		t.Errorf("limits = %d/%d, want %d/%d", got.BTDownloadLimitKiB, got.BTUploadLimitKiB,
			want.BTDownloadLimitKiB, want.BTUploadLimitKiB)
	}
	if got.BTDHT != want.BTDHT || got.BTPEX != want.BTPEX ||
		got.BTSeedRatio != want.BTSeedRatio || got.BTMaxSeeding != want.BTMaxSeeding ||
		got.BTMaxConcurrent != want.BTMaxConcurrent {
		t.Errorf("bt flags = %v/%v/%v/%d/%d, want %v/%v/%v/%d/%d",
			got.BTDHT, got.BTPEX, got.BTSeedRatio, got.BTMaxSeeding, got.BTMaxConcurrent,
			want.BTDHT, want.BTPEX, want.BTSeedRatio, want.BTMaxSeeding, want.BTMaxConcurrent)
	}
	if got.BTTrackers != want.BTTrackers {
		t.Errorf("BTTrackers = %q, want %q", got.BTTrackers, want.BTTrackers)
	}
	if got.BTMaxUnverifiedMiB != want.BTMaxUnverifiedMiB ||
		got.BTMaxPeerReqKiB != want.BTMaxPeerReqKiB ||
		got.BTPeersHighWater != want.BTPeersHighWater {
		t.Errorf("bt memory params = %d/%d/%d, want %d/%d/%d",
			got.BTMaxUnverifiedMiB, got.BTMaxPeerReqKiB, got.BTPeersHighWater,
			want.BTMaxUnverifiedMiB, want.BTMaxPeerReqKiB, want.BTPeersHighWater)
	}
}

// TestSettingsLimitEnabledMigration 验证旧库补 limit_enabled 列时的回填：
// 旧版本没有开关，已配置限速（含历史 BT 独立限速）即为生效状态；未配置
// 则保持关闭。限速数值本身不被迁移改动。
func TestSettingsLimitEnabledMigration(t *testing.T) {
	cases := []struct {
		name         string
		down, up     int
		btDown, btUp int
		want         bool
	}{
		{"download limit active", 500, 0, 0, 0, true},
		{"upload limit active", 0, 200, 0, 0, true},
		{"legacy bt limit active", 0, 0, 300, 50, true},
		{"no limits", 0, 0, 0, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legacy.db")
			raw, err := sql.Open("sqlite", "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := raw.Exec(`CREATE TABLE settings (
				id INTEGER PRIMARY KEY CHECK (id=1),
				default_save_dir TEXT NOT NULL DEFAULT '',
				default_threads INTEGER NOT NULL DEFAULT 4,
				min_chunk_size INTEGER NOT NULL DEFAULT 1048576,
				user_agent TEXT NOT NULL DEFAULT '',
				cookies TEXT NOT NULL DEFAULT '',
				ftp_passive INTEGER NOT NULL DEFAULT 1,
				prealloc INTEGER NOT NULL DEFAULT 1,
				max_concurrent INTEGER NOT NULL DEFAULT 0,
				log_level TEXT NOT NULL DEFAULT 'info',
				download_limit INTEGER NOT NULL DEFAULT 0,
				upload_limit INTEGER NOT NULL DEFAULT 0,
				bt_download_limit INTEGER NOT NULL DEFAULT 0,
				bt_upload_limit INTEGER NOT NULL DEFAULT 0
			);
			INSERT INTO settings (id, download_limit, upload_limit, bt_download_limit, bt_upload_limit)
			VALUES (1, ?, ?, ?, ?);`, tc.down, tc.up, tc.btDown, tc.btUp); err != nil {
				raw.Close()
				t.Fatal(err)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}

			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			got, err := s.LoadSettings()
			if err != nil {
				t.Fatal(err)
			}
			if got.LimitEnabled != tc.want {
				t.Errorf("LimitEnabled = %v, want %v", got.LimitEnabled, tc.want)
			}
			if got.DownloadLimitKiB != tc.down || got.UploadLimitKiB != tc.up ||
				got.BTDownloadLimitKiB != tc.btDown || got.BTUploadLimitKiB != tc.btUp {
				t.Errorf("migration changed limit values: %+v", got)
			}
		})
	}
}

// TestSettingsBittorrentSeedingMigration 验证旧库只有布尔 bt_seeding 时,
// 新列 bt_seed_ratio / bt_max_seeding / bt_max_concurrent 的 -1 哨兵
// 会落到新版默认值。
func TestSettingsBittorrentSeedingMigration(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, err := s.LoadSettings(); err != nil { // 创建 settings 行
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE settings SET bt_seeding=1, bt_seed_ratio=-1, bt_max_seeding=-1, bt_max_concurrent=-1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.BTSeedRatio != DefaultBTSeedRatio || got.BTMaxSeeding != DefaultBTMaxSeeding ||
		got.BTMaxConcurrent != DefaultBTMaxConcurrent {
		t.Errorf("legacy defaults = ratio %v / seeding %d / concurrent %d, want %v / %d / %d",
			got.BTSeedRatio, got.BTMaxSeeding, got.BTMaxConcurrent,
			DefaultBTSeedRatio, DefaultBTMaxSeeding, DefaultBTMaxConcurrent)
	}

	if _, err := s.db.Exec(`UPDATE settings SET bt_seeding=0, bt_seed_ratio=-1, bt_max_seeding=-1, bt_max_concurrent=-1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	got, err = s.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.BTSeedRatio != DefaultBTSeedRatio || got.BTMaxSeeding != DefaultBTMaxSeeding ||
		got.BTMaxConcurrent != DefaultBTMaxConcurrent {
		t.Errorf("legacy defaults = ratio %v / seeding %d / concurrent %d, want %v / %d / %d",
			got.BTSeedRatio, got.BTMaxSeeding, got.BTMaxConcurrent,
			DefaultBTSeedRatio, DefaultBTMaxSeeding, DefaultBTMaxConcurrent)
	}
}

// TestTorrentMetainfoCache 覆盖 BT 元数据缓存表:写入后可读、重复写入
// 覆盖、删除任务时一并清理(否则 bt_metainfo 会留下永不回收的孤儿行)。
func TestTorrentMetainfoCache(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 未缓存时返回 (nil, nil),调用方据此回退到磁力链接。
	if got, err := s.LoadTorrentMetainfo("t1"); err != nil || got != nil {
		t.Fatalf("LoadTorrentMetainfo(empty) = %v, %v; want nil, nil", got, err)
	}
	info := []byte("d4:infodё-fake-info-bytes")
	if err := s.SaveTorrentMetainfo("t1", info); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadTorrentMetainfo("t1")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(info) {
		t.Fatalf("cached info = %q, want %q", got, info)
	}
	// 覆盖写。
	if err := s.SaveTorrentMetainfo("t1", []byte("second")); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.LoadTorrentMetainfo("t1"); string(got) != "second" {
		t.Fatalf("cached info after overwrite = %q, want second", got)
	}
	// 空字节视为「没有元数据」,不写库。
	if err := s.SaveTorrentMetainfo("t2", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.LoadTorrentMetainfo("t2"); got != nil {
		t.Fatalf("empty info should not be cached, got %q", got)
	}

	// 删除任务必须级联清掉缓存。
	tk := &Task{ID: "t1", URL: "magnet:?xt=urn:btih:x", SavePath: dir, Protocol: "BT",
		Status: TaskStatus.Pending}
	if err := s.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTorrentMetainfo("t1", info); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTask("t1"); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.LoadTorrentMetainfo("t1"); got != nil {
		t.Fatalf("metainfo survived task deletion: %q", got)
	}
}

// TestTorrentMetaCache 覆盖完整元数据缓存：info 与完整 metainfo（含
// tracker/webseed）一起写入读取，兼容旧版只有 info 的记录，并校验
// 空 info 不写入。
func TestTorrentMetaCache(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if info, meta, err := s.LoadTorrentMeta("missing"); err != nil || info != nil || meta != nil {
		t.Fatalf("LoadTorrentMeta(missing) = %v, %v, %v; want nil, nil, nil", info, meta, err)
	}
	info := []byte("info-bytes")
	meta := []byte("full-metainfo-bytes")
	if err := s.SaveTorrentMeta("t1", info, meta); err != nil {
		t.Fatal(err)
	}
	gotInfo, gotMeta, err := s.LoadTorrentMeta("t1")
	if err != nil {
		t.Fatal(err)
	}
	if string(gotInfo) != string(info) || string(gotMeta) != string(meta) {
		t.Fatalf("cached meta = %q / %q, want %q / %q", gotInfo, gotMeta, info, meta)
	}
	// 旧接口只写 info 的记录：metainfo 为 nil（调用方需走旧版补全路径）。
	if err := s.SaveTorrentMetainfo("legacy", info); err != nil {
		t.Fatal(err)
	}
	gotInfo, gotMeta, err = s.LoadTorrentMeta("legacy")
	if err != nil {
		t.Fatal(err)
	}
	if string(gotInfo) != string(info) || gotMeta != nil {
		t.Fatalf("legacy record = %q / %q, want info only", gotInfo, gotMeta)
	}
	// 空 info 不写库。
	if err := s.SaveTorrentMeta("empty", nil, meta); err != nil {
		t.Fatal(err)
	}
	if info, meta, err := s.LoadTorrentMeta("empty"); err != nil || info != nil || meta != nil {
		t.Fatalf("empty record = %v, %v, %v; want nil, nil, nil", info, meta, err)
	}
}

// TestTaskBTFileRoundtrip 覆盖 BT 单文件任务的相对路径列:它决定 UI 的
// 「打开文件」按钮指向哪个文件。
func TestTaskBTFileRoundtrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	tk := &Task{ID: "bt1", URL: "magnet:?xt=urn:btih:y", SavePath: filepath.Join(dir, "task"),
		Protocol: "BT", Status: TaskStatus.Pending, BTFile: "ubuntu.iso"}
	if err := s.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTask("bt1")
	if err != nil {
		t.Fatal(err)
	}
	if got.BTFile != "ubuntu.iso" {
		t.Fatalf("BTFile = %q, want ubuntu.iso", got.BTFile)
	}
	if err := s.UpdateTaskBTFile("bt1", ""); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetTask("bt1"); err != nil {
		t.Fatal(err)
	}
	if got.BTFile != "" {
		t.Fatalf("BTFile after clear = %q, want empty", got.BTFile)
	}
}

// TestLoadSettingsEx_SavedFlag 锁定「这份设置是否已经被保存过」的判定。
//
// settings 表要求恰好一行,LoadSettings 在库里没有行时会插入一条占位行。
// 占位行不能当成「用户保存过设置」——否则「下载目录被清空」这类单字段
// 异常会被误判成首次运行,把一整套设置重置成默认值。
func TestLoadSettingsEx_SavedFlag(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 全新库:还没有任何行。
	if _, saved, err := s.LoadSettingsEx(); err != nil {
		t.Fatal(err)
	} else if saved {
		t.Fatal("fresh database reported saved=true")
	}

	// LoadSettings 会插入占位行,但占位行不代表用户保存过设置。
	if _, err := s.LoadSettings(); err != nil {
		t.Fatal(err)
	}
	if _, saved, err := s.LoadSettingsEx(); err != nil {
		t.Fatal(err)
	} else if saved {
		t.Fatal("placeholder row must not count as saved")
	}

	// 真正保存过一次之后才算 saved。
	if err := s.SaveSettings(Settings{DefaultSaveDir: dir}); err != nil {
		t.Fatal(err)
	}
	if _, saved, err := s.LoadSettingsEx(); err != nil {
		t.Fatal(err)
	} else if !saved {
		t.Fatal("after SaveSettings expected saved=true")
	}
}

// TestLoadSettingsEx_EmptyDirStillSaved 验证「保存过但目录为空」仍算
// saved:true —— 这正是旧版把整套设置重置掉的那个场景。
func TestLoadSettingsEx_EmptyDirStillSaved(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.SaveSettings(Settings{DefaultThreads: 16}); err != nil {
		t.Fatal(err)
	}
	got, saved, err := s.LoadSettingsEx()
	if err != nil {
		t.Fatal(err)
	}
	if !saved {
		t.Fatal("saved=false for an explicitly saved row with an empty dir")
	}
	if got.DefaultThreads != 16 {
		t.Fatalf("DefaultThreads = %d, want 16", got.DefaultThreads)
	}
}

func TestMigrateAddsDownloadValidatorColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`CREATE TABLE tasks (
		id TEXT PRIMARY KEY,
		url TEXT NOT NULL,
		save_path TEXT NOT NULL,
		protocol TEXT NOT NULL,
		total_size INTEGER NOT NULL DEFAULT -1,
		downloaded INTEGER NOT NULL DEFAULT 0,
		support_range INTEGER NOT NULL DEFAULT 0,
		is_allocated INTEGER NOT NULL DEFAULT 0,
		chunk_count INTEGER NOT NULL DEFAULT 4,
		chunk_progress TEXT NOT NULL DEFAULT '[]',
		status TEXT NOT NULL DEFAULT 'Pending',
		auth_data TEXT NOT NULL DEFAULT '{}',
		error_message TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL
	);
	INSERT INTO tasks (id,url,save_path,protocol,created_at,updated_at)
	VALUES ('legacy','https://example/file','/tmp/file','HTTP',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP);`)
	if err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tk, err := s.GetTask("legacy")
	if err != nil {
		t.Fatal(err)
	}
	if tk.ETag != "" || tk.LastModified != "" {
		t.Fatalf("legacy validators = %q / %q, want empty", tk.ETag, tk.LastModified)
	}
}

// TestSettingsBittorrentMemoryParamsClamp 锁住三个内存参数的 [Min, Max]
// 夹取行为。
//
// 下限不是装饰:每连接请求缓冲低于 256 KiB 会让上游 waitForDataAlloc
// 拒绝超过上限的 peer 请求(做种直接失效);候选 peer 地址上限低于 100
// 会与上游的 TorrentPeersLowWater(50)冲突,陷入「拿到地址就被裁掉」的
// 抖动;未校验数据低于 16 MiB 时,分片长度 4 MiB 的种子会一直卡在
// 「一达到上限就停止请求新分片」。这些值必须夹住,不能原样透传。
func TestSettingsBittorrentMemoryParamsClamp(t *testing.T) {
	cases := []struct {
		name string
		got  int
		want int
	}{
		// <=0 视为未配置 → 默认值。
		{"unverified 未配置", Settings{}.EffectiveBTMaxUnverifiedMiB(), DefaultBTMaxUnverifiedMiB},
		{"peerReq 未配置", Settings{}.EffectiveBTMaxPeerReqKiB(), DefaultBTMaxPeerReqKiB},
		{"highWater 未配置", Settings{}.EffectiveBTPeersHighWater(), DefaultBTPeersHighWater},
		// 低于下限 → 夹到下限(这三条是真正会破坏功能的情况)。
		{"unverified 过小", Settings{BTMaxUnverifiedMiB: 1}.EffectiveBTMaxUnverifiedMiB(), MinBTMaxUnverifiedMiB},
		{"peerReq 过小", Settings{BTMaxPeerReqKiB: 16}.EffectiveBTMaxPeerReqKiB(), MinBTMaxPeerReqKiB},
		{"highWater 过小", Settings{BTPeersHighWater: 1}.EffectiveBTPeersHighWater(), MinBTPeersHighWater},
		// 高于上限 → 夹到上限。
		{"unverified 过大", Settings{BTMaxUnverifiedMiB: 1 << 20}.EffectiveBTMaxUnverifiedMiB(), MaxBTMaxUnverifiedMiB},
		{"peerReq 过大", Settings{BTMaxPeerReqKiB: 1 << 20}.EffectiveBTMaxPeerReqKiB(), MaxBTMaxPeerReqKiB},
		{"highWater 过大", Settings{BTPeersHighWater: 1 << 20}.EffectiveBTPeersHighWater(), MaxBTPeersHighWater},
		// 区间内 → 原样返回。
		{"unverified 正常", Settings{BTMaxUnverifiedMiB: 64}.EffectiveBTMaxUnverifiedMiB(), 64},
		{"peerReq 正常", Settings{BTMaxPeerReqKiB: 512}.EffectiveBTMaxPeerReqKiB(), 512},
		{"highWater 正常", Settings{BTPeersHighWater: 300}.EffectiveBTPeersHighWater(), 300},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Errorf("got %d, want %d", tc.got, tc.want)
			}
		})
	}
}

// TestSettingsBittorrentMemoryParamsClampOnLoad 校验越界值不会从库里
// 原样流出:旧版本或第三方客户端可能已经写进了越界值,LoadSettingsEx
// 必须夹住,而不是让它们一路流到 BT 客户端。
func TestSettingsBittorrentMemoryParamsClampOnLoad(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.SaveSettings(Settings{}); err != nil {
		t.Fatal(err)
	}
	// 绕过 SaveSettings 的夹取,直接写越界值进库。
	if _, err := s.db.Exec(`UPDATE settings SET
		bt_max_unverified_mib = 1,
		bt_max_peer_req_kib = 16,
		bt_peers_high_water = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}

	got, err := s.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.BTMaxUnverifiedMiB != MinBTMaxUnverifiedMiB ||
		got.BTMaxPeerReqKiB != MinBTMaxPeerReqKiB ||
		got.BTPeersHighWater != MinBTPeersHighWater {
		t.Errorf("越界值未夹取: %d/%d/%d, want %d/%d/%d",
			got.BTMaxUnverifiedMiB, got.BTMaxPeerReqKiB, got.BTPeersHighWater,
			MinBTMaxUnverifiedMiB, MinBTMaxPeerReqKiB, MinBTPeersHighWater)
	}
}

// TestTaskPriorityUpdateAndOrderedPending 覆盖 D6 的优先级列：
// CreateTask/GetTask 往返、UpdateTaskPriority 越界夹取、以及
// ListPendingTasksByProtocolOrdered 的 FIFO / priority-first 两种顺序。
func TestTaskPriorityUpdateAndOrderedPending(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	base := time.Now().UTC()
	seed := []*Task{
		{ID: "p0-old", URL: "https://example.com/a", SavePath: "/tmp/a", Protocol: "HTTPS", Status: TaskStatus.Pending, CreatedAt: base},
		{ID: "p0-new", URL: "https://example.com/b", SavePath: "/tmp/b", Protocol: "HTTPS", Status: TaskStatus.Pending, CreatedAt: base.Add(5 * time.Second)},
		{ID: "p1-new", URL: "https://example.com/c", SavePath: "/tmp/c", Protocol: "HTTPS", Status: TaskStatus.Pending, CreatedAt: base.Add(10 * time.Second), Priority: 1, SchedPolicy: "priority"},
		{ID: "bt-p1", URL: "magnet:?xt=urn:btih:x", SavePath: "/tmp/bt", Protocol: "BT", Status: TaskStatus.Pending, CreatedAt: base.Add(time.Second), Priority: 1},
		{ID: "done-p2", URL: "https://example.com/d", SavePath: "/tmp/d", Protocol: "HTTPS", Status: TaskStatus.Completed, CreatedAt: base, Priority: 2},
	}
	for _, tk := range seed {
		tk.ChunkProgress = []int64{}
		if err := s.CreateTask(tk); err != nil {
			t.Fatalf("CreateTask %s: %v", tk.ID, err)
		}
	}

	got, err := s.GetTask("p1-new")
	if err != nil {
		t.Fatal(err)
	}
	if got.Priority != 1 || got.SchedPolicy != "priority" {
		t.Fatalf("priority/sched_policy 往返 = %d/%q", got.Priority, got.SchedPolicy)
	}

	// FIFO（带宽预算关闭）：只看创建时间。
	fifo, err := s.ListPendingTasksByProtocolOrdered(10, false, false)
	if err != nil {
		t.Fatal(err)
	}
	fifoTarget := []string{"p0-old", "p0-new", "p1-new"}
	for i, id := range fifoTarget {
		if len(fifo) != len(fifoTarget) || fifo[i].ID != id {
			t.Fatalf("FIFO = %v, want %v", taskIDs(fifo), fifoTarget)
		}
	}

	// priority-first：带宽预算开启，高优先级任务即使创建更晚也排在前面。
	prio, err := s.ListPendingTasksByProtocolOrdered(10, false, true)
	if err != nil {
		t.Fatal(err)
	}
	prioTarget := []string{"p1-new", "p0-old", "p0-new"}
	for i, id := range prioTarget {
		if len(prio) != len(prioTarget) || prio[i].ID != id {
			t.Fatalf("priority-first = %v, want %v", taskIDs(prio), prioTarget)
		}
	}

	// BT 过滤保持独立。
	bt, err := s.ListPendingTasksByProtocolOrdered(10, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(bt) != 1 || bt[0].ID != "bt-p1" {
		t.Fatalf("BT pending = %v, want [bt-p1]", taskIDs(bt))
	}

	// 越界值夹到 [0,2]。
	if err := s.UpdateTaskPriority("p0-old", 99); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetTask("p0-old"); got.Priority != 2 {
		t.Errorf("优先级上限夹取 = %d, want 2", got.Priority)
	}
	if err := s.UpdateTaskPriority("p0-old", -5); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetTask("p0-old"); got.Priority != 0 {
		t.Errorf("优先级下限夹取 = %d, want 0", got.Priority)
	}
}

func taskIDs(tasks []*Task) []string {
	out := make([]string, len(tasks))
	for i, tk := range tasks {
		out[i] = tk.ID
	}
	return out
}

// TestSettingsBandwidthFieldsRoundtrip 覆盖 D5 新增的三个设置列往返与
// 权重夹取。
func TestSettingsBandwidthFieldsRoundtrip(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const schedule = `[{"start_hour":22,"end_hour":6,"limit_kib":256}]`
	want := Settings{
		BandwidthBTDownloadWeight: 3,
		BandwidthBTUploadWeight:   5,
		BandwidthSchedule:         schedule,
	}
	if err := s.SaveSettings(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.BandwidthBTDownloadWeight != 3 || got.BandwidthBTUploadWeight != 5 {
		t.Errorf("权重往返 = %d/%d, want 3/5", got.BandwidthBTDownloadWeight, got.BandwidthBTUploadWeight)
	}
	if got.BandwidthSchedule != schedule {
		t.Errorf("时段表往返 = %q, want %q", got.BandwidthSchedule, schedule)
	}

	// 全新库默认值为 0（由 settings.Load 首启默认套用）。
	if (Settings{}).EffectiveBandwidthBTDownloadWeight() != DefaultBandwidthBTDownloadWeight ||
		(Settings{}).EffectiveBandwidthBTUploadWeight() != DefaultBandwidthBTUploadWeight {
		t.Error("零值权重应回落默认值")
	}
	if (Settings{BandwidthBTDownloadWeight: 99}).EffectiveBandwidthBTDownloadWeight() != MaxBandwidthWeight ||
		(Settings{BandwidthBTUploadWeight: 99}).EffectiveBandwidthBTUploadWeight() != MaxBandwidthWeight {
		t.Error("超上限权重应夹到 MaxBandwidthWeight")
	}
}

// TestMigrateAddsPriorityColumns 验证旧库（没有 priority / sched_policy 列）
// 升级后新列有默认值，且后续更新优先级可用。
func TestMigrateAddsPriorityColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`CREATE TABLE tasks (
		id TEXT PRIMARY KEY,
		url TEXT NOT NULL,
		save_path TEXT NOT NULL,
		protocol TEXT NOT NULL,
		total_size INTEGER NOT NULL DEFAULT -1,
		downloaded INTEGER NOT NULL DEFAULT 0,
		support_range INTEGER NOT NULL DEFAULT 0,
		is_allocated INTEGER NOT NULL DEFAULT 0,
		chunk_count INTEGER NOT NULL DEFAULT 4,
		chunk_progress TEXT NOT NULL DEFAULT '[]',
		status TEXT NOT NULL DEFAULT 'Pending',
		auth_data TEXT NOT NULL DEFAULT '{}',
		error_message TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL
	);
	INSERT INTO tasks (id,url,save_path,protocol,created_at,updated_at)
	VALUES ('legacy','https://example/file','/tmp/file','HTTP',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP);`)
	if err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tk, err := s.GetTask("legacy")
	if err != nil {
		t.Fatal(err)
	}
	if tk.Priority != 0 || tk.SchedPolicy != "" {
		t.Fatalf("legacy priority/sched_policy = %d/%q, want 0/\"\"", tk.Priority, tk.SchedPolicy)
	}
	if err := s.UpdateTaskPriority("legacy", 2); err != nil {
		t.Fatalf("UpdateTaskPriority: %v", err)
	}
	if got, _ := s.GetTask("legacy"); got.Priority != 2 {
		t.Errorf("迁移后更新优先级 = %d, want 2", got.Priority)
	}
	if len(tk.Mirrors) != 0 {
		t.Errorf("legacy mirrors = %v, want empty", tk.Mirrors)
	}
}

// TestTaskMirrorsRoundtrip 验证 mirrors 列表能随任务落库并原样读回。
func TestTaskMirrorsRoundtrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	mirrors := []string{"https://m1.example.com/a.bin", "https://m2.example.com/a.bin"}
	tk := &Task{
		ID:         "task-mirrors",
		URL:        "https://primary.example.com/a.bin",
		SavePath:   filepath.Join(dir, "a.bin"),
		Protocol:   "HTTPS",
		ChunkCount: 4,
		Status:     TaskStatus.Pending,
		AuthData:   `{}`,
		Mirrors:    mirrors,
	}
	if err := s.CreateTask(tk); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	got, err := s.GetTask("task-mirrors")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Mirrors) != len(mirrors) || got.Mirrors[0] != mirrors[0] || got.Mirrors[1] != mirrors[1] {
		t.Fatalf("mirrors = %v, want %v", got.Mirrors, mirrors)
	}
	// Clone 必须深拷贝镜像切片。
	clone := got.Clone()
	clone.Mirrors[0] = "changed"
	if got.Mirrors[0] != mirrors[0] {
		t.Errorf("Clone 未深拷贝 Mirrors: %v", got.Mirrors)
	}
	// 未设置镜像的任务读回为空切片。
	plain := &Task{
		ID: "plain", URL: "https://example.com/b", SavePath: filepath.Join(dir, "b"),
		Protocol: "HTTPS", ChunkCount: 1, Status: TaskStatus.Pending, AuthData: `{}`,
	}
	if err := s.CreateTask(plain); err != nil {
		t.Fatal(err)
	}
	gotPlain, err := s.GetTask("plain")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotPlain.Mirrors) != 0 {
		t.Errorf("plain mirrors = %v, want empty", gotPlain.Mirrors)
	}
}

func TestConvertTaskToBittorrent(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	tk := &Task{
		ID: "conv-1", URL: "https://example.com/download?id=1",
		SavePath: "/old/dir/download.bin", Protocol: "HTTP",
		TotalSize: 4096, Downloaded: 1024, SupportRange: true,
		ETag: `"v1"`, LastModified: "Thu, 29 Oct 2026 04:00:00 GMT",
		DigestAlgorithm: "sha256", Digest: "abc",
		IsAllocated: true, ChunkCount: 4,
		ChunkProgress: []int64{256, 256, 0, 0},
		ChunkRanges:   []int64{0, 1023, 1024, 2047, 2048, 3071, 3072, 4095},
		Status:        TaskStatus.Pending,
		AuthData:      `{"user":"u"}`, Priority: 2, SchedPolicy: "p",
		Mirrors: []string{"https://mirror.example/download"}, BTSequential: true,
		BTFiles: []string{"a.bin"}, FinalURL: "https://example.com/final",
	}
	if err := s.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateTaskProgress(tk.ID, 4096, tk.ChunkProgress, TaskStatus.Completed, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateTaskErrorKind(tk.ID, "network"); err != nil {
		t.Fatal(err)
	}
	info := []byte("info-bytes")
	meta := []byte("full-metainfo-bytes")
	if err := s.ConvertTaskToBittorrent(tk.ID, "/new/seed-dir", info, meta, TaskStatus.Paused); err != nil {
		t.Fatalf("ConvertTaskToBittorrent: %v", err)
	}
	got, err := s.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Protocol != "BT" || got.SavePath != "/new/seed-dir" || got.Status != TaskStatus.Paused {
		t.Fatalf("converted identity = protocol %q path %q status %q", got.Protocol, got.SavePath, got.Status)
	}
	if got.TotalSize != 0 || got.Downloaded != 0 || got.SupportRange || got.IsAllocated {
		t.Fatalf("progress not reset: total=%d downloaded=%d range=%v alloc=%v",
			got.TotalSize, got.Downloaded, got.SupportRange, got.IsAllocated)
	}
	if got.ETag != "" || got.LastModified != "" || got.DigestAlgorithm != "" || got.Digest != "" {
		t.Fatalf("validators not cleared: %q/%q/%q/%q",
			got.ETag, got.LastModified, got.DigestAlgorithm, got.Digest)
	}
	if len(got.ChunkProgress) != 0 || len(got.ChunkRanges) != 0 {
		t.Fatalf("chunk progress not cleared: %v / %v", got.ChunkProgress, got.ChunkRanges)
	}
	if got.ErrorMessage != "" || got.ErrorKind != "" || !got.CompletedAt.IsZero() {
		t.Fatalf("terminal fields not cleared: err=%q kind=%q completed=%v",
			got.ErrorMessage, got.ErrorKind, got.CompletedAt)
	}
	if got.BTFile != "" || len(got.Mirrors) != 0 || got.BTSequential || len(got.BTFiles) != 0 || got.FinalURL != "" {
		t.Fatalf("BT/aux fields not reset: btfile=%q mirrors=%v seq=%v btfiles=%v final=%q",
			got.BTFile, got.Mirrors, got.BTSequential, got.BTFiles, got.FinalURL)
	}
	if got.AuthData != tk.AuthData || got.Priority != 2 || got.SchedPolicy != "p" {
		t.Fatalf("preserved fields changed: auth=%q priority=%d policy=%q",
			got.AuthData, got.Priority, got.SchedPolicy)
	}
	gotInfo, gotMeta, err := s.LoadTorrentMeta(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotInfo) != string(info) || string(gotMeta) != string(meta) {
		t.Fatalf("meta = %q / %q, want %q / %q", gotInfo, gotMeta, info, meta)
	}

	if err := s.ConvertTaskToBittorrent("missing", "/x", info, meta, TaskStatus.Pending); err == nil {
		t.Fatal("converting missing task should fail")
	}
	if err := s.ConvertTaskToBittorrent(tk.ID, "/x", nil, meta, TaskStatus.Pending); err == nil {
		t.Fatal("empty info should fail")
	}
}

func TestCompleteSeedingPreservesCompletionTimeAndProgress(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	tk := &Task{ID: "seed-1", URL: "/x.torrent", SavePath: t.TempDir(), Protocol: "BT"}
	if err := s.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateTaskProgress(tk.ID, 100, []int64{100}, TaskStatus.Seeding, ""); err != nil {
		t.Fatal(err)
	}
	seeding, err := s.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if seeding.Status != TaskStatus.Seeding || seeding.CompletedAt.IsZero() {
		t.Fatalf("seeding row status=%s completed_at=%v", seeding.Status, seeding.CompletedAt)
	}
	seedList, err := s.ListTasks(FilterSeeding, SortCreatedAsc)
	if err != nil {
		t.Fatal(err)
	}
	if len(seedList) != 1 || seedList[0].ID != tk.ID {
		t.Fatalf("seeding filter = %+v, want seed-1", seedList)
	}
	completedList, err := s.ListTasks(FilterCompleted, SortCreatedAsc)
	if err != nil {
		t.Fatal(err)
	}
	if len(completedList) != 0 {
		t.Fatalf("completed filter must exclude Seeding, got %+v", completedList)
	}

	changed, err := s.CompleteSeeding(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("CompleteSeeding should transition from Seeding")
	}
	done, err := s.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != TaskStatus.Completed || done.Downloaded != 100 {
		t.Fatalf("after complete status=%s downloaded=%d", done.Status, done.Downloaded)
	}
	if !done.CompletedAt.Equal(seeding.CompletedAt) {
		t.Fatalf("CompletedAt changed from %v to %v", seeding.CompletedAt, done.CompletedAt)
	}
	changed, err = s.CompleteSeeding(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("CompleteSeeding must be a no-op when status is not Seeding")
	}
	changed, err = s.CompleteSeeding("missing")
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("CompleteSeeding should return false for missing task")
	}
}

// TestTrafficTotalsSumsDownloadedAndUploaded 验证累计流量汇总：下载量是
// 所有任务 downloaded 之和，上传量是 BT 任务 bt_uploaded 之和；空库
// 返回 0 而不是报错。
func TestTrafficTotalsSumsDownloadedAndUploaded(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	down, up, err := s.TrafficTotals()
	if err != nil {
		t.Fatalf("TrafficTotals on empty store: %v", err)
	}
	if down != 0 || up != 0 {
		t.Fatalf("空库累计流量 = (%d, %d), want (0, 0)", down, up)
	}

	if err := s.CreateTask(&Task{
		ID: "http", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Protocol: "HTTPS", Status: TaskStatus.Completed, Downloaded: 1000, TotalSize: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(&Task{
		ID: "bt", URL: "magnet:?xt=urn:btih:0000000000000000000000000000000000000000",
		SavePath: "/tmp/bt", Protocol: "BT", Status: TaskStatus.Seeding, Downloaded: 500, TotalSize: 500,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateTaskBTUploaded("bt", 2000); err != nil {
		t.Fatal(err)
	}

	down, up, err = s.TrafficTotals()
	if err != nil {
		t.Fatal(err)
	}
	if down != 1500 {
		t.Errorf("累计下载量 = %d, want 1500", down)
	}
	if up != 2000 {
		t.Errorf("累计上传量 = %d, want 2000", up)
	}
}

func TestListTasksSortByCompletedAt(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	base := time.Now().UTC()
	for i, id := range []string{"old", "new", "unfinished"} {
		if err := s.CreateTask(&Task{
			ID: id, URL: "u-" + id, SavePath: "/tmp/" + id + ".bin", Protocol: "HTTP",
			ChunkProgress: []int64{}, Status: TaskStatus.Completed,
			CreatedAt: base.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE tasks SET completed_at=? WHERE id='old'`, base.Add(1*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE tasks SET completed_at=? WHERE id='new'`, base.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE tasks SET status=?, completed_at=NULL WHERE id='unfinished'`, string(TaskStatus.Downloading)); err != nil {
		t.Fatal(err)
	}

	check := func(sort TaskSort, want string) {
		t.Helper()
		got, err := s.ListTasks(FilterAll, sort)
		if err != nil {
			t.Fatal(err)
		}
		if ids := gotIDs(got); len(ids) != 3 || ids[0]+ids[1]+ids[2] != want {
			t.Fatalf("%s order = %v, want %s", sort, ids, want)
		}
	}
	check(SortCompletedDesc, "newoldunfinished")
	check(SortCompletedAsc, "oldnewunfinished")
}

func TestUpdateTaskEditable(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tk := &Task{
		ID: "e1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Protocol: "HTTPS", ChunkCount: 2, ChunkProgress: []int64{0, 0},
		Status: TaskStatus.Pending, AuthData: `{"UserAgent":"old"}`,
	}
	if err := s.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	err = s.UpdateTaskEditable("e1", TaskEditable{
		SavePath: "/tmp/b.bin", ChunkCount: 4, Priority: 2,
		Mirrors:    []string{"https://mirror.example.com/b.bin"},
		BTTrackers: []string{"udp://task.example:6969/announce"}, AuthData: `{"UserAgent":"new"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTask("e1")
	if err != nil {
		t.Fatal(err)
	}
	if got.SavePath != "/tmp/b.bin" || got.ChunkCount != 4 || got.Priority != 2 {
		t.Fatalf("editable fields = %+v", got)
	}
	if len(got.Mirrors) != 1 || got.Mirrors[0] != "https://mirror.example.com/b.bin" {
		t.Fatalf("Mirrors = %v", got.Mirrors)
	}
	if len(got.BTTrackers) != 1 || got.BTTrackers[0] != "udp://task.example:6969/announce" {
		t.Fatalf("BTTrackers = %v", got.BTTrackers)
	}
	if got.AuthData != `{"UserAgent":"new"}` {
		t.Fatalf("AuthData = %q", got.AuthData)
	}
	if err := s.UpdateTaskEditable("missing", TaskEditable{SavePath: "/x", ChunkCount: 1}); err == nil {
		t.Fatal("missing task should fail")
	}
}

// TestSettingsStartupFlagsRoundTrip 校验启动恢复与退出确认开关的默认值与持久化。
func TestSettingsStartupFlagsRoundTrip(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 第一次读取只建占位行；再读拿到列默认值 1。
	if _, _, err := s.LoadSettingsEx(); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.LoadSettingsEx()
	if err != nil {
		t.Fatal(err)
	}
	if !got.ResumeOnStartup || !got.ConfirmBeforeExit || !got.DesktopNotifications {
		t.Errorf("默认值 = %v/%v/%v, want true/true/true", got.ResumeOnStartup, got.ConfirmBeforeExit, got.DesktopNotifications)
	}
	if got.ClipboardWatch {
		t.Error("ClipboardWatch default = true, want false")
	}

	got.ResumeOnStartup = false
	got.ConfirmBeforeExit = false
	got.DesktopNotifications = false
	got.ClipboardWatch = true
	if err := s.SaveSettings(got); err != nil {
		t.Fatal(err)
	}
	back, _, err := s.LoadSettingsEx()
	if err != nil {
		t.Fatal(err)
	}
	if back.ResumeOnStartup || back.ConfirmBeforeExit || back.DesktopNotifications || !back.ClipboardWatch {
		t.Errorf("持久化后 = %v/%v/%v/%v, want false/false/false/true", back.ResumeOnStartup, back.ConfirmBeforeExit, back.DesktopNotifications, back.ClipboardWatch)
	}
}
