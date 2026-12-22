// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package remoteauth 是远程 HTTP 服务监督者持有的独立认证库（auth.sqlite）。
//
// 它只保存用户、会话、OAuth 绑定与可访问路径，不含任何下载任务数据——
// 任务数据由每个登录用户各自的 worker 进程持有（数据隔离）。
//
// 用户分两类：builtin（**全库唯一**，由设置页配置用户名与 argon2id 密码，
// 代表普通使用者）与 system（系统账号，由 CLI --remote-system-auth 门控，
// 只有绑定记录、无密码）。OAuth 绑定指向已有用户，**不自动创建任何账号**。
package remoteauth

import "time"

// UserKind 是用户来源类型。
type UserKind string

const (
	UserBuiltin UserKind = "builtin"
	UserSystem  UserKind = "system"
)

// User 是一个认证用户。内置用户全库唯一、供普通使用者登录，拥有程序的
// 全部功能，不做角色或方法级限制；系统用户按系统账号绑定，用于降权隔离。
type User struct {
	ID           string
	Username     string
	Kind         UserKind
	PasswordHash string // 仅 builtin 有；system 用户为空
	Disabled     bool
	CreatedAt    time.Time
}

// SystemUserInfo 是系统账号的降权参数（uid/gid/home）。放在契约侧
// remoteauth 包里，便于 sysauth 实现与 remotehttp 监督者共用同一签名。
type SystemUserInfo struct {
	UID     int
	GID     int
	HomeDir string
}

// SystemAuthenticator 是系统用户认证的抽象。Authenticate 用系统账号密码
// 校验；Lookup 只取 uid/gid/home（OAuth 绑定已有账号时用）；AccountUsable
// 只看账号状态（是否存在、是否锁定/过期），不需要密码。三者都不创建
// 系统账号——系统账号只由操作系统管理。
type SystemAuthenticator interface {
	Authenticate(username, password string) (SystemUserInfo, error)
	Lookup(username string) (SystemUserInfo, error)
	// AccountUsable 报告账号当前是否可用于登录；账号不存在时返回错误，
	// 账号被锁定或已过期时返回 (false, nil)。
	AccountUsable(username string) (bool, error)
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
