// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package grpcx

import (
	"slices"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc/grpcx/pb"
)

// 本文件是契约层（internal/api）与 protobuf 之间的唯一转换点：客户端与
// 服务端都走这里的函数，两边不会各自写一份而慢慢走偏。
//
// 枚举映射表一律显式写出 UNSPECIFIED 条目，不依赖「map 缺失键返回零值」
// 这类隐式行为——隐式行为在重构或换语言实现时很容易碎。
//
// 每张映射表都有真实调用点：状态走 Task，筛选与排序走 ListRequest，
// 代理模式走 Settings 与 AuthOptions，协议种类走 AddTaskRequest。
//
// 映射表里的空串条目（「"" → UNSPECIFIED」）表示的是**未设置**，不是
// 「空串是某个合法状态值」：契约层的零值就是空串，它对应 proto3 的
// UNSPECIFIED（没有状态 / 不过滤 / 默认排序）。
//
// proto3 的枚举有两个固有限制，这里都改不掉，只能写明：
//
//  1. 枚举带不了未知值。契约层出现表里没有的取值时（比如
//     api.Status("Verifying")），这里会静默降级成 UNSPECIFIED，原值在
//     对端就变成了空串——httpx 那边走 JSON，原样透传。internal/api 侧的
//     枚举取值被测试锁住，线上不会出现表外取值，所以这个降级碰不到。
//  2. repeated 字段在空的时候不上线传输，反序列化后必然是 nil，Go 侧
//     分不出「空切片」与「没设置」。所以 taskToPB 用 slices.Clone 原样
//     克隆（非 nil 的空切片仍是空切片），taskFromPB 用 nilIfEmpty 归一成
//     nil。httpx 那边 JSON 的 [] 解码成非 nil 的空切片，两种传输在这个
//     边角上仍然不同——改成 nilIfEmpty 是行为上的空操作，解决不了分歧。

// ---- 状态枚举映射 ----

var statusToPB = map[api.Status]pb.Status{
	"":                    pb.Status_STATUS_UNSPECIFIED,
	api.StatusPending:     pb.Status_STATUS_PENDING,
	api.StatusDownloading: pb.Status_STATUS_DOWNLOADING,
	api.StatusPaused:      pb.Status_STATUS_PAUSED,
	api.StatusSeeding:     pb.Status_STATUS_SEEDING,
	api.StatusCompleted:   pb.Status_STATUS_COMPLETED,
	api.StatusFailed:      pb.Status_STATUS_FAILED,
	api.StatusFileLost:    pb.Status_STATUS_FILE_LOST,
}

var statusFromPB = map[pb.Status]api.Status{
	pb.Status_STATUS_UNSPECIFIED: "",
	pb.Status_STATUS_PENDING:     api.StatusPending,
	pb.Status_STATUS_DOWNLOADING: api.StatusDownloading,
	pb.Status_STATUS_PAUSED:      api.StatusPaused,
	pb.Status_STATUS_SEEDING:     api.StatusSeeding,
	pb.Status_STATUS_COMPLETED:   api.StatusCompleted,
	pb.Status_STATUS_FAILED:      api.StatusFailed,
	pb.Status_STATUS_FILE_LOST:   api.StatusFileLost,
}

// ---- 筛选枚举映射 ----

// 契约层的零值（空串）表示「不过滤」，与 HTTP 传输传空字符串的语义一致。
var filterToPB = map[api.StatusFilter]pb.StatusFilter{
	"":                    pb.StatusFilter_STATUS_FILTER_UNSPECIFIED,
	api.FilterAll:         pb.StatusFilter_STATUS_FILTER_ALL,
	api.FilterPending:     pb.StatusFilter_STATUS_FILTER_PENDING,
	api.FilterDownloading: pb.StatusFilter_STATUS_FILTER_DOWNLOADING,
	api.FilterSeeding:     pb.StatusFilter_STATUS_FILTER_SEEDING,
	api.FilterPaused:      pb.StatusFilter_STATUS_FILTER_PAUSED,
	api.FilterCompleted:   pb.StatusFilter_STATUS_FILTER_COMPLETED,
	api.FilterFailed:      pb.StatusFilter_STATUS_FILTER_FAILED,
	api.FilterFileLost:    pb.StatusFilter_STATUS_FILTER_FILE_LOST,
}

var filterFromPB = map[pb.StatusFilter]api.StatusFilter{
	pb.StatusFilter_STATUS_FILTER_UNSPECIFIED: "",
	pb.StatusFilter_STATUS_FILTER_ALL:         api.FilterAll,
	pb.StatusFilter_STATUS_FILTER_PENDING:     api.FilterPending,
	pb.StatusFilter_STATUS_FILTER_DOWNLOADING: api.FilterDownloading,
	pb.StatusFilter_STATUS_FILTER_SEEDING:     api.FilterSeeding,
	pb.StatusFilter_STATUS_FILTER_PAUSED:      api.FilterPaused,
	pb.StatusFilter_STATUS_FILTER_COMPLETED:   api.FilterCompleted,
	pb.StatusFilter_STATUS_FILTER_FAILED:      api.FilterFailed,
	pb.StatusFilter_STATUS_FILTER_FILE_LOST:   api.FilterFileLost,
}

// ---- 排序枚举映射 ----

