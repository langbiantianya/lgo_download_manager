// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package adaptive 实现下载引擎的闭环策略层：源画像（吞吐/延迟/失败率/
// 并发上界）、AIMD 并发控制，以及后续的熔断、带宽预算与选源。
//
// 本包不持有引擎锁、不接触分片计划；引擎只通过值类型快照与指令接口
// 与本包交互，因此策略可被单测、替换或整体关闭。
package adaptive

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

const (
	// profileTTL 之后画像只作为「初始猜测」，首次实测会立刻覆盖主要字段。
	profileTTL = 7 * 24 * time.Hour
	// throughputAlpha 是吞吐与 TTFB 的 EWMA 平滑系数。
	throughputAlpha = 0.3
	// probeAlpha 让探测阶段的实测值占更大权重（一次探测比单分片更接近真实链路）。
	probeAlpha = 0.5
	// failAlpha 是失败率的 EWMA 系数；成功时按 (1-failAlpha) 衰减。
	failAlpha = 0.3
)

// ProfileKey 是画像的聚合维度：按 host（去端口）与文件大小档位聚合。
type ProfileKey struct {
	Host       string
	SizeBucket int
}

// SizeBucketOf 把文件大小归入三个粗粒度档位，避免把小文件的快速响应
// 误当作大文件也能快。
func SizeBucketOf(total int64) int {
	switch {
	case total <= 0:
		return 1
	case total < 10<<20:
		return 0
	case total <= 1<<30:
		return 1
	default:
		return 2
	}
}

// HostOf 从 URL 中提取小写主机名（不含端口）。解析失败时尽量退化为
// 原始字符串，保证不会 panic 也不会返回空导致画像全部落到同一桶。
func HostOf(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return strings.ToLower(strings.TrimSpace(rawURL))
	}
	return strings.ToLower(u.Hostname())
}

// KeyFor 返回 URL/大小对应的画像键。
func KeyFor(rawURL string, total int64) ProfileKey {
	return ProfileKey{Host: HostOf(rawURL), SizeBucket: SizeBucketOf(total)}
}

// Registry 是源画像的内存热表 + 持久化桥接。
//
// 所有写操作先更新内存并标记 dirty；调度器在现有 2 秒刷盘节拍里调用
// DrainDirty 合并写库，避免每片一次写事务。读取方拿到的是值拷贝。
type Registry struct {
	mu       sync.Mutex
	profiles map[ProfileKey]store.SourceProfile
	dirty    map[ProfileKey]struct{}
	// breakers 是按 host 聚合的三态熔断器；与 profiles 共用 r.mu。
	breakers map[string]*hostBreaker
	st       *store.Store
	now      func() time.Time
}

// NewRegistry 构造画像注册表并从 store 载入历史画像。st 可为 nil（测试）。
func NewRegistry(st *store.Store) (*Registry, error) {
	r := &Registry{
		profiles: make(map[ProfileKey]store.SourceProfile),
		dirty:    make(map[ProfileKey]struct{}),
		breakers: make(map[string]*hostBreaker),
		st:       st,
		now:      time.Now,
	}
	if st == nil {
		return r, nil
	}
	loaded, err := st.LoadSourceProfiles()
	if err != nil {
		return nil, err
	}
	now := r.now()
	for _, p := range loaded {
		r.profiles[ProfileKey{Host: p.Host, SizeBucket: p.SizeBucket}] = p
	}
	r.seedBreakersLocked(loaded, now)
	return r, nil
}

// Lookup 返回画像副本；exists=false 表示没有历史记录。
func (r *Registry) Lookup(rawURL string, total int64) (store.SourceProfile, bool) {
	key := KeyFor(rawURL, total)
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.profiles[key]
	return p, ok
}

// Fresh 报告画像是否仍在 TTL 内（过期画像只作为初始猜测）。
func Fresh(p store.SourceProfile, now time.Time) bool {
	if p.VerifiedAt.IsZero() {
		return false
	}
	return now.Sub(p.VerifiedAt) <= profileTTL
}

// Penalized 报告源是否处于熔断冷却期。
func Penalized(p store.SourceProfile, now time.Time) bool {
	return !p.PenaltyUntil.IsZero() && now.Before(p.PenaltyUntil)
}

// ObserveProbe 把探测阶段的实测能力写进画像。caps 为 nil 时忽略。
func (r *Registry) ObserveProbe(rawURL string, total int64, caps *protocol.DriverCapabilities) {
	if caps == nil {
		return
	}
	if caps.TotalSize > 0 {
		total = caps.TotalSize
	}
	key := KeyFor(rawURL, total)
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.profiles[key]
	if !ok {
		p = store.SourceProfile{Host: key.Host, SizeBucket: key.SizeBucket, SupportsRange: true}
	}
	p.SupportsRange = caps.SupportRange
	if caps.ServerInfo != "" {
		p.ServerInfo = caps.ServerInfo
	}
	if caps.HTTP2Only {
		p.H2Only = true
	}
	if caps.ProbeThroughput > 0 {
		if p.ThroughputEWMA <= 0 {
			p.ThroughputEWMA = caps.ProbeThroughput
		} else {
			p.ThroughputEWMA = probeAlpha*caps.ProbeThroughput + (1-probeAlpha)*p.ThroughputEWMA
		}
	}
	if caps.TTFB > 0 {
		ms := float64(caps.TTFB) / float64(time.Millisecond)
		if p.TTFBMsEWMA <= 0 {
			p.TTFBMsEWMA = ms
		} else {
			p.TTFBMsEWMA = probeAlpha*ms + (1-probeAlpha)*p.TTFBMsEWMA
		}
	}
	p.VerifiedAt = r.now()
	r.profiles[key] = p
	r.dirty[key] = struct{}{}
}

