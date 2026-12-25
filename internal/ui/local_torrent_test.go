// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

func uiTestFileURL(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func TestFilterTorrentPaths(t *testing.T) {
	dir := t.TempDir()
	p1 := filepath.Join(dir, "My Seed#1.torrent")
	p2 := filepath.Join(dir, "other.TORRENT")
	if err := os.WriteFile(p1, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2, []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := filterTorrentPaths([]string{
		p1,
		" ",
		uiTestFileURL(p1),
		p1,
		filepath.Join(dir, "plain.txt"),
		p2,
		"https://example.com/remote.torrent",
	})
	want := []string{p1, p2, "https://example.com/remote.torrent"}
	if len(got) != len(want) {
		t.Fatalf("filterTorrentPaths = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("filterTorrentPaths[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestNormalizeTorrentSource(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	abs := filepath.Join(dir, "My Seed.torrent")

	cases := []struct {
		raw  string
		want string
	}{
		{"My Seed.torrent", abs},
		{uiTestFileURL(abs), abs},
		{"https://example.com/a.torrent", "https://example.com/a.torrent"},
		{testMagnetURL, testMagnetURL},
		{"plain/file.txt", "plain/file.txt"},
	}
	for _, c := range cases {
		if got := normalizeTorrentSource(c.raw); got != c.want {
			t.Errorf("normalizeTorrentSource(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
}

func TestAddTaskDialog_PickTorrent(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
	})
	p1 := filepath.Join(t.TempDir(), "one.torrent")
	p2 := filepath.Join(t.TempDir(), "two.torrent")

	var mu sync.Mutex
	var opts mygo.OpenDialogOptions
	var callbacks []func()
	oldOpen := openFileDialog
	openFileDialog = func(o mygo.OpenDialogOptions) ([]string, error) {
		mu.Lock()
		opts = o
		mu.Unlock()
		return []string{p1, "not-a-torrent.txt", p1, p2}, nil
	}
	t.Cleanup(func() { openFileDialog = oldOpen })

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{})
	f.postHook = func(fn func()) {
		mu.Lock()
		callbacks = append(callbacks, fn)
		mu.Unlock()
	}

	f.pickTorrent()
	waitFor(t, "file picker callback", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(callbacks) > 0
	})
	mu.Lock()
	fns := append([]func(){}, callbacks...)
	callbacks = nil
	mu.Unlock()
	for _, fn := range fns {
		fn()
	}

	mu.Lock()
	gotOpts := opts
	mu.Unlock()
	if gotOpts.Title != locales.AddTaskPickTorrent() {
		t.Errorf("picker title = %q, want %q", gotOpts.Title, locales.AddTaskPickTorrent())
	}
	if gotOpts.DefaultPath != saveDir {
		t.Errorf("picker default path = %q, want %q", gotOpts.DefaultPath, saveDir)
	}
	if !gotOpts.Multiple {
		t.Error("picker should allow multiple selection")
	}
	if len(gotOpts.Filters) != 1 ||
		len(gotOpts.Filters[0].Extensions) != 1 || gotOpts.Filters[0].Extensions[0] != "torrent" ||
		len(gotOpts.Filters[0].MIMETypes) != 1 || gotOpts.Filters[0].MIMETypes[0] != "application/x-bittorrent" {
		t.Errorf("picker filters = %+v", gotOpts.Filters)
	}
	if got, want := f.url.Peek(), p1+"\n"+p2; got != want {
		t.Errorf("url after picker = %q, want %q", got, want)
	}
}

func TestAddTaskDialog_LocalTorrentSubmit(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})
	torrentPath := filepath.Join(t.TempDir(), "My Seed.torrent")
	if err := os.WriteFile(torrentPath, []byte("torrent"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, presetURL := range []string{torrentPath, uiTestFileURL(torrentPath)} {
		svc := &addTaskTestSvc{}
		f := newAddTaskTestForm(t, svc, addTaskPreset{URL: presetURL})
		tt := ui.NewTester(f.view, 640, 480)

		wantSave := filepath.Join(saveDir, "My Seed")
		if !f.isDir.Peek() || !f.btHint.Peek() {
			t.Errorf("%q: isDir=%v btHint=%v, want true/true", presetURL, f.isDir.Peek(), f.btHint.Peek())
		}
		if got := f.savePath.Peek(); got != wantSave {
			t.Fatalf("%q: save path = %q, want %q", presetURL, got, wantSave)
		}
		if err := tt.Click(locales.AddTaskStart()); err != nil {
			t.Fatalf("%q: click start: %v", presetURL, err)
		}
		adds, starts := svc.recorded()
		if len(adds) != 1 || len(starts) != 1 {
			t.Fatalf("%q: AddTask/Start = %d/%d, want 1/1", presetURL, len(adds), len(starts))
		}
		if adds[0].URL != torrentPath {
			t.Errorf("%q: URL = %q, want absolute path %q", presetURL, adds[0].URL, torrentPath)
		}
		if adds[0].SavePath != wantSave {
			t.Errorf("%q: SavePath = %q, want %q", presetURL, adds[0].SavePath, wantSave)
		}
		if got := string(adds[0].Protocol); got != "BT" {
			t.Errorf("%q: Protocol = %q, want BT", presetURL, got)
		}
	}
}

func TestMainWindow_AddTorrentButtonAddsSelectedTasks(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 3,
		MinChunkSize:   1 << 20,
		UserAgent:      "UA/1.0",
		Cookies:        "session=abc",
	})
	dir := t.TempDir()
	p1 := filepath.Join(dir, "one.torrent")
	p2 := filepath.Join(dir, "two.TORRENT")
	for _, p := range []string{p1, p2} {
		if err := os.WriteFile(p, []byte("torrent"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var opts mygo.OpenDialogOptions
	oldOpen := openFileDialog
	openFileDialog = func(o mygo.OpenDialogOptions) ([]string, error) {
		mu.Lock()
		opts = o
		mu.Unlock()
		return []string{p1, filepath.Join(dir, "notes.txt"), p1, p2}, nil
	}
	t.Cleanup(func() { openFileDialog = oldOpen })

	svc := &addTaskTestSvc{}
	m := newShellOnlyMainWindow(t)
	m.svc = svc
	m.taskList = newTaskList(svc, m.filter, m.groupFilter)
	tt := ui.NewTester(func() { m.view() }, 1000, 640)

	if err := tt.Click(locales.MainToolbarAddTorrent()); err != nil {
		t.Fatalf("click add torrent: %v", err)
	}
	waitFor(t, "选中的种子任务已加入", func() bool {
		adds, starts := svc.recorded()
		return len(adds) == 2 && len(starts) == 2
	})

	mu.Lock()
	gotOpts := opts
	mu.Unlock()
	if gotOpts.Title != locales.MainToolbarAddTorrent() {
		t.Errorf("picker title = %q, want %q", gotOpts.Title, locales.MainToolbarAddTorrent())
	}
	if gotOpts.DefaultPath != saveDir {
		t.Errorf("picker default path = %q, want %q", gotOpts.DefaultPath, saveDir)
	}
	if !gotOpts.Multiple {
		t.Error("picker should allow multiple selection")
	}
	if len(gotOpts.Filters) != 1 ||
		len(gotOpts.Filters[0].Extensions) != 1 || gotOpts.Filters[0].Extensions[0] != "torrent" ||
		len(gotOpts.Filters[0].MIMETypes) != 1 || gotOpts.Filters[0].MIMETypes[0] != "application/x-bittorrent" {
		t.Errorf("picker filters = %+v", gotOpts.Filters)
	}

	adds, starts := svc.recorded()
	wantURLs := []string{p1, p2}
	wantSaves := []string{
		filepath.Join(saveDir, "one"),
		filepath.Join(saveDir, "two"),
	}
	for i := range wantURLs {
		if adds[i].URL != wantURLs[i] {
			t.Errorf("adds[%d].URL = %q, want %q", i, adds[i].URL, wantURLs[i])
		}
		if adds[i].SavePath != wantSaves[i] {
			t.Errorf("adds[%d].SavePath = %q, want %q", i, adds[i].SavePath, wantSaves[i])
		}
		if string(adds[i].Protocol) != "BT" {
			t.Errorf("adds[%d].Protocol = %q, want BT", i, adds[i].Protocol)
		}
		if adds[i].ChunkCount != 3 || adds[i].MinChunkSize != 1<<20 {
			t.Errorf("adds[%d] threads/chunk = %d/%d, want 3/%d", i, adds[i].ChunkCount, adds[i].MinChunkSize, 1<<20)
		}
		if adds[i].Auth.UserAgent != "UA/1.0" || adds[i].Auth.Cookies != "session=abc" {
			t.Errorf("adds[%d].Auth = %+v", i, adds[i].Auth)
		}
		if starts[i] != "task-"+strconv.Itoa(i+1) {
			t.Errorf("starts[%d] = %q, want task-%d", i, starts[i], i+1)
		}
	}
}

func TestMainWindow_AddTorrentButtonCancelDoesNothing(t *testing.T) {
	withAddTaskTestSettings(t, api.Settings{DefaultSaveDir: t.TempDir()})
	called := make(chan struct{})
	var once sync.Once
	oldOpen := openFileDialog
	openFileDialog = func(mygo.OpenDialogOptions) ([]string, error) {
		once.Do(func() { close(called) })
		return nil, nil
	}
	t.Cleanup(func() { openFileDialog = oldOpen })

	svc := &addTaskTestSvc{}
	m := newShellOnlyMainWindow(t)
	m.svc = svc
	m.taskList = newTaskList(svc, m.filter, m.groupFilter)
	tt := ui.NewTester(func() { m.view() }, 1000, 640)

	if err := tt.Click(locales.MainToolbarAddTorrent()); err != nil {
		t.Fatalf("click add torrent: %v", err)
	}
	<-called
	adds, starts := svc.recorded()
	if len(adds) != 0 || len(starts) != 0 {
		t.Fatalf("取消选择后 AddTask/Start = %d/%d, want 0/0", len(adds), len(starts))
	}
}