// 契约层的零值（空串）表示「默认排序」，与 HTTP 传输传空字符串的语义一致。
var sortToPB = map[api.TaskSort]pb.TaskSort{
	"":                    pb.TaskSort_TASK_SORT_UNSPECIFIED,
	api.SortCreatedDesc:   pb.TaskSort_TASK_SORT_CREATED_DESC,
	api.SortCreatedAsc:    pb.TaskSort_TASK_SORT_CREATED_ASC,
	api.SortNameAsc:       pb.TaskSort_TASK_SORT_NAME_ASC,
	api.SortNameDesc:      pb.TaskSort_TASK_SORT_NAME_DESC,
	api.SortCompletedDesc: pb.TaskSort_TASK_SORT_COMPLETED_DESC,
	api.SortCompletedAsc:  pb.TaskSort_TASK_SORT_COMPLETED_ASC,
}

var sortFromPB = map[pb.TaskSort]api.TaskSort{
	pb.TaskSort_TASK_SORT_UNSPECIFIED:    "",
	pb.TaskSort_TASK_SORT_CREATED_DESC:   api.SortCreatedDesc,
	pb.TaskSort_TASK_SORT_CREATED_ASC:    api.SortCreatedAsc,
	pb.TaskSort_TASK_SORT_NAME_ASC:       api.SortNameAsc,
	pb.TaskSort_TASK_SORT_NAME_DESC:      api.SortNameDesc,
	pb.TaskSort_TASK_SORT_COMPLETED_DESC: api.SortCompletedDesc,
	pb.TaskSort_TASK_SORT_COMPLETED_ASC:  api.SortCompletedAsc,
}

// ---- 代理模式映射 ----

var proxyToPB = map[api.ProxyMode]pb.ProxyMode{
	"":                    pb.ProxyMode_PROXY_MODE_UNSPECIFIED,
	api.ProxyModeSystem:   pb.ProxyMode_PROXY_MODE_SYSTEM,
	api.ProxyModeDisabled: pb.ProxyMode_PROXY_MODE_DISABLED,
	api.ProxyModeManual:   pb.ProxyMode_PROXY_MODE_MANUAL,
}

var proxyFromPB = map[pb.ProxyMode]api.ProxyMode{
	pb.ProxyMode_PROXY_MODE_UNSPECIFIED: "",
	pb.ProxyMode_PROXY_MODE_SYSTEM:      api.ProxyModeSystem,
	pb.ProxyMode_PROXY_MODE_DISABLED:    api.ProxyModeDisabled,
	pb.ProxyMode_PROXY_MODE_MANUAL:      api.ProxyModeManual,
}

// ---- 协议种类映射 ----

var kindToPB = map[api.ProtocolKind]pb.ProtocolKind{
	"":              pb.ProtocolKind_PROTOCOL_KIND_UNSPECIFIED,
	api.ProtoHTTP:   pb.ProtocolKind_PROTOCOL_KIND_HTTP,
	api.ProtoHTTPS:  pb.ProtocolKind_PROTOCOL_KIND_HTTPS,
	api.ProtoFTP:    pb.ProtocolKind_PROTOCOL_KIND_FTP,
	api.ProtoWebDAV: pb.ProtocolKind_PROTOCOL_KIND_WEBDAV,
	api.ProtoBT:     pb.ProtocolKind_PROTOCOL_KIND_BT,
}

var kindFromPB = map[pb.ProtocolKind]api.ProtocolKind{
	pb.ProtocolKind_PROTOCOL_KIND_UNSPECIFIED: "",
	pb.ProtocolKind_PROTOCOL_KIND_HTTP:        api.ProtoHTTP,
	pb.ProtocolKind_PROTOCOL_KIND_HTTPS:       api.ProtoHTTPS,
	pb.ProtocolKind_PROTOCOL_KIND_FTP:         api.ProtoFTP,
	pb.ProtocolKind_PROTOCOL_KIND_WEBDAV:      api.ProtoWebDAV,
	pb.ProtocolKind_PROTOCOL_KIND_BT:          api.ProtoBT,
}

// ---- DTO 映射 ----

// listParamsToPB 把列表查询参数转成 proto 请求。
func listParamsToPB(p *api.ListParams) *pb.ListRequest {
	if p == nil {
		return &pb.ListRequest{}
	}
	return &pb.ListRequest{
		Filter: filterToPB[p.Filter],
		Sort:   sortToPB[p.Sort],
	}
}

// listParamsFromPB 把 proto 请求转回列表查询参数。
func listParamsFromPB(r *pb.ListRequest) *api.ListParams {
	if r == nil {
		return &api.ListParams{}
	}
	return &api.ListParams{
		Filter: filterFromPB[r.GetFilter()],
		Sort:   sortFromPB[r.GetSort()],
	}
}

// editTaskParamsToPB 把编辑任务参数转成 proto 请求。
func editTaskParamsToPB(p api.EditTaskParams) *pb.EditTaskRequest {
	return &pb.EditTaskRequest{
		Id:               p.ID,
		SavePath:         p.SavePath,
		ChunkCount:       int32(p.ChunkCount),
		Priority:         int32(p.Priority),
		Mirrors:          slices.Clone(p.Mirrors),
		BtTrackers:       slices.Clone(p.BTTrackers),
		Auth:             authToPB(p.Auth),
		ScheduledStartAt: formatTime(p.ScheduledStartAt),
		ScheduledStopAt:  formatTime(p.ScheduledStopAt),
		Group:            p.Group,
		DownloadLimitKib: int32(p.DownloadLimitKiB),
		UploadLimitKib:   int32(p.UploadLimitKiB),
	}
}

