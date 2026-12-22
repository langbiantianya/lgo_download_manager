// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remoteauth

import (
	"sync"
	"time"
)

// LoginLimiter 限制登录失败次数，防止在线爆破。双维度计数：
//
//   - ip|username：常规的单账号爆破防护；
//   - ip：防止攻击者轮换用户名绕过单账号阈值（同一 IP 累计失败也封禁）。
//
// 纯内存实现：监督者重启即清空，足以覆盖运行时防护；持久化不是必要条件。
type LoginLimiter struct {
	mu        sync.Mutex
	entries   map[string]*failEntry // key = ip + "|" + username
	ipEntries map[string]*failEntry // key = ip
	now       func() time.Time
	lastPrune time.Time
}

type failEntry struct {
	failures int
	first    time.Time
	banUntil time.Time
}

// NewLoginLimiter 创建登录限速器。
func NewLoginLimiter() *LoginLimiter {
	now := time.Now
	return &LoginLimiter{
		entries:   make(map[string]*failEntry),
		ipEntries: make(map[string]*failEntry),
		now:       now,
		lastPrune: now(),
	}
}

// Allow 报告该 IP/用户名当前是否允许尝试登录；被临时封禁时返回 false 与解禁时间。
func (l *LoginLimiter) Allow(ip, username string) (bool, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked()
	if until, blocked := l.blockedLocked(l.entries, ip+"|"+username); blocked {
		return false, until
	}
	if until, blocked := l.blockedLocked(l.ipEntries, ip); blocked {
		return false, until
	}
	return true, time.Time{}
}

// Fail 记录一次登录失败；任一维度达到阈值后开始临时封禁。
func (l *LoginLimiter) Fail(ip, username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked()
	now := l.now()
	l.failLocked(l.entries, ip+"|"+username, now, loginMaxFailures, loginBanDuration)
	l.failLocked(l.ipEntries, ip, now, loginIPMaxFailures, loginIPBanDuration)
}

// Clear 在登录成功后清除该账号的失败记录；IP 维度按一次成功抵一次失败
// 递减，避免 NAT 后多个正常用户共享 IP 时长期累积误伤。
func (l *LoginLimiter) Clear(ip, username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, ip+"|"+username)
	if e := l.ipEntries[ip]; e != nil && e.failures > 0 {
		e.failures--
	}
}

// blockedLocked 返回该 key 的封禁截止时间；未封禁时清理过期记录并返回 false。
func (l *LoginLimiter) blockedLocked(m map[string]*failEntry, key string) (time.Time, bool) {
	e := m[key]
	if e == nil {
		return time.Time{}, false
	}
	now := l.now()
	if !e.banUntil.IsZero() {
		if now.Before(e.banUntil) {
			return e.banUntil, true
		}
		delete(m, key)
		return time.Time{}, false
	}
	if now.Sub(e.first) > loginWindow {
		delete(m, key)
	}
	return time.Time{}, false
}

func (l *LoginLimiter) failLocked(m map[string]*failEntry, key string, now time.Time, max int, ban time.Duration) {
	e := m[key]
	if e == nil {
		e = &failEntry{first: now}
		m[key] = e
	}
	if !e.banUntil.IsZero() {
		return
	}
	if now.Sub(e.first) > loginWindow {
		e.first = now
		e.failures = 0
	}
	e.failures++
	if e.failures >= max {
		e.banUntil = now.Add(ban)
	}
}

// pruneLocked 定期扫描两张表，删除过期条目，避免长时间运行时 map 无界增长。
func (l *LoginLimiter) pruneLocked() {
	now := l.now()
	if now.Sub(l.lastPrune) < pruneInterval {
		return
	}
	l.lastPrune = now
	for _, m := range []map[string]*failEntry{l.entries, l.ipEntries} {
		for k, e := range m {
			if !e.banUntil.IsZero() {
				if now.After(e.banUntil) {
					delete(m, k)
				}
				continue
			}
			if now.Sub(e.first) > loginWindow {
				delete(m, k)
			}
		}
	}
}
