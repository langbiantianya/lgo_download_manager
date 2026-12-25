// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package store 是下载任务的 SQLite 持久化层。
//
// 表结构：
//
//	id              TEXT PK
//	url             TEXT
//	save_path       TEXT
//	protocol        TEXT (HTTP/HTTPS/FTP/WEBDAV)
//	total_size      INTEGER
//	downloaded      INTEGER
//	support_range   INTEGER (0/1)
//	is_allocated    INTEGER (0/1)
//	chunk_count     INTEGER
//	chunk_progress  TEXT  JSON 数组
//	status          TEXT  Pending/Downloading/Seeding/Paused/Completed/Failed/FileLost
//	auth_data       TEXT  JSON (目前以明文保存，详见代码内注释)
//	error_message   TEXT
//	created_at      DATETIME
//	updated_at      DATETIME
//	bt_file         TEXT  BT 单文件任务的相对路径(多文件种子为空)
//
// BitTorrent 任务额外使用 bt_metainfo 表缓存种子的 info 字典:
// 磁力链接在首次抓到元数据后落库,后续「暂停 → 恢复」或进程重启
// 都能直接从本地元数据续传,不必再依赖 DHT/tracker 重新抓取。
//
// 所有写入都通过 (*Store).Flush 完成：engine 中的 Ticker 每 2 秒调用
// Flush 一次。生命周期事件（暂停/完成/失败）通过 FlushImmediate 强制同步。
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"lgo_download_manager/internal/protocol"

	_ "modernc.org/sqlite" // 纯 Go 实现的 sqlite 驱动
)

// Status 反映 Task 的生命周期状态。数据库中以纯文本存储。
type Status string

// 内部常量：禁止外部包直接引用，只能通过 TaskStatus 枚举类访问。
const (
	_pending     Status = "Pending"
	_downloading Status = "Downloading"
	_seeding     Status = "Seeding"
	_paused      Status = "Paused"
	_completed   Status = "Completed"
	_failed      Status = "Failed"
	_fileLost    Status = "FileLost"
)

// TaskStatus 是状态枚举类，提供所有合法的 Status 值。
// 外部包必须通过 TaskStatus 访问，禁止引用内部 _pending 等常量。
var TaskStatus = struct {
	Pending     Status
	Downloading Status
	Seeding     Status
	Paused      Status
	Completed   Status
	Failed      Status
	FileLost    Status
}{
	Pending:     _pending,
	Downloading: _downloading,
	Seeding:     _seeding,
	Paused:      _paused,
	Completed:   _completed,
	Failed:      _failed,
	FileLost:    _fileLost,
}

// String 返回状态的字符串表示。
func (s Status) String() string { return string(s) }

// IsTerminal 表示该状态为终态（已完成/失败/文件丢失）。
func (s Status) IsTerminal() bool { return s == _completed || s == _failed || s == _fileLost }

// IsActive 表示该状态为活跃状态（等待中/下载中）。
func (s Status) IsActive() bool { return s == _pending || s == _downloading }

// StatusFilter 用于 UI 侧边栏筛选任务。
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

// filterStatus 把 StatusFilter 映射到对应的 DB Status 值。
// 返回的 bool 表示该筛选器是否需要在 SQL WHERE 中加 status 条件。
func (f StatusFilter) filterStatus() (Status, bool) {
	switch f {
	case FilterPending:
		return _pending, true
	case FilterDownloading:
		return _downloading, true
	case FilterPaused:
		return _paused, true
	case FilterSeeding:
		return _seeding, true
	case FilterCompleted:
		return _completed, true
	case FilterFailed:
		return _failed, true
	case FilterFileLost:
		return _fileLost, true
	default:
		return "", false
	}
}

func (f StatusFilter) String() string { return string(f) }

// TaskSort 是任务列表的排序方式枚举类。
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

// orderByClause 把 TaskSort 翻译成 SQL ORDER BY 子句。
func (s TaskSort) orderByClause() string {
	switch s {
	case SortCreatedAsc:
		return "ORDER BY created_at ASC, id ASC"
	case SortNameAsc:
		return "ORDER BY save_path ASC, id ASC"
	case SortNameDesc:
		return "ORDER BY save_path DESC, id ASC"
	case SortCompletedAsc:
		// 未完成任务（completed_at 为 NULL）始终排在后面。
		return "ORDER BY (completed_at IS NULL) ASC, completed_at ASC, id ASC"
	case SortCompletedDesc:
		return "ORDER BY (completed_at IS NULL) ASC, completed_at DESC, id ASC"
	case SortCreatedDesc:
		// 必须按 created_at 排序：曾经这里用的是 updated_at，导致
		// 默认视图会随着每 2 秒的进度刷盘不断重新排序（行跳动），
		// 也与「按添加时间倒序」的语义不符。
		return "ORDER BY created_at DESC, id ASC"
	default:
		return "ORDER BY created_at DESC, id ASC"
	}
}

func (s TaskSort) String() string { return string(s) }

// Task 是数据库行的内存表示，便于 JSON 序列化。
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
	MinChunkSize    int64     `json:"min_chunk_size"` // engine 分块下界（字节）
	ChunkProgress   []int64   `json:"chunk_progress"` // 每个分块从起点开始的偏移量
	ChunkRanges     []int64   `json:"chunk_ranges"`   // [start0,end0,start1,end1,...] — 实际的 engine 分块布局
	Status          Status    `json:"status"`
	AuthData        string    `json:"auth_data"` // JSON：{username,password,...}
	ErrorMessage    string    `json:"error_message"`
	ErrorKind       string    `json:"error_kind,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	CompletedAt     time.Time `json:"completed_at"` // 零值表示尚未完成

	// BTFile 是 BT 任务在「种子只有一个文件」时该文件相对任务目录的路径
	// (例如 "ubuntu.iso");多文件种子为空——UI 据此决定「打开文件」按钮
	// 是打开这个文件还是打开任务目录。非 BT 任务恒为空。
	BTFile string `json:"bt_file,omitempty"`

	// Priority 是调度优先级：0=普通，1=高，2=紧急。promotePending 按
	// 优先级降序选取 Pending 任务（带宽预算关闭时回退为 FIFO）。
	Priority int `json:"priority"`
	// SchedPolicy 是任务级调度策略（保留字段，空串表示继承全局策略）。
	SchedPolicy string `json:"sched_policy,omitempty"`
	// Mirrors 是用户手动填写的镜像源地址（与主 URL 同协议类型、不含 BT）。
	// 仅在多源开关开启且任务支持 Range 时参与分片调度。
	Mirrors []string `json:"mirrors,omitempty"`
	// BTSequential 控制 BT 任务是否按顺序下载（边下边播）。
	BTSequential bool `json:"bt_sequential,omitempty"`
	// BTFiles 是 BT 选择性下载的文件列表（种子内相对路径）；为空表示
	// 下载种子内全部文件。
	BTFiles []string `json:"bt_files,omitempty"`
	// BTTrackers 是单个 BT 任务追加的 tracker 地址列表，与全局附加
	// tracker 共同生效。
	BTTrackers []string `json:"bt_trackers,omitempty"`
	// BTUploaded 是 BT 任务累计已上传的负载字节数。落库用于重启后恢复
	// 做种时延续分享率判断；非 BT 任务恒为 0。
	BTUploaded int64 `json:"bt_uploaded,omitempty"`
	// BTForceSeeding 表示任务由用户手动恢复做种：忽略设置里的分享率与
	// 做种开关，一直上传到用户手动停止做种。重启后仍然有效。
	BTForceSeeding bool `json:"bt_force_seeding,omitempty"`
	// BTSeedStopped 表示任务曾明确结束过做种（手动停止、分享率达标或
	// 关闭做种），重启时不再作为旧版本遗留 Completed 任务自动恢复做种。
	BTSeedStopped bool `json:"bt_seed_stopped,omitempty"`
	// FinalURL 是探测后记录的重定向链终点地址（仅安全时复用，见
	// protocol.DriverCapabilities.FinalURL）。
	FinalURL string `json:"final_url,omitempty"`
	// ScheduledStartAt 是自动开始下载的计划时间；零值表示未设置。
	// ScheduledStopAt 是自动暂停/停止做种的计划时间；零值表示未设置。
	// 两者均为一次性触发，触发后由调度器清空。
	ScheduledStartAt time.Time `json:"scheduled_start_at,omitempty"`
	ScheduledStopAt  time.Time `json:"scheduled_stop_at,omitempty"`
	// Group 是用户自定义的任务分组/分类名；空串表示未分组。
	Group string `json:"group,omitempty"`
	// DownloadLimitKiB / UploadLimitKiB 是单任务限速（KiB/s，0 表示不限速）。
	// 下载限速对 HTTP/FTP/WebDAV 与 BT 下载生效；上传限速仅对 BT 上传/做种
	// 生效。与全局限速同时存在时取更严格的那个。
	DownloadLimitKiB int `json:"download_limit_kib,omitempty"`
	UploadLimitKiB   int `json:"upload_limit_kib,omitempty"`
	// ETASeconds / ETALow / ETAHigh 是运行中任务的剩余时间估算（秒）与
	// 置信区间，由调度器在进度回调里写入；不落库，重新加载后为 0。
	ETASeconds int64 `json:"eta_seconds,omitempty"`
	ETALow     int64 `json:"eta_low,omitempty"`
	ETAHigh    int64 `json:"eta_high,omitempty"`
}

// Store 封装 *sql.DB，并缓存进度刷盘用的 prepared statement。
// 它是并发安全的；底层 sqlite 驱动在进程级别加锁，
// 因此写入通过 mu 串行化。
type Store struct {
	mu sync.Mutex
	db *sql.DB
	// path 是打开数据库时的文件路径，供需要与库同目录保存配套文件
	// （例如远程 OAuth 密钥文件）的调用方使用。
	path string

	// 高频刷盘语句的缓存：UpdateTaskProgress 每 2 秒会被每个下载中的
	// 任务调用一次，缓存在此避免每次都让驱动重新编译 SQL。
	stmtProgress  *sql.Stmt
	stmtCompleted *sql.Stmt
}

// 进度刷盘语句（UpdateTaskProgress / UpdateTasksProgress 共用同一份 SQL：
// Open 会把它们预编译成 prepared statement，避免每次 Exec 重新编译）。
const (
	sqlProgress = `UPDATE tasks SET
		downloaded=?, chunk_progress=?, status=?, error_message=?, updated_at=?
		WHERE id=?`
	sqlProgressCompleted = `UPDATE tasks SET
		downloaded=?, chunk_progress=?, status=?, error_message=?, updated_at=?,
		completed_at=COALESCE(completed_at, ?)
		WHERE id=?`
)

// maxOpenConns 限制连接池大小。SQLite 只有单个写者，写入已由 mu 串行化；
// 读可以并发（WAL 下读不阻塞写），4 条连接足够覆盖 UI 列表 + 状态刷盘，
// 同时避免连接与 page cache 无上限增长。
const maxOpenConns = 4

// Open 打开 path 指定的数据库，必要时创建父目录。
// DSN 启用 WAL、synchronous=NORMAL（WAL 下的推荐组合：提交不做 fsync，
// 仅 checkpoint 时落盘）与 5 秒 busy_timeout。
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("store mkdir: %w", err)
		}
	}
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store open: %w", err)
	}
	db.SetMaxOpenConns(maxOpenConns)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("store ping: %w", err)
	}
	s := &Store{db: db, path: path}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("store migrate: %w", err)
	}
	if s.stmtProgress, err = db.Prepare(sqlProgress); err != nil {
		db.Close()
		return nil, fmt.Errorf("store prepare progress: %w", err)
	}
	if s.stmtCompleted, err = db.Prepare(sqlProgressCompleted); err != nil {
		s.stmtProgress.Close()
		db.Close()
		return nil, fmt.Errorf("store prepare completed: %w", err)
	}
	return s, nil
}

// migrate 在全新数据库上创建表，并对旧数据库应用幂等的列迁移。
func (s *Store) migrate() error {
	const ddl = `CREATE TABLE IF NOT EXISTS tasks (
		id              TEXT PRIMARY KEY,
		url             TEXT NOT NULL,
		save_path       TEXT NOT NULL,
		protocol        TEXT NOT NULL,
		total_size      INTEGER NOT NULL DEFAULT -1,
		downloaded      INTEGER NOT NULL DEFAULT 0,
		support_range   INTEGER NOT NULL DEFAULT 0,
		etag            TEXT NOT NULL DEFAULT '',
		last_modified   TEXT NOT NULL DEFAULT '',
		digest_algorithm TEXT NOT NULL DEFAULT '',
		digest          TEXT NOT NULL DEFAULT '',
		is_allocated    INTEGER NOT NULL DEFAULT 0,
		chunk_count     INTEGER NOT NULL DEFAULT 4,
		min_chunk_size  INTEGER NOT NULL DEFAULT 1048576,
		chunk_progress  TEXT NOT NULL DEFAULT '[]',
		status          TEXT NOT NULL DEFAULT 'Pending',
		auth_data       TEXT NOT NULL DEFAULT '{}',
		error_message   TEXT NOT NULL DEFAULT '',
		error_kind      TEXT NOT NULL DEFAULT '',
		bt_file         TEXT NOT NULL DEFAULT '',
		priority        INTEGER NOT NULL DEFAULT 0,
		sched_policy    TEXT NOT NULL DEFAULT '',
		mirrors         TEXT NOT NULL DEFAULT '[]',
		bt_sequential   INTEGER NOT NULL DEFAULT 0,
		bt_files        TEXT NOT NULL DEFAULT '[]',
		bt_trackers     TEXT NOT NULL DEFAULT '[]',
		bt_uploaded     INTEGER NOT NULL DEFAULT 0,
		bt_force_seeding INTEGER NOT NULL DEFAULT 0,
		bt_seed_stopped INTEGER NOT NULL DEFAULT 0,
		final_url       TEXT NOT NULL DEFAULT '',
		scheduled_start_at INTEGER NOT NULL DEFAULT 0,
		scheduled_stop_at  INTEGER NOT NULL DEFAULT 0,
		group_name      TEXT NOT NULL DEFAULT '',
		download_limit_kib INTEGER NOT NULL DEFAULT 0,
		upload_limit_kib   INTEGER NOT NULL DEFAULT 0,
		created_at      DATETIME NOT NULL,
		updated_at      DATETIME NOT NULL
	);