// editTaskParamsFromPB 把 proto 请求转回编辑任务参数。
func editTaskParamsFromPB(r *pb.EditTaskRequest) *api.EditTaskParams {
	if r == nil {
		return &api.EditTaskParams{}
	}
	return &api.EditTaskParams{
		ID:               r.GetId(),
		SavePath:         r.GetSavePath(),
		ChunkCount:       int(r.GetChunkCount()),
		Priority:         int(r.GetPriority()),
		Mirrors:          slices.Clone(r.GetMirrors()),
		BTTrackers:       nilIfEmptyStrings(r.GetBtTrackers()),
		Auth:             authFromPB(r.GetAuth()),
		ScheduledStartAt: parseTime(r.GetScheduledStartAt()),
		ScheduledStopAt:  parseTime(r.GetScheduledStopAt()),
		Group:            r.GetGroup(),
		DownloadLimitKiB: int(r.GetDownloadLimitKib()),
		UploadLimitKiB:   int(r.GetUploadLimitKib()),
	}
}

// taskToPB 把任务转成 proto 消息。
func taskToPB(t *api.Task) *pb.Task {
	if t == nil {
		return nil
	}
	return &pb.Task{
		Id:               t.ID,
		Url:              t.URL,
		SavePath:         t.SavePath,
		Protocol:         t.Protocol,
		TotalSize:        t.TotalSize,
		Downloaded:       t.Downloaded,
		SupportRange:     t.SupportRange,
		Etag:             t.ETag,
		LastModified:     t.LastModified,
		DigestAlgorithm:  t.DigestAlgorithm,
		Digest:           t.Digest,
		IsAllocated:      t.IsAllocated,
		ChunkCount:       int32(t.ChunkCount),
		MinChunkSize:     t.MinChunkSize,
		ChunkProgress:    slices.Clone(t.ChunkProgress),
		ChunkRanges:      slices.Clone(t.ChunkRanges),
		Status:           statusToPB[t.Status],
		AuthData:         t.AuthData,
		ErrorMessage:     t.ErrorMessage,
		ErrorKind:        t.ErrorKind,
		CreatedAt:        formatTime(t.CreatedAt),
		UpdatedAt:        formatTime(t.UpdatedAt),
		CompletedAt:      formatTime(t.CompletedAt),
		BtFile:           t.BTFile,
		Priority:         int32(t.Priority),
		SchedPolicy:      t.SchedPolicy,
		EtaSeconds:       t.ETASeconds,
		EtaLow:           t.ETALow,
		EtaHigh:          t.ETAHigh,
		Mirrors:          slices.Clone(t.Mirrors),
		BtSequential:     t.BTSequential,
		BtFiles:          slices.Clone(t.BTFiles),
		BtTrackers:       slices.Clone(t.BTTrackers),
		BtUploaded:       t.BTUploaded,
		BtForceSeeding:   t.BTForceSeeding,
		BtSeedStopped:    t.BTSeedStopped,
		FinalUrl:         t.FinalURL,
		ScheduledStartAt: formatTime(t.ScheduledStartAt),
		ScheduledStopAt:  formatTime(t.ScheduledStopAt),
		Group:            t.Group,
		DownloadLimitKib: int32(t.DownloadLimitKiB),
		UploadLimitKib:   int32(t.UploadLimitKiB),
	}
}

// taskFromPB 把 proto 消息转回任务。
func taskFromPB(t *pb.Task) *api.Task {
	if t == nil {
		return nil
	}
	return &api.Task{
		ID:               t.GetId(),
		URL:              t.GetUrl(),
		SavePath:         t.GetSavePath(),
		Protocol:         t.GetProtocol(),
		TotalSize:        t.GetTotalSize(),
		Downloaded:       t.GetDownloaded(),
		SupportRange:     t.GetSupportRange(),
		ETag:             t.GetEtag(),
		LastModified:     t.GetLastModified(),
		DigestAlgorithm:  t.GetDigestAlgorithm(),
		Digest:           t.GetDigest(),
		IsAllocated:      t.GetIsAllocated(),
		ChunkCount:       int(t.GetChunkCount()),
		MinChunkSize:     t.GetMinChunkSize(),
		ChunkProgress:    nilIfEmpty(t.GetChunkProgress()),
		ChunkRanges:      nilIfEmpty(t.GetChunkRanges()),
		Status:           statusFromPB[t.GetStatus()],
		AuthData:         t.GetAuthData(),
		ErrorMessage:     t.GetErrorMessage(),
		ErrorKind:        t.GetErrorKind(),
		CreatedAt:        parseTime(t.GetCreatedAt()),
		UpdatedAt:        parseTime(t.GetUpdatedAt()),
		CompletedAt:      parseTime(t.GetCompletedAt()),
		BTFile:           t.GetBtFile(),
		Priority:         int(t.GetPriority()),
		SchedPolicy:      t.GetSchedPolicy(),
		ETASeconds:       t.GetEtaSeconds(),
		ETALow:           t.GetEtaLow(),
		ETAHigh:          t.GetEtaHigh(),
		Mirrors:          nilIfEmptyStrings(t.GetMirrors()),
		BTSequential:     t.GetBtSequential(),
		BTFiles:          nilIfEmptyStrings(t.GetBtFiles()),
		BTTrackers:       nilIfEmptyStrings(t.GetBtTrackers()),
		BTUploaded:       t.GetBtUploaded(),
		BTForceSeeding:   t.GetBtForceSeeding(),
		BTSeedStopped:    t.GetBtSeedStopped(),
		FinalURL:         t.GetFinalUrl(),
		ScheduledStartAt: parseTime(t.GetScheduledStartAt()),
		ScheduledStopAt:  parseTime(t.GetScheduledStopAt()),
		Group:            t.GetGroup(),
		DownloadLimitKiB: int(t.GetDownloadLimitKib()),
		UploadLimitKiB:   int(t.GetUploadLimitKib()),
	}
}

