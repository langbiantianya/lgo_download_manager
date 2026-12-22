// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"crypto/tls"
	"errors"
	"strings"
)

// loadServerTLS 按证书/私钥路径构造 TLS 配置：
//   - 两者都为空 → 不启用 TLS（nil，明文 HTTP）；
//   - 只填一个 → 报错，避免误以为已启用 TLS 却明文监听；
//   - 都填写时立即加载校验，证书不存在/不匹配在绑定端口前暴露。
func loadServerTLS(certFile, keyFile string) (*tls.Config, error) {
	certFile = strings.TrimSpace(certFile)
	keyFile = strings.TrimSpace(keyFile)
	if certFile == "" && keyFile == "" {
		return nil, nil
	}
	if certFile == "" || keyFile == "" {
		return nil, errors.New("remotehttp: TLS 需要同时配置证书与私钥文件")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, errors.New("remotehttp: 加载 TLS 证书/私钥失败: " + err.Error())
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	}, nil
}
