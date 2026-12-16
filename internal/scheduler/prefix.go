// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

// contiguousResumePrefix 计算分片进度里从字节 0 开始连续已下载的前缀长度。
// 任一中间分片没有完成时就停在该分片已写到的位置，后面的零散进度不纳入
// 前缀（容易被源变化后的旧数据污染）。ranges 与 progress 长度不匹配或数据
// 不连续时返回 0（不做猜测）。
func contiguousResumePrefix(ranges, progress []int64) int64 {
	if len(ranges) == 0 || len(ranges) != 2*len(progress) {
		return 0
	}
	var prefix int64
	for i := 0; i < len(progress); i++ {
		start, end := ranges[2*i], ranges[2*i+1]
		if start != prefix || end < start {
			return 0
		}
		full := end - start + 1
		p := progress[i]
		if p >= full {
			prefix = end + 1
			continue
		}
		if p > 0 {
			prefix = start + p
		}
		break
	}
	return prefix
}

// progressWithinPrefix 把分片进度截断到已校验前缀 prefix 之内：前缀之前
// 的分片保持完成，前缀所在分片保留部分进度，前缀之后的分片清零。
func progressWithinPrefix(ranges, oldProgress []int64, prefix int64) []int64 {
	out := make([]int64, len(oldProgress))
	if len(ranges) != 2*len(oldProgress) {
		return out
	}
	for i := range out {
		start, end := ranges[2*i], ranges[2*i+1]
		if end < start || prefix <= start {
			out[i] = 0
			continue
		}
		full := end - start + 1
		if prefix >= end+1 {
			p := oldProgress[i]
			if p > full {
				p = full
			}
			if p < 0 {
				p = 0
			}
			out[i] = p
			continue
		}
		out[i] = prefix - start
	}
	return out
}
