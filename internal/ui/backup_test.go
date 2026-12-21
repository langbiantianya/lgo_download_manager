// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

type backupTestSvc struct {
	nopClient

	mu        sync.Mutex
	existing  []*api.Task
	added     []api.AddTaskInput
	edited    []api.EditTaskParams
	saved     []api.Settings
	addErrURL map[string]error
	editErr   error
	saveErr   error
	seq       int
}

func (s *backupTestSvc) List(api.StatusFilter, api.TaskSort) ([]*api.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*api.Task(nil), s.existing...), nil
}

func (s *backupTestSvc) AddTask(in api.AddTaskInput) (*api.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.addErrURL[in.URL]; err != nil {
		return nil, err
	}
	s.added = append(s.added, in)
	s.seq++
	tk := &api.Task{
		ID:           fmt.Sprintf("new-%d", s.seq),
		URL:          in.URL,
		SavePath:     in.SavePath,
		Protocol:     string(in.Protocol),
		ChunkCount:   in.ChunkCount,
		MinChunkSize: in.MinChunkSize,
		Priority:     in.Priority,
		Mirrors:      append([]string(nil), in.Mirrors...),
		BTSequential: in.BTSequential,
		BTFiles:      append([]string(nil), in.BTFiles...),
	}
	s.existing = append(s.existing, tk)
	return tk, nil
}

func (s *backupTestSvc) EditTask(p api.EditTaskParams) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.edited = append(s.edited, p)
	return s.editErr
}

func (s *backupTestSvc) SaveSettings(st api.Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	s.saved = append(s.saved, st)
	return nil
}