CREATE TABLE IF NOT EXISTS settings (
	id              INTEGER PRIMARY KEY CHECK (id = 1),
	default_save_dir    TEXT NOT NULL DEFAULT '',
	default_threads     INTEGER NOT NULL DEFAULT 4,
	min_chunk_size      INTEGER NOT NULL DEFAULT 1048576,
	user_agent          TEXT NOT NULL DEFAULT '',
	cookies             TEXT NOT NULL DEFAULT '',
	ftp_passive         INTEGER NOT NULL DEFAULT 1,
	prealloc            INTEGER NOT NULL DEFAULT 1,
	max_concurrent      INTEGER NOT NULL DEFAULT 0,
	log_level           TEXT NOT NULL DEFAULT 'info'
);
-- bt_metainfo 缓存每个 BT 任务种子的 info 字典(原始 bencode 字节)。
-- 与 tasks 分表存放:变长且可能很大(每 piece 20 字节),而 tasks 行
-- 会在每次进度事件里被序列化推给 UI,不能把元数据塞进 Task 结构体。
CREATE TABLE IF NOT EXISTS bt_metainfo (
	task_id         TEXT PRIMARY KEY,
	info            BLOB NOT NULL,
	metainfo        BLOB
);
-- 索引与 ListTasks 的筛选/排序形状对齐（见 TaskSort.orderByClause）：
-- status 服务侧边栏筛选，另外两条让默认排序与文件名排序免于全表排序。
CREATE INDEX IF NOT EXISTS idx_tasks_status       ON tasks(status);
CREATE INDEX IF NOT EXISTS idx_tasks_created      ON tasks(created_at DESC, id ASC);
CREATE INDEX IF NOT EXISTS idx_tasks_save_path    ON tasks(save_path ASC, id ASC);
`
	if _, err := s.db.Exec(ddl); err != nil {
		return err
	}
	if _, err := s.db.Exec(sourceProfileDDL); err != nil {
		return err
	}
	// 幂等的列迁移：向已存在的 tasks 表新增列，且不丢数据。
	if err := s.addColumnIfMissing("tasks", "min_chunk_size", "INTEGER NOT NULL DEFAULT 1048576"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "etag", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "last_modified", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "digest_algorithm", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "digest", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "chunk_ranges", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "completed_at", "DATETIME"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "bt_file", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "priority", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "sched_policy", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "mirrors", `TEXT NOT NULL DEFAULT '[]'`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "bt_sequential", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "bt_files", `TEXT NOT NULL DEFAULT '[]'`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "bt_trackers", `TEXT NOT NULL DEFAULT '[]'`); err != nil {
		return err
	}
	// bt_uploaded 记录 BT 任务累计已上传的负载字节数,用于进程重启后
	// 继续做种时接续分享率判断,也在分享率达到后阻止再次登记做种。
	if err := s.addColumnIfMissing("tasks", "bt_uploaded", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "bt_force_seeding", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "bt_seed_stopped", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "final_url", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "scheduled_start_at", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "scheduled_stop_at", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "group_name", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "download_limit_kib", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "upload_limit_kib", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("tasks", "error_kind", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "task_sort", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "proxy_url", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "proxy_bypass", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "proxy_mode", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("bt_metainfo", "metainfo", `BLOB`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "proxy_pac_url", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "download_limit", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "upload_limit", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "light_mode", `INTEGER NOT NULL DEFAULT 1`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "max_concurrent", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "max_retries", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "stall_timeout_sec", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "auto_start", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "start_minimized", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "resume_on_startup", `INTEGER NOT NULL DEFAULT 1`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "confirm_before_exit", `INTEGER NOT NULL DEFAULT 1`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "desktop_notifications", `INTEGER NOT NULL DEFAULT 1`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "clipboard_watch", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "post_download_action", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "post_download_script", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "log_level", `TEXT NOT NULL DEFAULT 'info'`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "language", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// rpc_transport 是 UI 首选的连接协议（grpc / http）。缺省 'grpc' 与改动前
	// 的行为一致：老库升级后不需要任何迁移动作，界面照旧用 gRPC 连。
	if err := s.addColumnIfMissing("settings", "rpc_transport", `TEXT NOT NULL DEFAULT 'grpc'`); err != nil {
		return err
	}
	// BitTorrent 相关设置列。数值列的 0/-1 是「尚未配置」哨兵,
	// 首次运行的具体默认值(可用端口、分享率 2、做种/下载并发 2 等)
	// 由 settings.Load 套用。
	if err := s.addColumnIfMissing("settings", "bt_port", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bt_max_peers", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bt_download_limit", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bt_upload_limit", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bt_dht", `INTEGER NOT NULL DEFAULT 1`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bt_pex", `INTEGER NOT NULL DEFAULT 1`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bt_seeding", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	// bt_seed_ratio 是新版的「分享率」设置。-1 是迁移哨兵:老库新增
	// 该列后读到 -1,由 LoadSettings 统一套用新版默认值 2。
	if err := s.addColumnIfMissing("settings", "bt_seed_ratio", `REAL NOT NULL DEFAULT -1`); err != nil {
		return err
	}
	// 0 表示不限制做种时间。
	if err := s.addColumnIfMissing("settings", "bt_seed_time_limit_min", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	// bt_max_seeding 是同时做种任务数上限。-1 同样是迁移哨兵,
	// 老库升级后落到默认值 2。
	if err := s.addColumnIfMissing("settings", "bt_max_seeding", `INTEGER NOT NULL DEFAULT -1`); err != nil {
		return err
	}
	// bt_max_concurrent 是 BT 任务专用的同时下载上限。-1 同样是迁移
	// 哨兵,老库升级后落到默认值 2。
	if err := s.addColumnIfMissing("settings", "bt_max_concurrent", `INTEGER NOT NULL DEFAULT -1`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bt_trackers", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// BT 客户端内存相关参数。0 是「尚未配置」哨兵,旧库升级后由
	// settings.Load 套用默认值(预算/缓冲/候选节点上限)。
	if err := s.addColumnIfMissing("settings", "bt_max_unverified_mib", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bt_max_peer_req_kib", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bt_peers_high_water", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bt_encryption", `TEXT NOT NULL DEFAULT 'preferred'`); err != nil {
		return err
	}
	for _, col := range []string{"bt_http_tracker", "bt_udp_tracker", "bt_local_discovery", "bt_utp", "bt_upnp"} {
		if err := s.addColumnIfMissing("settings", col, `INTEGER NOT NULL DEFAULT 1`); err != nil {
			return err
		}
	}
	if err := s.addColumnIfMissing("settings", "bt_ipv6_mode", `TEXT NOT NULL DEFAULT 'dual'`); err != nil {
		return err
	}
	// bt_max_uploading 是同时上传的做种任务数上限, 0 是「尚未配置」哨兵。
	if err := s.addColumnIfMissing("settings", "bt_max_uploading", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	// bt_seed_rotate_min / bt_seed_min_dwell_min: -1 是迁移哨兵, 0 是
	// 合法值(分别表示关闭轮换、不保护), 老库升级后落到默认值。
	if err := s.addColumnIfMissing("settings", "bt_seed_rotate_min", `INTEGER NOT NULL DEFAULT -1`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bt_seed_min_dwell_min", `INTEGER NOT NULL DEFAULT -1`); err != nil {
		return err
	}
	// 自适应下载策略开关与并发边界。布尔列默认 1（默认开启），
	// 旧库升级后老用户体验与「计划默认开启」一致；整数列 0 由
	// settings.Load / Effective* 落到默认值。
	for _, col := range []string{"adaptive_enabled", "adaptive_concurrency", "adaptive_retry", "multi_source", "bandwidth_broker"} {
		if err := s.addColumnIfMissing("settings", col, `INTEGER NOT NULL DEFAULT 1`); err != nil {
			return err
		}
	}
	if err := s.addColumnIfMissing("settings", "adaptive_min_concurrency", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "adaptive_max_concurrency", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	// 带宽预算权重与时段限速表（P3）。权重 0 表示未配置，Effective* 落到默认值。
	if err := s.addColumnIfMissing("settings", "bandwidth_bt_download_weight", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bandwidth_bt_upload_weight", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "bandwidth_schedule", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// 远程 HTTP 服务配置。默认关闭、仅回环、api 模式；端口缺省 0 由
	// settings.Normalize 兜底为 DefaultRemotePort（新库列默认值直接给常量，
	// 老库升级得到的 0 由归一逻辑修正，避免每次加载都重写库）。
	if err := s.addColumnIfMissing("settings", "remote_enabled", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "remote_mode", `TEXT NOT NULL DEFAULT 'api'`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "remote_host", fmt.Sprintf(`TEXT NOT NULL DEFAULT '%s'`, DefaultRemoteHost)); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "remote_port", fmt.Sprintf(`INTEGER NOT NULL DEFAULT %d`, DefaultRemotePort)); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "remote_static_dir", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "remote_oauth_config", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "remote_tls_cert", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("settings", "remote_tls_key", `TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// limit_enabled 控制是否应用全局限速配置。老库首次补列时按当前
	// 已配置的限速（含历史 BT 独立限速）回填：旧版本没有开关，只要配置
	// 了限速就是生效状态；没有配置则保持关闭。之后的启停只改这一列，
	// 不动限速数值。
	hadLimitEnabled, err := s.columnExists("settings", "limit_enabled")
	if err != nil {
		return fmt.Errorf("inspect settings.limit_enabled: %w", err)
	}
	if !hadLimitEnabled {
		if err := s.addColumnIfMissing("settings", "limit_enabled", `INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
		if _, err := s.db.Exec(`UPDATE settings SET limit_enabled=1
			WHERE id=1 AND (COALESCE(download_limit,0)>0 OR COALESCE(upload_limit,0)>0
				OR COALESCE(bt_download_limit,0)>0 OR COALESCE(bt_upload_limit,0)>0)`); err != nil {
			return err
		}
	}
	// initialized 标记「这份设置已经被保存过一次」。
	//
	// settings 表要求恰好一行(id=1),LoadSettings 在库里没有行时会插入
	// 一条占位行。占位行本身说明不了「用户保存过设置」——一旦拿它当
	// 首次运行标记,「下载目录被清空」这类场景就会把线程数/分块/UA/
	// BT 端口等一整套设置重置成默认值。用这一列显式记录「已保存过」,
	// 才能把「首次运行」和「保存过但某个字段为空」区分开。
	if err := s.addColumnIfMissing("settings", "initialized", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	// 老库升级:已经有下载目录的行一定是用户保存过的设置,补上标记,
	// 避免升级后被当成首次运行而重置一遍设置(老版本是用「目录为空」
	// 来近似判断首次运行的)。
	if _, err := s.db.Exec(`UPDATE settings SET initialized=1 WHERE id=1 AND default_save_dir<>''`); err != nil {
		return err
	}
	return nil
}

// columnExists 报告 table 是否已有 col 列。
//
// 注意：必须在返回前关闭 rows。曾经这里直接在 rows 未关闭的情况下返回，
// 导致一条连接连同其读语句被永久 pin 住——后果是 WAL 无法 checkpoint
// （实测 WAL 增长到 27MB 且不回收）且 Store.Close() 之后数据库文件仍被
// 占用（Windows 上表现为文件无法删除）。
func (s *Store) columnExists(table, col string) (bool, error) {
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

// addColumnIfMissing 是幂等的列迁移：列已存在时不做任何事。
// 先关闭探测用的 rows 再执行 ALTER，避免在同一连接上嵌套语句。
func (s *Store) addColumnIfMissing(table, col, decl string) error {
	found, err := s.columnExists(table, col)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", table, err)
	}
	if found {
		return nil
	}
	if _, err := s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + col + ` ` + decl); err != nil {
		return fmt.Errorf("alter %s add %s: %w", table, col, err)
	}
	return nil
}

// Path 返回数据库文件路径（Open 时传入的路径）。
func (s *Store) Path() string { return s.path }

// Close 释放数据库句柄。engine 在关闭时应通过 defer 调用。
func (s *Store) Close() error {
	if s.stmtProgress != nil {
		_ = s.stmtProgress.Close()
	}
	if s.stmtCompleted != nil {
		_ = s.stmtCompleted.Close()
	}
	return s.db.Close()
}

// CreateTask 插入一条新的任务记录。返回插入后的 Task（CreatedAt/UpdatedAt 已填充）或错误。
func (s *Store) CreateTask(t *Task) error {
	if t.ID == "" {
		return errors.New("store: empty task id")
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now().UTC()
	}
	t.UpdatedAt = time.Now().UTC()
	if t.ChunkProgress == nil {
		t.ChunkProgress = []int64{}
	}
	if t.ChunkRanges == nil {
		t.ChunkRanges = []int64{}
	}
	cpJSON, _ := json.Marshal(t.ChunkProgress)
	rgJSON, _ := json.Marshal(t.ChunkRanges)
	mirrors := t.Mirrors
	if mirrors == nil {
		mirrors = []string{}
	}
	mirrorsJSON, _ := json.Marshal(mirrors)
	btFiles := t.BTFiles
	if btFiles == nil {
		btFiles = []string{}
	}
	btFilesJSON, _ := json.Marshal(btFiles)
	btTrackers := t.BTTrackers
	if btTrackers == nil {
		btTrackers = []string{}
	}
	btTrackersJSON, _ := json.Marshal(btTrackers)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO tasks (
		id,url,save_path,protocol,total_size,downloaded,support_range,
		etag,last_modified,digest_algorithm,digest,is_allocated,chunk_count,min_chunk_size,chunk_progress,chunk_ranges,status,
		auth_data,error_message,error_kind,created_at,updated_at,completed_at,bt_file,priority,sched_policy,mirrors,bt_sequential,bt_files,bt_trackers,bt_uploaded,bt_force_seeding,bt_seed_stopped,final_url,scheduled_start_at,scheduled_stop_at,group_name,download_limit_kib,upload_limit_kib
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.ID, t.URL, t.SavePath, t.Protocol, t.TotalSize, t.Downloaded,
		boolToInt(t.SupportRange), t.ETag, t.LastModified,
		t.DigestAlgorithm, t.Digest,
		boolToInt(t.IsAllocated), t.ChunkCount,
		t.MinChunkSize,
		string(cpJSON), string(rgJSON), string(t.Status), t.AuthData,
		t.ErrorMessage, t.ErrorKind, t.CreatedAt, t.UpdatedAt, nil, t.BTFile,
		t.Priority, t.SchedPolicy, string(mirrorsJSON),
		boolToInt(t.BTSequential), string(btFilesJSON), string(btTrackersJSON), t.BTUploaded,
		boolToInt(t.BTForceSeeding), boolToInt(t.BTSeedStopped), t.FinalURL,
		scheduleUnix(t.ScheduledStartAt), scheduleUnix(t.ScheduledStopAt), t.Group,
		t.DownloadLimitKiB, t.UploadLimitKiB,
	)
	if err != nil {
		return fmt.Errorf("store insert: %w", err)
	}
	return nil
}

// ProgressUpdate 是一次进度刷盘的内容。
type ProgressUpdate struct {
	ID            string
	Downloaded    int64
	ChunkProgress []int64
	Status        Status
	ErrMsg        string
}

// recordsCompletion 表示该状态对应下载内容已经完整落盘。Seeding 也属于
// 已完成下载，需记录首次完成时间；后续转为 Completed 时保留原时间。
func recordsCompletion(st Status) bool {
	return st == _completed || st == _seeding
}

// progressArgs 把一次进度更新编码为 SQL 参数。
func progressArgs(u ProgressUpdate, now time.Time) ([]any, error) {
	if u.ChunkProgress == nil {
		u.ChunkProgress = []int64{}
	}
	cpJSON, err := json.Marshal(u.ChunkProgress)
	if err != nil {
		return nil, fmt.Errorf("store marshal chunk progress: %w", err)
	}
	args := []any{u.Downloaded, string(cpJSON), string(u.Status), u.ErrMsg, now}
	if recordsCompletion(u.Status) {
		args = append(args, now, u.ID)
	} else {
		args = append(args, u.ID)
	}
	return args, nil
}

// writeProgress 用 prepared statement 写一条进度（单条路径）。
func (s *Store) writeProgress(u ProgressUpdate, now time.Time) error {
	args, err := progressArgs(u, now)
	if err != nil {
		return err
	}
	var stmt *sql.Stmt
	if recordsCompletion(u.Status) {
		stmt = s.stmtCompleted
	} else {
		stmt = s.stmtProgress
	}
	_, err = stmt.Exec(args...)
	return err
}

// UpdateTaskProgress 是 engine 使用的高频刷盘路径。仅更新易变列
// （downloaded、chunk_progress、status）。当状态变为 Completed 或
// Seeding 时，首次写入 completed_at；其余情况保持原值。
func (s *Store) UpdateTaskProgress(id string, downloaded int64, chunkProgress []int64, status Status, errMsg string) error {
	u := ProgressUpdate{ID: id, Downloaded: downloaded, ChunkProgress: chunkProgress, Status: status, ErrMsg: errMsg}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeProgress(u, time.Now().UTC())
}

// CompleteSeeding 把仍在做种的任务转为 Completed，保留已完成下载的时间与
// 进度。仅当当前状态确为 Seeding 时生效，返回是否发生了状态转换。
func (s *Store) CompleteSeeding(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE tasks SET status=?, error_message='', updated_at=?,
		bt_force_seeding=0, bt_seed_stopped=1
		WHERE id=? AND status=?`,
		string(_completed), time.Now().UTC(), id, string(_seeding))
	if err != nil {
		return false, fmt.Errorf("store complete seeding: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store complete seeding rows: %w", err)
	}
	return n > 0, nil
}

