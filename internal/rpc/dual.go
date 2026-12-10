// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package rpc

import (
	"context"
	"net"

	"lgo_download_manager/internal/rpc/grpcx"
	"lgo_download_manager/internal/rpc/httpx"
	"lgo_download_manager/internal/rpc/mux"
)

// serveDual 在同一个监听器上同时服务 gRPC 与 net/http。
//
// 两侧共用一个地址是「运行中切换协议」与「自动兜底」的前提：UI 只要换一
// 条连接就能改用另一种协议，不需要业务进程重新监听，也不需要第二个端口与
// 第二份 token。
//
// 生命周期是「一荣俱荣、一损俱损」：任意一侧返回就取消另一侧。留着一侧单跑
// 只会得到半条通道——UI 可能连上它，却拿不到另一侧本该提供的行为。
func serveDual(ctx context.Context, ln net.Listener, token string, h Handler) error {
	grpcLn, httpLn, stop := mux.Split(ln)
	defer stop()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	errs := make(chan error, 2)
	go func() { errs <- grpcx.ServeListener(ctx, grpcLn, token, h) }()
	go func() { errs <- httpx.ServeListener(ctx, httpLn, token, h) }()

	first := <-errs
	cancel()
	second := <-errs

	if first != nil {
		return first
	}
	return second
}
