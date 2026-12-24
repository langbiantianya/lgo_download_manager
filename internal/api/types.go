// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package api

import "time"

// Task 是任务的对外视图，字段与 internal/store.Task 一一对应。
type Task struct {
	ID              string    `json:"id"`
	URL             string    `json:"url"`
	SavePath        string    `json:"save_path"`
	Protocol        string    `json:"protocol"`
	TotalSize       int64     `json:"total_size"`
	Downloaded      int64     `json:"downloaded"`
	SupportRange    bool      `json:"support_range"`
	ETag            string    `json:"etag"`
	LastModified    string    `json:"last_modified"`
	DigestAlgorithm string    `json:"digest_algorithm,omitempty"`
	Digest          string    `json:"digest,omitempty"`
	IsAllocated     bool      `json:"is_allocated"`
	ChunkCount      int       `json:"chunk_count"`
	MinChunkSize    int64     `json:"min_chunk_size"`
	ChunkProgress   []int64   `json:"chunk_progress"`
	ChunkRanges     []int64   `json:"chunk_ranges"`
	Status          Status    `json:"status"`
	AuthData        string    `json:"auth_data"`
	ErrorMessage    string    `json:"error_message"`
	ErrorKind       string    `json:"error_kind,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	CompletedAt     time.Time `json:"completed_at"`
	BTFile          string    `json:"bt_file,omitempty"`
	Priority        int       `json:"priority"`
	SchedPolicy     string    `json:"sched_policy,omitempty"`
	Mirrors         []string  `json:"mirrors,omitempty"`
	BTSequential    bool      `json:"bt_sequential,omitempty"`
	BTFiles         []string  `json:"bt_files,omitempty"`
	BTTrackers      []string  `json:"bt_trackers,omitempty"`
	BTUploaded      int64     `json:"bt_uploaded,omitempty"`
	BTForceSeeding  bool      `json:"bt_force_seeding,omitempty"`
	BTSeedStopped   bool      `json:"bt_seed_stopped,omitempty"`
	FinalURL        string    `json:"final_url,omitempty"`
	// ScheduledStartAt / ScheduledStopAt 是单次定时开始/暂停计划时间；
	// 零值表示未设置，触发后由引擎清空。
	ScheduledStartAt time.Time `json:"scheduled_start_at,omitempty"`
	ScheduledStopAt  time.Time `json:"scheduled_stop_at,omitempty"`
	// Group 是用户自定义的任务分组/分类名；空串表示未分组。
	Group string `json:"group,omitempty"`
	// DownloadLimitKiB / UploadLimitKiB 是单任务限速（KiB/s，0 表示不限速）。
	// 下载限速对 HTTP/FTP/WebDAV 与 BT 下载生效；上传限速仅对 BT 上传/做种
	// 生效。与全局限速同时存在时取更严格的那个。
	DownloadLimitKiB int   `json:"download_limit_kib,omitempty"`
	UploadLimitKiB   int   `json:"upload_limit_kib,omitempty"`
	ETASeconds       int64 `json:"eta_seconds,omitempty"`
	ETALow           int64 `json:"eta_low,omitempty"`
	ETAHigh          int64 `json:"eta_high,omitempty"`
}

// Settings 是权威设置快照，字段与 internal/store.Settings 一一对应。
type Settings struct {
	DefaultSaveDir     string    `json:"default_save_dir"`
	DefaultThreads     int       `json:"default_threads"`
	MinChunkSize       int64     `json:"min_chunk_size"`
	UserAgent          string    `json:"user_agent"`
	Cookies            string    `json:"cookies"`
	FTPPassive         bool      `json:"ftp_passive"`
	Prealloc           bool      `json:"prealloc"`
	TaskSort           TaskSort  `json:"task_sort"`
	ProxyMode          ProxyMode `json:"proxy_mode"`
	ProxyURL           string    `json:"proxy_url"`
	ProxyBypass        string    `json:"proxy_bypass"`
	ProxyAutoConfigURL string    `json:"proxy_auto_config_url"`
	// LimitEnabled 控制是否应用全局上下行限速配置。限速数值本身始终
	// 持久化保存，关闭开关只表示不应用这些配置（运行期限速按不限速处理）。
	LimitEnabled bool `json:"limit_enabled"`
	// DownloadLimitKiB 是全局下行限速（KiB/s，0=不限速），HTTP/FTP/WebDAV
	// 与 BT 下载共享同一份下行预算。
	DownloadLimitKiB int `json:"download_limit_kib"`
	// UploadLimitKiB 是全局上行限速（KiB/s，0=不限速），与
	// DownloadLimitKiB 彼此独立，约束所有上行流量（BT 上传/做种）。
	UploadLimitKiB  int  `json:"upload_limit_kib"`
	LightMode       bool `json:"light_mode"`
	MaxConcurrent   int  `json:"max_concurrent"`
	MaxRetries      int  `json:"max_retries"`
	StallTimeoutSec int  `json:"stall_timeout_sec"`
	AutoStart       bool `json:"auto_start"`
	// StartMinimized 控制启动时是否只保留托盘与后台任务、不拉起主窗口。
	StartMinimized bool `json:"start_minimized"`
	// ResumeOnStartup 控制引擎启动时是否自动恢复上次未完成的下载。
	ResumeOnStartup bool `json:"resume_on_startup"`
	// ConfirmBeforeExit 控制仍有活动下载时退出前是否弹确认。
	ConfirmBeforeExit bool `json:"confirm_before_exit"`
	// DesktopNotifications 控制任务完成/失败时是否显示系统桌面通知。
	DesktopNotifications bool `json:"desktop_notifications"`
	// ClipboardWatch 控制是否监视剪贴板中的下载链接并自动打开新建任务窗口。
	ClipboardWatch bool `json:"clipboard_watch"`
	// PostDownloadAction 控制任务完成后执行的动作；空串表示无动作。
	PostDownloadAction string `json:"post_download_action"`
	// PostDownloadScript 是 run_script 动作的脚本路径。
	PostDownloadScript string `json:"post_download_script"`
	// LogLevel 是运行期日志级别（debug/info/warn/error）。
	LogLevel string `json:"log_level"`
	Language string `json:"language"`
	// RpcTransport 是 UI 与业务进程之间使用的连接协议（grpc / http）。
	// 业务进程每次只启动这一种协议服务；修改后下次打开界面生效。
	RpcTransport string `json:"rpc_transport"`
	BTPort       int    `json:"bt_port"`
	BTMaxPeers   int    `json:"bt_max_peers"`
	// BTDownloadLimitKiB / BTUploadLimitKiB 仅为旧数据/契约兼容保留，
	// 不再作为独立限速生效（见 DownloadLimitKiB / UploadLimitKiB）。
	BTDownloadLimitKiB int     `json:"bt_download_limit_kib"`
	BTUploadLimitKiB   int     `json:"bt_upload_limit_kib"`
	BTDHT              bool    `json:"bt_dht"`
	BTPEX              bool    `json:"bt_pex"`
	BTSeedRatio        float64 `json:"bt_seed_ratio"`
	BTSeedTimeLimitMin int     `json:"bt_seed_time_limit_min"`
	BTMaxSeeding       int     `json:"bt_max_seeding"`
	// BTMaxUploading 是同时上传的做种任务数上限（含手动恢复做种的种子）。
	BTMaxUploading int `json:"bt_max_uploading"`
	// BTSeedRotateMin 是做种上传名额的轮换间隔（分钟，0=关闭轮换）。
	BTSeedRotateMin int `json:"bt_seed_rotate_min"`
	// BTSeedMinDwellMin 是最短驻留时间（分钟，0=不保护）。
	BTSeedMinDwellMin int    `json:"bt_seed_min_dwell_min"`
	BTMaxConcurrent   int    `json:"bt_max_concurrent"`
	BTTrackers        string `json:"bt_trackers"`
	// 以下三项是 BT 客户端内存相关参数:未校验数据上限(MiB)、
	// 每连接请求缓冲上限(KiB)、每种子候选 peer 地址上限。
	BTMaxUnverifiedMiB int `json:"bt_max_unverified_mib"`
	BTMaxPeerReqKiB    int `json:"bt_max_peer_req_kib"`
	BTPeersHighWater   int `json:"bt_peers_high_water"`
	// BT 高级网络与安全选项：协议混淆/加密策略、HTTP/UDP tracker 开关、
	// IPv4/IPv6 模式、本地服务发现（LSD）与 uTP 传输开关。
	BTEncryption     string `json:"bt_encryption"`
	BTHTTPTracker    bool   `json:"bt_http_tracker"`
	BTUDPTracker     bool   `json:"bt_udp_tracker"`
	BTIPv6Mode       string `json:"bt_ipv6_mode"`
	BTLocalDiscovery bool   `json:"bt_local_discovery"`
	BTUTP            bool   `json:"bt_utp"`
	BTUPnP           bool   `json:"bt_upnp"`

	// 自适应下载策略开关与并发边界（默认开启自适应）。
	AdaptiveEnabled           bool   `json:"adaptive_enabled"`
	AdaptiveConcurrency       bool   `json:"adaptive_concurrency"`
	AdaptiveRetry             bool   `json:"adaptive_retry"`
	MultiSource               bool   `json:"multi_source"`
	BandwidthBroker           bool   `json:"bandwidth_broker"`
	AdaptiveMinConcurrency    int    `json:"adaptive_min_concurrency"`
	AdaptiveMaxConcurrency    int    `json:"adaptive_max_concurrency"`
	BandwidthBTDownloadWeight int    `json:"bandwidth_bt_download_weight"`
	BandwidthBTUploadWeight   int    `json:"bandwidth_bt_upload_weight"`
	BandwidthSchedule         string `json:"bandwidth_schedule"`

	// ---- 远程 HTTP 服务 ----

	// RemoteEnabled 是否启用远程 HTTP 服务。
	RemoteEnabled bool `json:"remote_enabled"`
	// RemoteMode 服务模式：api（仅业务 API）/ api_static（含静态资源托管开关）。
	RemoteMode string `json:"remote_mode"`
	// RemoteHost 监听地址，默认 127.0.0.1；非回环绑定需强认证。
	RemoteHost string `json:"remote_host"`
	// RemotePort 监听端口。
	RemotePort int `json:"remote_port"`
	// RemoteStaticDir 前端静态资源根目录（api_static 模式托管）。
	RemoteStaticDir string `json:"remote_static_dir"`
	// RemoteTLSCert / RemoteTLSKey 是 TLS 终止使用的 PEM 证书/私钥路径；
	// 两者都为空表示明文 HTTP，只填一个视为配置错误。
	RemoteTLSCert string `json:"remote_tls_cert"`
	RemoteTLSKey  string `json:"remote_tls_key"`
	// RemoteOAuthConfig OAuth 配置 JSON（issuer/client_id/端点/claim 映射等）。
	RemoteOAuthConfig string `json:"remote_oauth_config"`
}

// AuthOptions 是随任务一起传递的凭据。字段与 internal/protocol.AuthOptions
// 对齐；ProxyMode 在契约层是字符串，见 vocab.go。
type AuthOptions struct {
	Username           string    `json:"username"`
	Password           string    `json:"password"`
	UserAgent          string    `json:"user_agent"`
	Cookies            string    `json:"cookies"`
	Referer            string    `json:"referer"`
	Headers            string    `json:"headers,omitempty"`
	FTPPassive         bool      `json:"ftp_passive"`
	InsecureSkipVerify bool      `json:"insecure_skip_verify,omitempty"`
	ProxyMode          ProxyMode `json:"proxy_mode"`
	ProxyURL           string    `json:"proxy_url"`
	ProxyBypass        string    `json:"proxy_bypass"`
	ProxyAutoConfigURL string    `json:"proxy_auto_config_url"`
}

// Event 是一条任务事件，语义与 internal/scheduler.Event 一致。
type Event struct {
	Why      string  `json:"why"`
	Task     *Task   `json:"task"`
	SpeedBPS float64 `json:"speed_bps"`
	// UploadBPS 是全局上传总速度（字节/秒），仅 why == "speed" 的事件
	// 有意义；该类事件的 SpeedBPS 是全局下载总速度且 Task 为 nil。
	UploadBPS float64 `json:"upload_bps"`
	// TotalDownloaded / TotalUploaded 是所有任务的累计下载量与累计上传量
	// （字节），仅 why == "speed" 的事件有意义。状态栏用它显示
	// 「下载总量 / 上传总量」。
	TotalDownloaded int64 `json:"total_downloaded"`
	TotalUploaded   int64 `json:"total_uploaded"`
	// ETA 与置信区间（秒），仅 progress 事件有意义。
	ETASeconds int64 `json:"eta_seconds,omitempty"`
	ETALow     int64 `json:"eta_low,omitempty"`
	ETAHigh    int64 `json:"eta_high,omitempty"`
}

// FileProgress 是种子内单个文件的进度。
type FileProgress struct {
	Path      string `json:"path"`
	Length    int64  `json:"length"`
	Completed int64  `json:"completed"`
	Selected  bool   `json:"selected"`
}

// PeerInfo 是当前已连接 peer 的实时快照。
type PeerInfo struct {
	Addr       string  `json:"addr"`
	Source     string  `json:"source"`
	Network    string  `json:"network"`
	DownBPS    float64 `json:"down_bps"`
	UpBPS      float64 `json:"up_bps"`
	Downloaded int64   `json:"downloaded"`
	Uploaded   int64   `json:"uploaded"`
	Pieces     int     `json:"pieces"`
}

// TrackerStatus 是单个 tracker 的最近 announce 状态。
type TrackerStatus struct {
	URL       string `json:"url"`
	Status    string `json:"status"`
	Message   string `json:"message,omitempty"`
	Successes int    `json:"successes"`
	Failures  int    `json:"failures"`
}

// BTDetail 是 BT 任务的实时详情快照。字段与 internal/bittorrent.Detail 对齐。
type BTDetail struct {
	Name         string  `json:"name"`
	InfoHash     string  `json:"info_hash"`
	Total        int64   `json:"total"`
	Downloaded   int64   `json:"downloaded"`
	Uploaded     int64   `json:"uploaded"`
	SpeedBPS     float64 `json:"speed_bps"`
	UploadBPS    float64 `json:"upload_bps"`
	Peers        int     `json:"peers"`
	TotalPeers   int     `json:"total_peers"`
	Seeders      int     `json:"seeders"`
	Leechers     int     `json:"leechers"`
	PieceLength  int64   `json:"piece_length"`
	Pieces       int     `json:"pieces"`
	PiecesDone   int     `json:"pieces_done"`
	PieceBuckets []uint8 `json:"piece_buckets"`
	// CompletePieceBuckets 与 piece_buckets 同宽，值是桶内「已通过哈希
	// 校验的完整分片」占比，供「完整分片热力图」着色。
	CompletePieceBuckets []uint8         `json:"complete_piece_buckets"`
	Seeding              bool            `json:"seeding"`
	Complete             bool            `json:"complete"`
	Files                []FileProgress  `json:"files"`
	Trackers             []string        `json:"trackers"`
	TrackerStatuses      []TrackerStatus `json:"tracker_statuses,omitempty"`
	PeerList             []PeerInfo      `json:"peer_list,omitempty"`
	State                string          `json:"state,omitempty"`
}

// AddTaskInput 描述一次「添加下载任务」。
type AddTaskInput struct {
	URL          string       `json:"url"`
	SavePath     string       `json:"save_path"`
	Protocol     ProtocolKind `json:"protocol"`
	Auth         AuthOptions  `json:"auth"`
	ChunkCount   int          `json:"chunk_count"`
	MinChunkSize int64        `json:"min_chunk_size"`
	Priority     int          `json:"priority"`
	Mirrors      []string     `json:"mirrors,omitempty"`
	// BTSequential 控制 BT 任务是否按顺序下载（边下边播）。
	BTSequential bool `json:"bt_sequential,omitempty"`
	// BTFiles 是 BT 任务选择性下载的文件列表（种子内相对路径）。
	BTFiles []string `json:"bt_files,omitempty"`
	// ScheduledStartAt / ScheduledStopAt 可选，零值表示不设置定时。
	ScheduledStartAt time.Time `json:"scheduled_start_at,omitempty"`
	ScheduledStopAt  time.Time `json:"scheduled_stop_at,omitempty"`
	// Group 可选，自定义任务分组/分类名。
	Group string `json:"group,omitempty"`
	// DownloadLimitKiB / UploadLimitKiB 可选，单任务限速（KiB/s，0 或留空不限速）。
	DownloadLimitKiB int `json:"download_limit_kib,omitempty"`
	UploadLimitKiB   int `json:"upload_limit_kib,omitempty"`
}

// ListParams 是列表查询参数，语义与 store.ListTasks 的筛选一致。
type ListParams struct {
	Filter StatusFilter `json:"filter"`
	Sort   TaskSort     `json:"sort"`
}

// ListResult 是列表查询的结果。
type ListResult struct {
	Tasks []*Task `json:"tasks"`
}

// TaskRef 引用单个任务。
type TaskRef struct {
	ID string `json:"id"`
}

// DeleteParams 是删除任务的请求。DeleteFiles 为真时同时删除磁盘上的
// 已下载数据；为假时只从任务列表移除记录，保留已下载文件。
type DeleteParams struct {
	ID          string `json:"id"`
	DeleteFiles bool   `json:"delete_files"`
}

// SetPriorityParams 是设置任务调度优先级的请求（0=普通，1=高，2=紧急）。
type SetPriorityParams struct {
	ID       string `json:"id"`
	Priority int    `json:"priority"`
}

// EditTaskParams 是编辑任务可修改参数的请求。保存路径与线程数只能在
// 尚未产生下载进度时修改；正在运行/做种的任务需先暂停。
type EditTaskParams struct {
	ID         string      `json:"id"`
	SavePath   string      `json:"save_path"`
	ChunkCount int         `json:"chunk_count"`
	Priority   int         `json:"priority"`
	Mirrors    []string    `json:"mirrors,omitempty"`
	BTTrackers []string    `json:"bt_trackers,omitempty"`
	Auth       AuthOptions `json:"auth"`
	// ScheduledStartAt / ScheduledStopAt 可选，零值表示清空定时。
	ScheduledStartAt time.Time `json:"scheduled_start_at,omitempty"`
	ScheduledStopAt  time.Time `json:"scheduled_stop_at,omitempty"`
	// Group 是任务分组/分类名；空串表示未分组。
	Group string `json:"group,omitempty"`
	// DownloadLimitKiB / UploadLimitKiB 是单任务限速（KiB/s，0 表示不限速）。
	DownloadLimitKiB int `json:"download_limit_kib,omitempty"`
	UploadLimitKiB   int `json:"upload_limit_kib,omitempty"`
}

// SetBTFilesParams 是更新 BT 任务选择性下载文件列表的请求。
type SetBTFilesParams struct {
	TaskID string   `json:"task_id"`
	Files  []string `json:"files"`
}

// ExportTorrentParams 是导出 BT 任务 .torrent 文件的请求。
type ExportTorrentParams struct {
	ID string `json:"id"`
}

// ExportTorrentResult 是导出的 .torrent 内容（bencode 字节；JSON 传输
// 按 base64 编码）。
type ExportTorrentResult struct {
	Data []byte `json:"data"`
}

// ProbeParams 是体积探测的请求。
type ProbeParams struct {
	URL string `json:"url"`
}

// BTFileEntry 是种子文件列表预览中的单个文件条目。
//
// Path 是种子内相对路径（不含种子名目录），多文件种子形如
// "docs/readme.txt"；Length 是文件字节数。UI 勾选后把这些路径作为
// AddTaskInput.BTFiles 提交，业务侧按同样的相对路径匹配。
type BTFileEntry struct {
	Path   string `json:"path"`
	Length int64  `json:"length"`
}

// ProbeResult 是体积探测的结果。
//
// 对 BT 源还会带上种子名与文件清单，供新建任务弹窗在提交前预览文件
// 列表并勾选要下载的文件；其他协议这两个字段为空。
type ProbeResult struct {
	TotalSize int64         `json:"total_size"`
	Filename  string        `json:"filename,omitempty"`
	BTName    string        `json:"bt_name,omitempty"`
	BTFiles   []BTFileEntry `json:"bt_files,omitempty"`
}

// BoolResult 是布尔结果。
type BoolResult struct {
	Value bool `json:"value"`
}

// BTInfoParams 是 BT 详情查询的请求。
type BTInfoParams struct {
	TaskID string `json:"task_id"`
}

// RemoteBuiltinConfig 是唯一内置用户的配置快照。
//
// Password 只在「配置」请求里由 UI 明文提交（走已鉴权的本地业务通道），
// 「读取」响应里永远为空——密码哈希绝不越过进程边界。
// 空密码表示保留现有密码不改。
type RemoteBuiltinConfig struct {
	Username string `json:"username"`
	Password string `json:"password,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
}

// OAuthBinding 是一条已绑定的 OAuth 身份（只读展示用）。
type OAuthBinding struct {
	Provider string `json:"provider"`
	Subject  string `json:"subject"`
	Username string `json:"username"`
}

// OAuthBindingList 是绑定列表的响应。
type OAuthBindingList struct {
	Bindings []OAuthBinding `json:"bindings,omitempty"`
}

// OAuthBindingDelete 是解绑一条 OAuth 身份的请求。
type OAuthBindingDelete struct {
	Provider string `json:"provider"`
	Subject  string `json:"subject"`
}

// Empty 是无负载请求/响应的占位类型。
type Empty struct{}
