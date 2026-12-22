// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package sysauth 用纯 Go 校验系统账号（/etc/shadow 的 crypt 哈希）。
//
// 仅在 CLI --remote-system-auth 开启时由监督者构造；未开启时不会读取
// shadow，也不会创建任何系统账号。支持 libxcrypt 常见的
// $y$ (yescrypt) / $6$ (SHA-512) / $5$ (SHA-256) / $1$ (MD5)，覆盖
// Alpine/musl 与 glibc 发行版的默认配置，全程无 cgo。
package sysauth

import (
	"bufio"
	"crypto/subtle"
	"errors"
	"fmt"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/go-encryptions/unixcrypt"
	yescrypt "github.com/openwall/yescrypt-go"

	"lgo_download_manager/internal/remoteauth"
)

// DefaultShadowPath 是 Linux 系统账号哈希库的位置。
const DefaultShadowPath = "/etc/shadow"

// 常见失败原因，供监督者给出可读提示（不把哈希内容写进日志）。
var (
	ErrUserNotFound = errors.New("sysauth: 系统用户不存在")
	ErrLocked       = errors.New("sysauth: 系统账号已锁定或无密码")
	ErrExpired      = errors.New("sysauth: 系统账号已过期")
	ErrUnsupported  = errors.New("sysauth: 不支持的 shadow 哈希格式")
	ErrPrivilege    = errors.New("sysauth: 无法读取 shadow（需要 root 或 shadow 组权限）")
	ErrRootWorker   = errors.New("sysauth: 拒绝以 root 身份运行系统用户 worker")
)

// Authenticator 从 shadow 文件读取哈希并校验口令，从 passwd 取降权参数。
// 它不缓存哈希：管理员改密后立即生效。
type Authenticator struct {
	shadowPath string
	// lookup 仅供测试注入；生产路径走 os/user.Lookup。
	lookup func(string) (remoteauth.SystemUserInfo, error)
}

// New 构造认证器并立即检查 shadow 是否可读。权限不足要明确报错，
// 不能静默退化成「系统认证不可用但服务照常起来」。
func New(path string) (*Authenticator, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultShadowPath
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil, fmt.Errorf("%w: %s: %v", ErrPrivilege, path, err)
		}
		return nil, fmt.Errorf("sysauth: 打开 %s: %w", path, err)
	}
	_ = f.Close()
	return &Authenticator{shadowPath: path}, nil
}

var _ remoteauth.SystemAuthenticator = (*Authenticator)(nil)

// Authenticate 校验系统账号密码，成功返回 uid/gid/home。用户名不存在、
// 账号锁定、账号过期与密码错误都返回错误，由调用方统一转成 401，避免枚举差异。
func (a *Authenticator) Authenticate(username, password string) (remoteauth.SystemUserInfo, error) {
	if a == nil {
		return remoteauth.SystemUserInfo{}, errors.New("sysauth: 认证器未初始化")
	}
	if !validUsername(username) {
		return remoteauth.SystemUserInfo{}, ErrUserNotFound
	}
	entry, err := a.readEntry(username)
	if err != nil {
		return remoteauth.SystemUserInfo{}, err
	}
	if expired, err := entry.expired(); err != nil {
		return remoteauth.SystemUserInfo{}, err
	} else if expired {
		return remoteauth.SystemUserInfo{}, ErrExpired
	}
	ok, err := verifyHash(password, entry.hash)
	if err != nil {
		return remoteauth.SystemUserInfo{}, err
	}
	if !ok {
		return remoteauth.SystemUserInfo{}, errors.New("sysauth: 密码错误")
	}
	return a.Lookup(username)
}

// AccountUsable 报告系统账号当前是否可用于登录：存在、未锁定（有可用密码
// 哈希）、未过期。锁定账号（passwd -l、无密码、服务账号占位哈希）与过期
// 账号都返回 false——它们不该通过任何登录路径拿到会话。
//
// 与 Authenticate 的区别：这里不需要密码，只看账号状态；OAuth 绑定已存在
// 系统账号时用它做准入判断，避免锁定账号被 OAuth 绑定绕过。
func (a *Authenticator) AccountUsable(username string) (bool, error) {
	if a == nil {
		return false, errors.New("sysauth: 认证器未初始化")
	}
	if !validUsername(username) {
		return false, ErrUserNotFound
	}
	entry, err := a.readEntry(username)
	if err != nil {
		if errors.Is(err, ErrLocked) {
			return false, nil
		}
		return false, err
	}
	expired, err := entry.expired()
	if err != nil {
		return false, err
	}
	return !expired, nil
}