// settingsToPB 把设置转成 proto 消息。
func settingsToPB(s api.Settings) *pb.Settings {
	return &pb.Settings{
		DefaultSaveDir:            s.DefaultSaveDir,
		DefaultThreads:            int32(s.DefaultThreads),
		MinChunkSize:              s.MinChunkSize,
		UserAgent:                 s.UserAgent,
		Cookies:                   s.Cookies,
		FtpPassive:                s.FTPPassive,
		Prealloc:                  s.Prealloc,
		TaskSort:                  sortToPB[s.TaskSort],
		ProxyMode:                 proxyToPB[s.ProxyMode],
		ProxyUrl:                  s.ProxyURL,
		ProxyBypass:               s.ProxyBypass,
		ProxyAutoConfigUrl:        s.ProxyAutoConfigURL,
		LimitEnabled:              s.LimitEnabled,
		DownloadLimitKib:          int32(s.DownloadLimitKiB),
		UploadLimitKib:            int32(s.UploadLimitKiB),
		LightMode:                 s.LightMode,
		MaxConcurrent:             int32(s.MaxConcurrent),
		MaxRetries:                int32(s.MaxRetries),
		StallTimeoutSec:           int32(s.StallTimeoutSec),
		AutoStart:                 s.AutoStart,
		StartMinimized:            s.StartMinimized,
		ResumeOnStartup:           s.ResumeOnStartup,
		ConfirmBeforeExit:         s.ConfirmBeforeExit,
		DesktopNotifications:      s.DesktopNotifications,
		ClipboardWatch:            s.ClipboardWatch,
		PostDownloadAction:        s.PostDownloadAction,
		PostDownloadScript:        s.PostDownloadScript,
		LogLevel:                  s.LogLevel,
		Language:                  s.Language,
		BtPort:                    int32(s.BTPort),
		BtMaxPeers:                int32(s.BTMaxPeers),
		BtDownloadLimitKib:        int32(s.BTDownloadLimitKiB),
		BtUploadLimitKib:          int32(s.BTUploadLimitKiB),
		BtDht:                     s.BTDHT,
		BtPex:                     s.BTPEX,
		BtSeedRatio:               s.BTSeedRatio,
		BtSeedTimeLimitMin:        int32(s.BTSeedTimeLimitMin),
		BtMaxSeeding:              int32(s.BTMaxSeeding),
		BtMaxUploading:            int32(s.BTMaxUploading),
		BtSeedRotateMin:           int32(s.BTSeedRotateMin),
		BtSeedMinDwellMin:         int32(s.BTSeedMinDwellMin),
		BtMaxConcurrent:           int32(s.BTMaxConcurrent),
		BtTrackers:                s.BTTrackers,
		BtMaxUnverifiedMib:        int32(s.BTMaxUnverifiedMiB),
		BtMaxPeerReqKib:           int32(s.BTMaxPeerReqKiB),
		BtPeersHighWater:          int32(s.BTPeersHighWater),
		BtEncryption:              s.BTEncryption,
		BtHttpTracker:             s.BTHTTPTracker,
		BtUdpTracker:              s.BTUDPTracker,
		BtIpv6Mode:                s.BTIPv6Mode,
		BtLocalDiscovery:          s.BTLocalDiscovery,
		BtUtp:                     s.BTUTP,
		BtUpnp:                    s.BTUPnP,
		AdaptiveEnabled:           s.AdaptiveEnabled,
		AdaptiveConcurrency:       s.AdaptiveConcurrency,
		AdaptiveRetry:             s.AdaptiveRetry,
		MultiSource:               s.MultiSource,
		BandwidthBroker:           s.BandwidthBroker,
		AdaptiveMinConcurrency:    int32(s.AdaptiveMinConcurrency),
		AdaptiveMaxConcurrency:    int32(s.AdaptiveMaxConcurrency),
		BandwidthBtDownloadWeight: int32(s.BandwidthBTDownloadWeight),
		BandwidthBtUploadWeight:   int32(s.BandwidthBTUploadWeight),
		BandwidthSchedule:         s.BandwidthSchedule,
		RemoteEnabled:             s.RemoteEnabled,
		RemoteMode:                s.RemoteMode,
		RemoteHost:                s.RemoteHost,
		RemotePort:                int32(s.RemotePort),
		RemoteStaticDir:           s.RemoteStaticDir,
		RemoteTlsCert:             s.RemoteTLSCert,
		RemoteTlsKey:              s.RemoteTLSKey,
		RemoteOauthConfig:         s.RemoteOAuthConfig,
	}
}

