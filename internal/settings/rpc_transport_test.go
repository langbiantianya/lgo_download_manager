// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package settings

import "testing"

func TestNormalizeRPCTransport(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "grpc"},       // 未设置：与引入可选协议之前的默认一致
		{"grpc", "grpc"},   //
		{"http", "http"},   //
		{" http ", "http"}, // 带空白也认
		{"auto", "grpc"},   // auto 是服务端模式，不能当首选协议
		{"h2", "grpc"},     // 无法识别的一律落到默认
		{"HTTP", "grpc"},   // 大小写不做宽容匹配，避免出现两种写法
	}
	for _, c := range cases {
		if got := NormalizeRPCTransport(c.in); got != c.want {
			t.Fatalf("NormalizeRPCTransport(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}
