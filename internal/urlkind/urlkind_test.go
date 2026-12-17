// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package urlkind

import (
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDetectKind(t *testing.T) {
	cases := []struct {
		raw  string
		hint ProtocolKind
		want ProtocolKind
		ok   bool
	}{
		{raw: "http://x/a.zip", want: ProtoHTTP, ok: true},
		{raw: "https://x/a.zip", want: ProtoHTTPS, ok: true},
		{raw: "ftp://x/a.zip", want: ProtoFTP, ok: true},
		{raw: "webdav://x/a", want: ProtoWebDAV, ok: true},
		{raw: "dav://x/a", want: ProtoWebDAV, ok: true},
		{raw: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", want: ProtoBT, ok: true},
		{raw: "http://x/a.torrent", want: ProtoBT, ok: true},
		{raw: "http://x/a.torrent?token=1", want: ProtoBT, ok: true},
		{raw: "http://x/a", hint: ProtoHTTP, want: ProtoHTTP, ok: true},
		{raw: "gopher://x/a", ok: false},
	}
	for _, c := range cases {
		got, err := DetectKind(c.raw, c.hint)
		if c.ok {
			if err != nil {
				t.Fatalf("DetectKind(%q,%q) 报错: %v", c.raw, c.hint, err)
			}
			if got != c.want {
				t.Fatalf("DetectKind(%q,%q) = %q, want %q", c.raw, c.hint, got, c.want)
			}
		} else if err == nil {
			t.Fatalf("DetectKind(%q,%q) 应当报错", c.raw, c.hint)
		}
	}
}

func TestIsBitTorrent(t *testing.T) {
	if !IsBitTorrent("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567") {
		t.Fatal("磁力链接应识别为 BT")
	}
	if !IsBitTorrent("/tmp/a.torrent") {
		t.Fatal(".torrent 应识别为 BT")
	}
	if IsBitTorrent("http://x/a.zip") {
		t.Fatal("普通 URL 不应识别为 BT")
	}
}

func TestResolveURL(t *testing.T) {
	if got := ResolveURL("webdav://h/p", ProtoWebDAV); got != "https://h/p" {
		t.Fatalf("ResolveURL webdav = %q", got)
	}
	if got := ResolveURL("dav://h/p", ProtoWebDAV); got != "http://h/p" {
		t.Fatalf("ResolveURL dav = %q", got)
	}
	if got := ResolveURL("https://h/p", ProtoHTTPS); got != "https://h/p" {
		t.Fatalf("ResolveURL https = %q", got)
	}
}

// TestBittorrentDefaultDir 校验默认任务目录名的推导:磁力链接优先用 dn,
// 没有 dn 用 infohash 前缀,种子文件用去掉后缀的文件名。
//
// 这组用例原先住在 internal/scheduler（那��有同名的薄封装）。实现迁到
// urlkind 后薄封装被删,用例一并搬过来——覆盖不能跟着封装一起消失。
func TestBittorrentDefaultDir(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Ubuntu%2024.04", "Ubuntu 24.04"},
		{"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", "magnet-0123456789abcdef"},
		{"magnet:?xt=urn:btmh:1220caf1e1c30e81cb361b9ee167c4aa64228a7fa4fa914f7d0483e0c8cc8b0bb1e1", "magnet-1220caf1e1c30e81"},
		{"magnet:?xs=urn:btih:zzz", "magnet"},
		{"https://example.com/files/debian-13.iso.torrent", "debian-13.iso"},
		{"/home/user/incoming/ubuntu.torrent", "ubuntu"},
		{"https://example.com/files/debian.iso.torrent?token=abc", "debian.iso"},
		{"file:///home/user/incoming/My%20Seed.torrent", "My Seed"},
		{"/tmp/a?b#c.torrent", "a_b#c"},
		{`C:\downloads\WinSeed.torrent`, "WinSeed"},
		{"https://example.com/a.zip", ""},
	}
	for _, c := range cases {
		if got := BittorrentDefaultDir(c.url); got != c.want {
			t.Errorf("BittorrentDefaultDir(%q) = %q, want %q", c.url, got, c.want)
		}
	}
}

// TestSafeDirNameTruncatesOnRuneBoundary 守住「截断后仍是合法 UTF-8」。
//
// SafeDirName 按**字节**上限 80 截断名字。按字节切会切在多字节字符中间，
// 产出非法 UTF-8——中文种子名/文件名是常见输入，这条路径必须真的走到。
func TestSafeDirNameTruncatesOnRuneBoundary(t *testing.T) {
	// 40 个汉字 = 120 字节，必然超过 80 字节上限。
	name := strings.Repeat("测试种子名称", 8)

	got := SafeDirName(name, "fallback")

	if !utf8.ValidString(got) {
		t.Fatalf("截断结果不是合法 UTF-8: %q", got)
	}
	if len(got) > 80 {
		t.Fatalf("截断结果 %d 字节，超过上限 80", len(got))
	}
	if got == "fallback" {
		t.Fatal("不该退化成 fallback")
	}
	// 结果必须仍是完整的中文，不能出现半个字。
	if !strings.HasPrefix(got, "测试") {
		t.Fatalf("截断结果开头不对: %q", got)
	}
	for _, r := range got {
		if r == '�' {
			t.Fatalf("结果里有替换字符 U+FFFD，说明截断了多字节字符: %q", got)
		}
	}
}

// TestSafeDirNameKeepsShortNamesUnchanged 守住「不超长就不动」——截断逻辑
// 不能误伤正常长度的名字。
func TestSafeDirNameKeepsShortNamesUnchanged(t *testing.T) {
	if got := SafeDirName("My Movie", "fb"); got != "My Movie" {
		t.Fatalf("短名字被改动: %q", got)
	}
	if got := SafeDirName("  ", "fb"); got != "fb" {
		t.Fatalf("空白名应返回 fallback, got %q", got)
	}
	if got := SafeDirName("a/b:c", "fb"); got != "a_b_c" {
		t.Fatalf("非法字符未被替换: %q", got)
	}
}

func TestLocalPath(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{raw: "/tmp/ubuntu.torrent", want: "/tmp/ubuntu.torrent", ok: true},
		{raw: "relative/seed.torrent", want: "relative/seed.torrent", ok: true},
		{raw: "a?b#c.torrent", want: "a?b#c.torrent", ok: true},
		{raw: "/tmp/100% legit.torrent", want: "/tmp/100% legit.torrent", ok: true},
		{raw: "foo:bar.torrent", want: "foo:bar.torrent", ok: true},
		{raw: `C:\downloads\seed.torrent`, want: `C:\downloads\seed.torrent`, ok: true},
		{raw: "https://example.com/a.torrent", ok: false},
		{raw: "magnet:?xt=urn:btih:abc", ok: false},
		{raw: "ftp://example.com/a.torrent", ok: false},
		{raw: "file:///tmp/bad%ZZ.torrent", ok: false},
		{raw: "", ok: false},
	}
	if runtime.GOOS != "windows" {
		cases = append(cases,
			struct {
				raw  string
				want string
				ok   bool
			}{raw: "file:///tmp/My%20Seed.torrent", want: "/tmp/My Seed.torrent", ok: true},
			struct {
				raw  string
				want string
				ok   bool
			}{raw: "file://localhost/tmp/seed.torrent", want: "/tmp/seed.torrent", ok: true},
			struct {
				raw  string
				want string
				ok   bool
			}{raw: "file://server/share/seed.torrent", want: "//server/share/seed.torrent", ok: true},
		)
	} else {
		cases = append(cases,
			struct {
				raw  string
				want string
				ok   bool
			}{raw: "file:///C:/downloads/My%20Seed.torrent", want: `C:\downloads\My Seed.torrent`, ok: true},
			struct {
				raw  string
				want string
				ok   bool
			}{raw: "file://localhost/C:/downloads/seed.torrent", want: `C:\downloads\seed.torrent`, ok: true},
			struct {
				raw  string
				want string
				ok   bool
			}{raw: `\\server\share\seed.torrent`, want: `\\server\share\seed.torrent`, ok: true},
		)
	}
	for _, c := range cases {
		got, ok := LocalPath(c.raw)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("LocalPath(%q) = (%q, %v), want (%q, %v)", c.raw, got, ok, c.want, c.ok)
		}
	}
}