// settingsFromPB 把 proto 消息转回设置。
func settingsFromPB(s *pb.Settings) api.Settings {
	if s == nil {
		return api.Settings{}
	}
	return api.Settings{
		DefaultSaveDir:            s.GetDefaultSaveDir(),
		DefaultThreads:            int(s.GetDefaultThreads()),
		MinChunkSize:              s.GetMinChunkSize(),
		UserAgent:                 s.GetUserAgent(),
		Cookies:                   s.GetCookies(),
		FTPPassive:                s.GetFtpPassive(),
		Prealloc:                  s.GetPrealloc(),
		TaskSort:                  sortFromPB[s.GetTaskSort()],
		ProxyMode:                 proxyFromPB[s.GetProxyMode()],
		ProxyURL:                  s.GetProxyUrl(),
		ProxyBypass:               s.GetProxyBypass(),
		ProxyAutoConfigURL:        s.GetProxyAutoConfigUrl(),
		LimitEnabled:              s.GetLimitEnabled(),
		DownloadLimitKiB:          int(s.GetDownloadLimitKib()),
		UploadLimitKiB:            int(s.GetUploadLimitKib()),
		LightMode:                 s.GetLightMode(),
		MaxConcurrent:             int(s.GetMaxConcurrent()),
		MaxRetries:                int(s.GetMaxRetries()),
		StallTimeoutSec:           int(s.GetStallTimeoutSec()),
		AutoStart:                 s.GetAutoStart(),
		StartMinimized:            s.GetStartMinimized(),
		ResumeOnStartup:           s.GetResumeOnStartup(),
		ConfirmBeforeExit:         s.GetConfirmBeforeExit(),
		DesktopNotifications:      s.GetDesktopNotifications(),
		ClipboardWatch:            s.GetClipboardWatch(),
		PostDownloadAction:        s.GetPostDownloadAction(),
		PostDownloadScript:        s.GetPostDownloadScript(),
		LogLevel:                  s.GetLogLevel(),
		Language:                  s.GetLanguage(),
		BTPort:                    int(s.GetBtPort()),
		BTMaxPeers:                int(s.GetBtMaxPeers()),
		BTDownloadLimitKiB:        int(s.GetBtDownloadLimitKib()),
		BTUploadLimitKiB:          int(s.GetBtUploadLimitKib()),
		BTDHT:                     s.GetBtDht(),
		BTPEX:                     s.GetBtPex(),
		BTSeedRatio:               s.GetBtSeedRatio(),
		BTSeedTimeLimitMin:        int(s.GetBtSeedTimeLimitMin()),
		BTMaxSeeding:              int(s.GetBtMaxSeeding()),
		BTMaxUploading:            int(s.GetBtMaxUploading()),
		BTSeedRotateMin:           int(s.GetBtSeedRotateMin()),
		BTSeedMinDwellMin:         int(s.GetBtSeedMinDwellMin()),
		BTMaxConcurrent:           int(s.GetBtMaxConcurrent()),
		BTTrackers:                s.GetBtTrackers(),
		BTMaxUnverifiedMiB:        int(s.GetBtMaxUnverifiedMib()),
		BTMaxPeerReqKiB:           int(s.GetBtMaxPeerReqKib()),
		BTPeersHighWater:          int(s.GetBtPeersHighWater()),
		BTEncryption:              s.GetBtEncryption(),
		BTHTTPTracker:             s.GetBtHttpTracker(),
		BTUDPTracker:              s.GetBtUdpTracker(),
		BTIPv6Mode:                s.GetBtIpv6Mode(),
		BTLocalDiscovery:          s.GetBtLocalDiscovery(),
		BTUTP:                     s.GetBtUtp(),
		BTUPnP:                    s.GetBtUpnp(),
		AdaptiveEnabled:           s.GetAdaptiveEnabled(),
		AdaptiveConcurrency:       s.GetAdaptiveConcurrency(),
		AdaptiveRetry:             s.GetAdaptiveRetry(),
		MultiSource:               s.GetMultiSource(),
		BandwidthBroker:           s.GetBandwidthBroker(),
		AdaptiveMinConcurrency:    int(s.GetAdaptiveMinConcurrency()),
		AdaptiveMaxConcurrency:    int(s.GetAdaptiveMaxConcurrency()),
		BandwidthBTDownloadWeight: int(s.GetBandwidthBtDownloadWeight()),
		BandwidthBTUploadWeight:   int(s.GetBandwidthBtUploadWeight()),
		BandwidthSchedule:         s.GetBandwidthSchedule(),
		RemoteEnabled:             s.GetRemoteEnabled(),
		RemoteMode:                s.GetRemoteMode(),
		RemoteHost:                s.GetRemoteHost(),
		RemotePort:                int(s.GetRemotePort()),
		RemoteStaticDir:           s.GetRemoteStaticDir(),
		RemoteTLSCert:             s.GetRemoteTlsCert(),
		RemoteTLSKey:              s.GetRemoteTlsKey(),
		RemoteOAuthConfig:         s.GetRemoteOauthConfig(),
	}
}

// ---- 远程 HTTP 服务管理 DTO ----

func remoteBuiltinConfigToPB(c api.RemoteBuiltinConfig) *pb.RemoteBuiltinConfig {
	return &pb.RemoteBuiltinConfig{
		Username: c.Username,
		Password: c.Password,
		Disabled: c.Disabled,
	}
}

func remoteBuiltinConfigFromPB(c *pb.RemoteBuiltinConfig) api.RemoteBuiltinConfig {
	if c == nil {
		return api.RemoteBuiltinConfig{}
	}
	return api.RemoteBuiltinConfig{
		Username: c.GetUsername(),
		Password: c.GetPassword(),
		Disabled: c.GetDisabled(),
	}
}

func oauthBindingListToPB(l api.OAuthBindingList) *pb.OAuthBindingList {
	out := &pb.OAuthBindingList{}
	for _, b := range l.Bindings {
		out.Bindings = append(out.Bindings, &pb.OAuthBinding{
			Provider: b.Provider, Subject: b.Subject, Username: b.Username,
		})
	}
	return out
}

func oauthBindingListFromPB(l *pb.OAuthBindingList) api.OAuthBindingList {
	if l == nil {
		return api.OAuthBindingList{}
	}
	out := api.OAuthBindingList{}
	for _, b := range l.GetBindings() {
		out.Bindings = append(out.Bindings, api.OAuthBinding{
			Provider: b.GetProvider(), Subject: b.GetSubject(),
			Username: b.GetUsername(),
		})
	}
	return out
}

func oauthBindingDeleteToPB(d api.OAuthBindingDelete) *pb.OAuthBindingDelete {
	return &pb.OAuthBindingDelete{Provider: d.Provider, Subject: d.Subject}
}