// ObserveChunk 记录一次分片尝试的结果。调用方已把错误分类留给本函数。
func (r *Registry) ObserveChunk(rawURL string, total int64, bytes int64, dur, ttfb time.Duration, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	key := KeyFor(rawURL, total)
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.profiles[key]
	if !ok {
		p = store.SourceProfile{Host: key.Host, SizeBucket: key.SizeBucket, SupportsRange: true}
	}
	now := r.now()
	if err == nil {
		if bytes > 0 && dur > 0 {
			rate := float64(bytes) / dur.Seconds()
			if p.ThroughputEWMA <= 0 {
				p.ThroughputEWMA = rate
			} else {
				p.ThroughputEWMA = throughputAlpha*rate + (1-throughputAlpha)*p.ThroughputEWMA
			}
		}
		if ttfb > 0 {
			ms := float64(ttfb) / float64(time.Millisecond)
			if p.TTFBMsEWMA <= 0 {
				p.TTFBMsEWMA = ms
			} else {
				p.TTFBMsEWMA = throughputAlpha*ms + (1-throughputAlpha)*p.TTFBMsEWMA
			}
		}
		p.FailRate = (1 - failAlpha) * p.FailRate
		p.VerifiedAt = now
	} else {
		p.FailRate = (1-failAlpha)*p.FailRate + failAlpha
		info := protocol.ClassifyError(err)
		if info.Kind == "rate_limited" || (info.Kind == "server_error" && protocol.HTTPStatus(err) == 503) {
			p.RateLimitCount++
			p.RateLimitedAt = now
		}
	}
	r.profiles[key] = p
	r.dirty[key] = struct{}{}
}

// RecordConcurrency 回写由 AIMD 收敛得到的并发上界。
func (r *Registry) RecordConcurrency(rawURL string, total int64, ceiling int) {
	if ceiling <= 0 {
		return
	}
	key := KeyFor(rawURL, total)
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.profiles[key]
	if !ok {
		p = store.SourceProfile{Host: key.Host, SizeBucket: key.SizeBucket, SupportsRange: true}
	}
	if ceiling != p.MaxConcurrencySeen {
		p.MaxConcurrencySeen = ceiling
		p.VerifiedAt = r.now()
		r.profiles[key] = p
		r.dirty[key] = struct{}{}
	}
}

// SetPenalty 记录源级冷却截止时间（供熔断器与后续阶段使用）。
func (r *Registry) SetPenalty(rawURL string, total int64, until time.Time) {
	key := KeyFor(rawURL, total)
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.profiles[key]
	if !ok {
		p = store.SourceProfile{Host: key.Host, SizeBucket: key.SizeBucket, SupportsRange: true}
	}
	if until.After(p.PenaltyUntil) {
		p.PenaltyUntil = until
		r.profiles[key] = p
		r.dirty[key] = struct{}{}
	}
}

// DrainDirty 取出并清空本轮需要落盘的画像。调度器在刷盘节拍里调用。
func (r *Registry) DrainDirty() []store.SourceProfile {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.dirty) == 0 {
		return nil
	}
	out := make([]store.SourceProfile, 0, len(r.dirty))
	for key := range r.dirty {
		if p, ok := r.profiles[key]; ok {
			out = append(out, p)
		}
	}
	r.dirty = make(map[ProfileKey]struct{})
	return out
}

// Requeue 在落盘失败时把画像重新标脏，下个节拍再试。
func (r *Registry) Requeue(profiles []store.SourceProfile) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range profiles {
		r.dirty[ProfileKey{Host: p.Host, SizeBucket: p.SizeBucket}] = struct{}{}
	}
}

// Snapshot 返回全部画像的拷贝（测试/诊断用）。
func (r *Registry) Snapshot() []store.SourceProfile {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.SourceProfile, 0, len(r.profiles))
	for _, p := range r.profiles {
		out = append(out, p)
	}
	return out
}

// Reset 清空内存画像与持久化表（设置页「重置学习到的源画像」）。
func (r *Registry) Reset() error {
	r.mu.Lock()
	r.profiles = make(map[ProfileKey]store.SourceProfile)
	r.dirty = make(map[ProfileKey]struct{})
	r.breakers = make(map[string]*hostBreaker)
	st := r.st
	r.mu.Unlock()
	if st != nil {
		return st.ClearSourceProfiles()
	}
	return nil
}
