// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件实现 D4 多源：镜像填写的格式/协议校验、运行前逐镜像探测与
// 一致性筛选、拼接安全性判定，以及构建引擎源池。
package scheduler

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"lgo_download_manager/internal/engine"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

// maxMirrorProbeConcurrent 限制添加任务时风格不会触发的并发探测数，
// 避免一次填十几个镜像同时打出十几路探测请求。
const maxMirrorProbeConcurrent = 4

// normalizeMirrors 校验并规范化用户手填的镜像地址：
//   - 去空白、去重、剔除与主 URL 相同的项；
//   - 每条镜像必须是合法 URL 且协议类型与主任务一致；
//   - BT 任务不支持镜像（BT 始终单一种子独立下载）。
func normalizeMirrors(primaryURL string, kind protocol.ProtocolKind, raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	primaryURL = strings.TrimSpace(primaryURL)
	primaryKind := kind
	if primaryKind == "" {
		if detected, err := protocol.DetectKind(primaryURL, ""); err == nil {
			primaryKind = detected
		}
	}
	var out []string
	seen := map[string]struct{}{primaryURL: {}}
	for _, entry := range raw {
		mirror := strings.TrimSpace(entry)
		if mirror == "" {
			continue
		}
		if primaryKind == protocol.ProtoBT {
			return nil, fmt.Errorf("scheduler: bittorrent tasks do not support mirrors")
		}
		mirrorKind, err := protocol.DetectKind(mirror, "")
		if err != nil {
			return nil, fmt.Errorf("scheduler: invalid mirror %q: %w", mirror, err)
		}
		if mirrorKind != primaryKind {
			return nil, fmt.Errorf("scheduler: mirror %q protocol %s does not match task protocol %s",
				mirror, mirrorKind, primaryKind)
		}
		if _, dup := seen[mirror]; dup {
			continue
		}
		seen[mirror] = struct{}{}
		out = append(out, mirror)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// multiSourceEnabled 报告该任务本次启动是否应启用多源调度。
func (s *Scheduler) multiSourceEnabled(tk *store.Task, kind protocol.ProtocolKind) bool {
	if kind == protocol.ProtoBT || tk == nil || len(tk.Mirrors) == 0 {
		return false
	}
	cfg := s.adaptiveConfig()
	return cfg.Enabled && cfg.MultiSource
}

type mirrorProbeResult struct {
	url    string
	driver protocol.ProtocolDriver
	caps   *protocol.DriverCapabilities
	err    error
}

// buildMirrorSourcePool 并发探测镜像并筛选出可用源，返回包含主源的完整
// 源池（下标 0 为主源）。没有可用镜像时返回 nil（调用方退回单源路径）。
//
// 筛选规则（设计文档 D4）：
//   - 探测失败 / 不支持 Range / 总大小与主源不一致 → 剔除；
//   - 摘要算法相同但摘要值不同 → 永久剔除并告警；
//   - 强 ETag 或摘要与主源一致 → SpliceSafe=true（允许分片中途换源）；
//     其余（弱 ETag / 无校验器 / 弱校验不一致）只作为整片独占源。
func (s *Scheduler) buildMirrorSourcePool(
	ctx context.Context,
	tk *store.Task,
	kind protocol.ProtocolKind,
	auth protocol.AuthOptions,
	primaryDriver protocol.ProtocolDriver,
	primaryCaps *protocol.DriverCapabilities,
	cfg AdaptiveConfig,
) []engine.Source {
	if tk == nil || len(tk.Mirrors) == 0 || primaryCaps == nil ||
		primaryCaps.TotalSize <= 0 || !primaryCaps.SupportRange {
		return nil
	}
	mirrors := append([]string(nil), tk.Mirrors...)
	results := make([]mirrorProbeResult, len(mirrors))
	sem := make(chan struct{}, maxMirrorProbeConcurrent)
	var wg sync.WaitGroup
	for i, rawURL := range mirrors {
		wg.Add(1)
		go func(i int, rawURL string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				results[i] = mirrorProbeResult{url: rawURL, err: ctx.Err()}
				return
			}
			driver, err := protocol.New(rawURL, kind, protocol.Auth{AuthOptions: auth})
			if err != nil {
				results[i] = mirrorProbeResult{url: rawURL, err: err}
				return
			}
			probeCtx, probeCancel := context.WithTimeout(ctx, 30*time.Second)
			caps, perr := probeWithRetry(probeCtx, driver)
			probeCancel()
			if perr != nil {
				_ = driver.Close()
				results[i] = mirrorProbeResult{url: rawURL, err: perr}
				return
			}
			results[i] = mirrorProbeResult{url: rawURL, driver: driver, caps: caps}
		}(i, rawURL)
	}
	wg.Wait()
	if ctx.Err() != nil {
		for _, r := range results {
			if r.driver != nil {
				_ = r.driver.Close()
			}
		}
		return nil
	}

	mirrorSources := make([]engine.Source, 0, len(mirrors))
	for _, r := range results {
		if r.err != nil {
			logging.Printf("adaptive: mirror %s skipped: probe failed: %v", r.url, r.err)
			continue
		}
		if r.caps == nil || r.caps.TotalSize <= 0 || r.caps.TotalSize != primaryCaps.TotalSize {
			logging.Printf("adaptive: mirror %s skipped: total size mismatch (primary %d, mirror %d)",
				r.url, primaryCaps.TotalSize, capsTotalSize(r.caps))
			_ = r.driver.Close()
			continue
		}
		if !r.caps.SupportRange {
			logging.Printf("adaptive: mirror %s skipped: byte ranges not supported", r.url)
			_ = r.driver.Close()
			continue
		}
		if mirrorDigestConflict(primaryCaps, r.caps) {
			logging.Printf("adaptive: mirror %s skipped: digest conflicts with primary source", r.url)
			_ = r.driver.Close()
			continue
		}
		// 探测结果同样写入源画像：后续选源会按镜像的实测吞吐加权。
		s.recordProbeProfile(r.url, r.caps)
		src := engine.Source{
			Driver:     r.driver,
			URL:        r.url,
			SpliceSafe: mirrorSpliceSafe(primaryCaps, r.caps),
		}
		if cfg.Enabled && cfg.Retry {
			src.RetryController = s.newRetryPolicy(tk.ID, r.url, primaryCaps.TotalSize)
		}
		mirrorSources = append(mirrorSources, src)
	}
	if len(mirrorSources) == 0 {
		return nil
	}
	pool := make([]engine.Source, 0, 1+len(mirrorSources))
	pool = append(pool, engine.Source{Driver: primaryDriver, URL: tk.URL, SpliceSafe: true})
	pool = append(pool, mirrorSources...)
	return pool
}

func capsTotalSize(caps *protocol.DriverCapabilities) int64 {
	if caps == nil {
		return -1
	}
	return caps.TotalSize
}

// mirrorDigestConflict 报告镜像与主源是否声明了同算法但不同的摘要。
// 这种情况说明两个源内容不一致，必须永久剔除镜像。
func mirrorDigestConflict(primary, mirror *protocol.DriverCapabilities) bool {
	if primary == nil || mirror == nil {
		return false
	}
	if primary.Digest == "" || mirror.Digest == "" {
		return false
	}
	if primary.DigestAlgorithm != mirror.DigestAlgorithm {
		return false
	}
	return primary.Digest != mirror.Digest
}

// mirrorSpliceSafe 判定镜像是否可安全参与分片中途拼接：只有强 ETag 或
// 完整内容摘要与主源一致时才允许。弱 ETag（W/ 前缀）、无校验器或校验器
// 不一致的源只能作为整片独占源。
func mirrorSpliceSafe(primary, mirror *protocol.DriverCapabilities) bool {
	if primary == nil || mirror == nil {
		return false
	}
	if primary.Digest != "" && mirror.Digest != "" &&
		primary.DigestAlgorithm == mirror.DigestAlgorithm && primary.Digest == mirror.Digest {
		return true
	}
	if strongETag(primary.ETag) && strongETag(mirror.ETag) && primary.ETag == mirror.ETag {
		return true
	}
	return false
}

func strongETag(etag string) bool {
	etag = strings.TrimSpace(etag)
	if etag == "" {
		return false
	}
	return !strings.HasPrefix(strings.ToLower(etag), "w/")
}

// sourceSelectorURLs 抽取源池的 URL 列表供选源器使用。
func sourceSelectorURLs(pool []engine.Source) []string {
	urls := make([]string, len(pool))
	for i := range pool {
		urls[i] = pool[i].URL
	}
	return urls
}