func oauthBindingDeleteFromPB(d *pb.OAuthBindingDelete) api.OAuthBindingDelete {
	if d == nil {
		return api.OAuthBindingDelete{}
	}
	return api.OAuthBindingDelete{Provider: d.GetProvider(), Subject: d.GetSubject()}
}

// authToPB 把凭据转成 proto 消息。
func authToPB(a api.AuthOptions) *pb.AuthOptions {
	return &pb.AuthOptions{
		Username:           a.Username,
		Password:           a.Password,
		UserAgent:          a.UserAgent,
		Cookies:            a.Cookies,
		Referer:            a.Referer,
		Headers:            a.Headers,
		FtpPassive:         a.FTPPassive,
		InsecureSkipVerify: a.InsecureSkipVerify,
		ProxyMode:          proxyToPB[a.ProxyMode],
		ProxyUrl:           a.ProxyURL,
		ProxyBypass:        a.ProxyBypass,
		ProxyAutoConfigUrl: a.ProxyAutoConfigURL,
	}
}

// authFromPB 把 proto 消息转回凭据。
func authFromPB(a *pb.AuthOptions) api.AuthOptions {
	if a == nil {
		return api.AuthOptions{}
	}
	return api.AuthOptions{
		Username:           a.GetUsername(),
		Password:           a.GetPassword(),
		UserAgent:          a.GetUserAgent(),
		Cookies:            a.GetCookies(),
		Referer:            a.GetReferer(),
		Headers:            a.GetHeaders(),
		FTPPassive:         a.GetFtpPassive(),
		InsecureSkipVerify: a.GetInsecureSkipVerify(),
		ProxyMode:          proxyFromPB[a.GetProxyMode()],
		ProxyURL:           a.GetProxyUrl(),
		ProxyBypass:        a.GetProxyBypass(),
		ProxyAutoConfigURL: a.GetProxyAutoConfigUrl(),
	}
}

// addTaskInputToPB 把「添加下载任务」的入参转成 proto 请求。
func addTaskInputToPB(in *api.AddTaskInput) *pb.AddTaskRequest {
	if in == nil {
		return &pb.AddTaskRequest{}
	}
	return &pb.AddTaskRequest{
		Url:              in.URL,
		SavePath:         in.SavePath,
		Protocol:         kindToPB[in.Protocol],
		Auth:             authToPB(in.Auth),
		ChunkCount:       int32(in.ChunkCount),
		MinChunkSize:     in.MinChunkSize,
		Priority:         int32(in.Priority),
		Mirrors:          slices.Clone(in.Mirrors),
		BtSequential:     in.BTSequential,
		BtFiles:          slices.Clone(in.BTFiles),
		ScheduledStartAt: formatTime(in.ScheduledStartAt),
		ScheduledStopAt:  formatTime(in.ScheduledStopAt),
		Group:            in.Group,
		DownloadLimitKib: int32(in.DownloadLimitKiB),
		UploadLimitKib:   int32(in.UploadLimitKiB),
	}
}

// addTaskInputFromPB 把 proto 请求转回「添加下载任务」的入参。
func addTaskInputFromPB(r *pb.AddTaskRequest) *api.AddTaskInput {
	if r == nil {
		return &api.AddTaskInput{}
	}
	return &api.AddTaskInput{
		URL:              r.GetUrl(),
		SavePath:         r.GetSavePath(),
		Protocol:         kindFromPB[r.GetProtocol()],
		Auth:             authFromPB(r.GetAuth()),
		ChunkCount:       int(r.GetChunkCount()),
		MinChunkSize:     r.GetMinChunkSize(),
		Priority:         int(r.GetPriority()),
		Mirrors:          nilIfEmptyStrings(r.GetMirrors()),
		BTSequential:     r.GetBtSequential(),
		BTFiles:          nilIfEmptyStrings(r.GetBtFiles()),
		ScheduledStartAt: parseTime(r.GetScheduledStartAt()),
		ScheduledStopAt:  parseTime(r.GetScheduledStopAt()),
		Group:            r.GetGroup(),
		DownloadLimitKiB: int(r.GetDownloadLimitKib()),
		UploadLimitKiB:   int(r.GetUploadLimitKib()),
	}
}

// btDetailToPB 把 BT 详情转成 proto 消息。
func btDetailToPB(d *api.BTDetail) *pb.BTDetail {
	if d == nil {
		return nil
	}
	files := make([]*pb.FileProgress, 0, len(d.Files))
	for _, f := range d.Files {
		files = append(files, &pb.FileProgress{
			Path:      f.Path,
			Length:    f.Length,
			Completed: f.Completed,
			Selected:  f.Selected,
		})
	}
	buckets := make([]uint32, 0, len(d.PieceBuckets))
	for _, b := range d.PieceBuckets {
		buckets = append(buckets, uint32(b))
	}
	completeBuckets := make([]uint32, 0, len(d.CompletePieceBuckets))
	for _, b := range d.CompletePieceBuckets {
		completeBuckets = append(completeBuckets, uint32(b))
	}
	peers := make([]*pb.PeerInfo, 0, len(d.PeerList))
	for _, p := range d.PeerList {
		peers = append(peers, &pb.PeerInfo{
			Addr:       p.Addr,
			Source:     p.Source,
			Network:    p.Network,
			DownBps:    p.DownBPS,
			UpBps:      p.UpBPS,
			Downloaded: p.Downloaded,
			Uploaded:   p.Uploaded,
			Pieces:     int32(p.Pieces),
		})
	}
	trackerStatuses := make([]*pb.TrackerStatus, 0, len(d.TrackerStatuses))
	for _, ts := range d.TrackerStatuses {
		trackerStatuses = append(trackerStatuses, &pb.TrackerStatus{
			Url:       ts.URL,
			Status:    ts.Status,
			Message:   ts.Message,
			Successes: int32(ts.Successes),
			Failures:  int32(ts.Failures),
		})
	}
	return &pb.BTDetail{
		Name:                 d.Name,
		InfoHash:             d.InfoHash,
		Total:                d.Total,
		Downloaded:           d.Downloaded,
		Uploaded:             d.Uploaded,
		SpeedBps:             d.SpeedBPS,
		UploadBps:            d.UploadBPS,
		Peers:                int32(d.Peers),
		TotalPeers:           int32(d.TotalPeers),
		Seeders:              int32(d.Seeders),
		Leechers:             int32(d.Leechers),
		PieceLength:          d.PieceLength,
		Pieces:               int32(d.Pieces),
		PiecesDone:           int32(d.PiecesDone),
		PieceBuckets:         buckets,
		CompletePieceBuckets: completeBuckets,
		Seeding:              d.Seeding,
		Complete:             d.Complete,
		Files:                files,
		Trackers:             slices.Clone(d.Trackers),
		TrackerStatuses:      trackerStatuses,
		PeerList:             peers,
		State:                d.State,
	}
}