// UpdateTasksProgress 在一个事务里批量落盘多条进度。
// scheduler 的 2 秒 tick 用它把本周期所有 dirty 任务合并为一次提交，
// 取代逐任务一次 Exec/一次提交的写法。
func (s *Store) UpdateTasksProgress(updates []ProgressUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store begin: %w", err)
	}
	now := time.Now().UTC()
	for _, u := range updates {
		args, aerr := progressArgs(u, now)
		if aerr != nil {
			_ = tx.Rollback()
			return aerr
		}
		query := sqlProgress
		if recordsCompletion(u.Status) {
			query = sqlProgressCompleted
		}
		if _, err := tx.Exec(query, args...); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// UpdateTaskMeta 在 Probe 完成后更新非易变字段。
func (s *Store) UpdateTaskMeta(id string, totalSize int64, supportRange, isAllocated bool, chunkCount int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE tasks SET
		total_size=?, support_range=?, is_allocated=?, chunk_count=?, updated_at=?
		WHERE id=?`,
		totalSize, boolToInt(supportRange), boolToInt(isAllocated), chunkCount,
		time.Now().UTC(), id)
	return err
}

// UpdateTaskSavePath 持久化服务器在响应元数据中建议的新文件名。
// 调用方负责保证路径是安全的单段文件名，并在更新前完成必要的本地
// 文件迁移。
func (s *Store) UpdateTaskSavePath(id, savePath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE tasks SET save_path=?, updated_at=? WHERE id=?`,
		savePath, time.Now().UTC(), id)
	return err
}

// UpdateTaskValidators 持久化 HTTP 资源版本元数据。ETag/Last-Modified
// 不参与高频进度刷盘，只在 Probe 结果变化时更新。
func (s *Store) UpdateTaskValidators(id, etag, lastModified string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE tasks SET etag=?, last_modified=?, updated_at=? WHERE id=?`,
		etag, lastModified, time.Now().UTC(), id)
	return err
}

// UpdateTaskIntegrity 持久化来源声明的完整内容摘要。摘要与 ETag/
// Last-Modified 分开更新，避免旧 HTTP 资源在服务器不再返回摘要时
// 继续使用过期校验值。
func (s *Store) UpdateTaskIntegrity(id, algorithm, digest string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE tasks SET digest_algorithm=?, digest=?, updated_at=? WHERE id=?`,
		algorithm, digest, time.Now().UTC(), id)
	return err
}

// UpdateTaskFinalURL 持久化探测得到的重定向链终点地址。
func (s *Store) UpdateTaskFinalURL(id, finalURL string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE tasks SET final_url=?, updated_at=? WHERE id=?`,
		finalURL, time.Now().UTC(), id)
	return err
}

// UpdateTaskErrorKind 持久化面向 UI 的错误分类。原始错误仍保留在
// ErrorMessage，供日志和高级排障使用。
func (s *Store) UpdateTaskErrorKind(id, kind string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE tasks SET error_kind=?, updated_at=? WHERE id=?`,
		kind, time.Now().UTC(), id)
	return err
}

// GetTask 按 ID 获取任务。若不存在则返回 sql.ErrNoRows。
func (s *Store) GetTask(id string) (*Task, error) {
	row := s.db.QueryRow(`SELECT
		id,url,save_path,protocol,total_size,downloaded,support_range,
		etag,last_modified,digest_algorithm,digest,is_allocated,chunk_count,min_chunk_size,chunk_progress,chunk_ranges,status,
		auth_data,error_message,error_kind,created_at,updated_at,completed_at,bt_file,priority,sched_policy,mirrors,bt_sequential,bt_files,bt_trackers,bt_uploaded,bt_force_seeding,bt_seed_stopped,final_url,scheduled_start_at,scheduled_stop_at,group_name,download_limit_kib,upload_limit_kib
		FROM tasks WHERE id=?`, id)
	return scanTask(row)
}

