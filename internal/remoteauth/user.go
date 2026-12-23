// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remoteauth

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

// argon2id 参数（OWASP 推荐下限附近，兼顾登录延迟）。编码格式与常见
// 实现一致：$argon2id$v=19$m=<mem>,t=<time>,p=<threads>$<salt b64>$<hash b64>
const (
	argonTime    = 2
	argonMemory  = 64 * 1024 // KiB = 64 MiB
	argonThreads = 1
	argonKeyLen  = 32
	argonSaltLen = 16
)

// HashPassword 用 argon2id 生成密码哈希（含随机盐）。
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth rand salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

// VerifyPassword 校验密码与编码后的 argon2id 哈希是否匹配。常数时间比较；
// 哈希格式非法时返回 false 而不是 panic。
func VerifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	// 形如 ["", "argon2id", "v=19", "m=..,t=..,p=..", "salt", "hash"]
	if len(parts) != 6 || parts[1] != "argon2id" || !strings.HasPrefix(parts[2], "v=") {
		return false
	}
	var memory, timeCost uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &timeCost, &threads); err != nil {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, timeCost, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// newID 生成一个随机的 16 字节用户 ID（hex 字符串）。
func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ConfigureBuiltinUser 创建或更新唯一的内置用户（设置页单用户配置面板）。
//
// 内置用户全库唯一，代表普通使用者并拥有程序的全部功能；重复调用只覆盖
// 用户名与密码，不会产生第二个 builtin 行（DB 层另有唯一索引兜底）。
func (a *DB) ConfigureBuiltinUser(username, password string) (*User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, fmt.Errorf("auth: empty username")
	}
	if password == "" {
		return nil, fmt.Errorf("auth: empty password")
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	existing, err := a.getBuiltinUserLocked()
	if err != nil {
		return nil, err
	}
	if existing != nil {
		// 密码真的变了才撤销旧会话：设置页每次保存都会覆盖式调用本方法，
		// 密码没变时不应把当前用户踢下线。
		passwordChanged := !VerifyPassword(existing.PasswordHash, password)
		if _, err := a.db.Exec(`UPDATE users SET username=?, password_hash=? WHERE id=? AND kind='builtin'`,
			username, hash, existing.ID); err != nil {
			return nil, fmt.Errorf("auth configure builtin: %w", err)
		}
		if passwordChanged {
			if err := a.revokeUserSessionsLocked(existing.ID); err != nil {
				return nil, err
			}
		}
		existing.Username = username
		existing.PasswordHash = hash
		return existing, nil
	}

	id, err := newID()
	if err != nil {
		return nil, err
	}
	if _, err := a.db.Exec(`INSERT INTO users (id, username, kind, password_hash, disabled, created_at)
		VALUES (?, ?, 'builtin', ?, 0, ?)`, id, username, hash, time.Now().UTC()); err != nil {
		return nil, fmt.Errorf("auth configure builtin: %w", err)
	}
	return &User{ID: id, Username: username, PasswordHash: hash, CreatedAt: time.Now().UTC()}, nil
}

// SetBuiltinUsername 只改用户名，保留现有密码哈希与会话。设置页的
// 「覆盖式配置」在密码框留空时走这里——否则每保存一次设置都会把用户踢下线。
func (a *DB) SetBuiltinUsername(username string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		return fmt.Errorf("auth: empty username")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	existing, err := a.getBuiltinUserLocked()
	if err != nil {
		return err
	}
	if existing == nil {
		return fmt.Errorf("auth: 内置用户尚未配置，必须同时设置密码")
	}
	_, err = a.db.Exec(`UPDATE users SET username=? WHERE id=? AND kind='builtin'`, username, existing.ID)
	if err != nil {
		return fmt.Errorf("auth rename builtin: %w", err)
	}
	return nil
}

// GetBuiltinUser 返回唯一的内置用户；尚未配置时返回 (nil, nil)。
func (a *DB) GetBuiltinUser() (*User, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.getBuiltinUserLocked()
}

func (a *DB) getBuiltinUserLocked() (*User, error) {
	return a.queryUser(`SELECT id, username, password_hash, disabled, created_at
		FROM users WHERE kind='builtin' LIMIT 1`)
}

// GetUserByUsername 按用户名查内置用户。
func (a *DB) GetUserByUsername(username string) (*User, error) {
	return a.queryUser(`SELECT id, username, password_hash, disabled, created_at FROM users WHERE username=? AND kind='builtin'`, username)
}

// GetUserByID 按 ID 查内置用户。
func (a *DB) GetUserByID(id string) (*User, error) {
	return a.queryUser(`SELECT id, username, password_hash, disabled, created_at FROM users WHERE id=? AND kind='builtin'`, id)
}

func (a *DB) queryUser(query string, args ...any) (*User, error) {
	var u User
	var disabled int
	err := a.db.QueryRow(query, args...).Scan(&u.ID, &u.Username, &u.PasswordHash, &disabled, &u.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("auth get user: %w", err)
	}
	u.Disabled = disabled != 0
	return &u, nil
}

// SetPassword 更新一个内置用户的密码哈希，并撤销其全部旧会话：改密后
// 用旧密码签发的会话必须立即失效。
func (a *DB) SetPassword(userID, password string) error {
	if password == "" {
		return fmt.Errorf("auth: empty password")
	}
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	_, err = a.db.Exec(`UPDATE users SET password_hash=? WHERE id=? AND kind='builtin'`, hash, userID)
	if err != nil {
		return fmt.Errorf("auth set password: %w", err)
	}
	return a.revokeUserSessionsLocked(userID)
}

// SetDisabled 启用/禁用某用户；禁用时撤销其全部会话（authed 每请求也会
// 复查 Disabled，双保险）。
func (a *DB) SetDisabled(userID string, disabled bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, err := a.db.Exec(`UPDATE users SET disabled=? WHERE id=?`, boolToInt(disabled), userID)
	if err != nil {
		return fmt.Errorf("auth set disabled: %w", err)
	}
	return a.revokeUserSessionsLocked(userID)
}

// DeleteUser 删除用户及其会话、OAuth 绑定与路径（显式级联，避免依赖 SQLite
// 外键开关）。内置用户可删除后由 ConfigureBuiltinUser 重新配置。
func (a *DB) DeleteUser(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	tx, err := a.db.Begin()
	if err != nil {
		return fmt.Errorf("auth delete begin: %w", err)
	}
	defer tx.Rollback()
	for _, stmt := range []string{
		`DELETE FROM sessions WHERE user_id=?`,
		`DELETE FROM oauth_identities WHERE user_id=?`,
		`DELETE FROM user_paths WHERE user_id=?`,
		`DELETE FROM users WHERE id=?`,
	} {
		if _, err := tx.Exec(stmt, id); err != nil {
			return fmt.Errorf("auth delete cascade: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("auth delete commit: %w", err)
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