func TestTorrentNameFromPathKeepsLocalSpecialChars(t *testing.T) {
	cases := map[string]string{
		"/tmp/a?b#c.torrent":                         "a?b#c",
		"file:///tmp/My%20Seed.torrent":              "My Seed",
		"file:///tmp/Decoded%23Hash.torrent":         "Decoded#Hash",
		"https://example.com/a.torrent?token=1#frag": "a",
	}
	for raw, want := range cases {
		if got := TorrentNameFromPath(raw); got != want {
			t.Errorf("TorrentNameFromPath(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestLooksLikeTorrentName(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"https://example.com/a.torrent", true},
		{"https://example.com/a.TORRENT?token=1#frag", true},
		{"/tmp/ubuntu.torrent", true},
		{"/tmp/a?b#c.torrent", true},
		{"file:///tmp/My%20Seed.torrent", true},
		{`C:\downloads\seed.TORRENT`, true},
		{"https://example.com/a.torrent/download", false},
		{"https://example.com/a.zip", false},
		{"", false},
	}
	for _, c := range cases {
		if got := LooksLikeTorrentName(c.name); got != c.want {
			t.Errorf("LooksLikeTorrentName(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestIsTorrentContentType(t *testing.T) {
	cases := []struct {
		value string
		want  bool
	}{
		{"application/x-bittorrent", true},
		{"Application/X-BitTorrent; charset=binary", true},
		{"application/bittorrent", true},
		{"application/octet-stream", false},
		{"text/html", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsTorrentContentType(c.value); got != c.want {
			t.Errorf("IsTorrentContentType(%q) = %v, want %v", c.value, got, c.want)
		}
	}
}
