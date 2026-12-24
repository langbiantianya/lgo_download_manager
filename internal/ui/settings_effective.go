// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/urlkind"
)

// 契约层 api.Settings 只携带存储值，不带「零值即默认」的判定；而设置页
// 要把与业务侧一致的有效值显示给用户（空白输入框应该显示 3 而不是 0）。
// 下面四个助手是 internal/store.Settings 上同名 Effective* 方法的镜像。
//
// 默认值必须与 internal/store/store.go 的 Default* 常量逐字相同：
// UI 只是把业务侧的判定抄一份用于渲染，判定规则本身归业务侧所有。
// 两处一旦漂移，设置页显示的数字就会和实际生效值对不上，
// settings_effective_test.go 用硬编码期望值锁住这四个默认值。
const (
	defaultMaxConcurrent     = 3
	defaultMaxRetries        = 8
	maxRetriesLimit          = 32
	defaultStallTimeoutSec   = 60
	minStallTimeoutSec       = 5
	maxStallTimeoutSec       = 3600
	defaultBTMaxPeers        = 50
	defaultBTMaxSeeding      = 2
	defaultBTMaxUploading    = 2
	defaultBTSeedRotateMin   = 10
	defaultBTSeedMinDwellMin = 3
	defaultBTMaxConcurrent   = 2
	// 做种上传名额轮换相关参数的边界，与 internal/store 的 Max* 常量一致。
	maxBTMaxUploading    = 64
	maxBTSeedRotateMin   = 24 * 60
	maxBTSeedMinDwellMin = 60
	// BT 客户端内存相关参数默认值,与 internal/store 的 DefaultBT* 常量一致。
	defaultBTMaxUnverifiedMiB = 32
	defaultBTMaxPeerReqKiB    = 256
	defaultBTPeersHighWater   = 200
)

// BT 客户端内存相关参数的输入边界,与 internal/store 的 Min/Max 常量一致。
//
// 下限不是随便定的:每连接请求缓冲低于 256 KiB 会让上游拒绝超过上限的
// peer 请求(做种失效);候选 peer 地址上限低于 100 会与上游的
// TorrentPeersLowWater(50)打架,陷入「拿到地址就被裁掉」的抖动。
// 这些值在 UI 侧拦一道,是为了让用户立刻看到输入被拒绝,而不是存进库
// 之后由业务侧静默夹取。
const (
	minBTMaxUnverifiedMiB = 16
	maxBTMaxUnverifiedMiB = 4096
	minBTMaxPeerReqKiB    = 256
	maxBTMaxPeerReqKiB    = 65536
	minBTPeersHighWater   = 100
	maxBTPeersHighWater   = 10000
	// 自适应并发边界默认值与上限,与 internal/store 常量一致。
	defaultAdaptiveMinConcurrency = 1
	defaultAdaptiveMaxConcurrency = 32
	maxAdaptiveConcurrency        = 64
	// 带宽预算权重默认值与边界,与 internal/store 常量一致。
	defaultBandwidthBTDownloadWeight = 2
	defaultBandwidthBTUploadWeight   = 1
	minBandwidthWeight               = 1
	maxBandwidthWeight               = 16
)

// effectiveGlobalDownloadLimitKiB 返回全局下行限速（KiB/s，0 表示不限速）。
//
// 旧版本把 HTTP/FTP 总限速（DownloadLimitKiB）、BT 下载限速与 BT 上传
// 限速分开保存；拆分为全局下行/全局上行两个选项后，下行以
// DownloadLimitKiB 为准；若它未设置（旧用户只配了 BT 限速），则取 BT
// 两项中的最大值，避免打开设置页时把已有的限速悄悄清零。
func effectiveGlobalDownloadLimitKiB(s api.Settings) int {
	if s.DownloadLimitKiB > 0 {
		return s.DownloadLimitKiB
	}
	if s.BTDownloadLimitKiB > s.BTUploadLimitKiB {
		return s.BTDownloadLimitKiB
	}
	return s.BTUploadLimitKiB
}

// effectiveGlobalUploadLimitKiB 返回全局上行限速（KiB/s，0 表示不限速）。
// 以 UploadLimitKiB 为准；旧版本数据若没有设置它，则回退到旧的 BT 上传
// 限速 BTUploadLimitKiB，避免升级后丢失已有的上传限速。
func effectiveGlobalUploadLimitKiB(s api.Settings) int {
	if s.UploadLimitKiB > 0 {
		return s.UploadLimitKiB
	}
	return s.BTUploadLimitKiB
}

// effectiveMaxConcurrent 返回 HTTP/FTP 并发上限的有效值：<=0 视为默认。
func effectiveMaxConcurrent(s api.Settings) int {
	if s.MaxConcurrent <= 0 {
		return defaultMaxConcurrent
	}
	return s.MaxConcurrent
}

// effectiveMaxRetries 返回重试预算的有效值：<=0 用默认值，超上限夹到上限。
func effectiveMaxRetries(s api.Settings) int {
	if s.MaxRetries <= 0 {
		return defaultMaxRetries
	}
	if s.MaxRetries > maxRetriesLimit {
		return maxRetriesLimit
	}
	return s.MaxRetries
}

// effectiveStallTimeoutSec 返回连接停滞超时的有效值（秒）。
func effectiveStallTimeoutSec(s api.Settings) int {
	return clampEffective(s.StallTimeoutSec, defaultStallTimeoutSec,
		minStallTimeoutSec, maxStallTimeoutSec)
}

// effectiveBTMaxConcurrent 返回 BT 专用并发上限的有效值：<=0 视为默认。
func effectiveBTMaxConcurrent(s api.Settings) int {
	if s.BTMaxConcurrent <= 0 {
		return defaultBTMaxConcurrent
	}
	return s.BTMaxConcurrent
}