// ListTasks 返回任务列表，按 sort 指定的排序方式在 SQL 层 ORDER BY。
// filter 控制 SQL 过滤：FilterAll 返回所有任务，其它值通过
// WHERE status = ? 在 DB 层过滤，避免把不匹配的行拉回内存。
func (s *Store) ListTasks(filter StatusFilter, sort TaskSort) ([]*Task, error) {
	statusVal, useWhere := filter.filterStatus()
	query := `SELECT
		id,url,save_path,protocol,total_size,downloaded,support_range,
		etag,last_modified,digest_algorithm,digest,is_allocated,chunk_count,min_chunk_size,chunk_progress,chunk_ranges,status,
		auth_data,error_message,error_kind,created_at,updated_at,completed_at,bt_file,priority,sched_policy,mirrors,bt_sequential,bt_files,bt_trackers,bt_uploaded,bt_force_seeding,bt_seed_stopped,final_url,scheduled_start_at,scheduled_stop_at,group_name,download_limit_kib,upload_limit_kib
		FROM tasks`
	if useWhere {
		query += ` WHERE status = ?`
	}
	query += ` ` + sort.orderByClause()

	var (
		rows *sql.Rows
		err  error
	)
	if useWhere {
		rows, err = s.db.Query(query, string(statusVal))
	} else {
		rows, err = s.db.Query(query)
	}
	if err != nil {
		return nil, fmt.Errorf("store list: %w", err)
	}
	defer rows.Close()
	var out []*Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListPendingTasks 按 FIFO 返回最多 limit 条 Pending 任务。调度器有
// slot 释放时只需解码这一小批候选，而不是把全部历史任务加载进内存。
func (s *Store) ListPendingTasks(limit int) ([]*Task, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT
		id,url,save_path,protocol,total_size,downloaded,support_range,
		etag,last_modified,digest_algorithm,digest,is_allocated,chunk_count,min_chunk_size,chunk_progress,chunk_ranges,status,
		auth_data,error_message,error_kind,created_at,updated_at,completed_at,bt_file,priority,sched_policy,mirrors,bt_sequential,bt_files,bt_trackers,bt_uploaded,bt_force_seeding,bt_seed_stopped,final_url,scheduled_start_at,scheduled_stop_at,group_name,download_limit_kib,upload_limit_kib
		FROM tasks WHERE status=? AND (scheduled_start_at=0 OR scheduled_start_at<=?)
		ORDER BY created_at ASC, id ASC LIMIT ?`,
		string(TaskStatus.Pending), time.Now().Unix(), limit)
	if err != nil {
		return nil, fmt.Errorf("store list pending: %w", err)
	}
	defer rows.Close()
	out := make([]*Task, 0, limit)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListPendingTasksByProtocol 在增量 Pending 查询上增加 BT/非 BT 过滤。
// 调度器分别取少量两类候选再合并 FIFO，避免 BT 专用名额已满时，队列
// 前部的大量 BT 任务把后面的 HTTP/FTP 候选挡在单次 LIMIT 之外。
func (s *Store) ListPendingTasksByProtocol(limit int, bittorrent bool) ([]*Task, error) {
	return s.ListPendingTasksByProtocolOrdered(limit, bittorrent, false)
}

// ListPendingTasksByProtocolOrdered 与 ListPendingTasksByProtocol 相同，
// 但 priorityFirst 为 true 时按 priority DESC, created_at ASC 取候选，
// 让高优先级任务即使创建较晚也能进入这一批候选（带宽预算关闭时保持
// 纯 FIFO 顺序）。
func (s *Store) ListPendingTasksByProtocolOrdered(limit int, bittorrent, priorityFirst bool) ([]*Task, error) {
	if limit <= 0 {
		return nil, nil
	}
	condition := `protocol=?`
	arg := string(protocol.ProtoBT)
	if !bittorrent {
		condition = `protocol<>?`
	}
	order := `created_at ASC, id ASC`
	if priorityFirst {
		order = `priority DESC, created_at ASC, id ASC`
	}
	rows, err := s.db.Query(`SELECT
		id,url,save_path,protocol,total_size,downloaded,support_range,
		etag,last_modified,digest_algorithm,digest,is_allocated,chunk_count,min_chunk_size,chunk_progress,chunk_ranges,status,
		auth_data,error_message,error_kind,created_at,updated_at,completed_at,bt_file,priority,sched_policy,mirrors,bt_sequential,bt_files,bt_trackers,bt_uploaded,bt_force_seeding,bt_seed_stopped,final_url,scheduled_start_at,scheduled_stop_at,group_name,download_limit_kib,upload_limit_kib
		FROM tasks WHERE status=? AND (scheduled_start_at=0 OR scheduled_start_at<=?) AND `+condition+`
		ORDER BY `+order+` LIMIT ?`,
		string(TaskStatus.Pending), time.Now().Unix(), arg, limit)
	if err != nil {
		return nil, fmt.Errorf("store list pending by protocol: %w", err)
	}
	defer rows.Close()
	out := make([]*Task, 0, limit)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Clone 深拷贝任务。用于把 Task 交给可能就地修改它的 UI 消费者，
// 避免影响 engine 当前持有的视图。
func (t *Task) Clone() *Task {
	if t == nil {
		return nil
	}
	cp := *t
	if t.ChunkProgress != nil {
		cp.ChunkProgress = append([]int64(nil), t.ChunkProgress...)
	}
	if t.ChunkRanges != nil {
		cp.ChunkRanges = append([]int64(nil), t.ChunkRanges...)
	}
	if t.Mirrors != nil {
		cp.Mirrors = append([]string(nil), t.Mirrors...)
	}
	if t.BTFiles != nil {
		cp.BTFiles = append([]string(nil), t.BTFiles...)
	}
	if t.BTTrackers != nil {
		cp.BTTrackers = append([]string(nil), t.BTTrackers...)
	}
	return &cp
}

// DeleteTask 按 ID 删除任务。
func (s *Store) DeleteTask(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`DELETE FROM tasks WHERE id=?`, id); err != nil {
		return err
	}
	// 同一把锁内顺手清掉该任务的 BT 元数据缓存(magnet 的 info 字典),
	// 避免删除任务后 bt_metainfo 表里留下永不回收的孤儿行。
	_, err := s.db.Exec(`DELETE FROM bt_metainfo WHERE task_id=?`, id)
	return err
}

// UpdateTaskBTFile 记录 BT 单文件任务的相对路径(多文件种子传空串)。
// 由 scheduler 在拿到种子元数据后写入,供 UI 的「打开文件」按钮使用。
func (s *Store) UpdateTaskBTFile(id, rel string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE tasks SET bt_file=?, updated_at=? WHERE id=?`,
		rel, time.Now().UTC(), id)
	return err
}

