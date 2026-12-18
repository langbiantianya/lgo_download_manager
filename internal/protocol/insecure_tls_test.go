// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package protocol

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPDriverInsecureSkipVerify(t *testing.T) {
	oldTLS := tlsClientConfig
	tlsClientConfig = nil
	t.Cleanup(func() { tlsClientConfig = oldTLS })

	payload := []byte("hello-tls")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "a.bin", time.Time{}, bytes.NewReader(payload))
	}))
	defer srv.Close()

	// 默认校验证书：自签证书必须探测失败。
	strict, err := newHTTPDriver(srv.URL, AuthOptions{ProxyMode: ProxyModeDisabled})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := strict.Probe(context.Background()); err == nil {
		strict.Close()
		t.Fatal("默认应拒绝自签证书")
	}
	strict.Close()

	// 显式跳过校验后探测成功，且读取的是同一份字节。
	insecure, err := newHTTPDriver(srv.URL, AuthOptions{
		ProxyMode:          ProxyModeDisabled,
		InsecureSkipVerify: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer insecure.Close()
	caps, err := insecure.Probe(context.Background())
	if err != nil {
		t.Fatalf("跳过证书校验后应探测成功: %v", err)
	}
	if caps.TotalSize != int64(len(payload)) {
		t.Fatalf("TotalSize = %d, want %d", caps.TotalSize, len(payload))
	}
}
