// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package api 是托盘、引擎与 UI 进程之间的契约层：只包含与传输
// 无关的词汇表（枚举取值）与 DTO（请求/响应数据结构）。
//
// 本包是叶子包，只依赖 internal/urlkind 与标准库，因此可以被
// 传输层（internal/rpc 及其 httpx/grpcx 实现）与业务侧
// （internal/appservice）同时引用，而不会形成依赖环。契约的
// 序列化形态（JSON / protobuf）由各传输实现自行决定。
package api

import "lgo_download_manager/internal/urlkind"

// ProtocolKind 是任务所属的传输协议。类型别名让 api 与 internal/protocol
// 共用同一个类型，跨层转换时不需要任何映射。
type ProtocolKind = urlkind.ProtocolKind

const (
	ProtoHTTP   = urlkind.ProtoHTTP
	ProtoHTTPS  = urlkind.ProtoHTTPS
	ProtoFTP    = urlkind.ProtoFTP
	ProtoWebDAV = urlkind.ProtoWebDAV
	ProtoBT     = urlkind.ProtoBT
)

// Status 反映 Task 的生命周期状态。取值与 internal/store 完全一致
// （首字母大写），appservice 的转换测试锁定两侧取值集合相同。
type Status string

const (
	StatusPending     Status = "Pending"
	StatusDownloading Status = "Downloading"
	StatusPaused      Status = "Paused"
	StatusSeeding     Status = "Seeding"
	StatusCompleted   Status = "Completed"
	StatusFailed      Status = "Failed"
	StatusFileLost    Status = "FileLost"
)

// StatusFilter 是 UI 侧边栏的任务筛选条件。
type StatusFilter string

const (
	FilterAll         StatusFilter = "all"
	FilterPending     StatusFilter = "pending"
	FilterDownloading StatusFilter = "downloading"
	FilterSeeding     StatusFilter = "seeding"
	FilterPaused      StatusFilter = "paused"
	FilterCompleted   StatusFilter = "completed"
	FilterFailed      StatusFilter = "failed"
	FilterFileLost    StatusFilter = "filelost"
)

// TaskSort 是任务列表的排序方式。
type TaskSort string

const (
	SortCreatedDesc   TaskSort = "created_desc"   // 按添加时间倒序（默认，最新的在前）
	SortCreatedAsc    TaskSort = "created_asc"    // 按添加时间正序（最老的在前）
	SortNameAsc       TaskSort = "name_asc"       // 按文件名正序（A-Z）
	SortNameDesc      TaskSort = "name_desc"      // 按文件名倒序（Z-A）
	SortCompletedDesc TaskSort = "completed_desc" // 按完成时间倒序（最近完成的在前）
	SortCompletedAsc  TaskSort = "completed_asc"  // 按完成时间正序（最早完成的在前）
)

// AllTaskSorts 列出所有可选排序选项，用于 UI 渲染。
func AllTaskSorts() []TaskSort {
	return []TaskSort{
		SortCreatedDesc, SortCreatedAsc,
		SortNameAsc, SortNameDesc,
		SortCompletedDesc, SortCompletedAsc,
	}
}

// ProxyMode 是代理模式。internal/protocol 那边是 iota 整数枚举，
// 这里用它的稳定字符串表示：字符串在 JSON 与 proto 枚举之间更好映射。
type ProxyMode string

const (
	ProxyModeSystem   ProxyMode = "system"
	ProxyModeDisabled ProxyMode = "disabled"
	ProxyModeManual   ProxyMode = "manual"
)

// 下载完成后动作的取值。空串表示不执行动作。
const (
	PostDownloadActionNone       = ""
	PostDownloadActionOpenFile   = "open_file"
	PostDownloadActionOpenFolder = "open_folder"
	PostDownloadActionRunScript  = "run_script"
	PostDownloadActionPlaySound  = "play_sound"
	PostDownloadActionExit       = "exit_app"
	PostDownloadActionShutdown   = "shutdown"
)

// AllPostDownloadActions 列出所有可选完成后动作。
func AllPostDownloadActions() []string {
	return []string{
		PostDownloadActionNone,
		PostDownloadActionOpenFile,
		PostDownloadActionOpenFolder,
		PostDownloadActionRunScript,
		PostDownloadActionPlaySound,
		PostDownloadActionExit,
		PostDownloadActionShutdown,
	}
}

// 远程 HTTP 服务模式。api 只暴露业务 API；api_static 额外托管前端静态资源
// （静态托管本身在后续阶段兑现，此处先登记取值）。
const (
	RemoteModeAPI       = "api"
	RemoteModeAPIStatic = "api_static"
)

// 远程 HTTP 服务的默认监听参数，与 store 层的迁移默认值保持一致。
// UI 侧只依赖契约层，因此默认值在这里也留一份公开常量。
const (
	DefaultRemoteHost = "127.0.0.1"
	DefaultRemotePort = 18710
	// RemoteSystemAuthEnv 由托盘在拉起引擎/UI 子进程时注入，供设置页显示
	// 「系统认证已启用」只读状态。真正开关仍是引擎 CLI -remote-system-auth。
	RemoteSystemAuthEnv = "LDM_REMOTE_SYSTEM_AUTH"
	// RemoteTrustProxyEnv 由托盘在拉起 UI 子进程时注入，供设置页显示
	// 「反代信任已启用」只读状态。真正开关仍是引擎 CLI -remote-trust-proxy。
	RemoteTrustProxyEnv = "LDM_REMOTE_TRUST_PROXY"
)

// AllRemoteModes 列出所有可选的远程服务模式，供 UI 渲染与归一校验共用。
func AllRemoteModes() []string {
	return []string{RemoteModeAPI, RemoteModeAPIStatic}
}

// BT 详情状态取值，与 internal/bittorrent 采样结果对齐。
const (
	BTStateMetadata    = "metadata"
	BTStateSearching   = "searching"
	BTStateStalled     = "stalled"
	BTStateDownloading = "downloading"
	BTStateCompleted   = "completed"
	BTStateSeeding     = "seeding"
)