// UpdateTaskBTFiles 持久化 BT 选择性下载文件列表（空列表表示全部文件）。
func (s *Store) UpdateTaskBTFiles(id string, files []string) error {
	if files == nil {
		files = []string{}
	}
	blob, err := json.Marshal(files)
	if err != nil {
		return fmt.Errorf("store marshal bt files: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE tasks SET bt_files=?, updated_at=? WHERE id=?`,
		string(blob), time.Now().UTC(), id)
	if err != nil {
		return fmt.Errorf("store update bt files: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// UpdateTaskBTUploaded 持久化 BT 任务累计已上传字节数，供重启后接续
// 做种分享率判断。
func (s *Store) UpdateTaskBTUploaded(id string, uploaded int64) error {
	if uploaded < 0 {
		uploaded = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE tasks SET bt_uploaded=?, updated_at=? WHERE id=?`,
		uploaded, time.Now().UTC(), id)
	return err
}

// TrafficTotals 汇总所有任务的累计下载量与累计上传量（字节）。
//
// 下载量是 tasks.downloaded 之和（HTTP 与 BT 任务都算），上传量是 BT
// 任务的 bt_uploaded 之和（只有 BT 会产生上传）。任务被删除后不再计入。
func (s *Store) TrafficTotals() (downloaded, uploaded int64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRow(`SELECT COALESCE(SUM(downloaded),0), COALESCE(SUM(bt_uploaded),0) FROM tasks`)
	if err = row.Scan(&downloaded, &uploaded); err != nil {
		return 0, 0, fmt.Errorf("store traffic totals: %w", err)
	}
	return downloaded, uploaded, nil
}

// UpdateTaskBTSeedingState 持久化手动做种开关与「已结束做种」标记。
func (s *Store) UpdateTaskBTSeedingState(id string, force, stopped bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE tasks SET bt_force_seeding=?, bt_seed_stopped=?, updated_at=? WHERE id=?`,
		boolToInt(force), boolToInt(stopped), time.Now().UTC(), id)
	return err
}

// UpdateTaskBTForceSeeding 只更新手动做种标记（不改变「已结束做种」标记）。
func (s *Store) UpdateTaskBTForceSeeding(id string, force bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE tasks SET bt_force_seeding=?, updated_at=? WHERE id=?`,
		boolToInt(force), time.Now().UTC(), id)
	return err
}

// SaveTorrentMetainfo 缓存一个 BT 任务的 info 字典(bencode 原始字节)。
// 磁力链接在首次拿到元数据后调用;任务重启时优先用它恢复,避免再次
// 依赖 DHT/tracker 抓元数据(离线或 tracker 全挂时也能续传)。
func (s *Store) SaveTorrentMetainfo(id string, info []byte) error {
	if len(info) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO bt_metainfo (task_id, info) VALUES (?, ?)
		ON CONFLICT(task_id) DO UPDATE SET info=excluded.info`, id, info)
	if err != nil {
		return fmt.Errorf("store save metainfo: %w", err)
	}
	return nil
}

// SaveTorrentMeta 缓存一个 BT 任务的完整元数据：info 字典（bencode 原始
// 字节）与完整 metainfo（`.torrent` 字节，含 announce-list / url-list /
// piece layers）。恢复任务时优先用完整 metainfo，避免丢失 tracker 与
// webseed；仅 info 作为离线兜底。metainfo 为空时只更新 info 列。
func (s *Store) SaveTorrentMeta(id string, info, metainfo []byte) error {
	if len(info) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO bt_metainfo (task_id, info, metainfo) VALUES (?, ?, ?)
		ON CONFLICT(task_id) DO UPDATE SET info=excluded.info, metainfo=excluded.metainfo`,
		id, info, metainfo)
	if err != nil {
		return fmt.Errorf("store save metainfo: %w", err)
	}
	return nil
}

// ConvertTaskToBittorrent 将任务原地转换为 BT 任务，并在同一事务内
// 重置 HTTP 侧状态、切换保存目录为 BT 任务目录、写入完整种子元数据。
// status 由调用方决定（通常为 Pending；准备阶段被暂停时为 Paused）。
func (s *Store) ConvertTaskToBittorrent(id, savePath string, info, metainfo []byte, status Status) error {
	if id == "" {
		return errors.New("store: empty task id")
	}
	if savePath == "" {
		return errors.New("store: empty bt save path")
	}
	if len(info) == 0 {
		return errors.New("store: empty torrent info")
	}
	if status == "" {
		status = _pending
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store convert begin: %w", err)
	}
	now := time.Now().UTC()
	res, err := tx.Exec(`UPDATE tasks SET
		protocol=?, save_path=?, total_size=0, downloaded=0, support_range=0,
		etag='', last_modified='', digest_algorithm='', digest='',
		is_allocated=0, chunk_progress='[]', chunk_ranges='[]',
		status=?, error_message='', error_kind='', completed_at=NULL,
		bt_file='', mirrors='[]', bt_sequential=0, bt_files='[]', bt_trackers='[]',
		bt_uploaded=0, bt_force_seeding=0, bt_seed_stopped=0, final_url='',
		updated_at=?
		WHERE id=?`,
		string(protocol.ProtoBT), savePath, string(status), now, id)
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("store convert task: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("store convert task rows: %w", err)
	}
	if n == 0 {
		_ = tx.Rollback()
		return sql.ErrNoRows
	}
	if _, err := tx.Exec(`INSERT INTO bt_metainfo (task_id, info, metainfo) VALUES (?, ?, ?)
		ON CONFLICT(task_id) DO UPDATE SET info=excluded.info, metainfo=excluded.metainfo`,
		id, info, metainfo); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("store convert metainfo: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store convert commit: %w", err)
	}
	return nil
}

// LoadTorrentMeta 读取缓存的 info 字典与完整 metainfo。没有缓存时返回
// (nil, nil, nil)；旧版本缓存只有 info 时 metainfo 为 nil，调用方需要
// 回退到仅 info 的恢复路径。
func (s *Store) LoadTorrentMeta(id string) (info, metainfo []byte, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err = s.db.QueryRow(`SELECT info, metainfo FROM bt_metainfo WHERE task_id=?`, id).Scan(&info, &metainfo)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("store load metainfo: %w", err)
	}
	return info, metainfo, nil
}

// LoadTorrentMetainfo 读取缓存的 info 字典。没有缓存时返回 (nil, nil),
// 让调用方回退到磁力链接/种子文件本身。
func (s *Store) LoadTorrentMetainfo(id string) ([]byte, error) {
	var info []byte
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.db.QueryRow(`SELECT info FROM bt_metainfo WHERE task_id=?`, id).Scan(&info)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store load metainfo: %w", err)
	}
	return info, nil
}

// UpdateTaskChunkRanges 记录 engine 为某个任务实际规划的分块布局。
// 每次 Start() 调用一次，位于 engine 完成分块规划之后
// （参见 engine.Options.ChunkCount + MinChunkSize）。持久化该布局后，
// UI 即可按真实的字节区间渲染分块详情，而不是按线程布局去猜测。
func (s *Store) UpdateTaskChunkRanges(id string, ranges []int64) error {
	if ranges == nil {
		ranges = []int64{}
	}
	rgJSON, _ := json.Marshal(ranges)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE tasks SET chunk_ranges=?, updated_at=? WHERE id=?`,
		string(rgJSON), time.Now().UTC(), id)
	return err
}

// UpdateTaskPriority 更新任务调度优先级（0=普通，1=高，2=紧急）。
// 越界值夹到 [0,2]。
func (s *Store) UpdateTaskPriority(id string, priority int) error {
	if priority < 0 {
		priority = 0
	}
	if priority > 2 {
		priority = 2
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE tasks SET priority=?, updated_at=? WHERE id=?`,
		priority, time.Now().UTC(), id)
	return err
}

// TaskEditable 是一次任务参数编辑要写入的列。
type TaskEditable struct {
	SavePath         string
	ChunkCount       int
	Priority         int
	Mirrors          []string
	BTTrackers       []string
	AuthData         string
	ScheduledStartAt time.Time
	ScheduledStopAt  time.Time
	Group            string
	DownloadLimitKiB int
	UploadLimitKiB   int
}

// UpdateTaskEditable 持久化任务可编辑参数。调用方负责校验运行状态与
// 结构字段是否允许修改。
func (s *Store) UpdateTaskEditable(id string, e TaskEditable) error {
	if e.Priority < 0 {
		e.Priority = 0
	}
	if e.Priority > 2 {
		e.Priority = 2
	}
	mirrors := e.Mirrors
	if mirrors == nil {
		mirrors = []string{}
	}
	mirrorsJSON, err := json.Marshal(mirrors)
	if err != nil {
		return fmt.Errorf("store marshal mirrors: %w", err)
	}
	btTrackers := e.BTTrackers
	if btTrackers == nil {
		btTrackers = []string{}
	}
	btTrackersJSON, err := json.Marshal(btTrackers)
	if err != nil {
		return fmt.Errorf("store marshal bt trackers: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE tasks SET save_path=?, chunk_count=?, priority=?, mirrors=?, bt_trackers=?, auth_data=?,
		scheduled_start_at=?, scheduled_stop_at=?, group_name=?, download_limit_kib=?, upload_limit_kib=?, updated_at=? WHERE id=?`,
		e.SavePath, e.ChunkCount, e.Priority, string(mirrorsJSON), string(btTrackersJSON), e.AuthData,
		scheduleUnix(e.ScheduledStartAt), scheduleUnix(e.ScheduledStopAt), e.Group,
		e.DownloadLimitKiB, e.UploadLimitKiB, time.Now().UTC(), id)
	if err != nil {
		return fmt.Errorf("store update editable: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// scheduleUnix 把计划时间编码为 Unix 秒；零值表示未设置，落库为 0。
func scheduleUnix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// unixSchedule 把库里的 Unix 秒还原为 UTC 时间；0 表示未设置。
func unixSchedule(sec int64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

// UpdateTaskSchedule 更新任务的定时计划字段（零值表示清空）。
func (s *Store) UpdateTaskSchedule(id string, startAt, stopAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE tasks SET scheduled_start_at=?, scheduled_stop_at=?, updated_at=? WHERE id=?`,
		scheduleUnix(startAt), scheduleUnix(stopAt), time.Now().UTC(), id)
	if err != nil {
		return fmt.Errorf("store update schedule: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ListDueScheduledTasks 返回在 now 时刻已到期的定时开始与定时暂停任务。
// 是否真正执行由调度器按任务状态决定（例如已完成任务不应被定时开始）。
func (s *Store) ListDueScheduledTasks(now time.Time) (starts, stops []*Task, err error) {
	collect := func(column string) ([]*Task, error) {
		rows, err := s.db.Query(`SELECT
			id,url,save_path,protocol,total_size,downloaded,support_range,
			etag,last_modified,digest_algorithm,digest,is_allocated,chunk_count,min_chunk_size,chunk_progress,chunk_ranges,status,
			auth_data,error_message,error_kind,created_at,updated_at,completed_at,bt_file,priority,sched_policy,mirrors,bt_sequential,bt_files,bt_trackers,bt_uploaded,bt_force_seeding,bt_seed_stopped,final_url,scheduled_start_at,scheduled_stop_at,group_name,download_limit_kib,upload_limit_kib
			FROM tasks WHERE `+column+` > 0 AND `+column+` <= ?`, now.Unix())
		if err != nil {
			return nil, fmt.Errorf("store list due schedule: %w", err)
		}
		defer rows.Close()
		var out []*Task
		for rows.Next() {
			t, err := scanTask(rows)
			if err != nil {
				return nil, err
			}
			out = append(out, t)
		}
		return out, rows.Err()
	}
	if starts, err = collect("scheduled_start_at"); err != nil {
		return nil, nil, err
	}
	if stops, err = collect("scheduled_stop_at"); err != nil {
		return nil, nil, err
	}
	return starts, stops, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanTask(s scanner) (*Task, error) {
	var (
		t              Task
		cp, rg, mir    string
		btf, btt       string
		support        int
		alloc          int
		seq            int
		force, stopped int
		total, dwn     int64
		completedAtNS  sql.NullTime
		schedStart     int64
		schedStop      int64
		group          string
		downloadLimit  int
		uploadLimit    int
	)
	err := s.Scan(&t.ID, &t.URL, &t.SavePath, &t.Protocol, &total, &dwn,
		&support, &t.ETag, &t.LastModified, &t.DigestAlgorithm, &t.Digest,
		&alloc, &t.ChunkCount, &t.MinChunkSize,
		&cp, &rg, &t.Status, &t.AuthData,
		&t.ErrorMessage, &t.ErrorKind, &t.CreatedAt, &t.UpdatedAt, &completedAtNS, &t.BTFile,
		&t.Priority, &t.SchedPolicy, &mir, &seq, &btf, &btt, &t.BTUploaded,
		&force, &stopped, &t.FinalURL, &schedStart, &schedStop, &group,
		&downloadLimit, &uploadLimit)
	if err != nil {
		return nil, err
	}
	if completedAtNS.Valid {
		t.CompletedAt = completedAtNS.Time
	}
	t.TotalSize = total
	t.Downloaded = dwn
	t.SupportRange = support != 0
	t.IsAllocated = alloc != 0
	t.BTSequential = seq != 0
	t.BTForceSeeding = force != 0
	t.BTSeedStopped = stopped != 0
	t.ScheduledStartAt = unixSchedule(schedStart)
	t.ScheduledStopAt = unixSchedule(schedStop)
	t.Group = group
	t.DownloadLimitKiB = downloadLimit
	t.UploadLimitKiB = uploadLimit
	t.ChunkProgress = []int64{}
	if cp != "" {
		_ = json.Unmarshal([]byte(cp), &t.ChunkProgress)
	}
	t.ChunkRanges = []int64{}
	if rg != "" {
		_ = json.Unmarshal([]byte(rg), &t.ChunkRanges)
	}
	if mir != "" && mir != "[]" {
		_ = json.Unmarshal([]byte(mir), &t.Mirrors)
	}
	if btf != "" && btf != "[]" {
		_ = json.Unmarshal([]byte(btf), &t.BTFiles)
	}
	if btt != "" && btt != "[]" {
		_ = json.Unmarshal([]byte(btt), &t.BTTrackers)
	}
	return &t, nil
}

type Settings struct {
	DefaultSaveDir string
	DefaultThreads int
	MinChunkSize   int64
	UserAgent      string
	Cookies        string
	FTPPassive     bool
	Prealloc       bool
	TaskSort       TaskSort // 任务列表排序方式
	ProxyMode      protocol.ProxyMode

	// ProxyURL 是 Manual 模式下使用的代理地址；其他模式忽略。
	ProxyURL           string
	ProxyBypass        string
	ProxyAutoConfigURL string

	// LimitEnabled 控制是否应用全局上下行限速配置；关闭时下面两个限速
	// 数值仍原样保存，只是运行期不应用。
	LimitEnabled bool

	// DownloadLimitKiB 是全局下行限速（KiB/s）；0 表示不限速。所有下行
	// 流量（HTTP/HTTPS/WebDAV/FTP 任务下载与 BT 下载）共享这一份预算，
	// 合计不超过该值。BTDownloadLimitKiB / BTUploadLimitKiB 仅为旧版本
	// 数据兼容保留，不再作为独立限速生效。
	DownloadLimitKiB int

	// UploadLimitKiB 是全局上行限速（KiB/s）；0 表示不限速。所有上行
	// 流量（当前为 BT 上传/做种）共享这一份预算，合计不超过该值。与
	// DownloadLimitKiB（全局下行限速）彼此独立，各自生效。
	UploadLimitKiB int

	// LightMode 为 true 时，关闭主窗口会直接退出 UI 子进程并释放其内存，
	// 仅保留托盘主进程；重新打开 UI 时再拉起子进程。
	LightMode bool

	// MaxConcurrent 是同时运行的最大下载任务数。<=0 表示使用默认值
	// (DefaultMaxConcurrent)。设置被改小不会自动暂停正在运行的下载,
	// 但超出限额后新加入的任务会保持 Pending 直到有 slot 释放。
	MaxConcurrent int

	// MaxRetries 是单分片/单流的连续失败重试预算（含首次尝试）；
	// <=0 使用 DefaultMaxRetries。
	MaxRetries int
	// StallTimeoutSec 是下载连接连续没有新字节时的停滞超时（秒）；
	// <=0 使用 DefaultStallTimeoutSec。
	StallTimeoutSec int

	// AutoStart 控制操作系统登录后是否自动启动托盘主进程。
	// 持久化开关由托盘主进程通过 mygo.App.SetOpenAtLogin 同步到系统。
	AutoStart bool

	// StartMinimized 控制启动时是否只保留托盘与后台任务、不拉起主窗口。
	// 与 AutoStart 独立配置，普通启动与开机自启都按此开关决定初始可见性。
	StartMinimized bool

	// ResumeOnStartup 控制引擎启动时是否自动恢复上次未完成的下载
	// （残留 Downloading 与 Pending 任务）。默认开启。
	ResumeOnStartup bool

	// ConfirmBeforeExit 控制仍有活动下载时退出托盘或关闭窗口前是否
	// 弹确认对话框。默认开启。
	ConfirmBeforeExit bool

	// DesktopNotifications 控制任务完成/失败时是否发系统桌面通知。默认开启。
	DesktopNotifications bool

	// ClipboardWatch 控制 UI 进程是否监视剪贴板中的下载链接并自动打开
	// 新建任务窗口。默认关闭。
	ClipboardWatch bool

	// PostDownloadAction 是任务完成后执行的动作（空串表示无动作）。
	PostDownloadAction string
	// PostDownloadScript 是 run_script 动作对应的脚本路径。
	PostDownloadScript string

	// LogLevel 是运行期日志级别（debug/info/warn/error），默认 info。
	LogLevel string

	// Language 是当前 UI 界面语言(BCP-47 标签,如 zh-Hans/zh-Hant/ru/de/ja/en)。
	// 空值表示「未设置」——settings.Load 会在首启时通过系统语言兜底;
	// settings.Load 也会校验持久化的值,不再受支持的标签会被替换为默认。
	Language string

	// RpcTransport 是托盘与 UI 子进程之间使用的连接协议:grpc 或 http。
	// 空值/非法值由 settings.Load 归一为 grpc(与改动前的默认一致)。
	//
	// 托盘每个 UI 会话只启动这一种协议服务(不再同时运行 gRPC 与
	// net/http)。修改后保存即写库,下次打开界面(新的 UI 会话)时生效。
	RpcTransport string

	// ---- BitTorrent ----

	// BTPort 是 BitTorrent 客户端的监听端口(同时用于 TCP 与 uTP/UDP);
	// 0 表示由操作系统随机分配一个可用端口。
	BTPort int

	// BTMaxPeers 是每个 BT 任务允许建立的已连接 peer 数上限;
	// <=0 表示使用 DefaultBTMaxPeers。
	BTMaxPeers int

	// BTDownloadLimitKiB / BTUploadLimitKiB 是旧版本分开保存的 BT 下载/
	// 上传限速(KiB/s)，仅为契约/存储兼容保留：限速已拆分为全局下行
	// DownloadLimitKiB 与全局上行 UploadLimitKiB，这两项不再独立生效，
	// 仅在对应全局字段未设置（为 0）时作为旧数据迁移的回退来源。
	BTDownloadLimitKiB int
	BTUploadLimitKiB   int

	// BTDHT 控制是否启用 DHT:磁力链接没有 tracker 时几乎完全依赖
	// DHT 找 peer,因此默认开启。
	BTDHT bool

	// BTPEX 控制是否启用 Peer Exchange(节点交换),默认开启。
	BTPEX bool

	// BTSeedRatio 是做种分享率:上传量达到下载量的该倍数后停止做种。
	// 0 表示下载完成后不再做种。
	BTSeedRatio float64

	// BTSeedTimeLimitMin 是单个任务自下载完成起的最长做种时长（分钟）。
	// 0 表示不限制；手动恢复做种不受该上限约束。
	BTSeedTimeLimitMin int

	// BTMaxSeeding 是自动做种的并发名额上限(只统计非 force 种子)。
	// <=0 表示使用默认值, 分享率为 0 时仍完全不做种。
	BTMaxSeeding int

	// BTMaxUploading 是同时上传的做种任务数上限, 统计全部种子(含手动
	// 恢复做种的 force 种子)。<=0 表示使用默认值。
	BTMaxUploading int

	// BTSeedRotateMin 是做种上传名额的轮换间隔(分钟)。0 表示关闭轮换,
	// 退回先进先出的队列语义; -1 是旧库迁移哨兵(落到默认值)。
	BTSeedRotateMin int

	// BTSeedMinDwellMin 是最短驻留时间(分钟): 刚被选中上传的种子在
	// 此时间内不会被轮换换下。0 表示不保护; -1 是旧库迁移哨兵。
	BTSeedMinDwellMin int

	// BTMaxConcurrent 是 BT 任务专用的同时下载上限。<=0 表示使用默认值。
	BTMaxConcurrent int

	// BTTrackers 是附加 tracker 列表(逗号或换行分隔),会追加到每个
	// BT 任务。对磁力链接尤其有用:内置 tracker 失效时仍能靠这些
	// tracker 找到 peer。
	BTTrackers string

	// BTMaxUnverifiedMiB 是客户端级「未校验数据」上限(MiB),跨所有
	// 种子共享。anacrolix 默认 64 MiB;调低能压掉 BT 的峰值内存,
	// 代价是极端网络下可能限制请求新分片的速度。<=0 表示默认值。
	BTMaxUnverifiedMiB int

	// BTMaxPeerReqKiB 是每条 peer 连接用于请求数据的缓冲上限(KiB)。
	// anacrolix 默认 1 MiB × 连接数,是 BT 内存的另一个大头;
	// <=0 表示默认值。
	BTMaxPeerReqKiB int

	// BTPeersHighWater 是每个种子保留的候选 peer 地址数上限。
	// anacrolix 默认 500;调低减少地址簿占用,<=0 表示默认值。
	BTPeersHighWater int

	// BTEncryption 是 BT 协议混淆/加密策略:preferred(优先,兼容明文)、
	// required(强制,拒绝明文)、disabled(关闭,仅明文)。
	BTEncryption string
	// BTHTTPTracker / BTUDPTracker 分别控制 HTTP(S) 与 UDP tracker 是否公告。
	BTHTTPTracker bool
	BTUDPTracker  bool
	// BTIPv6Mode 是 IP 协议模式:dual(IPv4+IPv6)、ipv4(仅 IPv4)、ipv6(仅 IPv6)。
	BTIPv6Mode string
	// BTLocalDiscovery 控制本地服务发现(LSD, BEP-14)。
	BTLocalDiscovery bool
	// BTUTP 控制是否使用 uTP 作为 peer 传输(关闭后仍保留 DHT 的 UDP socket)。
	BTUTP bool
	// BTUPnP 控制是否通过 UPnP/NAT-PMP 在网关上开放入站端口。
	BTUPnP bool

	// ---- 自适应下载策略 ----

	// AdaptiveEnabled 是自适应总开关；关闭时并发/重试/预算全部退回旧行为。
	AdaptiveEnabled bool
	// AdaptiveConcurrency 控制是否启用 AIMD 自适应并发（P1）。
	AdaptiveConcurrency bool
	// AdaptiveRetry 控制是否启用按错误类型分派与源级熔断（P2）。
	AdaptiveRetry bool
	// MultiSource 控制是否允许用户手填的镜像源参与下载（P4）。
	MultiSource bool
	// BandwidthBroker 控制是否启用全局带宽预算调度（P3）。
	BandwidthBroker bool
	// AdaptiveMinConcurrency / AdaptiveMaxConcurrency 是 AIMD 的并发边界。
	AdaptiveMinConcurrency int
	AdaptiveMaxConcurrency int
	// BandwidthBTDownloadWeight / BandwidthBTUploadWeight 是 BT 下载/上传
	// 在全局带宽预算中的权重（普通 HTTP 任务权重为 1）。
	BandwidthBTDownloadWeight int
	BandwidthBTUploadWeight   int
	// BandwidthSchedule 是时段限速表 JSON（[]adaptive.BandwidthScheduleEntry）。
	// 空串表示不启用时段策略。
	BandwidthSchedule string

	// ---- 远程 HTTP 服务（迁移/读写已接入，设置页 UI 待 P1-6）----

	// RemoteEnabled 是否启用远程 HTTP 服务。
	RemoteEnabled bool
	// RemoteMode 服务模式：api / api_static（见 api.AllRemoteModes）。
	RemoteMode string
	// RemoteHost 监听地址，默认 127.0.0.1。
	RemoteHost string
	// RemotePort 监听端口。
	RemotePort int
	// RemoteStaticDir 前端静态资源根目录（api_static 模式托管）。
	RemoteStaticDir string
	// RemoteTLSCert / RemoteTLSKey 是 TLS 终止使用的 PEM 证书与私钥路径；
	// 两者都为空表示明文 HTTP，缺一个视为配置错误。
	RemoteTLSCert string
	RemoteTLSKey  string
	// RemoteOAuthConfig OAuth 配置 JSON（issuer/client_id/端点/claim 映射等）；
	// 其中 client_secret 在落库前由 settings 加密，读取时透明解密。
	RemoteOAuthConfig string
}

// 远程 HTTP 服务的默认监听地址与端口。默认仅回环，避免开箱暴露到局域网。
const (
	DefaultRemoteHost = "127.0.0.1"
	DefaultRemotePort = 18710
)

// DefaultMaxConcurrent 是 MaxConcurrent 为 0/负数时的兜底默认值;
// 同时也是首次运行 / 列缺省时落盘的初始值。设 3 是为了与主流下载器
// (aria2c 默认 5、IDM 默认 4) 的轻量级场景对齐。
const DefaultMaxConcurrent = 3

// DefaultMaxRetries 是单分片连续失败重试预算的默认值（含首次尝试）。
const DefaultMaxRetries = 8

// MaxMaxRetries 是允许配置的最大重试预算，避免极端值导致长时间卡在重试。
const MaxMaxRetries = 32

// DefaultStallTimeoutSec 是下载连接连续无新字节的默认停滞超时（秒）。
const DefaultStallTimeoutSec = 60

// MinStallTimeoutSec / MaxStallTimeoutSec 是停滞超时允许配置的范围（秒）。
const (
	MinStallTimeoutSec = 5
	MaxStallTimeoutSec = 3600
)

// DefaultBTMaxPeers 是 BTMaxPeers 为 0/负数时的兜底默认值。50 与
// anacrolix/torrent 自身的 EstablishedConnsPerTorrent 默认值一致。
const DefaultBTMaxPeers = 50

// DefaultBTSeedRatio 是首次运行与旧库迁移时使用的做种分享率。
const DefaultBTSeedRatio = 2.0

// DefaultBTMaxSeeding 是同时做种任务数的兜底默认值。
const DefaultBTMaxSeeding = 2

// DefaultBTMaxUploading 是同时上传的做种任务数兜底默认值。
const DefaultBTMaxUploading = 2

// DefaultBTSeedRotateMin 是做种上传名额轮换间隔的兜底默认值(分钟)。
const DefaultBTSeedRotateMin = 10

// DefaultBTSeedMinDwellMin 是最短驻留时间的兜底默认值(分钟)。
const DefaultBTSeedMinDwellMin = 3

// 做种上传名额轮换相关参数的允许范围。上限防止手滑填出离谱的值。
const (
	MaxBTMaxUploading    = 64
	MaxBTSeedRotateMin   = 24 * 60
	MaxBTSeedMinDwellMin = 60
)

// DefaultBTMaxConcurrent 是 BTMaxConcurrent 未配置时的兜底值。
const DefaultBTMaxConcurrent = 2

// BT 客户端内存相关参数的默认值(比 anacrolix 的上游默认更省内存):
//   - 未校验数据上限 64 MiB → 32 MiB;
//   - 每连接请求缓冲 1 MiB → 256 KiB;
//   - 每种子候选 peer 地址上限 500 → 200。
const (
	DefaultBTMaxUnverifiedMiB = 32
	DefaultBTMaxPeerReqKiB    = 256
	DefaultBTPeersHighWater   = 200
)

// BT 加密策略与 IPv6 模式的合法取值及默认值。
const (
	DefaultBTEncryption  = "preferred"
	BTEncryptionRequired = "required"
	BTEncryptionDisabled = "disabled"

	DefaultBTIPv6Mode = "dual"
	BTIPv4Only        = "ipv4"
	BTIPv6Only        = "ipv6"
)

// BT 客户端内存相关参数的**硬下限**。调得比这更低不会更省内存,
// 只会让 BT 传输退化甚至失效——这三个下限都对应上游的具体行为:
//
//   - 每连接请求缓冲:上游 waitForDataAlloc 在「请求长度 > 上限」时
//     直接拒绝该请求(peerconn.go),而 peer 单次请求长度上限是
//     4 × max(chunkSize, 16 KiB) = 64 KiB。设成 16 KiB 会让所有
//     64 KiB 请求被 reject,做种直接失效。上游 CLI 自己也用
//     max(值, 256 KiB) 兜底。
//   - 候选 peer 地址上限:上游 wantPeers() 用 TorrentPeersLowWater
//     (默认 50,lgdm 未覆盖)判断「要不要再找 peer」,而 addPeer 会把
//     地址簿裁到 HighWater。HighWater < LowWater 时会陷入「刚拿到
//     地址就被裁掉、于是又去要地址」的抖动。
//   - 未校验数据上限:上游按**整片长度**累加未校验字节,一旦达到
//     上限就停止请求新分片。设成 1 MiB 时,分片长度 4 MiB 的种子
//     永远处于「一达到上限就停」的状态,吞吐被压到接近单分片串行。
const (
	MinBTMaxUnverifiedMiB = 16
	MinBTMaxPeerReqKiB    = 256
	MinBTPeersHighWater   = 100
)

// MaxBTMaxUnverifiedMiB 等是 UI/库允许的上限,防止手滑填出离谱的值
// (比如把未校验数据设成 4 GiB,反而比上游默认更费内存)。
const (
	MaxBTMaxUnverifiedMiB = 4096
	MaxBTMaxPeerReqKiB    = 65536
	MaxBTPeersHighWater   = 10000
)

// 自适应并发的默认边界。自适应开关首次运行默认开启，
// 用户可在设置页单独关闭或回退到旧行为。
const (
	DefaultAdaptiveMinConcurrency = 1
	DefaultAdaptiveMaxConcurrency = 32
	MaxAdaptiveConcurrencyLimit   = 64
)

// EffectiveAdaptiveMinConcurrency / EffectiveAdaptiveMaxConcurrency 返回
// 有效的并发边界，并保证 min <= max。
func (s Settings) EffectiveAdaptiveMinConcurrency() int {
	hi := clampInt(s.AdaptiveMaxConcurrency, DefaultAdaptiveMaxConcurrency, 1, MaxAdaptiveConcurrencyLimit)
	lo := clampInt(s.AdaptiveMinConcurrency, DefaultAdaptiveMinConcurrency, 1, MaxAdaptiveConcurrencyLimit)
	if lo > hi {
		lo = hi
	}
	return lo
}

func (s Settings) EffectiveAdaptiveMaxConcurrency() int {
	return clampInt(s.AdaptiveMaxConcurrency, DefaultAdaptiveMaxConcurrency, 1, MaxAdaptiveConcurrencyLimit)
}

// 带宽预算权重默认值与允许范围。
const (
	DefaultBandwidthBTDownloadWeight = 2
	DefaultBandwidthBTUploadWeight   = 1
	MinBandwidthWeight               = 1
	MaxBandwidthWeight               = 16
)

// EffectiveBandwidthBTDownloadWeight / EffectiveBandwidthBTUploadWeight
// 把未配置（<=0）与越界值夹到默认值/允许范围内。
func (s Settings) EffectiveBandwidthBTDownloadWeight() int {
	return clampInt(s.BandwidthBTDownloadWeight, DefaultBandwidthBTDownloadWeight, MinBandwidthWeight, MaxBandwidthWeight)
}

func (s Settings) EffectiveBandwidthBTUploadWeight() int {
	return clampInt(s.BandwidthBTUploadWeight, DefaultBandwidthBTUploadWeight, MinBandwidthWeight, MaxBandwidthWeight)
}

// clampInt 把 v 夹到 [lo, hi];v <= 0 表示「未配置」,落到 def。
func clampInt(v, def, lo, hi int) int {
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

// EffectiveMaxConcurrent 返回 MaxConcurrent 的有效值:<=0 视为默认。
func (s Settings) EffectiveMaxConcurrent() int {
	if s.MaxConcurrent <= 0 {
		return DefaultMaxConcurrent
	}
	return s.MaxConcurrent
}

// EffectiveMaxRetries 返回重试预算的有效值：<=0 用默认值，超上限夹到上限。
func (s Settings) EffectiveMaxRetries() int {
	if s.MaxRetries <= 0 {
		return DefaultMaxRetries
	}
	if s.MaxRetries > MaxMaxRetries {
		return MaxMaxRetries
	}
	return s.MaxRetries
}

// EffectiveStallTimeoutSec 返回停滞超时的有效值（秒）：<=0 用默认值，
// 其余夹到 [MinStallTimeoutSec, MaxStallTimeoutSec]。
func (s Settings) EffectiveStallTimeoutSec() int {
	return clampInt(s.StallTimeoutSec, DefaultStallTimeoutSec,
		MinStallTimeoutSec, MaxStallTimeoutSec)
}

// EffectiveBTMaxConcurrent 返回 BT 专用并发上限的有效值:<=0 视为默认。
func (s Settings) EffectiveBTMaxConcurrent() int {
	if s.BTMaxConcurrent <= 0 {
		return DefaultBTMaxConcurrent
	}
	return s.BTMaxConcurrent
}

// EffectiveBTMaxSeeding 返回同时做种任务数的有效值:<=0 视为默认。
func (s Settings) EffectiveBTMaxSeeding() int {
	if s.BTMaxSeeding <= 0 {
		return DefaultBTMaxSeeding
	}
	return s.BTMaxSeeding
}

// EffectiveBTMaxUploading 返回同时上传做种任务数的有效值:<=0 视为默认,
// 超出上限时夹到 MaxBTMaxUploading。
func (s Settings) EffectiveBTMaxUploading() int {
	if s.BTMaxUploading <= 0 {
		return DefaultBTMaxUploading
	}
	if s.BTMaxUploading > MaxBTMaxUploading {
		return MaxBTMaxUploading
	}
	return s.BTMaxUploading
}

// EffectiveBTSeedRotateMin 返回轮换间隔的有效值(分钟):<0 视为默认,
// 0 表示关闭轮换,超出上限时夹到 MaxBTSeedRotateMin。
func (s Settings) EffectiveBTSeedRotateMin() int {
	if s.BTSeedRotateMin < 0 {
		return DefaultBTSeedRotateMin
	}
	if s.BTSeedRotateMin > MaxBTSeedRotateMin {
		return MaxBTSeedRotateMin
	}
	return s.BTSeedRotateMin
}

// EffectiveBTSeedMinDwellMin 返回最短驻留时间的有效值(分钟):<0 视为
// 默认,0 表示不保护,超出上限时夹到 MaxBTSeedMinDwellMin。
func (s Settings) EffectiveBTSeedMinDwellMin() int {
	if s.BTSeedMinDwellMin < 0 {
		return DefaultBTSeedMinDwellMin
	}
	if s.BTSeedMinDwellMin > MaxBTSeedMinDwellMin {
		return MaxBTSeedMinDwellMin
	}
	return s.BTSeedMinDwellMin
}

// EffectiveBTMaxPeers 返回 BTMaxPeers 的有效值:<=0 视为默认。
func (s Settings) EffectiveBTMaxPeers() int {
	if s.BTMaxPeers <= 0 {
		return DefaultBTMaxPeers
	}
	return s.BTMaxPeers
}

// EffectiveBTMaxUnverifiedMiB 返回未校验数据上限的有效值(MiB):
// <=0 视为默认,超出 [Min, Max] 时夹到边界。
func (s Settings) EffectiveBTMaxUnverifiedMiB() int {
	return clampInt(s.BTMaxUnverifiedMiB, DefaultBTMaxUnverifiedMiB,
		MinBTMaxUnverifiedMiB, MaxBTMaxUnverifiedMiB)
}

// EffectiveBTMaxPeerReqKiB 返回每连接请求缓冲上限的有效值(KiB):
// <=0 视为默认,超出 [Min, Max] 时夹到边界。下限 256 KiB 是硬要求——
// 低于它会让上游拒绝超过上限的 peer 请求,做种直接失效。
func (s Settings) EffectiveBTMaxPeerReqKiB() int {
	return clampInt(s.BTMaxPeerReqKiB, DefaultBTMaxPeerReqKiB,
		MinBTMaxPeerReqKiB, MaxBTMaxPeerReqKiB)
}

// EffectiveBTPeersHighWater 返回每种子候选 peer 地址上限的有效值:
// <=0 视为默认,超出 [Min, Max] 时夹到边界。下限必须高于上游的
// TorrentPeersLowWater(50),否则会陷入「拿到地址就被裁掉」的抖动。
func (s Settings) EffectiveBTPeersHighWater() int {
	return clampInt(s.BTPeersHighWater, DefaultBTPeersHighWater,
		MinBTPeersHighWater, MaxBTPeersHighWater)
}

// LoadSettings 读取持久化设置。若 settings 表里还没有 id=1 的行，
// 则插入一条全零的记录（由调用方负责套用默认值），
// 并返回零值的 Settings。
func (s *Store) LoadSettings() (Settings, error) {
	set, _, err := s.LoadSettingsEx()
	return set, err
}

// LoadSettingsEx 与 LoadSettings 相同，但额外报告「这份设置是否已经被
// 保存过」。
//
// saved=false 表示这是真正的首次运行：settings 表里只有一条占位行，
// 用户从来没有保存过设置，调用方应当套用全套默认值；
// saved=true 表示用户已经保存过设置，此时即便某些字段为空（例如下载
// 目录被清空）也必须原样保留 —— 否则一次误操作就会把用户配置全部重置。
func (s *Store) LoadSettingsEx() (Settings, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var (
		saveDir             string
		threads             int
		minChunk            int64
		ua                  string
		cookies             string
		passive             int
		prealloc            int
		taskSort            string
		proxyMode           string
		proxyURL            string
		proxyBypass         string
		proxyPACURL         string
		limitEnabled        int
		downloadLimit       int
		uploadLimit         int
		lightMode           int
		maxConc             int
		maxRetries          int
		stallTimeoutSec     int
		autoStart           int
		startMinimized      int
		resumeOnStartup     int
		confirmBeforeExit   int
		desktopNotify       int
		clipboardWatch      int
		postDownloadAction  string
		postDownloadScript  string
		logLevel            string
		language            string
		btPort              int
		btMaxPeers          int
		btDlLimit           int
		btUlLimit           int
		btDHT               int
		btPEX               int
		btSeedRatio         float64
		btSeedTimeLimit     int
		btMaxSeeding        int
		btMaxConcurrent     int
		btTrackers          string
		btMaxUnverified     int
		btMaxPeerReq        int
		btPeersHigh         int
		btEncryption        string
		btHTTPTracker       int
		btUDPTracker        int
		btIPv6Mode          string
		btLSD               int
		btUTP               int
		btUPnP              int
		btMaxUploading      int
		btSeedRotateMin     int
		btSeedMinDwellMin   int
		adaptiveEnabled     int
		adaptiveConc        int
		adaptiveRetry       int
		multiSource         int
		bandwidthBroker     int
		adaptiveMinConc     int
		adaptiveMaxConc     int
		bandwidthBTDlWeight int
		bandwidthBTUlWeight int
		bandwidthSchedule   string
		rpcTransport        string
		remoteEnabled       int
		remoteMode          string
		remoteHost          string
		remotePort          int
		remoteStaticDir     string
		remoteTLSCert       string
		remoteTLSKey        string
		remoteOAuthConfig   string
		initialized         int
	)
	err := s.db.QueryRow(fmt.Sprintf(`SELECT default_save_dir, default_threads, min_chunk_size,
		user_agent, cookies, ftp_passive, prealloc, task_sort,
		COALESCE(proxy_mode, ''), COALESCE(proxy_url, ''), COALESCE(proxy_bypass, ''),
		COALESCE(proxy_pac_url, ''), COALESCE(limit_enabled, 0),
		COALESCE(download_limit, 0), COALESCE(upload_limit, 0),
		COALESCE(light_mode, 1),
		COALESCE(max_concurrent, 0),
		COALESCE(max_retries, 0),
		COALESCE(stall_timeout_sec, 0),
		COALESCE(auto_start, 0),
		COALESCE(start_minimized, 0),
		COALESCE(resume_on_startup, 1),
		COALESCE(confirm_before_exit, 1),
		COALESCE(desktop_notifications, 1),
		COALESCE(clipboard_watch, 0),
		COALESCE(post_download_action, ''),
		COALESCE(post_download_script, ''),
		COALESCE(log_level, 'info'),
		COALESCE(language, ''),
		COALESCE(rpc_transport, 'grpc'),
		COALESCE(bt_port, 0),
		COALESCE(bt_max_peers, 0),
		COALESCE(bt_download_limit, 0),
		COALESCE(bt_upload_limit, 0),
		COALESCE(bt_dht, 1),
		COALESCE(bt_pex, 1),
		COALESCE(bt_seed_ratio, -1),
		COALESCE(bt_seed_time_limit_min, 0),
		COALESCE(bt_max_seeding, -1),
		COALESCE(bt_max_concurrent, -1),
		COALESCE(bt_trackers, ''),
		COALESCE(bt_max_unverified_mib, 0),
		COALESCE(bt_max_peer_req_kib, 0),
		COALESCE(bt_peers_high_water, 0),
		COALESCE(bt_max_uploading, 0),
		COALESCE(bt_seed_rotate_min, -1),
		COALESCE(bt_seed_min_dwell_min, -1),
		COALESCE(adaptive_enabled, 1),
		COALESCE(adaptive_concurrency, 1),
		COALESCE(adaptive_retry, 1),
		COALESCE(multi_source, 1),
		COALESCE(bandwidth_broker, 1),
		COALESCE(adaptive_min_concurrency, 0),
		COALESCE(adaptive_max_concurrency, 0),
		COALESCE(bandwidth_bt_download_weight, 0),
		COALESCE(bandwidth_bt_upload_weight, 0),
		COALESCE(bandwidth_schedule, ''),
		COALESCE(remote_enabled, 0),
		COALESCE(remote_mode, 'api'),
		COALESCE(remote_host, '%s'),
		COALESCE(remote_port, %d),
		COALESCE(remote_static_dir, ''),
		COALESCE(remote_tls_cert, ''),
		COALESCE(remote_tls_key, ''),
		COALESCE(remote_oauth_config, ''),
		COALESCE(bt_encryption, 'preferred'),
		COALESCE(bt_http_tracker, 1),
		COALESCE(bt_udp_tracker, 1),
		COALESCE(bt_ipv6_mode, 'dual'),
		COALESCE(bt_local_discovery, 1),
		COALESCE(bt_utp, 1),
		COALESCE(bt_upnp, 1),
		COALESCE(initialized, 0)
		FROM settings WHERE id=1`, DefaultRemoteHost, DefaultRemotePort),
	).Scan(&saveDir, &threads, &minChunk, &ua, &cookies, &passive, &prealloc, &taskSort,
		&proxyMode, &proxyURL, &proxyBypass, &proxyPACURL, &limitEnabled, &downloadLimit, &uploadLimit,
		&lightMode, &maxConc, &maxRetries, &stallTimeoutSec, &autoStart, &startMinimized, &resumeOnStartup, &confirmBeforeExit, &desktopNotify, &clipboardWatch, &postDownloadAction, &postDownloadScript, &logLevel, &language, &rpcTransport,
		&btPort, &btMaxPeers, &btDlLimit, &btUlLimit, &btDHT, &btPEX, &btSeedRatio, &btSeedTimeLimit, &btMaxSeeding, &btMaxConcurrent, &btTrackers,
		&btMaxUnverified, &btMaxPeerReq, &btPeersHigh,
		&btMaxUploading, &btSeedRotateMin, &btSeedMinDwellMin,
		&adaptiveEnabled, &adaptiveConc, &adaptiveRetry, &multiSource, &bandwidthBroker,
		&adaptiveMinConc, &adaptiveMaxConc,
		&bandwidthBTDlWeight, &bandwidthBTUlWeight, &bandwidthSchedule,
		&remoteEnabled, &remoteMode, &remoteHost, &remotePort, &remoteStaticDir,
		&remoteTLSCert, &remoteTLSKey, &remoteOAuthConfig,
		&btEncryption, &btHTTPTracker, &btUDPTracker, &btIPv6Mode, &btLSD, &btUTP, &btUPnP,
		&initialized)
	if errors.Is(err, sql.ErrNoRows) {
		// 首次运行：插入一条全零行，以便后续 LoadSettings 能读到。
		// 该行的 initialized 保持 0 —— 它只是占位，不代表用户保存过设置。
		_, ierr := s.db.Exec(`INSERT OR IGNORE INTO settings (id) VALUES (1)`)
		if ierr != nil {
			return Settings{}, false, fmt.Errorf("settings init: %w", ierr)
		}
		return Settings{}, false, nil
	}
	if err != nil {
		return Settings{}, false, fmt.Errorf("settings load: %w", err)
	}
	// 兼容升级：未持久化 proxy_mode 时根据 proxy_url 是否非空推断。
	// - 空 URL ⇒ System（默认，与"未启用"语义一致）
	// - 非空 URL ⇒ Manual（旧版的"启用 HTTP 代理"）
	if btSeedRatio < 0 {
		// 兼容旧库:旧版只有布尔 bt_seeding,-1 表示尚未配置。
		// 新版的默认分享率是 2,老库升级后也落到这个新默认。
		btSeedRatio = DefaultBTSeedRatio
	}
	if btMaxConcurrent < 0 {
		btMaxConcurrent = DefaultBTMaxConcurrent
	}
	if btMaxSeeding < 0 {
		btMaxSeeding = DefaultBTMaxSeeding
	}
	if btSeedTimeLimit < 0 {
		btSeedTimeLimit = 0
	}
	if btMaxUploading < 0 {
		btMaxUploading = DefaultBTMaxUploading
	}
	if btSeedRotateMin < 0 {
		btSeedRotateMin = DefaultBTSeedRotateMin
	}
	if btSeedMinDwellMin < 0 {
		btSeedMinDwellMin = DefaultBTSeedMinDwellMin
	}
	// 内存相关参数夹到 [Min, Max]:库里可能存着旧版本写入的越界值
	// (或被其它客户端直接改过),不能让它们原样流到 BT 客户端。
	btMaxUnverified = clampInt(btMaxUnverified, DefaultBTMaxUnverifiedMiB,
		MinBTMaxUnverifiedMiB, MaxBTMaxUnverifiedMiB)
	btMaxPeerReq = clampInt(btMaxPeerReq, DefaultBTMaxPeerReqKiB,
		MinBTMaxPeerReqKiB, MaxBTMaxPeerReqKiB)
	btPeersHigh = clampInt(btPeersHigh, DefaultBTPeersHighWater,
		MinBTPeersHighWater, MaxBTPeersHighWater)
	mode := protocol.ParseProxyMode(proxyMode)
	if proxyMode == "" {
		if proxyURL != "" {
			mode = protocol.ProxyModeManual
		} else {
			mode = protocol.ProxyModeSystem
		}
	}
	return Settings{
		DefaultSaveDir:     saveDir,
		DefaultThreads:     threads,
		MinChunkSize:       minChunk,
		UserAgent:          ua,
		Cookies:            cookies,
		FTPPassive:         passive != 0,
		Prealloc:           prealloc != 0,
		TaskSort:           TaskSort(taskSort),
		ProxyMode:          mode,
		ProxyURL:           proxyURL,
		ProxyBypass:        proxyBypass,
		ProxyAutoConfigURL: proxyPACURL,
		LimitEnabled:       limitEnabled != 0,
		DownloadLimitKiB:   downloadLimit,
		UploadLimitKiB:     uploadLimit,
		// light_mode 列缺省值为 1（轻量模式为新用户的默认）；
		// 老数据库在迁移后会得到这个缺省，无需特别处理。
		LightMode: lightMode != 0,
		// max_concurrent 列缺省值为 0(<DefaultMaxConcurrent 视为未配置);
		// 调用方 (settings.Load) 会套用首次运行默认值。
		MaxConcurrent:   maxConc,
		MaxRetries:      maxRetries,
		StallTimeoutSec: stallTimeoutSec,
		// auto_start 列缺省值为 0:首次运行不自动开机自启,符合
		// 「默认不打扰用户」原则;用户在「设置」里显式开启才会注册。
		AutoStart:      autoStart != 0,
		StartMinimized: startMinimized != 0,
		// resume_on_startup / confirm_before_exit 缺省为 1：默认自动恢复
		// 未完成任务，并在仍有活动任务时退出前确认。
		ResumeOnStartup:      resumeOnStartup != 0,
		ConfirmBeforeExit:    confirmBeforeExit != 0,
		DesktopNotifications: desktopNotify != 0,
		ClipboardWatch:       clipboardWatch != 0,
		PostDownloadAction:   postDownloadAction,
		PostDownloadScript:   postDownloadScript,
		LogLevel:             logLevel,
		// language 列缺省值为空:settings.Load 把空值视为「未设置」,
		// 走系统语言兜底;校验/兜底都在 settings 层,这里只透传原始值。
		Language: language,
		// rpc_transport 列缺省 'grpc':校验与兜底都在 settings 层,这里只
		// 透传原始值(空串也照传,由 settings.Load 归一)。
		RpcTransport: rpcTransport,
		// BT 列的缺省值只表达「尚未配置」;首次运行默认值由 settings.Load
		// 套用,旧库的 bt_seeding 布尔开关在上方迁移为分享率/并发默认值。
		BTPort:                    btPort,
		BTMaxPeers:                btMaxPeers,
		BTDownloadLimitKiB:        btDlLimit,
		BTUploadLimitKiB:          btUlLimit,
		BTDHT:                     btDHT != 0,
		BTPEX:                     btPEX != 0,
		BTSeedRatio:               btSeedRatio,
		BTSeedTimeLimitMin:        btSeedTimeLimit,
		BTMaxSeeding:              btMaxSeeding,
		BTMaxConcurrent:           btMaxConcurrent,
		BTTrackers:                btTrackers,
		BTMaxUnverifiedMiB:        btMaxUnverified,
		BTMaxPeerReqKiB:           btMaxPeerReq,
		BTPeersHighWater:          btPeersHigh,
		BTEncryption:              btEncryption,
		BTHTTPTracker:             btHTTPTracker != 0,
		BTUDPTracker:              btUDPTracker != 0,
		BTIPv6Mode:                btIPv6Mode,
		BTLocalDiscovery:          btLSD != 0,
		BTUTP:                     btUTP != 0,
		BTUPnP:                    btUPnP != 0,
		BTMaxUploading:            btMaxUploading,
		BTSeedRotateMin:           btSeedRotateMin,
		BTSeedMinDwellMin:         btSeedMinDwellMin,
		AdaptiveEnabled:           adaptiveEnabled != 0,
		AdaptiveConcurrency:       adaptiveConc != 0,
		AdaptiveRetry:             adaptiveRetry != 0,
		MultiSource:               multiSource != 0,
		BandwidthBroker:           bandwidthBroker != 0,
		AdaptiveMinConcurrency:    adaptiveMinConc,
		AdaptiveMaxConcurrency:    adaptiveMaxConc,
		BandwidthBTDownloadWeight: bandwidthBTDlWeight,
		BandwidthBTUploadWeight:   bandwidthBTUlWeight,
		BandwidthSchedule:         bandwidthSchedule,
		RemoteEnabled:             remoteEnabled != 0,
		RemoteMode:                remoteMode,
		RemoteHost:                remoteHost,
		RemotePort:                remotePort,
		RemoteStaticDir:           remoteStaticDir,
		RemoteTLSCert:             remoteTLSCert,
		RemoteTLSKey:              remoteTLSKey,
		RemoteOAuthConfig:         remoteOAuthConfig,
	}, initialized != 0, nil
}

// SaveSettings upsert 已持久化的 settings 行。
//
// 写入时同时把 initialized 置 1：这份设置从此算「用户保存过」，
// 下次启动不再走首次运行的全套默认值（见 LoadSettingsEx）。
func (s *Store) SaveSettings(s2 Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO settings (id, default_save_dir, default_threads,
		min_chunk_size, user_agent, cookies, ftp_passive, prealloc, task_sort,
		proxy_mode, proxy_url, proxy_bypass, proxy_pac_url, limit_enabled, download_limit, upload_limit,
		light_mode, max_concurrent, max_retries, stall_timeout_sec, auto_start, start_minimized,
		language, rpc_transport, bt_port, bt_max_peers, bt_download_limit, bt_upload_limit,
		bt_dht, bt_pex, bt_seeding, bt_seed_ratio, bt_seed_time_limit_min, bt_max_seeding, bt_max_concurrent, bt_trackers,
		bt_max_unverified_mib, bt_max_peer_req_kib, bt_peers_high_water,
		bt_max_uploading, bt_seed_rotate_min, bt_seed_min_dwell_min,
		adaptive_enabled, adaptive_concurrency, adaptive_retry, multi_source, bandwidth_broker,
		adaptive_min_concurrency, adaptive_max_concurrency,
		bandwidth_bt_download_weight, bandwidth_bt_upload_weight, bandwidth_schedule,
		resume_on_startup, confirm_before_exit, desktop_notifications, clipboard_watch,
		post_download_action, post_download_script, log_level,
		remote_enabled, remote_mode, remote_host, remote_port, remote_static_dir,
		remote_tls_cert, remote_tls_key, remote_oauth_config,
		bt_encryption, bt_http_tracker, bt_udp_tracker, bt_ipv6_mode, bt_local_discovery, bt_utp, bt_upnp,
		initialized)
	VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)
	ON CONFLICT(id) DO UPDATE SET
			default_save_dir=excluded.default_save_dir,
			default_threads=excluded.default_threads,
			min_chunk_size=excluded.min_chunk_size,
			user_agent=excluded.user_agent,
			cookies=excluded.cookies,
			ftp_passive=excluded.ftp_passive,
			prealloc=excluded.prealloc,
			task_sort=excluded.task_sort,
			proxy_mode=excluded.proxy_mode,
			proxy_url=excluded.proxy_url,
			proxy_bypass=excluded.proxy_bypass,
			proxy_pac_url=excluded.proxy_pac_url,
			limit_enabled=excluded.limit_enabled,
			download_limit=excluded.download_limit,
			upload_limit=excluded.upload_limit,
			light_mode=excluded.light_mode,
			max_concurrent=excluded.max_concurrent,
			max_retries=excluded.max_retries,
			stall_timeout_sec=excluded.stall_timeout_sec,
			auto_start=excluded.auto_start,
			start_minimized=excluded.start_minimized,
			language=excluded.language,
			rpc_transport=excluded.rpc_transport,
			bt_port=excluded.bt_port,
			bt_max_peers=excluded.bt_max_peers,
			bt_download_limit=excluded.bt_download_limit,
			bt_upload_limit=excluded.bt_upload_limit,
			bt_dht=excluded.bt_dht,
			bt_pex=excluded.bt_pex,
			bt_seeding=excluded.bt_seeding,
			bt_seed_ratio=excluded.bt_seed_ratio,
			bt_seed_time_limit_min=excluded.bt_seed_time_limit_min,
			bt_max_seeding=excluded.bt_max_seeding,
			bt_max_concurrent=excluded.bt_max_concurrent,
			bt_trackers=excluded.bt_trackers,
			bt_max_unverified_mib=excluded.bt_max_unverified_mib,
			bt_max_peer_req_kib=excluded.bt_max_peer_req_kib,
			bt_peers_high_water=excluded.bt_peers_high_water,
			bt_max_uploading=excluded.bt_max_uploading,
			bt_seed_rotate_min=excluded.bt_seed_rotate_min,
			bt_seed_min_dwell_min=excluded.bt_seed_min_dwell_min,
			adaptive_enabled=excluded.adaptive_enabled,
			adaptive_concurrency=excluded.adaptive_concurrency,
			adaptive_retry=excluded.adaptive_retry,
			multi_source=excluded.multi_source,
			bandwidth_broker=excluded.bandwidth_broker,
			adaptive_min_concurrency=excluded.adaptive_min_concurrency,
			adaptive_max_concurrency=excluded.adaptive_max_concurrency,
			bandwidth_bt_download_weight=excluded.bandwidth_bt_download_weight,
			bandwidth_bt_upload_weight=excluded.bandwidth_bt_upload_weight,
			bandwidth_schedule=excluded.bandwidth_schedule,
			resume_on_startup=excluded.resume_on_startup,
			confirm_before_exit=excluded.confirm_before_exit,
			desktop_notifications=excluded.desktop_notifications,
			clipboard_watch=excluded.clipboard_watch,
			post_download_action=excluded.post_download_action,
			post_download_script=excluded.post_download_script,
			log_level=excluded.log_level,
			remote_enabled=excluded.remote_enabled,
			remote_mode=excluded.remote_mode,
			remote_host=excluded.remote_host,
			remote_port=excluded.remote_port,
			remote_static_dir=excluded.remote_static_dir,
			remote_tls_cert=excluded.remote_tls_cert,
			remote_tls_key=excluded.remote_tls_key,
			remote_oauth_config=excluded.remote_oauth_config,
			bt_encryption=excluded.bt_encryption,
			bt_http_tracker=excluded.bt_http_tracker,
			bt_udp_tracker=excluded.bt_udp_tracker,
			bt_ipv6_mode=excluded.bt_ipv6_mode,
			bt_local_discovery=excluded.bt_local_discovery,
			bt_utp=excluded.bt_utp,
			bt_upnp=excluded.bt_upnp,
			initialized=excluded.initialized`,
		s2.DefaultSaveDir, s2.DefaultThreads, s2.MinChunkSize,
		s2.UserAgent, s2.Cookies, boolToInt(s2.FTPPassive), boolToInt(s2.Prealloc),
		string(s2.TaskSort),
		string(protocol.ProxyMode(s2.ProxyMode).String()), s2.ProxyURL, s2.ProxyBypass,
		s2.ProxyAutoConfigURL, boolToInt(s2.LimitEnabled), s2.DownloadLimitKiB, s2.UploadLimitKiB,
		boolToInt(s2.LightMode),
		s2.MaxConcurrent,
		s2.MaxRetries,
		s2.StallTimeoutSec,
		boolToInt(s2.AutoStart),
		boolToInt(s2.StartMinimized),
		s2.Language,
		s2.RpcTransport,
		s2.BTPort,
		s2.BTMaxPeers,
		s2.BTDownloadLimitKiB,
		s2.BTUploadLimitKiB,
		boolToInt(s2.BTDHT),
		boolToInt(s2.BTPEX),
		boolToInt(s2.BTSeedRatio > 0),
		s2.BTSeedRatio,
		s2.BTSeedTimeLimitMin,
		s2.BTMaxSeeding,
		s2.BTMaxConcurrent,
		s2.BTTrackers,
		s2.BTMaxUnverifiedMiB,
		s2.BTMaxPeerReqKiB,
		s2.BTPeersHighWater,
		s2.BTMaxUploading,
		s2.BTSeedRotateMin,
		s2.BTSeedMinDwellMin,
		boolToInt(s2.AdaptiveEnabled),
		boolToInt(s2.AdaptiveConcurrency),
		boolToInt(s2.AdaptiveRetry),
		boolToInt(s2.MultiSource),
		boolToInt(s2.BandwidthBroker),
		s2.AdaptiveMinConcurrency,
		s2.AdaptiveMaxConcurrency,
		s2.BandwidthBTDownloadWeight,
		s2.BandwidthBTUploadWeight,
		s2.BandwidthSchedule,
		boolToInt(s2.ResumeOnStartup),
		boolToInt(s2.ConfirmBeforeExit),
		boolToInt(s2.DesktopNotifications),
		boolToInt(s2.ClipboardWatch),
		s2.PostDownloadAction,
		s2.PostDownloadScript,
		s2.LogLevel,
		boolToInt(s2.RemoteEnabled),
		s2.RemoteMode,
		s2.RemoteHost,
		s2.RemotePort,
		s2.RemoteStaticDir,
		s2.RemoteTLSCert,
		s2.RemoteTLSKey,
		s2.RemoteOAuthConfig,
		s2.BTEncryption,
		boolToInt(s2.BTHTTPTracker),
		boolToInt(s2.BTUDPTracker),
		s2.BTIPv6Mode,
		boolToInt(s2.BTLocalDiscovery),
		boolToInt(s2.BTUTP),
		boolToInt(s2.BTUPnP),
	)
	if err != nil {
		return fmt.Errorf("settings save: %w", err)
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
