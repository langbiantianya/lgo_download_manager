// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

// maxTaskLimitKiB 是单任务限速的上限（1 TiB/s），防止误输入极大值在
// 换算成字节/秒时溢出或制造无意义的巨大突发窗口。0 表示不限速。
const maxTaskLimitKiB = 1 << 30

// normalizeTaskLimitKiB 把任务限速归一到 [0, maxTaskLimitKiB]：
// 负数按不限速处理（0）。
func normalizeTaskLimitKiB(v int) int {
	if v < 0 {
		return 0
	}
	if v > maxTaskLimitKiB {
		return maxTaskLimitKiB
	}
	return v
}

// effectiveTaskRateBPS 合并全局分配额度与单任务限速：0 表示不限速；
// 两者都有限制时取更严格的那个，保证单任务限速不会突破全局预算。
func effectiveTaskRateBPS(globalBPS, taskLimitBPS int64) int64 {
	if taskLimitBPS <= 0 {
		return globalBPS
	}
	if globalBPS <= 0 || taskLimitBPS < globalBPS {
		return taskLimitBPS
	}
	return globalBPS
}

// splitBTBPS 把 BT 类别的整体预算按活跃任务均分，并尊重每个任务的
// 单任务限速（caps 为 0 表示该任务不限速）。totalBPS<=0 表示全局不限速，
// 此时每个任务只受自己的单任务限速约束。返回每个任务实际可用的
// 字节/秒速率，0 表示不限速。
func splitBTBPS(totalBPS int64, caps []int64) []int64 {
	n := len(caps)
	out := make([]int64, n)
	if n == 0 {
		return out
	}
	if totalBPS <= 0 {
		for i, c := range caps {
			if c > 0 {
				out[i] = c
			}
		}
		return out
	}
	active := make([]bool, n)
	for i := range active {
		active[i] = true
	}
	activeCount := n
	remaining := totalBPS
	for activeCount > 0 && remaining > 0 {
		share := remaining / int64(activeCount)
		extra := int(remaining % int64(activeCount))
		assigned := int64(0)
		var capped []int
		for i := 0; i < n; i++ {
			if !active[i] {
				continue
			}
			give := share
			if extra > 0 {
				give++
				extra--
			}
			if caps[i] > 0 && out[i]+give > caps[i] {
				give = caps[i] - out[i]
			}
			out[i] += give
			assigned += give
			if caps[i] > 0 && out[i] >= caps[i] {
				capped = append(capped, i)
			}
		}
		remaining -= assigned
		if len(capped) == 0 {
			break
		}
		for _, i := range capped {
			active[i] = false
			activeCount--
		}
	}
	return out
}
