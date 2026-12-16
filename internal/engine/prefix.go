// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package engine

import (
	"context"
	"sync/atomic"
	"time"

	"lgo_download_manager/internal/protocol"
)

// contiguousPrefix 返回当前分片计划中从字节 0 开始连续已写入的前缀长度。
func (j *Job) contiguousPrefix() int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	var prefix int64
	for i := range j.chunks {
		c := &j.chunks[i]
		if c.start != prefix || c.end < c.start {
			return 0
		}
		p := atomic.LoadInt64(&c.progress)
		if p >= c.end+1 {
			prefix = c.end + 1
			continue
		}
		if p > c.start {
			prefix = p
		}
		break
	}
	return prefix
}

// tryPreservePrefix 在源变化（ErrRangeUnavailable/ErrSourceChanged）后尝试
// 保留已下载前缀：重新探测来源拿到新校验器，若总大小未变则校验本地前缀
// 是否与新资源一致。返回 (可保留字节数, 是否成功)。最多尝试一次，避免
// 在持续报错的源上循环。
func (j *Job) tryPreservePrefix(ctx context.Context) (int64, bool) {
	if j.total <= 0 || j.prefixRecoveries.Add(1) > 1 {
		return 0, false
	}
	prefix := j.contiguousPrefix()
	if prefix <= 0 {
		return 0, false
	}
	driver := j.primaryDriver()
	if driver == nil {
		return 0, false
	}
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	caps, err := driver.Probe(pctx)
	if err != nil || caps == nil || caps.TotalSize != j.total {
		return 0, false
	}
	kept := protocol.VerifyReusablePrefix(pctx, driver, j.total, prefix, j.dest)
	if kept <= 0 {
		return 0, false
	}
	return kept, true
}

// keepVerifiedPrefix 把分片计划的进度收敛到已校验前缀：前缀之前的分片
// 视为从磁盘恢复（initialResumed），前缀之后清零，并同步累计计数器。
func (j *Job) keepVerifiedPrefix(prefix int64, bytesDone *atomic.Int64, chunksDone *atomic.Int32, resumed *atomic.Int64) {
	j.mu.Lock()
	completed := 0
	for i := range j.chunks {
		c := &j.chunks[i]
		p := c.start
		if prefix > c.start {
			p = prefix
			if p > c.end+1 {
				p = c.end + 1
			}
		}
		if p < c.start {
			p = c.start
		}
		atomic.StoreInt64(&c.progress, p)
		c.initialResumed = p - c.start
		// 保留前缀是对主源重新探测校验后的结论；未完成分片统一回到主源
		// 重新分配，避免继续沿用源变化前绑定的旧镜像/失效源。
		c.src = 0
		c.srcFails = 0
		c.deadSrcs = nil
		if p > c.end {
			completed++
		}
	}
	j.mu.Unlock()
	if bytesDone != nil {
		bytesDone.Store(0)
	}
	if chunksDone != nil {
		chunksDone.Store(int32(completed))
	}
	if resumed != nil {
		resumed.Store(prefix)
	}
}