// effectiveBTMaxSeeding 返回同时做种任务数的有效值：<=0 视为默认。
func effectiveBTMaxSeeding(s api.Settings) int {
	if s.BTMaxSeeding <= 0 {
		return defaultBTMaxSeeding
	}
	return s.BTMaxSeeding
}

// effectiveBTMaxUploading 返回同时上传做种任务数的有效值：
// <=0 视为默认，超出上限时夹到 maxBTMaxUploading。
func effectiveBTMaxUploading(s api.Settings) int {
	if s.BTMaxUploading <= 0 {
		return defaultBTMaxUploading
	}
	if s.BTMaxUploading > maxBTMaxUploading {
		return maxBTMaxUploading
	}
	return s.BTMaxUploading
}

// effectiveBTSeedRotateMin 返回做种上传轮换间隔的有效值（分钟）：
// <0 视为默认，0 表示关闭轮换。
func effectiveBTSeedRotateMin(s api.Settings) int {
	v := s.BTSeedRotateMin
	if v < 0 {
		return defaultBTSeedRotateMin
	}
	if v > maxBTSeedRotateMin {
		return maxBTSeedRotateMin
	}
	return v
}

// effectiveBTSeedMinDwellMin 返回做种最短驻留时间的有效值（分钟）：
// <0 视为默认，0 表示不保护。
func effectiveBTSeedMinDwellMin(s api.Settings) int {
	v := s.BTSeedMinDwellMin
	if v < 0 {
		return defaultBTSeedMinDwellMin
	}
	if v > maxBTSeedMinDwellMin {
		return maxBTSeedMinDwellMin
	}
	return v
}

// effectiveBTMaxPeers 返回 BTMaxPeers 的有效值：<=0 视为默认。
func effectiveBTMaxPeers(s api.Settings) int {
	if s.BTMaxPeers <= 0 {
		return defaultBTMaxPeers
	}
	return s.BTMaxPeers
}

// effectiveBTMaxUnverifiedMiB 返回未校验数据上限的有效值(MiB)：
// <=0 视为默认，超出 [min, max] 时夹到边界（与 store 的 clamp 一致）。
func effectiveBTMaxUnverifiedMiB(s api.Settings) int {
	return clampEffective(s.BTMaxUnverifiedMiB, defaultBTMaxUnverifiedMiB,
		minBTMaxUnverifiedMiB, maxBTMaxUnverifiedMiB)
}

// effectiveBTMaxPeerReqKiB 返回每连接请求缓冲上限的有效值(KiB)：
// <=0 视为默认，超出 [min, max] 时夹到边界。
func effectiveBTMaxPeerReqKiB(s api.Settings) int {
	return clampEffective(s.BTMaxPeerReqKiB, defaultBTMaxPeerReqKiB,
		minBTMaxPeerReqKiB, maxBTMaxPeerReqKiB)
}

// effectiveBTPeersHighWater 返回每种子候选 peer 地址上限的有效值：
// <=0 视为默认，超出 [min, max] 时夹到边界。
func effectiveBTPeersHighWater(s api.Settings) int {
	return clampEffective(s.BTPeersHighWater, defaultBTPeersHighWater,
		minBTPeersHighWater, maxBTPeersHighWater)
}

// clampEffective 与 internal/store 的 clampInt 同语义：<=0 落到默认值，
// 其余夹到 [lo, hi]。
func clampEffective(v, def, lo, hi int) int {
	if v <= 0 {
		return def
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// effectiveAdaptiveMaxConcurrency / effectiveAdaptiveMinConcurrency 返回
// 自适应并发边界的有效值（与 store.Effective* 一致，并保证 min <= max）。
func effectiveAdaptiveMaxConcurrency(s api.Settings) int {
	return clampEffective(s.AdaptiveMaxConcurrency, defaultAdaptiveMaxConcurrency,
		1, maxAdaptiveConcurrency)
}

func effectiveAdaptiveMinConcurrency(s api.Settings) int {
	hi := effectiveAdaptiveMaxConcurrency(s)
	v := clampEffective(s.AdaptiveMinConcurrency, defaultAdaptiveMinConcurrency,
		1, maxAdaptiveConcurrency)
	if v > hi {
		v = hi
	}
	return v
}

// effectiveBandwidthBTDownloadWeight / effectiveBandwidthBTUploadWeight
// 返回 BT 在全局带宽预算中权重的有效值，与 store.Effective* 一致。
func effectiveBandwidthBTDownloadWeight(s api.Settings) int {
	return clampEffective(s.BandwidthBTDownloadWeight, defaultBandwidthBTDownloadWeight,
		minBandwidthWeight, maxBandwidthWeight)
}

func effectiveBandwidthBTUploadWeight(s api.Settings) int {
	return clampEffective(s.BandwidthBTUploadWeight, defaultBandwidthBTUploadWeight,
		minBandwidthWeight, maxBandwidthWeight)
}

// isBittorrentTask 报告任务是否应交给 BitTorrent 面板处理。
//
// 与业务侧 scheduler.IsBittorrentTask 的判定保持一致：协议显式标记为
// BT 时直接成立；协议非空且不是 BT 时明确否定；协议为空（历史数据）
// 时再按 URL 形态兜底识别磁力链接与 .torrent。
func isBittorrentTask(t *api.Task) bool {
	if t == nil {
		return false
	}
	if t.Protocol == string(api.ProtoBT) {
		return true
	}
	if t.Protocol != "" {
		return false
	}
	return urlkind.IsBitTorrent(t.URL)
}
