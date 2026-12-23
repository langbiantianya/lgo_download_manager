// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remoteauth

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"fmt"
	"time"
)

// IssueSession 为用户签发一个新会话，返回明文 token（仅此一次可见）。
// 库中只存 token 的 SHA-256 哈希，泄露数据库也拿不到可用 token。
func (a *DB) IssueSession(userID string) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("auth rand session: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	a.mu.Lock()
	defer a.mu.Unlock()
	_, err := a.db.Exec(`INSERT INTO sessions (token_hash, user_id, expires_at) VALUES (?, ?, ?)`,
		hashToken(token), userID, time.Now().UTC().Add(SessionTTL))
	if err != nil {
		return "", fmt.Errorf("auth issue session: %w", err)
	}
	return token, nil
}

// ResolveSession 校验 token，返回对应用户。过期会话返回 (nil, nil)。
// 剩余寿命不足 SessionSliding 时自动续期到 SessionTTL。
func (a *DB) ResolveSession(token string) (*User, error) {
	h := hashToken(token)
	a.mu.Lock()
	defer a.mu.Unlock()

	var userID string
	var expires time.Time
	err := a.db.QueryRow(`SELECT user_id, expires_at FROM sessions WHERE token_hash=?`, h).Scan(&userID, &expires)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("auth resolve session: %w", err)
	}
	now := time.Now().UTC()
	if !now.Before(expires) {
		_, _ = a.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, h)
		return nil, nil
	}
	if expires.Sub(now) < SessionSliding {
		if _, err := a.db.Exec(`UPDATE sessions SET expires_at=? WHERE token_hash=?`, now.Add(SessionTTL), h); err != nil {
			return nil, fmt.Errorf("auth renew session: %w", err)
		}
	}
	return a.queryUser(`SELECT id, username, password_hash, disabled, created_at FROM users WHERE id=? AND kind='builtin'`, userID)
}

// RevokeSession 登出：删除 token 对应的会话。
func (a *DB) RevokeSession(token string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, err := a.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, hashToken(token))
	if err != nil {
		return fmt.Errorf("auth revoke session: %w", err)
	}
	return nil
}

// RevokeUserSessions 撤销某用户的全部会话（禁用/改密后调用）。
func (a *DB) RevokeUserSessions(userID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.revokeUserSessionsLocked(userID)
}

// revokeUserSessionsLocked 是 RevokeUserSessions 的无锁版本，供已持有 a.mu
// 的用户管理操作（改密/禁用/覆盖配置）调用，避免同一把锁重入死锁。
func (a *DB) revokeUserSessionsLocked(userID string) error {
	_, err := a.db.Exec(`DELETE FROM sessions WHERE user_id=?`, userID)
	if err != nil {
		return fmt.Errorf("auth revoke user sessions: %w", err)
	}
	return nil
}

// hashToken 返回 token 的 SHA-256 哈希（hex）。库中只存哈希，泄露数据库
// 也拿不到可用 token；校验时由 SQL 精确匹配承担查找。
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return fmt.Sprintf("%x", sum)
}
