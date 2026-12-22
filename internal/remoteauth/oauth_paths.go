// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remoteauth

import (
	"database/sql"
	"errors"
	"fmt"
)

// FindIdentityBySubject 按 (provider, subject) 查绑定的用户。未绑定返回 nil。
func (a *DB) FindIdentityBySubject(provider, subject string) (*User, error) {
	var userID string
	err := a.db.QueryRow(`SELECT user_id FROM oauth_identities WHERE provider=? AND subject=?`, provider, subject).Scan(&userID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("auth find identity: %w", err)
	}
	return a.GetUserByID(userID)
}

// BindIdentity 把一条 OAuth 身份绑定到用户（覆盖已有绑定）。
func (a *DB) BindIdentity(provider, subject, userID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, err := a.db.Exec(`INSERT INTO oauth_identities (provider, subject, user_id) VALUES (?, ?, ?)
		ON CONFLICT(provider, subject) DO UPDATE SET user_id=excluded.user_id`, provider, subject, userID)
	if err != nil {
		return fmt.Errorf("auth bind identity: %w", err)
	}
	return nil
}

// DeleteIdentity 解绑一条 OAuth 身份。
func (a *DB) DeleteIdentity(provider, subject string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, err := a.db.Exec(`DELETE FROM oauth_identities WHERE provider=? AND subject=?`, provider, subject)
	if err != nil {
		return fmt.Errorf("auth delete identity: %w", err)
	}
	return nil
}

// ListIdentities 返回全部 OAuth 绑定。
func (a *DB) ListIdentities() ([]Identity, error) {
	rows, err := a.db.Query(`SELECT provider, subject, user_id FROM oauth_identities ORDER BY provider, subject`)
	if err != nil {
		return nil, fmt.Errorf("auth list identities: %w", err)
	}
	defer rows.Close()
	var out []Identity
	for rows.Next() {
		var id Identity
		if err := rows.Scan(&id.Provider, &id.Subject, &id.UserID); err != nil {
			return nil, fmt.Errorf("auth scan identity: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// IdentityForUser 返回某用户在指定 provider 下的绑定；未绑定返回 (nil, nil)。
// OAuth 绑定时用它挡住「一个账号被第二个 subject 抢绑」：同一 provider 下
// 一个账号只允许一个身份，换身份必须先在设置页解绑。
func (a *DB) IdentityForUser(provider, userID string) (*Identity, error) {
	var id Identity
	err := a.db.QueryRow(`SELECT provider, subject, user_id FROM oauth_identities
		WHERE provider=? AND user_id=? LIMIT 1`, provider, userID).Scan(&id.Provider, &id.Subject, &id.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("auth identity for user: %w", err)
	}
	return &id, nil
}

// SetPaths 覆盖某用户可访问的目录 ACL（空列表表示清空）。
func (a *DB) SetPaths(userID string, roots []string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	tx, err := a.db.Begin()
	if err != nil {
		return fmt.Errorf("auth paths begin: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM user_paths WHERE user_id=?`, userID); err != nil {
		return fmt.Errorf("auth paths clear: %w", err)
	}
	seen := make(map[string]bool, len(roots))
	for _, root := range roots {
		if root == "" || seen[root] {
			continue
		}
		seen[root] = true
		if _, err := tx.Exec(`INSERT INTO user_paths (user_id, root_path) VALUES (?, ?)`, userID, root); err != nil {
			return fmt.Errorf("auth paths add: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("auth paths commit: %w", err)
	}
	return nil
}

// AddPaths 追加目录 ACL（OAuth claim 覆盖/追加策略中的「追加」路径），去重。
func (a *DB) AddPaths(userID string, roots []string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, root := range roots {
		if root == "" {
			continue
		}
		if _, err := a.db.Exec(`INSERT OR IGNORE INTO user_paths (user_id, root_path) VALUES (?, ?)`, userID, root); err != nil {
			return fmt.Errorf("auth paths add: %w", err)
		}
	}
	return nil
}

// GetPaths 返回某用户可访问的目录列表。
func (a *DB) GetPaths(userID string) ([]string, error) {
	rows, err := a.db.Query(`SELECT root_path FROM user_paths WHERE user_id=? ORDER BY root_path`, userID)
	if err != nil {
		return nil, fmt.Errorf("auth get paths: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("auth scan path: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