func TestTaskBackupRoundTrip(t *testing.T) {
	authBlob := `{"Username":"alice","Password":"secret","Cookies":"sid=1","InsecureSkipVerify":true,"ProxyMode":2,"ProxyURL":"http://127.0.0.1:8080"}`
	startAt := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	stopAt := startAt.Add(2 * time.Hour)
	tasks := []*api.Task{
		nil,
		{ID: "empty"},
		{
			ID:               "bt",
			URL:              "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
			SavePath:         "/downloads/bt",
			Protocol:         string(api.ProtoBT),
			ChunkCount:       8,
			MinChunkSize:     2 << 20,
			Priority:         2,
			Mirrors:          []string{"https://mirror.example/a"},
			BTSequential:     true,
			BTFiles:          []string{"a.bin"},
			BTTrackers:       []string{"udp://tracker.example:80/announce"},
			AuthData:         authBlob,
			ScheduledStartAt: startAt,
			ScheduledStopAt:  stopAt,
			Group:            "Work",
			DownloadLimitKiB: 128,
			UploadLimitKiB:   64,
		},
	}
	data, err := encodeTaskBackup(tasks)
	if err != nil {
		t.Fatalf("encodeTaskBackup: %v", err)
	}
	entries, err := decodeTaskBackup(data)
	if err != nil {
		t.Fatalf("decodeTaskBackup: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.URL != tasks[2].URL || e.SavePath != tasks[2].SavePath ||
		e.Protocol != api.ProtoBT || e.ChunkCount != 8 ||
		e.MinChunkSize != 2<<20 || e.Priority != 2 ||
		!e.BTSequential || len(e.BTFiles) != 1 || e.BTFiles[0] != "a.bin" ||
		len(e.BTTrackers) != 1 || len(e.Mirrors) != 1 ||
		!e.ScheduledStartAt.Equal(startAt) || !e.ScheduledStopAt.Equal(stopAt) ||
		e.Group != "Work" || e.DownloadLimitKiB != 128 || e.UploadLimitKiB != 64 {
		t.Fatalf("decoded entry mismatch: %+v", e)
	}
	if e.Auth.Username != "alice" || e.Auth.Password != "secret" ||
		e.Auth.Cookies != "sid=1" || !e.Auth.InsecureSkipVerify ||
		e.Auth.ProxyMode != api.ProxyModeManual || e.Auth.ProxyURL != "http://127.0.0.1:8080" {
		t.Fatalf("decoded auth mismatch: %+v", e.Auth)
	}
}

func TestTaskBackupDecodeRejectsBadInput(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"invalid-json", "{"},
		{"bad-version", `{"version":2,"tasks":[]}`},
		{"missing-version", `{"tasks":[]}`},
		{"empty-url", `{"version":1,"tasks":[{"save_path":"/tmp/a"}]}`},
		{"empty-path", `{"version":1,"tasks":[{"url":"https://example.com/a"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeTaskBackup([]byte(tc.raw)); err == nil {
				t.Fatalf("decodeTaskBackup(%s) succeeded, want error", tc.raw)
			}
		})
	}
}

func TestConfigBackupRoundTrip(t *testing.T) {
	s := api.Settings{
		DefaultSaveDir:     "/downloads",
		DefaultThreads:     8,
		MinChunkSize:       4 << 20,
		UserAgent:          "lgdm-test",
		TaskSort:           api.SortNameAsc,
		ProxyMode:          api.ProxyModeManual,
		ProxyURL:           "http://127.0.0.1:7890",
		DownloadLimitKiB:   100,
		UploadLimitKiB:     50,
		StartMinimized:     true,
		ClipboardWatch:     true,
		MaxRetries:         6,
		StallTimeoutSec:    90,
		PostDownloadAction: "run_script",
		PostDownloadScript: "/tmp/hook.sh",
		BTSeedRatio:        1.5,
		BTSeedTimeLimitMin: 30,
	}
	data, err := encodeConfigBackup(s)
	if err != nil {
		t.Fatalf("encodeConfigBackup: %v", err)
	}
	got, err := decodeConfigBackup(data)
	if err != nil {
		t.Fatalf("decodeConfigBackup: %v", err)
	}
	if !reflect.DeepEqual(got, s) {
		t.Fatalf("decoded settings = %+v, want %+v", got, s)
	}
	if _, err := decodeConfigBackup([]byte(`{"version":1}`)); err != nil {
		t.Fatalf("config without settings should decode as zero value: %v", err)
	}
	if _, err := decodeConfigBackup([]byte(`{"version":99,"settings":{}}`)); err == nil {
		t.Fatal("unsupported config version should fail")
	}
	if _, err := decodeConfigBackup([]byte("{")); err == nil {
		t.Fatal("invalid config json should fail")
	}
}

func TestImportTaskBackupsSkipsDuplicatesAndEditsBT(t *testing.T) {
	svc := &backupTestSvc{
		existing: []*api.Task{
			{ID: "old-http", URL: "https://example.com/a.bin"},
			{ID: "old-magnet", URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"},
		},
		addErrURL: map[string]error{
			"https://bad.example/x": errors.New("add failed: boom"),
		},
	}
	entries := []taskBackupEntry{
		{URL: "https://example.com/a.bin", SavePath: "/tmp/a"},
		{URL: "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567", SavePath: "/tmp/m"},
		{
			URL: "https://example.com/b.bin", SavePath: "/tmp/b",
			ChunkCount: 6, MinChunkSize: 2 << 20, Priority: 1,
			Mirrors: []string{"https://m1.example/b"},
			Auth:    api.AuthOptions{UserAgent: "ua-test"},
		},
		{URL: "https://example.com/b.bin", SavePath: "/tmp/b-dup"},
		{
			URL:              "magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			SavePath:         "/tmp/bt",
			Protocol:         api.ProtoBT,
			ChunkCount:       8,
			Priority:         2,
			BTSequential:     true,
			BTFiles:          []string{"x.bin"},
			BTTrackers:       []string{"udp://tracker.example:80/announce"},
			Auth:             api.AuthOptions{Referer: "https://bt.example/"},
			ScheduledStartAt: time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC),
			ScheduledStopAt:  time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
			DownloadLimitKiB: 256,
			UploadLimitKiB:   128,
		},
		{URL: "https://bad.example/x", SavePath: "/tmp/x"},
	}
	sum, err := importTaskBackups(entries, svc)
	if err != nil {
		t.Fatalf("importTaskBackups: %v", err)
	}
	if sum.Imported != 2 || sum.Skipped != 3 || len(sum.Failures) != 1 {
		t.Fatalf("summary = %+v, want imported=2 skipped=3 failures=1", sum)
	}
	if !strings.Contains(sum.Failures[0], "https://bad.example/x") ||
		!strings.Contains(sum.Failures[0], "add failed: boom") {
		t.Fatalf("failure = %q", sum.Failures[0])
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if len(svc.added) != 2 {
		t.Fatalf("AddTask calls = %d, want 2", len(svc.added))
	}
	httpIn := svc.added[0]
	if httpIn.URL != "https://example.com/b.bin" || httpIn.SavePath != "/tmp/b" ||
		httpIn.ChunkCount != 6 || httpIn.MinChunkSize != 2<<20 || httpIn.Priority != 1 ||
		len(httpIn.Mirrors) != 1 || httpIn.Mirrors[0] != "https://m1.example/b" ||
		httpIn.Auth.UserAgent != "ua-test" {
		t.Fatalf("first AddTask input = %+v", httpIn)
	}
	btIn := svc.added[1]
	if btIn.Protocol != api.ProtoBT || !btIn.BTSequential ||
		len(btIn.BTFiles) != 1 || btIn.BTFiles[0] != "x.bin" ||
		btIn.Auth.Referer != "https://bt.example/" ||
		btIn.ScheduledStartAt.IsZero() || btIn.ScheduledStopAt.IsZero() ||
		btIn.DownloadLimitKiB != 256 || btIn.UploadLimitKiB != 128 {
		t.Fatalf("second AddTask input = %+v", btIn)
	}
	if len(svc.edited) != 1 {
		t.Fatalf("EditTask calls = %d, want 1", len(svc.edited))
	}
	edit := svc.edited[0]
	if edit.ID != "new-2" || edit.SavePath != "/tmp/bt" || edit.ChunkCount != 8 ||
		edit.Priority != 2 || len(edit.BTTrackers) != 1 ||
		edit.BTTrackers[0] != "udp://tracker.example:80/announce" ||
		edit.Auth.Referer != "https://bt.example/" ||
		edit.ScheduledStartAt.IsZero() || edit.ScheduledStopAt.IsZero() ||
		edit.DownloadLimitKiB != 256 || edit.UploadLimitKiB != 128 {
		t.Fatalf("EditTask params = %+v", edit)
	}

	if _, err := importTaskBackups(entries[:1], nil); err == nil {
		t.Fatal("nil client should fail")
	}
}

func TestSettingsGeneralPaneShowsBackupControls(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp"})
	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil, nil) }, 1000, 1600)
	tt.Frame()
	for _, text := range []string{
		locales.SettingsLabelTaskBackup(),
		locales.SettingsExportTasksBtn(),
		locales.SettingsImportTasksBtn(),
		locales.SettingsLabelConfigBackup(),
		locales.SettingsExportConfigBtn(),
		locales.SettingsImportConfigBtn(),
	} {
		if !tt.HasText(text) {
			t.Errorf("general pane is missing %q", text)
		}
	}
}

func TestExportTasksBackupWritesFile(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: t.TempDir()})
	dir := t.TempDir()
	target := filepath.Join(dir, "tasks-out")
	optsCh := make(chan mygo.SaveDialogOptions, 1)
	oldSave := saveFileDialog
	saveFileDialog = func(opts mygo.SaveDialogOptions) (string, error) {
		optsCh <- opts
		return target, nil
	}
	t.Cleanup(func() { saveFileDialog = oldSave })

	svc := &backupTestSvc{existing: []*api.Task{
		{ID: "1", URL: "https://example.com/a.bin", SavePath: "/tmp/a", Status: api.StatusPaused},
	}}
	exportTasksBackup(svc, nil)
	waitFor(t, "任务导出文件写入", func() bool {
		_, err := os.Stat(target + ".json")
		return err == nil
	})
	opts := <-optsCh
	if !strings.HasSuffix(opts.DefaultPath, taskBackupFileName) || len(opts.Filters) == 0 {
		t.Fatalf("save dialog options = %+v", opts)
	}
	data, err := os.ReadFile(target + ".json")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := decodeTaskBackup(data)
	if err != nil {
		t.Fatalf("decode exported tasks: %v", err)
	}
	if len(entries) != 1 || entries[0].URL != "https://example.com/a.bin" {
		t.Fatalf("exported entries = %+v", entries)
	}
}

func TestExportConfigBackupWritesFile(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: t.TempDir(), DefaultThreads: 7, TaskSort: api.SortNameDesc})
	dir := t.TempDir()
	target := filepath.Join(dir, "config-out")
	optsCh := make(chan mygo.SaveDialogOptions, 1)
	oldSave := saveFileDialog
	saveFileDialog = func(opts mygo.SaveDialogOptions) (string, error) {
		optsCh <- opts
		return target, nil
	}
	t.Cleanup(func() { saveFileDialog = oldSave })

	exportConfigBackup(nil)
	waitFor(t, "配置导出文件写入", func() bool {
		_, err := os.Stat(target + ".json")
		return err == nil
	})
	opts := <-optsCh
	if !strings.HasSuffix(opts.DefaultPath, configBackupFileName) || len(opts.Filters) == 0 {
		t.Fatalf("save dialog options = %+v", opts)
	}
	data, err := os.ReadFile(target + ".json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeConfigBackup(data)
	if err != nil {
		t.Fatalf("decode exported config: %v", err)
	}
	if got.DefaultThreads != 7 || got.TaskSort != api.SortNameDesc {
		t.Fatalf("exported config = %+v", got)
	}
}

func TestImportTasksBackupFlow(t *testing.T) {
	settingsTestLocale(t, "en")
	oldWin := globalWin
	t.Cleanup(func() { globalWin = oldWin })
	globalWin = nil
	settingsTestSettings(t, api.Settings{DefaultSaveDir: t.TempDir()})
	dir := t.TempDir()
	file := filepath.Join(dir, "tasks.json")
	data, err := encodeTaskBackup([]*api.Task{
		{ID: "t1", URL: "https://example.com/import.bin", SavePath: "/tmp/import.bin", ChunkCount: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}

	openCh := make(chan mygo.OpenDialogOptions, 1)
	oldOpen := openFileDialog
	openFileDialog = func(opts mygo.OpenDialogOptions) ([]string, error) {
		openCh <- opts
		return []string{file}, nil
	}
	t.Cleanup(func() { openFileDialog = oldOpen })

	confirmMsgCh := make(chan string, 1)
	oldConfirm := showConfirmDialog
	showConfirmDialog = func(parent *mygo.Window, title, message, confirmText string, onConfirm func()) {
		confirmMsgCh <- message
		if onConfirm != nil {
			onConfirm()
		}
	}
	t.Cleanup(func() { showConfirmDialog = oldConfirm })

	infoMsgCh := make(chan string, 1)
	oldInfo := showInfoDialog
	showInfoDialog = func(parent *mygo.Window, title, message string) {
		infoMsgCh <- message
	}
	t.Cleanup(func() { showInfoDialog = oldInfo })

	svc := &backupTestSvc{}
	var changes atomic.Int32
	importTasksBackup(svc, nil, func() { changes.Add(1) })

	select {
	case msg := <-confirmMsgCh:
		if !strings.Contains(msg, "1") {
			t.Fatalf("confirm message = %q, want count 1", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("confirmation dialog was not shown")
	}
	select {
	case msg := <-infoMsgCh:
		if !strings.Contains(msg, "1") {
			t.Fatalf("info message = %q, want imported count", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("info dialog was not shown after import")
	}
	if got := changes.Load(); got != 1 {
		t.Fatalf("onChange calls = %d, want 1", got)
	}
	openOpts := <-openCh
	if len(openOpts.Filters) == 0 || openOpts.DefaultPath == "" {
		t.Fatalf("open dialog options = %+v", openOpts)
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if len(svc.added) != 1 || svc.added[0].URL != "https://example.com/import.bin" {
		t.Fatalf("added tasks = %+v", svc.added)
	}
}

func TestImportConfigBackupFlow(t *testing.T) {
	settingsTestLocale(t, "en")
	oldWin := globalWin
	t.Cleanup(func() { globalWin = oldWin })
	globalWin = nil
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/old"})
	want := api.Settings{DefaultSaveDir: "/imported", DefaultThreads: 9, MaxConcurrent: 4}
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	data, err := encodeConfigBackup(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}

	oldOpen := openFileDialog
	openFileDialog = func(mygo.OpenDialogOptions) ([]string, error) {
		return []string{file}, nil
	}
	t.Cleanup(func() { openFileDialog = oldOpen })

	oldConfirm := showConfirmDialog
	showConfirmDialog = func(parent *mygo.Window, title, message, confirmText string, onConfirm func()) {
		if onConfirm != nil {
			onConfirm()
		}
	}
	t.Cleanup(func() { showConfirmDialog = oldConfirm })

	infoCh := make(chan struct{}, 1)
	oldInfo := showInfoDialog
	showInfoDialog = func(parent *mygo.Window, title, message string) {
		infoCh <- struct{}{}
	}
	t.Cleanup(func() { showInfoDialog = oldInfo })

	svc := &backupTestSvc{}
	var changes, after atomic.Int32
	importConfigBackup(svc, nil,
		func() { changes.Add(1) },
		func() { after.Add(1) },
	)
	select {
	case <-infoCh:
	case <-time.After(2 * time.Second):
		t.Fatal("config import did not finish")
	}
	if !reflect.DeepEqual(GlobalSettings, want) {
		t.Fatalf("GlobalSettings = %+v, want %+v", GlobalSettings, want)
	}
	if changes.Load() != 1 || after.Load() != 1 {
		t.Fatalf("callbacks = %d/%d, want 1/1", changes.Load(), after.Load())
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if len(svc.saved) != 1 || !reflect.DeepEqual(svc.saved[0], want) {
		t.Fatalf("saved settings = %+v, want %+v", svc.saved, want)
	}
}

func TestImportConfigBackupRequiresConfirmation(t *testing.T) {
	settingsTestLocale(t, "en")
	oldWin := globalWin
	t.Cleanup(func() { globalWin = oldWin })
	globalWin = nil
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/old"})
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	data, err := encodeConfigBackup(api.Settings{DefaultSaveDir: "/imported"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}

	oldOpen := openFileDialog
	openFileDialog = func(mygo.OpenDialogOptions) ([]string, error) {
		return []string{file}, nil
	}
	t.Cleanup(func() { openFileDialog = oldOpen })

	confirmDone := make(chan struct{})
	oldConfirm := showConfirmDialog
	showConfirmDialog = func(parent *mygo.Window, title, message, confirmText string, onConfirm func()) {
		close(confirmDone)
	}
	t.Cleanup(func() { showConfirmDialog = oldConfirm })

	svc := &backupTestSvc{}
	importConfigBackup(svc, nil, nil, nil)
	select {
	case <-confirmDone:
	case <-time.After(2 * time.Second):
		t.Fatal("confirmation dialog was not shown")
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if len(svc.saved) != 0 {
		t.Fatalf("SaveSettings called before confirmation: %+v", svc.saved)
	}
	if GlobalSettings.DefaultSaveDir != "/old" {
		t.Fatalf("GlobalSettings changed before confirmation: %+v", GlobalSettings)
	}
}