// Lookup 只取 uid/gid/home，用于 OAuth 绑定已存在系统账号的场景。
// root 一律拒绝：worker 必须降权到普通用户，不能拿 root 跑下载。
func (a *Authenticator) Lookup(username string) (remoteauth.SystemUserInfo, error) {
	if !validUsername(username) {
		return remoteauth.SystemUserInfo{}, ErrUserNotFound
	}
	if a != nil && a.lookup != nil {
		return a.lookup(username)
	}
	u, err := user.Lookup(username)
	if err != nil {
		return remoteauth.SystemUserInfo{}, fmt.Errorf("%w: %v", ErrUserNotFound, err)
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return remoteauth.SystemUserInfo{}, fmt.Errorf("sysauth: 非法 uid/gid: %s:%s", u.Uid, u.Gid)
	}
	if uid <= 0 || gid <= 0 {
		return remoteauth.SystemUserInfo{}, ErrRootWorker
	}
	return remoteauth.SystemUserInfo{UID: uid, GID: gid, HomeDir: u.HomeDir}, nil
}

// shadowEntry 是 shadow 里一个账号的关键字段。
type shadowEntry struct {
	hash string
	// expires 是账号过期日期（自 1970-01-01 起的天数）；0 表示永不过期。
	expires int64
}

// expired 报告账号是否已过期。shadow 的过期字段格式非法时按不过期处理：
// 宁可放行一个格式异常的账号，也不要因为读不懂就锁死正常用户。
func (e shadowEntry) expired() (bool, error) {
	if e.expires <= 0 {
		return false, nil
	}
	today := time.Now().Unix() / 86400
	return e.expires < today, nil
}

// readEntry 从 shadow 里取对应账号的密码哈希与过期日期。每次都重新读文件，
// 这样管理员改密/锁定/解锁账号后监督者无需重启。
func (a *Authenticator) readEntry(username string) (shadowEntry, error) {
	f, err := os.Open(a.shadowPath)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return shadowEntry{}, fmt.Errorf("%w: %s: %v", ErrPrivilege, a.shadowPath, err)
		}
		return shadowEntry{}, fmt.Errorf("sysauth: 打开 shadow: %w", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Split(sc.Text(), ":")
		if len(fields) < 2 || fields[0] != username {
			continue
		}
		h := strings.TrimSpace(fields[1])
		if h == "" || h == "x" || h == "*" || strings.HasPrefix(h, "!") || strings.HasPrefix(h, "*") {
			return shadowEntry{}, ErrLocked
		}
		entry := shadowEntry{hash: h}
		// shadow 第 8 个字段（索引 7）是账号过期日期；格式非法时留 0。
		if len(fields) > 7 {
			if v, err := strconv.ParseInt(strings.TrimSpace(fields[7]), 10, 64); err == nil {
				entry.expires = v
			}
		}
		return entry, nil
	}
	if err := sc.Err(); err != nil {
		return shadowEntry{}, fmt.Errorf("sysauth: 读取 shadow: %w", err)
	}
	return shadowEntry{}, ErrUserNotFound
}

// verifyHash 按 crypt 前缀分派，比较全程常数时间。
func verifyHash(password, hash string) (bool, error) {
	switch {
	case strings.HasPrefix(hash, "$y$"):
		got, err := yescrypt.Hash([]byte(password), []byte(hash))
		if err != nil {
			return false, fmt.Errorf("%w: %v", ErrUnsupported, err)
		}
		return subtle.ConstantTimeCompare(got, []byte(hash)) == 1, nil
	case strings.HasPrefix(hash, "$6$"), strings.HasPrefix(hash, "$5$"):
		// 限制校验轮数，防止一条人为构造的 shadow 行把登录线程钉死。
		ok, err := unixcrypt.VerifyWithLimits(password, hash, unixcrypt.Limits{MaxRounds: 2_000_000})
		if err != nil {
			return false, fmt.Errorf("%w: %v", ErrUnsupported, err)
		}
		return ok, nil
	case strings.HasPrefix(hash, "$1$"):
		ok, err := unixcrypt.VerifyWithLimits(password, hash, unixcrypt.Limits{})
		if err != nil {
			return false, fmt.Errorf("%w: %v", ErrUnsupported, err)
		}
		return ok, nil
	default:
		return false, ErrUnsupported
	}
}

// validUsername 只接受常见 POSIX 账号名，避免把奇怪的字符串带进
// setuid worker 的目录与 HOME 拼接路径。
func validUsername(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i, r := range name {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '_' || r == '-' || r == '.' && i > 0
		if !ok {
			return false
		}
	}
	return true
}
