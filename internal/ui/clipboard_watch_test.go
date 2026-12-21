// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/locales"
)

func TestExtractClipboardURLs(t *testing.T) {
	magnet := "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		name string
		text string
		want []string
	}{
		{
			name: "plain-http",
			text: "https://example.com/a.zip",
			want: []string{"https://example.com/a.zip"},
		},
		{
			name: "plain-magnet",
			text: magnet,
			want: []string{magnet},
		},
		{
			name: "embedded-with-punctuation",
			text: "Download: https://example.com/a.zip, thanks!",
			want: []string{"https://example.com/a.zip"},
		},
		{
			name: "wrapped-in-parentheses",
			text: "(https://example.com/a.zip)",
			want: []string{"https://example.com/a.zip"},
		},
		{
			name: "multiple-lines-deduped",
			text: "https://example.com/a.zip\nsee " + magnet + "\nhttps://EXAMPLE.com/a.zip",
			want: []string{"https://example.com/a.zip", magnet},
		},
		{
			name: "local-torrent-path",
			text: "/tmp/movie.torrent",
			want: []string{"/tmp/movie.torrent"},
		},
		{
			name: "unsupported-scheme",
			text: "ssh://example.com/file\nmailto:a@example.com",
			want: nil,
		},
		{
			name: "plain-text",
			text: "hello world",
			want: nil,
		},
		{
			name: "empty",
			text: "  \n\t ",
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractClipboardURLs(tc.text)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("extractClipboardURLs(%q) = %#v, want %#v", tc.text, got, tc.want)
			}
		})
	}
}

func TestSyncClipboardWatchRegistersAndStops(t *testing.T) {
	oldSettings := GlobalSettings
	t.Cleanup(func() { GlobalSettings = oldSettings })
	oldOn := clipboardOnChanged
	t.Cleanup(func() { clipboardOnChanged = oldOn })

	var registered, stopped atomic.Int32
	clipboardOnChanged = func(fn func()) func() {
		registered.Add(1)
		return func() { stopped.Add(1) }
	}

	m := &MainWindow{}
	GlobalSettings.ClipboardWatch = false
	m.syncClipboardWatch()
	if got := registered.Load(); got != 0 {
		t.Fatalf("disabled setting registered watcher %d times", got)
	}

	GlobalSettings.ClipboardWatch = true
	m.syncClipboardWatch()
	m.syncClipboardWatch()
	if got := registered.Load(); got != 1 {
		t.Fatalf("enabled setting registered watcher %d times, want 1", got)
	}

	m.stopClipboardWatch()
	m.stopClipboardWatch()
	if got := stopped.Load(); got != 1 {
		t.Fatalf("stop called %d times, want 1", got)
	}

	m.syncClipboardWatch()
	if got := registered.Load(); got != 2 {
		t.Fatalf("re-enable registered watcher %d times, want 2", got)
	}
	m.Close()
	if got := stopped.Load(); got != 2 {
		t.Fatalf("Close stopped watcher %d times, want 2", got)
	}
}

func TestOnClipboardChangedOpensAddTaskDialog(t *testing.T) {
	oldSettings := GlobalSettings
	t.Cleanup(func() { GlobalSettings = oldSettings })
	GlobalSettings.ClipboardWatch = true
	selfClipboardWrite.mu.Lock()
	selfClipboardWrite.text = ""
	selfClipboardWrite.mu.Unlock()

	oldRead := readClipboardText
	t.Cleanup(func() { readClipboardText = oldRead })
	oldOpen := clipboardOpenAddTask
	t.Cleanup(func() { clipboardOpenAddTask = oldOpen })

	clipboardText := ""
	readClipboardText = func() string { return clipboardText }
	opened := make(chan []string, 4)
	clipboardOpenAddTask = func(_ *mygo.Window, _ rpc.Client, urls []string) {
		opened <- append([]string(nil), urls...)
	}

	m := &MainWindow{svc: nopClient{}}
	clipboardText = "check https://example.com/a.zip"
	m.onClipboardChanged()
	select {
	case got := <-opened:
		if !reflect.DeepEqual(got, []string{"https://example.com/a.zip"}) {
			t.Fatalf("opened urls = %v", got)
		}
	default:
		t.Fatal("clipboard link did not open add task dialog")
	}

	// 同一文本重复回调不重复弹窗。
	m.onClipboardChanged()
	select {
	case got := <-opened:
		t.Fatalf("duplicate clipboard event opened %v", got)
	default:
	}

	// 非下载文本不弹窗，但可让后续同一链接重新触发。
	clipboardText = "just text"
	m.onClipboardChanged()
	clipboardText = "https://example.com/a.zip"
	m.onClipboardChanged()
	select {
	case got := <-opened:
		if !reflect.DeepEqual(got, []string{"https://example.com/a.zip"}) {
			t.Fatalf("re-copied urls = %v", got)
		}
	default:
		t.Fatal("re-copied link did not open add task dialog")
	}
}

func TestClipboardWatchIgnoresSelfCopiedLink(t *testing.T) {
	oldSettings := GlobalSettings
	t.Cleanup(func() { GlobalSettings = oldSettings })
	GlobalSettings.ClipboardWatch = true
	selfClipboardWrite.mu.Lock()
	selfClipboardWrite.text = ""
	selfClipboardWrite.mu.Unlock()

	oldRead := readClipboardText
	t.Cleanup(func() { readClipboardText = oldRead })
	oldOpen := clipboardOpenAddTask
	t.Cleanup(func() { clipboardOpenAddTask = oldOpen })

	link := "https://example.com/self.zip"
	clipboardText := link
	readClipboardText = func() string { return clipboardText }
	opened := make(chan []string, 2)
	clipboardOpenAddTask = func(_ *mygo.Window, _ rpc.Client, urls []string) {
		opened <- urls
	}

	m := &MainWindow{svc: nopClient{}}
	rememberSelfClipboardWrite(link)
	m.onClipboardChanged()
	// 同一次写入被系统合并成两次回调时也不应触发。
	m.onClipboardChanged()
	select {
	case got := <-opened:
		t.Fatalf("self-copied link opened dialog: %v", got)
	default:
	}

	// 用户之后从外部重新复制同一链接仍会触发。
	clipboardText = "other"
	m.onClipboardChanged()
	clipboardText = link
	m.onClipboardChanged()
	select {
	case got := <-opened:
		if !reflect.DeepEqual(got, []string{link}) {
			t.Fatalf("external re-copy opened %v", got)
		}
	default:
		t.Fatal("external re-copy did not open dialog")
	}
}

func TestSettingsGeneralPaneShowsClipboardWatch(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp"})
	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil, nil) }, 1000, 1600)
	tt.Frame()
	if !tt.HasText(locales.SettingsLabelClipboardWatch()) {
		t.Errorf("general pane is missing %q", locales.SettingsLabelClipboardWatch())
	}
	if !tt.HasText(locales.SettingsClipboardWatchDesc()) {
		t.Errorf("general pane is missing clipboard watch description %q", locales.SettingsClipboardWatchDesc())
	}
}