// btDetailFromPB 把 proto 消息转回 BT 详情。
func btDetailFromPB(d *pb.BTDetail) *api.BTDetail {
	if d == nil {
		return nil
	}
	files := make([]api.FileProgress, 0, len(d.GetFiles()))
	for _, f := range d.GetFiles() {
		files = append(files, api.FileProgress{
			Path:      f.GetPath(),
			Length:    f.GetLength(),
			Completed: f.GetCompleted(),
			Selected:  f.GetSelected(),
		})
	}
	buckets := make([]uint8, 0, len(d.GetPieceBuckets()))
	for _, b := range d.GetPieceBuckets() {
		buckets = append(buckets, uint8(b))
	}
	completeBuckets := make([]uint8, 0, len(d.GetCompletePieceBuckets()))
	for _, b := range d.GetCompletePieceBuckets() {
		completeBuckets = append(completeBuckets, uint8(b))
	}
	peers := make([]api.PeerInfo, 0, len(d.GetPeerList()))
	for _, p := range d.GetPeerList() {
		peers = append(peers, api.PeerInfo{
			Addr:       p.GetAddr(),
			Source:     p.GetSource(),
			Network:    p.GetNetwork(),
			DownBPS:    p.GetDownBps(),
			UpBPS:      p.GetUpBps(),
			Downloaded: p.GetDownloaded(),
			Uploaded:   p.GetUploaded(),
			Pieces:     int(p.GetPieces()),
		})
	}
	trackerStatuses := make([]api.TrackerStatus, 0, len(d.GetTrackerStatuses()))
	for _, ts := range d.GetTrackerStatuses() {
		trackerStatuses = append(trackerStatuses, api.TrackerStatus{
			URL:       ts.GetUrl(),
			Status:    ts.GetStatus(),
			Message:   ts.GetMessage(),
			Successes: int(ts.GetSuccesses()),
			Failures:  int(ts.GetFailures()),
		})
	}
	return &api.BTDetail{
		Name:                 d.GetName(),
		InfoHash:             d.GetInfoHash(),
		Total:                d.GetTotal(),
		Downloaded:           d.GetDownloaded(),
		Uploaded:             d.GetUploaded(),
		SpeedBPS:             d.GetSpeedBps(),
		UploadBPS:            d.GetUploadBps(),
		Peers:                int(d.GetPeers()),
		TotalPeers:           int(d.GetTotalPeers()),
		Seeders:              int(d.GetSeeders()),
		Leechers:             int(d.GetLeechers()),
		PieceLength:          d.GetPieceLength(),
		Pieces:               int(d.GetPieces()),
		PiecesDone:           int(d.GetPiecesDone()),
		PieceBuckets:         buckets,
		CompletePieceBuckets: completeBuckets,
		Seeding:              d.GetSeeding(),
		Complete:             d.GetComplete(),
		Files:                files,
		Trackers:             slices.Clone(d.GetTrackers()),
		TrackerStatuses:      trackerStatuses,
		PeerList:             peers,
		State:                d.GetState(),
	}
}

// eventToPB 把事件转成 proto 消息。
func eventToPB(e api.Event) *pb.Event {
	return &pb.Event{
		Why:             e.Why,
		Task:            taskToPB(e.Task),
		SpeedBps:        e.SpeedBPS,
		UploadBps:       e.UploadBPS,
		TotalDownloaded: e.TotalDownloaded,
		TotalUploaded:   e.TotalUploaded,
		EtaSeconds:      e.ETASeconds,
		EtaLow:          e.ETALow,
		EtaHigh:         e.ETAHigh,
	}
}

// eventFromPB 把 proto 消息转回事件。
func eventFromPB(e *pb.Event) api.Event {
	if e == nil {
		return api.Event{}
	}
	return api.Event{
		Why:             e.GetWhy(),
		Task:            taskFromPB(e.GetTask()),
		SpeedBPS:        e.GetSpeedBps(),
		UploadBPS:       e.GetUploadBps(),
		TotalDownloaded: e.GetTotalDownloaded(),
		TotalUploaded:   e.GetTotalUploaded(),
		ETASeconds:      e.GetEtaSeconds(),
		ETALow:          e.GetEtaLow(),
		ETAHigh:         e.GetEtaHigh(),
	}
}

