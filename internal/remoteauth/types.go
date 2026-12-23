// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package remoteauth 是远程 HTTP 服务监督者持有的独立认证库（auth.sqlite）。
//
// 它只保存唯一内置用户、会话、OAuth 绑定与可访问路径，不含任何下载任务
// 数据——业务请求在进程内直接交给主引擎 appservice，与本地桌面用户共用
// 主 lgdm.sqlite。库中只有一个内置用户，OAuth 只绑定该用户，不创建任何账号。
package remoteauth

import "time"

// User 是唯一的内置认证用户。内置用户供普通使用者登录，拥有程序的全部
// 功能，不做角色或方法级限制。
type User struct {
	ID           string
	Username     string
	PasswordHash string
	Disabled     bool
	CreatedAt    time.Time
}

// Identity 是一条 OAuth 身份绑定：(provider, subject) → 用户。
type Identity struct {
	Provider string
	Subject  string
	UserID   string
}

// 会话策略：token 随机 32 字节；库中只存 SHA-256 哈希。
// 采用滑动窗口：剩余寿命不足 SessionSliding 时自动续到 SessionTTL；持续
// 活跃可以一直续期（不是固定绝对过期），长时间不访问则按 TTL 自然过期。
const (
	SessionTTL     = 12 * time.Hour
	SessionSliding = 30 * time.Minute
)

// 登录失败限速：双维度（ip|username 与 仅 ip），任一维度在 window 内失败
// 超过阈值即临时封禁。IP 维度阈值更高，用于挡住「轮换用户名」绕过。
const (
	loginWindow        = 5 * time.Minute
	loginMaxFailures   = 8
	loginBanDuration   = 15 * time.Minute
	loginIPMaxFailures = 40
	loginIPBanDuration = 15 * time.Minute
	pruneInterval      = time.Minute
)
