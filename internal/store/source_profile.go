// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件提供「源画像」的持久化：按 (host, size_bucket) 记录每个下载源
// 的历史吞吐、首字节延迟、失败率、并发上界与能力位。画像是自适应的
// 初始猜测而非运行期事实——读取方按 verified_at 判断是否过期，运行中
// 一律以本次任务实测为准。
package store

import (
	"database/sql"
	"fmt"
	"time"
)

// SourceProfile 是每个源一条的持久化性能/能力画像。
type SourceProfile struct {
	Host               string
	SizeBucket         int // 0: <10MiB, 1: 10MiB–1GiB, 2: >1GiB
	ThroughputEWMA     float64
	TTFBMsEWMA         float64
	FailRate           float64
	RateLimitCount     int
	RateLimitedAt      time.Time
	MaxConcurrencySeen int
	SupportsRange      bool
	H2Only             bool
	ServerInfo         string
	VerifiedAt         time.Time
	PenaltyUntil       time.Time
}

const sourceProfileDDL = `CREATE TABLE IF NOT EXISTS source_profiles (
	host                  TEXT NOT NULL,
	size_bucket           INTEGER NOT NULL,
	throughput_ewma       REAL NOT NULL DEFAULT 0,
	ttfb_ms_ewma          REAL NOT NULL DEFAULT 0,
	fail_rate             REAL NOT NULL DEFAULT 0,
	rate_limit_count      INTEGER NOT NULL DEFAULT 0,
	rate_limited_at       DATETIME,
	max_concurrency_seen  INTEGER NOT NULL DEFAULT 0,
	supports_range        INTEGER NOT NULL DEFAULT 1,
	h2_only               INTEGER NOT NULL DEFAULT 0,
	server_info           TEXT NOT NULL DEFAULT '',
	verified_at           DATETIME,
	penalty_until         DATETIME,
	PRIMARY KEY (host, size_bucket)
);`

// LoadSourceProfiles 读取全部源画像。表为空时返回空切片。
func (s *Store) LoadSourceProfiles() ([]SourceProfile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT host, size_bucket, throughput_ewma, ttfb_ms_ewma,
		fail_rate, rate_limit_count, rate_limited_at, max_concurrency_seen,
		supports_range, h2_only, server_info, verified_at, penalty_until
		FROM source_profiles`)
	if err != nil {
		return nil, fmt.Errorf("store load source profiles: %w", err)
	}
	defer rows.Close()
	var out []SourceProfile
	for rows.Next() {
		var p SourceProfile
		var rateLimitedAt, verifiedAt, penaltyUntil sql.NullTime
		if err := rows.Scan(&p.Host, &p.SizeBucket, &p.ThroughputEWMA, &p.TTFBMsEWMA,
			&p.FailRate, &p.RateLimitCount, &rateLimitedAt, &p.MaxConcurrencySeen,
			&p.SupportsRange, &p.H2Only, &p.ServerInfo, &verifiedAt, &penaltyUntil); err != nil {
			return nil, fmt.Errorf("store scan source profile: %w", err)
		}
		p.RateLimitedAt = nullTimeValue(rateLimitedAt)
		p.VerifiedAt = nullTimeValue(verifiedAt)
		p.PenaltyUntil = nullTimeValue(penaltyUntil)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store iterate source profiles: %w", err)
	}
	return out, nil
}

// UpsertSourceProfiles 在一个事务里批量写入/更新源画像。调度器的刷盘
// 节拍会合并调用它，避免每次采样都单独写库。
func (s *Store) UpsertSourceProfiles(profiles []SourceProfile) error {
	if len(profiles) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store begin source profiles: %w", err)
	}
	stmt, err := tx.Prepare(`INSERT INTO source_profiles (
		host, size_bucket, throughput_ewma, ttfb_ms_ewma, fail_rate,
		rate_limit_count, rate_limited_at, max_concurrency_seen,
		supports_range, h2_only, server_info, verified_at, penalty_until
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(host, size_bucket) DO UPDATE SET
		throughput_ewma=excluded.throughput_ewma,
		ttfb_ms_ewma=excluded.ttfb_ms_ewma,
		fail_rate=excluded.fail_rate,
		rate_limit_count=excluded.rate_limit_count,
		rate_limited_at=excluded.rate_limited_at,
		max_concurrency_seen=excluded.max_concurrency_seen,
		supports_range=excluded.supports_range,
		h2_only=excluded.h2_only,
		server_info=excluded.server_info,
		verified_at=excluded.verified_at,
		penalty_until=excluded.penalty_until`)
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("store prepare source profile: %w", err)
	}
	defer stmt.Close()
	for _, p := range profiles {
		if _, err := stmt.Exec(
			p.Host, p.SizeBucket, p.ThroughputEWMA, p.TTFBMsEWMA, p.FailRate,
			p.RateLimitCount, nullableTimeArg(p.RateLimitedAt), p.MaxConcurrencySeen,
			boolToInt(p.SupportsRange), boolToInt(p.H2Only), p.ServerInfo,
			nullableTimeArg(p.VerifiedAt), nullableTimeArg(p.PenaltyUntil),
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store upsert source profile: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("store commit source profiles: %w", err)
	}
	return nil
}

// ClearSourceProfiles 清空全部源画像（设置页「重置学习到的源画像」）。
func (s *Store) ClearSourceProfiles() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`DELETE FROM source_profiles`); err != nil {
		return fmt.Errorf("store clear source profiles: %w", err)
	}
	return nil
}

func nullableTimeArg(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

func nullTimeValue(v sql.NullTime) time.Time {
	if v.Valid {
		return v.Time
	}
	return time.Time{}
}