// messageToPB 把契约层消息转成 proto 消息。
//
// 类别总是显式写进 kind 字段：载荷缺席时（oneof 未设置）类别不能丢。
//
// api.Message.Event 与 api.Message.ShowAddTask 都是指针，契约上允许为 nil
// （rpc 共享客户端的 dispatch 就显式判过 msg.Event != nil），所以载荷为
// nil 时**故意不设 oneof**，让对端能分辨「类别是 event」与「类别是 event
// 但没有事件载荷」——httpx 传输靠 JSON 的 omitempty 表达同一件事。
//
// 未知类别：只写 kind，载荷缺席。类别原样保留，不被悄悄改写成空串。
func messageToPB(m api.Message) *pb.Message {
	out := &pb.Message{Kind: string(m.Kind)}
	switch m.Kind {
	case api.MessageKindEvent:
		if m.Event == nil {
			return out
		}
		out.Payload = &pb.Message_Event{Event: eventToPB(*m.Event)}
	case api.MessageKindShow:
		out.Payload = &pb.Message_Show{Show: true}
	case api.MessageKindShowAddTask:
		if m.ShowAddTask == nil {
			return out
		}
		out.Payload = &pb.Message_ShowAddTask{ShowAddTask: &pb.ShowAddTaskParams{
			Url:     m.ShowAddTask.URL,
			Name:    m.ShowAddTask.Name,
			Ua:      m.ShowAddTask.UA,
			Cookies: m.ShowAddTask.Cookies,
			Headers: m.ShowAddTask.Headers,
		}}
	case api.MessageKindShowSettings:
		out.Payload = &pb.Message_ShowSettings{ShowSettings: true}
	case api.MessageKindLanguage:
		out.Payload = &pb.Message_Language{Language: m.Language}
	case api.MessageKindClose:
		out.Payload = &pb.Message_Close{Close: true}
	default:
		// 未知类别：载荷缺席，只保留 kind。
	}
	return out
}

// messageFromPB 把 proto 消息转回契约层消息。
//
// 类别取自 kind 字段，不从 oneof 的类型反推：载荷缺席时类别仍然要保留；
// 载荷类型与类别对不上时也以 kind 为准（kind 是显式的类别来源）。
// oneof 缺席时载荷保持 nil——这正是 messageToPB 表达「载荷缺席」的方式。
func messageFromPB(m *pb.Message) api.Message {
	if m == nil {
		return api.Message{}
	}
	out := api.Message{Kind: api.MessageKind(m.GetKind())}
	switch p := m.GetPayload().(type) {
	case *pb.Message_Event:
		if p.Event != nil {
			ev := eventFromPB(p.Event)
			out.Event = &ev
		}
	case *pb.Message_Show:
		// show 没有载荷，类别已经在 kind 里。
	case *pb.Message_ShowSettings:
		// show_settings 没有载荷，类别已经在 kind 里。
	case *pb.Message_ShowAddTask:
		out.ShowAddTask = &api.ShowAddTaskParams{
			URL:     p.ShowAddTask.GetUrl(),
			Name:    p.ShowAddTask.GetName(),
			UA:      p.ShowAddTask.GetUa(),
			Headers: p.ShowAddTask.GetHeaders(),
			Cookies: p.ShowAddTask.GetCookies(),
		}
	case *pb.Message_Language:
		out.Language = p.Language
	case *pb.Message_Close:
		// close 没有载荷，类别已经在 kind 里。
	}
	return out
}

// formatTime 把时间转成 RFC3339 字符串。
//
// 零值时间会格式化成 "0001-01-01T00:00:00Z"，而不是空串：proto3 的
// string 字段本来就没有「有值 / 没值」之分，用空串表达零值会让「零值」
// 和「没设置」混成一团。
func formatTime(t time.Time) string {
	return t.Format(time.RFC3339Nano)
}

// parseTime 解析 RFC3339 字符串；空串或非法值返回零值。
func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// nilIfEmpty 把空切片归一成 nil。
//
// proto3 的 repeated 字段在空的时候不上线传输，反序列化后必然是 nil。
// 归一之后「空切片」和「nil」在契约层就是同一件事，只在这一处处理。
func nilIfEmpty(v []int64) []int64 {
	if len(v) == 0 {
		return nil
	}
	return slices.Clone(v)
}

func nilIfEmptyStrings(v []string) []string {
	if len(v) == 0 {
		return nil
	}
	return slices.Clone(v)
}

// probeResultToPB 把体积/BT 文件预览探测结果转成 proto 响应。
func probeResultToPB(p *api.ProbeResult) *pb.ProbeResponse {
	if p == nil {
		return &pb.ProbeResponse{}
	}
	res := &pb.ProbeResponse{
		TotalSize: p.TotalSize,
		Filename:  p.Filename,
		BtName:    p.BTName,
	}
	if len(p.BTFiles) > 0 {
		res.BtFiles = make([]*pb.BTFileEntry, 0, len(p.BTFiles))
		for _, f := range p.BTFiles {
			res.BtFiles = append(res.BtFiles, &pb.BTFileEntry{Path: f.Path, Length: f.Length})
		}
	}
	return res
}

// probeResultFromPB 把 proto 响应转回体积/BT 文件预览探测结果。
func probeResultFromPB(r *pb.ProbeResponse) *api.ProbeResult {
	if r == nil {
		return &api.ProbeResult{}
	}
	out := &api.ProbeResult{
		TotalSize: r.GetTotalSize(),
		Filename:  r.GetFilename(),
		BTName:    r.GetBtName(),
	}
	if files := r.GetBtFiles(); len(files) > 0 {
		out.BTFiles = make([]api.BTFileEntry, 0, len(files))
		for _, f := range files {
			if f == nil {
				continue
			}
			out.BTFiles = append(out.BTFiles, api.BTFileEntry{Path: f.GetPath(), Length: f.GetLength()})
		}
	}
	return out
}
