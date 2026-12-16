// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件把 FTP 应答码翻译成与 HTTP 对齐的错误语义，让引擎的重试预算、
// 熔断器与终态判定对 FTP 任务同样生效。
package protocol

import (
	"errors"
	"fmt"
	"net/textproto"
	"strconv"
)

// FTP 应答码中与重试/终态判定相关的子集（RFC 959）：
//   - 421 服务不可用即将断开、425 无法打开数据连接、450/451 临时文件
//     不可用：可重试并触发源级冷却；
//   - 426 数据连接关闭、传输中断：连接中断，可重试；
//   - 530 未登录：认证失败，终态；
//   - 550 文件不可用（不存在/无权限）、553 文件名不允许：终态；
//   - 其余 5xx：永久错误，终态。
const (
	ftpCodeServiceUnavailable   = 421
	ftpCodeCantOpenDataConn     = 425
	ftpCodeTransferInterrupted  = 426
	ftpCodeTransientFileUnavail = 450
	ftpCodeActionAbortedTemp    = 451
	ftpCodeNotLoggedIn          = 530
	ftpCodeFileUnavailable      = 550
	ftpCodeFileNameNotAllowed   = 553
)

// FTPStatusError 是 FTP 控制连接返回的应答码错误。它独立于
// StatusError（HTTP 语义），避免把 FTP 的 4xx/5xx 误当成 HTTP 状态。
type FTPStatusError struct {
	Code int
	Msg  string
	Op   string // 触发该应答的操作（如 "RETR"），用于诊断
	Err  error  // 底层错误（通常是 *textproto.Error）
}

func (e *FTPStatusError) Error() string {
	// 刻意不用 "status NNN" 字样：HTTPStatus 的字符串兜底会把它误判成
	// HTTP 状态码。
	prefix := "protocol: ftp code " + strconv.Itoa(e.Code)
	if e.Op != "" {
		prefix = e.Op + ": " + prefix
	}
	if e.Msg != "" {
		return prefix + ": " + e.Msg
	}
	if e.Err != nil {
		return prefix + ": " + e.Err.Error()
	}
	return prefix
}

func (e *FTPStatusError) Unwrap() error { return e.Err }

// NewFTPStatusError 构造一个 FTP 应答码错误。
func NewFTPStatusError(code int, msg string, cause error) error {
	return &FTPStatusError{Code: code, Msg: msg, Err: cause}
}

// ftpReplyError 把 *textproto.Error 转成 FTPStatusError；非应答码错误
// 保持原样包装（保留 errors.Is/As 链，如 net.Error、os 错误）。
func ftpReplyError(op string, err error) error {
	if err == nil {
		return nil
	}
	var te *textproto.Error
	if errors.As(err, &te) {
		return &FTPStatusError{Code: te.Code, Msg: te.Msg, Op: op, Err: err}
	}
	return fmt.Errorf("%s: %w", op, err)
}

// FTPStatus 返回错误链中第一个 FTPStatusError 的应答码；不存在返回 -1。
func FTPStatus(err error) int {
	if err == nil {
		return -1
	}
	var fe *FTPStatusError
	if errors.As(err, &fe) {
		return fe.Code
	}
	return -1
}

// ftpRetryable 报告该 FTP 应答码是否属于临时性故障（可重试）。
func ftpRetryable(code int) bool {
	switch code {
	case ftpCodeServiceUnavailable, ftpCodeCantOpenDataConn,
		ftpCodeTransferInterrupted, ftpCodeTransientFileUnavail,
		ftpCodeActionAbortedTemp:
		return true
	}
	return false
}
