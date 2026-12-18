// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package protocol

import (
	"net/http"
	"testing"
)

// TestDecorateAppliesCustomHeaders 验证扩展透传的自定义请求头会附加到请求，
// 且逐跳头/范围头被过滤、显式字段优先于同名头。
func TestDecorateAppliesCustomHeaders(t *testing.T) {
	auth := AuthOptions{
		UserAgent: "explicit-ua",
		Cookies:   "session=explicit",
		Referer:   "https://explicit.example/",
		Headers: "X-Token: secret\r\n" +
			"Referer: https://header.example/\r\n" +
			"User-Agent: header-ua\r\n" +
			"Cookie: header=cookie\r\n" +
			"Range: bytes=0-1\r\n" +
			"Host: evil.example\r\n" +
			"X-Empty: \r\n" +
			"X-Multi: a\r\n" +
			"X-Multi: b\r\n" +
			"Bad Header: nope\r\n" +
			"MalformedLineWithoutColon\r\n" +
			"X-Time: 12:30:45\r\n",
	}
	d := &httpBase{auth: auth}
	req, err := http.NewRequest(http.MethodGet, "https://example.com/file.bin", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=10-20")
	d.decorate(req)

	if got := req.Header.Get("X-Token"); got != "secret" {
		t.Errorf("X-Token = %q, want secret", got)
	}
	if got := req.Header.Get("X-Time"); got != "12:30:45" {
		t.Errorf("含冒号的值被截断: %q", got)
	}
	if got := req.Header.Values("X-Multi"); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("X-Multi = %v, want [a b]", got)
	}
	if got := req.Header.Get("User-Agent"); got != "explicit-ua" {
		t.Errorf("User-Agent = %q, want explicit-ua（显式字段应覆盖同名头）", got)
	}
	if got := req.Header.Get("Cookie"); got != "session=explicit" {
		t.Errorf("Cookie = %q, want session=explicit", got)
	}
	if got := req.Header.Get("Referer"); got != "https://explicit.example/" {
		t.Errorf("Referer = %q, want explicit", got)
	}
	if got := req.Header.Get("Accept-Encoding"); got != "identity" {
		t.Errorf("Accept-Encoding = %q, want identity", got)
	}
	if got := req.Header.Get("Range"); got != "bytes=10-20" {
		t.Errorf("Range = %q, 不应被自定义头覆盖", got)
	}
	if got := req.Header.Get("Host"); got != "" {
		t.Errorf("Host 不应被自定义头写入: %q", got)
	}
	if got := req.Header.Get("Bad Header"); got != "" {
		t.Errorf("非法头名应被忽略: %q", got)
	}
}
