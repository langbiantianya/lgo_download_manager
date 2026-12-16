// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package protocol

import (
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"testing"
	"time"
)

func TestFTPStatusClassification(t *testing.T) {
	cases := []struct {
		code       int
		kind       string
		retryable  bool
		isTerminal bool
	}{
		{550, "not_found", false, true},
		{553, "permission", false, true},
		{530, "authentication", false, true},
		{421, "server_error", true, false},
		{425, "server_error", true, false},
		{450, "server_error", true, false},
		{451, "server_error", true, false},
		{426, "connection_interrupted", true, false},
		{500, "unknown", false, true},
		{502, "unknown", false, true},
	}
	for _, tc := range cases {
		err := fmt.Errorf("ftp RETR: %w", NewFTPStatusError(tc.code, "msg", nil))
		info := ClassifyError(err)
		if info.Kind != tc.kind || info.Retryable != tc.retryable {
			t.Errorf("code %d: ClassifyError = %+v, want kind=%s retryable=%v",
				tc.code, info, tc.kind, tc.retryable)
		}
		if got := IsTerminal(err); got != tc.isTerminal {
			t.Errorf("code %d: IsTerminal = %v, want %v", tc.code, got, tc.isTerminal)
		}
		if got := FTPStatus(err); got != tc.code {
			t.Errorf("FTPStatus = %d, want %d", got, tc.code)
		}
		if got := HTTPStatus(err); got != -1 {
			t.Errorf("FTP 错误不应被误判为 HTTP 状态: HTTPStatus=%d", got)
		}
	}
}

func TestFTPReplyErrorWrapsTextprotoAndPreservesCause(t *testing.T) {
	err := fmt.Errorf("ftp RETR: %w",
		ftpReplyError("ftp RETR", &textproto.Error{Code: 550, Msg: "No such file"}))
	if got := FTPStatus(err); got != 550 {
		t.Fatalf("FTPStatus = %d, want 550", got)
	}
	if got := ClassifyError(err).Kind; got != "not_found" {
		t.Fatalf("ClassifyError = %q, want not_found", got)
	}
	if !IsTerminal(err) {
		t.Fatal("550 应为终态")
	}

	cause := &net.OpError{Op: "read", Err: net.ErrClosed}
	nonStatus := ftpReplyError("ftp chunk read", cause)
	if FTPStatus(nonStatus) != -1 {
		t.Fatal("非应答码错误不应产生 FTPStatusError")
	}
	if !errors.Is(nonStatus, net.ErrClosed) {
		t.Fatalf("非应答码错误应保留底层错误链: %v", nonStatus)
	}
}

type stubTimeGetter struct {
	t   time.Time
	err error
}

func (s stubTimeGetter) GetTime(string) (time.Time, error) { return s.t, s.err }

func TestFTPVerifyMDTMDetectsSourceChange(t *testing.T) {
	probed := time.Date(2026, 10, 29, 4, 0, 0, 0, time.UTC)
	d := &ftpDriver{path: "a.bin", lastModified: probed.Format(time.RFC3339Nano)}

	if err := d.verifyMDTM(stubTimeGetter{t: probed}); err != nil {
		t.Fatalf("MDTM 一致时不应报错: %v", err)
	}
	// MDTM 查询失败（服务器未实现）不阻断下载，保持旧行为兼容。
	if err := d.verifyMDTM(stubTimeGetter{err: errors.New("unsupported")}); err != nil {
		t.Fatalf("MDTM 不可用时应放行: %v", err)
	}

	changed := probed.Add(time.Minute)
	err := d.verifyMDTM(stubTimeGetter{t: changed})
	if err == nil {
		t.Fatal("MDTM 变化应返回错误")
	}
	if !errors.Is(err, ErrRangeUnavailable) || !errors.Is(err, ErrSourceChanged) {
		t.Fatalf("MDTM 变化错误应同时包裹 Range 不可用与源变化: %v", err)
	}
	if got := ClassifyError(err).Kind; got != "source_changed" {
		t.Fatalf("ClassifyError = %q, want source_changed", got)
	}
	if !IsTerminal(err) {
		t.Fatal("源变化应终止当前 Range 路径，由上层回退整文件重下")
	}

	// 探测阶段没有拿到 MDTM 时不做校验。
	noMDTM := &ftpDriver{path: "a.bin"}
	if err := noMDTM.verifyMDTM(stubTimeGetter{t: changed}); err != nil {
		t.Fatalf("无 MDTM 基准时不应校验: %v", err)
	}
}
