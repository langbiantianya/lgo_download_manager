// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remoteauth

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite" // 纯 Go sqlite 驱动
)

// DB 是认证库的句柄。所有写操作由 mu 串行化；SQLite 本身单写者，
// WAL 下读可并发。连接池大小与 store 包一致。
type DB struct {
	db *sql.DB
	mu sync.Mutex
}

const maxOpenConns = 4

// Open 打开 path 指定的认证库，必要时建父目录并建表。DSN 与 store 一致
// （WAL + synchronous=NORMAL + busy_timeout）。
//
// 认证库存的是口令哈希、会话哈希与 OAuth 绑定，比任务库敏感：目录收紧到
// 0700、库文件收紧到 0600。路径按 SQLite URI 规则转义，避免路径里的
// '?'/'#'/'%' 被当成 DSN 参数或转义符。
func Open(path string) (*DB, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("auth mkdir: %w", err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("auth mkdir chmod: %w", err)
		}
	}
	escaped := strings.ReplaceAll(url.PathEscape(path), "%2F", "/")
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)", escaped)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("auth open: %w", err)
	}
	db.SetMaxOpenConns(maxOpenConns)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("auth ping: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, fmt.Errorf("auth chmod: %w", err)
	}
	a := &DB{db: db}
	if err := a.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("auth migrate: %w", err)
	}
	return a, nil
}

// Close 释放数据库句柄。
func (a *DB) Close() error { return a.db.Close() }

func (a *DB) migrate() error {
	const ddl = `
CREATE TABLE IF NOT EXISTS users (
	id              TEXT PRIMARY KEY,
	username        TEXT NOT NULL UNIQUE,
	kind            TEXT NOT NULL DEFAULT 'builtin',
	password_hash   TEXT NOT NULL DEFAULT '',
	disabled        INTEGER NOT NULL DEFAULT 0,
	created_at      DATETIME NOT NULL
);
-- 内置用户全库唯一（kind 列保留用于兼容旧库，单用户模式下只写入 builtin）。
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_single_builtin
	ON users((CASE WHEN kind='builtin' THEN 1 ELSE NULL END));
CREATE TABLE IF NOT EXISTS sessions (
	token_hash      TEXT PRIMARY KEY,
	user_id         TEXT NOT NULL,
	expires_at      DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);
CREATE TABLE IF NOT EXISTS oauth_identities (
	provider        TEXT NOT NULL,
	subject         TEXT NOT NULL,
	user_id         TEXT NOT NULL,
	PRIMARY KEY (provider, subject)
);
CREATE INDEX IF NOT EXISTS idx_oauth_identities_user ON oauth_identities(user_id);
CREATE TABLE IF NOT EXISTS user_paths (
	user_id         TEXT NOT NULL,
	root_path       TEXT NOT NULL,
	PRIMARY KEY (user_id, root_path)
);
`
	if _, err := a.db.Exec(ddl); err != nil {
		return err
	}
	// 旧版本曾支持多个系统用户（kind='system'）。单内置用户模式下这些
	// 记录不再可用，连同其会话、OAuth 绑定与路径 ACL 一并清理，避免遗留
	// 绑定继续签发会话。
	for _, stmt := range []string{
		`DELETE FROM sessions WHERE user_id IN (SELECT id FROM users WHERE kind <> 'builtin')`,
		`DELETE FROM oauth_identities WHERE user_id IN (SELECT id FROM users WHERE kind <> 'builtin')`,
		`DELETE FROM user_paths WHERE user_id IN (SELECT id FROM users WHERE kind <> 'builtin')`,
		`DELETE FROM users WHERE kind <> 'builtin'`,
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			return fmt.Errorf("auth cleanup legacy users: %w", err)
		}
	}
	return nil
}
