// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

func TestSplitPresetHeaders(t *testing.T) {
	raw := "User-Agent: Mozilla/5.0\r\n" +
		"cookie: sid=abc; theme=dark\r\n" +
		"\n" +
		"Referer: https://example.com/page?a=1:2\n" +
		"Accept: text/html, application/xhtml+xml\n" +
		"X-Trace: one:two\n" +
		"User-Agent: duplicate-ignored\n"

	rest, ua, cookies, referer := splitPresetHeaders(raw)
	if ua != "Mozilla/5.0" {
		t.Errorf("ua = %q, want %q", ua, "Mozilla/5.0")
	}
	if cookies != "sid=abc; theme=dark" {
		t.Errorf("cookies = %q", cookies)
	}
	if referer != "https://example.com/page?a=1:2" {
		t.Errorf("referer = %q", referer)
	}
	const wantRest = "Accept: text/html, application/xhtml+xml\nX-Trace: one:two"
	if rest != wantRest {
		t.Errorf("rest = %q, want %q", rest, wantRest)
	}
}

func TestAddTaskDialog_PresetHeadersPrefilledAndEditable(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
		UserAgent:      "GlobalUA/1.0",
		Cookies:        "global=1",
	})

	preset := addTaskPreset{
		URL: "https://example.com/pkg.tar.gz",
		Headers: "User-Agent: ExtUA/1.0\n" +
			"Cookie: sid=abc\n" +
			"Referer: https://example.com/page\n" +
			"Accept: application/octet-stream\n" +
			"Accept-Language: zh-CN,zh;q=0.9\n",
	}
	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, preset)

	if got := f.userAgent.Peek(); got != "ExtUA/1.0" {
		t.Fatalf("预填 UserAgent = %q, want %q", got, "ExtUA/1.0")
	}
	if got := f.cookies.Peek(); got != "sid=abc" {
		t.Fatalf("预填 Cookies = %q, want %q", got, "sid=abc")
	}
	if got := f.referer.Peek(); got != "https://example.com/page" {
		t.Fatalf("预填 Referer = %q", got)
	}
	const wantHeaders = "Accept: application/octet-stream\nAccept-Language: zh-CN,zh;q=0.9"
	if got := f.headers.Peek(); got != wantHeaders {
		t.Fatalf("预填 Headers = %q, want %q", got, wantHeaders)
	}

	f.userAgent.Set("EditedUA/2.0")
	f.cookies.Set("sid=edited")
	f.referer.Set("https://example.com/other")
	f.headers.Set("Accept: */*\nX-Extra: yes")

	tt := ui.NewTester(f.view, 640, 720)
	if err := tt.Click(locales.AddTaskStart()); err != nil {
		t.Fatalf("click start: %v", err)
	}
	adds, _ := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask 调用 %d 次, want 1", len(adds))
	}
	auth := adds[0].Auth
	if auth.UserAgent != "EditedUA/2.0" || auth.Cookies != "sid=edited" ||
		auth.Referer != "https://example.com/other" || auth.Headers != "Accept: */*\nX-Extra: yes" {
		t.Fatalf("提交 Auth 未采用编辑后的值: %+v", auth)
	}
	if GlobalSettings.UserAgent != "GlobalUA/1.0" || GlobalSettings.Cookies != "global=1" {
		t.Errorf("GlobalSettings 被污染: UA=%q Cookies=%q", GlobalSettings.UserAgent, GlobalSettings.Cookies)
	}
}

func TestAddTaskDialog_PresetExplicitUAOverridesHeaderLine(t *testing.T) {
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: t.TempDir(),
		UserAgent:      "GlobalUA/1.0",
	})
	f := newAddTaskTestForm(t, &addTaskTestSvc{}, addTaskPreset{
		URL:     "https://example.com/a.bin",
		UA:      "ParamUA/1.0",
		Cookies: "param=1",
		Headers: "User-Agent: HeaderUA/1.0\nCookie: header=1\nAccept: */*",
	})
	if got := f.userAgent.Peek(); got != "ParamUA/1.0" {
		t.Errorf("UserAgent = %q, want ParamUA/1.0", got)
	}
	if got := f.cookies.Peek(); got != "param=1" {
		t.Errorf("Cookies = %q, want param=1", got)
	}
	if got := f.headers.Peek(); got != "Accept: */*" {
		t.Errorf("Headers = %q, want Accept: */*", got)
	}
	if filepath.Base(f.savePath.Peek()) != "a.bin" {
		t.Errorf("save path = %q", f.savePath.Peek())
	}
}
