// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package bittorrent 基于 anacrolix/torrent 为 lgdm 提供 BitTorrent 下载。
//
// 设计要点:
//
//   - 进程内共享一个 torrent.Client(多任务共用同一个 TCP/uTP 监听端口、
//     一份 DHT 路由表与一份连接池),每个任务只持有自己的 *torrent.Torrent
//     句柄与各自的数据目录;
//   - 每个任务通过 storage.NewFileOpts(ClientBaseDir=任务目录) 指定独立的
//     存储根目录,种子内容因此落在 <任务目录>/<种子名>/... 之下(单文件
//     种子则是 <任务目录>/<文件名>);
//   - 数据先写入 ".part" 文件,该文件全部下载完成后由 anacrolix 重命名为
//     正式文件名——「任务目录里出现正式文件」即「该文件已完成」的天然
//     标记,断点续传因此不需要额外的状态文件;
//   - 下载/上传限速通过原地调整 rate.Limiter 生效;监听端口、DHT、PEX、
//     连接数上限这类客户端构造期参数则需要在客户端重建时生效:Manager
//     在没有活动任务时立刻重建,否则延后到最后一个任务结束(见 ApplyConfig)。
//
// 与 HTTP 分片引擎的关系:scheduler 对 BT 任务不再构造 ProtocolDriver,
// 而是走本包的 Manager/Handle,进度由 Handle.Snapshot 提供。
//
// uTP 传输层:github.com/anacrolix/go-utp 在 CGO_ENABLED=0 时自动使用纯 Go
// 实现,不需要额外 build tag;项目正式构建固定 CGO_ENABLED=0。
package bittorrent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"golang.org/x/time/rate"

	"lgo_download_manager/internal/logging"
)

// ErrAlreadyAdded 表示同一个种子(infohash)已经在当前客户端里下载。
// scheduler 用它判定「重复添加」并给出可读错误,而不是让两个任务
// 共享同一个 Torrent(那会让两者的进度互相覆盖)。
var ErrAlreadyAdded = errors.New("bittorrent: torrent already added")

// Config 是 BT 客户端的运行参数,由 scheduler 从 store.Settings 映射而来。
type Config struct {
	// ListenPort 是 BT 客户端的 TCP/uTP 监听端口;0 表示由系统随机分配。
	ListenPort int
	// MaxPeersPerTorrent 是每个种子允许建立的已连接 peer 数上限;<=0 用默认值。
	MaxPeersPerTorrent int
	// DownloadLimit / UploadLimit 是全局共享限速(字节/秒,所有种子合计);
	// <=0 表示不限速。限速器挂在每个种子上,支持原地调整。
	DownloadLimit int64
	UploadLimit   int64
	// EnableDHT 控制是否启用 DHT(磁力链接无 tracker 时的主要 peer 来源)。
	EnableDHT bool
	// EnablePEX 控制是否启用 Peer Exchange(节点交换)。
	EnablePEX bool
	// SeedRatio 是做种分享率:上传量达到下载量的该倍数后由 scheduler
	// 停止做种。0 表示任务完成即断开。
	SeedRatio float64
	// SeedTimeLimit 是单个任务自下载完成起的最长做种时长;<=0 不限制。
	// 手动恢复做种不受该上限约束。
	SeedTimeLimit time.Duration
	// MaxSeeding 是 scheduler 允许同时上传的自动做种任务数(不含手动
	// 恢复做种的 force 种子)。
	MaxSeeding int
	// MaxUploading 是 scheduler 允许同时上传的做种任务数上限(含 force
	// 种子);<=0 时 scheduler 退回 MaxSeeding。
	MaxUploading int
	// SeedRotateMin 是做种上传名额的轮换间隔(分钟);0 表示关闭轮换,
	// 退回先进先出的队列语义。
	SeedRotateMin int
	// SeedMinDwellMin 是最短驻留时间(分钟):刚被选中上传的种子在此时间
	// 内不会被轮换换下;0 表示不保护。
	SeedMinDwellMin int
	// MaxConcurrentTasks 是 scheduler 允许同时运行的 BT 任务数;
	// 该值不参与底层客户端构造,仅随配置一起传递。
	MaxConcurrentTasks int
	// ExtraTrackers 是追加到每个任务的 tracker 列表(逗号/换行已在
	// scheduler 侧拆分)。磁力链接自带 tracker 较少时尤其有用。
	ExtraTrackers []string
	// MaxUnverifiedBytes 是跨所有种子共享的未校验数据上限(字节)。
	// <=0 用 defaultMaxUnverifiedBytes(32 MiB,小于上游默认的 64 MiB)。
	// 未校验数据是 BT 客户端的主要常驻内存来源之一。
	MaxUnverifiedBytes int64
	// MaxAllocPeerRequestDataPerConn 是每条 peer 连接的请求数据缓冲
	// 上限(字节)。<=0 用 defaultMaxAllocPeerRequestDataPerConn
	// (256 KiB,小于上游默认的 1 MiB)。必须不小于对端的请求块大小。
	MaxAllocPeerRequestDataPerConn int
	// TorrentPeersHighWater 是每个种子保留的候选 peer 地址数上限。
	// <=0 用 defaultTorrentPeersHighWater(200,上游默认 500)。
	TorrentPeersHighWater int
	// HTTPProxy 供 tracker 公告 / webseed / HTTP 抓取元数据使用的代理
	// 解析函数,通常来自 protocol.HTTPProxyFunc()。
	HTTPProxy func(*http.Request) (*url.URL, error)
	// PeerProxy 解析 peer 连接(host:port)应使用的代理地址,通常来自
	// protocol.PeerProxyFunc()。每次拨号动态解析,仅在用户配置手动代理时
	// 返回代理地址;nil 表示 peer 连接沿用 anacrolix 默认直连拨号器。
	PeerProxy func(hostPort string) (*url.URL, error)
	// Encryption 是协议混淆/加密策略:空串或 preferred 表示优先混淆但
	// 兼容明文;required 强制加密并拒绝明文;disabled 关闭混淆仅用明文。
	Encryption string
	// DisableHTTPTracker / DisableUDPTracker 分别禁用 HTTP(S) 与 UDP tracker。
	DisableHTTPTracker bool
	DisableUDPTracker  bool
	// IPv6Mode 是 IP 协议模式:空串或 dual 表示 IPv4+IPv6 双栈;ipv4 仅
	// IPv4(禁用 IPv6);ipv6 仅 IPv6(禁用 IPv4)。
	IPv6Mode string
	// DisableLSD 禁用本地服务发现(LSD, BEP-14)。
	DisableLSD bool
	// DisableUTP 禁用 uTP peer 传输(关闭后仍保留 DHT 用的 UDP socket)。
	DisableUTP bool
	// EnableUPnP 允许通过 UPnP/NAT-PMP 在网关上开放 TCP/UDP 监听端口。
	EnableUPnP bool
}

// defaultMaxPeersPerTorrent 与 anacrolix/torrent 的
// EstablishedConnsPerTorrent 默认值保持一致。
const defaultMaxPeersPerTorrent = 50

// 内存相关参数的兜底默认值,均比 anacrolix 上游默认更省内存:
// 未校验数据 64 MiB → 32 MiB、每连接请求缓冲 1 MiB → 256 KiB、
// 每种子候选 peer 地址上限 500 → 200。
const (
	defaultMaxUnverifiedBytes             = 32 << 20
	defaultMaxAllocPeerRequestDataPerConn = 256 << 10
	defaultTorrentPeersHighWater          = 200
)

// minSpeedSample 是两次速度采样之间的最小间隔。低于这个间隔就沿用
// 上一次的结果而不重置基准——调度器(每秒采一次进度)与详情面板
// (每秒采一次详情)都会读速度,若每次采样都重置基准,两者会互相
// 「偷走」字节增量,各自算出来的速度都偏低。
const minSpeedSample = 500 * time.Millisecond

// maxPieceBuckets 是详情快照里分片进度的最大桶数。分片热力图最多画
// maxTiles(1024) 块,再细也看不出来。
const maxPieceBuckets = 1024

// maxPieceScan 是单次采样最多读取的分片数。超大体积 + 极小分片的种子
// 会有几十万个分片,逐个读会让每次详情采样变得很重;超过这个数就
// 按等距抽样(桶内的完成度用样本估算)。
const maxPieceScan = 65536

// btStallThreshold 是判定「下载停滞」的无进度时长阈值。
const btStallThreshold = 20 * time.Second

// Detail.State 的取值。契约层用同名常量暴露给 UI。
const (
	btStateMetadata    = "metadata"
	btStateSearching   = "searching"
	btStateStalled     = "stalled"
	btStateDownloading = "downloading"
	btStateCompleted   = "completed"
	btStateSeeding     = "seeding"
)

// Detail.State 的导出取值，供调度器重建离线详情时复用。
const (
	StateMetadata    = btStateMetadata
	StateSearching   = btStateSearching
	StateStalled     = btStateStalled
	StateDownloading = btStateDownloading
	StateCompleted   = btStateCompleted
	StateSeeding     = btStateSeeding
)

// trackerStateBook 记录客户端最近的 tracker announce 状态。回调可能在
// anacrolix 持有客户端锁时触发,因此使用独立互斥锁,不在锁内调用客户端。
type trackerStateBook struct {
	mu      sync.Mutex
	entries map[string]trackerEntry
}

type trackerEntry struct {
	status    string
	message   string
	successes int
	failures  int
}

func newTrackerStateBook() *trackerStateBook {
	return &trackerStateBook{entries: make(map[string]trackerEntry)}
}

func trackerStateKey(infoHash, url string) string {
	return strings.ToLower(infoHash) + "\x00" + url
}

func (b *trackerStateBook) handle(ev torrent.StatusUpdatedEvent) {
	if b == nil || ev.InfoHash == "" || ev.Url == "" {
		return
	}
	key := trackerStateKey(ev.InfoHash, ev.Url)
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[key]
	if e.status == "" {
		e.status = "idle"
	}
	switch ev.Event {
	case torrent.TrackerConnected:
		e.status = "working"
		e.message = ""
	case torrent.TrackerDisconnected:
		if e.status != "error" {
			e.status = "idle"
		}
	case torrent.TrackerAnnounceSuccessful:
		e.status = "working"
		e.message = ""
		e.successes++
	case torrent.TrackerAnnounceError:
		e.status = "error"
		e.failures++
		if ev.Error != nil {
			e.message = ev.Error.Error()
		} else {
			e.message = "tracker announce failed"
		}
	}
	b.entries[key] = e
}

func (b *trackerStateBook) snapshot(infoHash string, urls []string) []TrackerStatus {
	if len(urls) == 0 {
		return nil
	}
	out := make([]TrackerStatus, 0, len(urls))
	if b != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
	}
	for _, u := range urls {
		ts := TrackerStatus{URL: u, Status: "idle"}
		if b != nil {
			if e, ok := b.entries[trackerStateKey(infoHash, u)]; ok {
				ts.Status = e.status
				if ts.Status == "" {
					ts.Status = "idle"
				}
				ts.Message = e.message
				ts.Successes = e.successes
				ts.Failures = e.failures
			}
		}
		out = append(out, ts)
	}
	return out
}

// torrentLimiters 是单个种子独有的一对限速器。每个任务各自持有一份，
// 调度器通过 Handle.SetLimits 按「单任务限速 + 全局分配」写入速率，
// 不会再出现多个种子共享同一限速器导致无法单独限速的问题。
type torrentLimiters struct {
	dl, ul *rate.Limiter
}

// Manager 拥有进程内共享的 BT 客户端。
//
// 并发安全:所有导出方法都可以从多个 goroutine 调用。
type Manager struct {
	mu sync.Mutex
	// cfg 是最近一次生效的配置;重启客户端的延迟重建也以它为准。
	cfg Config
	cl  *torrent.Client
	// limMu 保护 torrentLimiters:活动种子到其独立限速器的映射。
	// 锁序固定为 m.mu -> limMu（需要同时持有时先取 m.mu）。
	limMu           sync.RWMutex
	torrentLimiters map[*torrent.Torrent]*torrentLimiters
	// active 是当前已加入客户端的种子数(下载中 + 做种中)。
	active int
	// restartPending 表示配置里存在只能在客户端构造期生效的改动,
	// 等 active 归零后重建客户端。
	restartPending bool
	closed         bool
	// trackerState 保存当前客户端最近一次 tracker announce 状态。
	trackerState *trackerStateBook
}

// Handle 是单个 BT 任务的下载句柄。
type Handle struct {
	m   *Manager
	t   *torrent.Torrent
	dir string
	st  storage.ClientImplCloser
	// dl/ul 是该种子独有的限速器（不是客户端共享的）。上游会同时检查
	// 种子级与客户端级限速器；这里把客户端下载限速保持 nil，避免限速
	// 耗尽令牌时拒绝新连接，因此单任务与全局 BT 分配都写在这一对上。
	dl, ul *rate.Limiter

	once sync.Once
	// done 在 Close 时关闭,用于让「等元数据再标记下载」的 goroutine 退出。
	done chan struct{}

	// 任务级下载选项（顺序下载 / 选择性下载）与其唤醒通道。选项由
	// SetSequential / SetFilePriority 写入，downloadLoop 统一应用。
	downloadOnce sync.Once
	optsMu       sync.Mutex
	sequential   bool
	files        []string
	optsVer      uint64
	wake         chan struct{}

	sampleMu   sync.Mutex
	lastBytes  int64
	lastSample time.Time
	speed      float64

	// 进度停滞检测基准：最后一次观察到已下载字节增长的时刻。
	progressMu        sync.Mutex
	lastProgressBytes int64
	lastProgressAt    time.Time

	trackerState *trackerStateBook
	// 上传方向的速度采样:与下载方向同构,单独记一份基准字节数与
	// 基准时间(两者共用一个时间基准会让后采样的一方永远算出 0)。
	lastUpBytes  int64
	lastUpSample time.Time
	upSpeed      float64

	// closed 在 Close 之后置位。Close 会把种子从客户端摘除,此后
	// Torrent 上的统计/文件表都不再可信;而详情采样(UI 轮询)与做种
	// 监控可能正与 Close 并发,置位后它们直接返回,不去触碰已失效的
	// Torrent 对象。
	closed atomic.Bool
}

// FileProgress 是单个种子文件(相对任务目录)的进度。
type FileProgress struct {
	// Path 是文件相对任务目录的路径(含种子名目录,使用 '/' 分隔,
	// 与 anacrolix 默认文件存储的落盘布局一致):
	// 单文件种子 = <种子名>,多文件种子 = <种子名>/<种子内相对路径>。
	Path string
	// Length 是文件字节数;Completed 是已完成字节数。
	Length    int64
	Completed int64
	// Selected 表示该文件是否在选择性下载范围内（未设置选择时全部为 true）。
	Selected bool
}

// PeerInfo 是当前已连接 peer 的实时快照。
type PeerInfo struct {
	Addr       string
	Source     string
	Network    string
	DownBPS    float64
	UpBPS      float64
	Downloaded int64
	Uploaded   int64
	Pieces     int
}

// TrackerStatus 是单个 tracker 的最近 announce 状态。
type TrackerStatus struct {
	URL       string
	Status    string
	Message   string
	Successes int
	Failures  int
}

// Snapshot 是一次进度采样:一次调用取齐 UI/调度器需要的全部易变字段。
type Snapshot struct {
	Name       string
	Total      int64
	Downloaded int64
	SpeedBPS   float64
	Peers      int
	Seeding    bool
	Complete   bool
	Files      []FileProgress
}

// Detail 是 BT 任务的详情快照:供「任务详情」窗口展示。
//
// 字段组织参照 qBittorrent / aria2 的 BT 信息面板——种子哈希(Infohash)、
// 分片大小与数量、上下行速度、已连接 peer 的构成、做种状态、tracker 列表
// 与文件清单。这些全是**易变**数据(peer 数每秒都在变),必须实时采样,
// 因此不走 store.Task(那是落库的静态快照),而是单独一条 IPC 查询。
type Detail struct {
	// Name 是种子名(元数据未到时可能为空)。
	Name string
	// InfoHash 是种子的 infohash(40 位十六进制)。
	InfoHash string
	// Total 是种子总大小;Downloaded/Uploaded 分别是已下载/已上传字节数。
	Total      int64
	Downloaded int64
	Uploaded   int64
	// SpeedBPS 是下载速度(字节/秒);UploadBPS 是上传速度(字节/秒)。
	SpeedBPS  float64
	UploadBPS float64
	// Peers 是已建立的连接数;TotalPeers 是 tracker/DHT 报告的 peer 总数;
	// Seeders 是其中已连接的做种者;Leechers 是其余(下载者)。
	Peers      int
	TotalPeers int
	Seeders    int
	Leechers   int
	// PieceLength 是分片大小;Pieces 是分片总数;PiecesDone 是已完成分片数。
	PieceLength int64
	Pieces      int
	PiecesDone  int
	// PieceBuckets 是分片级进度:把全部分片按等宽分成最多 maxPieceBuckets
	// 个桶,每个桶一个字节(0=未开始,255=完整),值是桶内已下载字节的占比。
	// 「分片热力图」按它着色——分片数可能上万,而马赛克最多画 1024 块,
	// 聚合后既够画又不占 IPC 带宽。
	PieceBuckets []uint8
	// CompletePieceBuckets 与 PieceBuckets 同宽,但值是桶内「已通过哈希
	// 校验的完整分片」占比。已下满字节但未校验(或校验失败)的分片不计入,
	// 「完整分片热力图」按它着色,能看出哪些区域真正拿到了手。
	CompletePieceBuckets []uint8
	// Seeding 表示数据已完整且正在做种;Complete 表示数据已完整。
	Seeding  bool
	Complete bool
	// Files 是种子内各文件的进度。
	Files []FileProgress
	// Trackers 是种子声明的 tracker 地址(announce URL)。
	Trackers []string
	// TrackerStatuses 与 Trackers 一一对应，附带最近的 announce 状态。
	TrackerStatuses []TrackerStatus
	// PeerList 是当前已连接 peer 的逐条快照。
	PeerList []PeerInfo
	// State 是综合种子进度/peer/停滞情况得到的状态名。
	State string
}

// New 构造 Manager 并立即创建底层客户端。cfg 中的代理函数可以为 nil。
func New(cfg Config) (*Manager, error) {
	m := &Manager{cfg: cfg}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startClientLocked(); err != nil {
		return nil, err
	}
	return m, nil
}

// ApplyConfig 应用新的设置。限速会立刻生效;监听端口 / DHT / PEX /
// 连接数上限等构造期参数只在客户端重建后生效——没有活动任务时立即
// 重建,有任务时延后到最后一个任务结束(见 release)。
func (m *Manager) ApplyConfig(cfg Config) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.cfg
	m.cfg = cfg
	if m.cl == nil || m.closed {
		return
	}
	if old.DownloadLimit != cfg.DownloadLimit || old.UploadLimit != cfg.UploadLimit {
		m.setAllTorrentLimitsLocked(cfg.DownloadLimit, cfg.UploadLimit)
	}
	if requiresRestart(old, cfg) {
		if m.active == 0 {
			if err := m.restartLocked(); err != nil {
				logging.Printf("bittorrent: restart client: %v", err)
			}
			return
		}
		m.restartPending = true
	}
}

// SetLimits 原地调整管理器级下载/上传限速（字节/秒，<=0 表示不限速），
// 对当前所有活动种子生效，并写入 cfg 供后续新种子沿用。按任务限速由
// 调度器直接调用 Handle.SetLimits 下发，不经过这里。
func (m *Manager) SetLimits(dl, ul int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.DownloadLimit = dl
	m.cfg.UploadLimit = ul
	if m.cl == nil || m.closed {
		return
	}
	m.setAllTorrentLimitsLocked(dl, ul)
}

// Close 关闭底层客户端并结束所有任务。之后不应再调用其它方法。
func (m *Manager) Close() error {
	m.mu.Lock()
	cl := m.cl
	m.cl = nil
	m.closed = true
	m.active = 0
	m.mu.Unlock()
	if cl == nil {
		return nil
	}
	// anacrolix 的 Close 返回错误切片,合并成一个便于日志阅读的错误。
	if errs := cl.Close(); len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

// Active 返回当前已加入客户端的种子数(下载中 + 做种中)。
func (m *Manager) Active() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

// applyNetworkSecurityConfig 把加密混淆、IP 协议版本、LSD 与 uTP 开关写进
// 客户端构造配置。单独成函数便于脱离网络监听做单元测试。
func applyNetworkSecurityConfig(tc *torrent.ClientConfig, cfg Config) {
	switch strings.ToLower(strings.TrimSpace(cfg.Encryption)) {
	case "required":
		tc.HeaderObfuscationPolicy = torrent.HeaderObfuscationPolicy{
			Preferred:        true,
			RequirePreferred: true,
		}
	case "disabled":
		tc.HeaderObfuscationPolicy = torrent.HeaderObfuscationPolicy{
			Preferred:        false,
			RequirePreferred: true,
		}
	default:
		tc.HeaderObfuscationPolicy = torrent.HeaderObfuscationPolicy{
			Preferred:        true,
			RequirePreferred: false,
		}
	}
	switch strings.ToLower(strings.TrimSpace(cfg.IPv6Mode)) {
	case "ipv4":
		tc.DisableIPv6 = true
	case "ipv6":
		tc.DisableIPv4 = true
	}
	tc.DisableUTP = cfg.DisableUTP
	tc.NoDefaultPortForwarding = !cfg.EnableUPnP
	if cfg.DisableLSD {
		tc.LocalServiceDiscovery = nil
	} else {
		tc.LocalServiceDiscovery = &torrent.LocalServiceDiscoveryConfig{
			Ip6: strings.ToLower(strings.TrimSpace(cfg.IPv6Mode)) != "ipv4",
		}
	}
}

// startClientLocked 用当前 cfg 创建客户端。调用方须持有 m.mu。
func (m *Manager) startClientLocked() error {
	cfg := m.cfg
	tc := torrent.NewDefaultClientConfig()
	tc.ListenPort = cfg.ListenPort // 0 => 系统随机分配
	tc.NoDHT = !cfg.EnableDHT
	tc.DisablePEX = !cfg.EnablePEX
	applyNetworkSecurityConfig(tc, cfg)
	// 客户端层面始终允许做种(Seed=true):是否在下载完成后保留种子上传由
	// scheduler 依据分享率/同时做种上限决定(keepSeeding/Close)。上游的
	// config.Seed 只是「愿意无偿上传」的总开关,若它随 SeedRatio 在构造期
	// 固化,用户运行中修改分享率或客户端早于设置创建时,AllowUpload 会失效,
	// 任务完成后无法进入做种。
	tc.Seed = true
	maxPeers := cfg.MaxPeersPerTorrent
	if maxPeers <= 0 {
		maxPeers = defaultMaxPeersPerTorrent
	}
	tc.EstablishedConnsPerTorrent = maxPeers
	tc.HalfOpenConnsPerTorrent = maxPeers / 2
	if tc.HalfOpenConnsPerTorrent < 1 {
		tc.HalfOpenConnsPerTorrent = 1
	}
	// 内存相关参数:不覆盖时全部沿用 anacrolix 的宽松默认
	// (64 MiB 未校验数据 + 1 MiB × 每连接缓冲 + 500 个候选地址),
	// 这些是 BT 客户端最值得压的水位。
	tc.MaxUnverifiedBytes = cfg.MaxUnverifiedBytes
	if tc.MaxUnverifiedBytes <= 0 {
		tc.MaxUnverifiedBytes = defaultMaxUnverifiedBytes
	}
	tc.MaxAllocPeerRequestDataPerConn = cfg.MaxAllocPeerRequestDataPerConn
	if tc.MaxAllocPeerRequestDataPerConn <= 0 {
		tc.MaxAllocPeerRequestDataPerConn = defaultMaxAllocPeerRequestDataPerConn
	}
	tc.TorrentPeersHighWater = cfg.TorrentPeersHighWater
	if tc.TorrentPeersHighWater <= 0 {
		tc.TorrentPeersHighWater = defaultTorrentPeersHighWater
	}
	tc.HTTPProxy = cfg.HTTPProxy
	if cfg.PeerProxy != nil {
		// peer 拨号全部交给下面的 proxyDialer 处理（每次拨号按当前代理
		// 配置决定直连/走代理），不再把监听 socket 直接当成拨号器，
		// 否则本地 socket 会绕过代理直连 peer。
		tc.DialForPeerConns = false
	}
	// 客户端级默认存储:每个任务都会在 spec.Storage 里指定自己的任务目录,
	// 这里只是「没有显式存储时」的兜底。必须显式设置——anacrolix 在
	// DefaultStorage 为 nil 时会构造一个「按目录的 bolt 分片完成库」,
	// DataDir 为空时那就是进程的工作目录,等于在用户的 CWD 里凭空
	// 生成一个 .torrent.bolt.db。这里用「内存完成状态 + .part 文件」
	// 的组合(与每任务存储一致),不落任何额外文件。
	// ClientBaseDir 留空是安全的:lgdm 的每个任务都带 spec.Storage,
	// 客户端级默认存储实际上不会被用来落数据。
	tc.DefaultStorage = newFileStorage(storage.NewFileClientOpts{
		PieceCompletion: storage.NewMapPieceCompletion(),
	})
	if lg := logging.L(); lg != nil {
		tc.Slogger = lg
	}
	trackerState := newTrackerStateBook()
	tc.Callbacks.StatusUpdated = append(tc.Callbacks.StatusUpdated, trackerState.handle)
	// 限速器挂到每个种子自己的那一对（addSpec 中 SetRateLimiters），
	// 而不是客户端的 DownloadRateLimiter/UploadRateLimiter：上游在
	// 客户端级下载限速器 tokens 耗尽时会拒绝所有新连接（newConnsAllowed），
	// 限速期间连下载中的上传也会被阻断。客户端级下载限速器保持 nil；
	// 上传限速器保持默认的非 nil 不限速（上游上传路径直接对客户端上传
	// 限速器 ReserveN）。
	tc.DownloadRateLimiter = nil
	// 磁力链接拿到元数据后会合并其中的 webseed（UrlList）；上游默认
	// 合并时用客户端下载限速器（此时为 nil）作为 webseed 限速，这里改为
	// 查找该种子自己的下载限速器，避免元数据里的 webseed 绕过单任务/全局
	// 预算。
	tc.MetainfoSourcesMerger = mergeMetaInfoWithWebseedLimit(m.downLimiterForTorrent)

	cl, err := torrent.NewClient(tc)
	if err != nil {
		return fmt.Errorf("bittorrent: new client: %w", err)
	}
	if cfg.PeerProxy != nil {
		cl.AddDialer(&proxyDialer{resolve: cfg.PeerProxy})
	}
	m.cl = cl
	m.trackerState = trackerState
	m.restartPending = false
	return nil
}

// downLimiterForTorrent 返回某个活动种子自己的下载限速器。找不到时
// 返回 nil（webseed 不受限），避免在客户端回调里阻塞或 panic。
func (m *Manager) downLimiterForTorrent(t *torrent.Torrent) *rate.Limiter {
	if m == nil || t == nil {
		return nil
	}
	m.limMu.RLock()
	defer m.limMu.RUnlock()
	if l := m.torrentLimiters[t]; l != nil {
		return l.dl
	}
	return nil
}

// setAllTorrentLimitsLocked 把管理器级限速写进全部活动种子自己的限速器。
// 调用方须持有 m.mu。
func (m *Manager) setAllTorrentLimitsLocked(dl, ul int64) {
	m.limMu.RLock()
	defer m.limMu.RUnlock()
	for _, l := range m.torrentLimiters {
		if l == nil {
			continue
		}
		setLimit(l.dl, dl, 1<<20)
		setLimit(l.ul, ul, 1<<17)
	}
}

// requiresRestart 报告从 old 到 cfg 是否有必须重建客户端的字段。
// 限速(下载/上传)是原地调整的,不参与比较。
func requiresRestart(old, cfg Config) bool {
	if old.ListenPort != cfg.ListenPort ||
		old.MaxPeersPerTorrent != cfg.MaxPeersPerTorrent ||
		old.EnableDHT != cfg.EnableDHT ||
		old.EnablePEX != cfg.EnablePEX ||
		old.MaxUnverifiedBytes != cfg.MaxUnverifiedBytes ||
		old.MaxAllocPeerRequestDataPerConn != cfg.MaxAllocPeerRequestDataPerConn ||
		old.TorrentPeersHighWater != cfg.TorrentPeersHighWater ||
		strings.Join(old.ExtraTrackers, ",") != strings.Join(cfg.ExtraTrackers, ",") ||
		(old.HTTPProxy == nil) != (cfg.HTTPProxy == nil) ||
		(old.PeerProxy == nil) != (cfg.PeerProxy == nil) ||
		old.Encryption != cfg.Encryption ||
		old.DisableHTTPTracker != cfg.DisableHTTPTracker ||
		old.DisableUDPTracker != cfg.DisableUDPTracker ||
		old.IPv6Mode != cfg.IPv6Mode ||
		old.DisableLSD != cfg.DisableLSD ||
		old.DisableUTP != cfg.DisableUTP ||
		old.EnableUPnP != cfg.EnableUPnP {
		return true
	}
	return false
}

// restartLocked 关闭旧客户端并按当前 cfg 重新创建(仅在 active==0 时调用)。
func (m *Manager) restartLocked() error {
	old := m.cl
	m.cl = nil
	if old != nil {
		if errs := old.Close(); len(errs) > 0 {
			logging.Printf("bittorrent: close old client: %v", errors.Join(errs...))
		}
	}
	return m.startClientLocked()
}

// clientLocked 返回当前客户端,必要时先把延后的重启做掉。调用方须持有 m.mu。
func (m *Manager) clientLocked() (*torrent.Client, error) {
	if m.closed {
		return nil, errors.New("bittorrent: manager closed")
	}
	if m.restartPending && m.active == 0 {
		if err := m.restartLocked(); err != nil {
			return nil, err
		}
	}
	if m.cl == nil {
		if err := m.startClientLocked(); err != nil {
			return nil, err
		}
	}
	return m.cl, nil
}

// release 在句柄关闭后调用:清理该种子的限速器登记,active 归零且有待
// 生效的配置时重建客户端。
func (m *Manager) release(h *Handle) {
	m.mu.Lock()
	if h != nil && h.t != nil {
		m.limMu.Lock()
		delete(m.torrentLimiters, h.t)
		m.limMu.Unlock()
	}
	if m.active > 0 {
		m.active--
	}
	if m.active == 0 && m.restartPending && m.cl != nil && !m.closed {
		if err := m.restartLocked(); err != nil {
			logging.Printf("bittorrent: deferred restart: %v", err)
		}
	}
	m.mu.Unlock()
}

// AddMagnet 用磁力链接添加一个任务。元数据(种子名、文件列表)可能
// 尚未拿到,调用方可用 Handle.WaitInfo 等待。
func (m *Manager) AddMagnet(ctx context.Context, magnetURI, dir string) (*Handle, error) {
	spec, err := torrent.TorrentSpecFromMagnetUri(magnetURI)
	if err != nil {
		return nil, fmt.Errorf("bittorrent: parse magnet: %w", err)
	}
	return m.addSpec(ctx, spec, dir)
}

// AddTorrentBytes 用 .torrent 文件内容添加一个任务。
func (m *Manager) AddTorrentBytes(ctx context.Context, data []byte, dir string) (*Handle, error) {
	mi, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("bittorrent: parse torrent file: %w", err)
	}
	spec, err := torrent.TorrentSpecFromMetaInfoErr(mi)
	if err != nil {
		return nil, fmt.Errorf("bittorrent: decode torrent info: %w", err)
	}
	return m.addSpec(ctx, spec, dir)
}

// AddInfoBytes 用本地缓存的 info 字典(见 store.SaveTorrentMetainfo)恢复
// 一个任务:恢复磁力链接时无需再次从 DHT/tracker 抓元数据,离线也能续传。
//
// 只接受 v1(BTIH)info:纯 v2(BEP 52)种子的 infohash 不是「info 字典的
// SHA-1」,无法由 info 字节反推,调用方应回退到磁力链接本身。
func (m *Manager) AddInfoBytes(ctx context.Context, info []byte, trackers [][]string, dir string) (*Handle, error) {
	parsed, err := (&metainfo.MetaInfo{InfoBytes: info}).UnmarshalInfo()
	if err != nil {
		return nil, fmt.Errorf("bittorrent: decode cached info: %w", err)
	}
	if !parsed.HasV1() {
		return nil, errors.New("bittorrent: cached info is not a v1 (BTIH) torrent")
	}
	spec := &torrent.TorrentSpec{
		Trackers: trackers,
		AddTorrentOpts: torrent.AddTorrentOpts{
			InfoBytes: info,
			InfoHash:  metainfo.HashBytes(info),
		},
	}
	return m.addSpec(ctx, spec, dir)
}

// ParsedTorrentFile 是严格校验后的 .torrent 内容摘要。
type ParsedTorrentFile struct {
	Name      string
	Total     int64
	InfoBytes []byte
}

// ParseTorrentFile 严格解析并校验 .torrent 内容。供 HTTP 响应自动识别
// 种子时使用：任何结构错误或超限都返回错误，调用方据此回退普通下载。
func ParseTorrentFile(data []byte) (ParsedTorrentFile, error) {
	if len(data) == 0 {
		return ParsedTorrentFile{}, errors.New("bittorrent: empty torrent file")
	}
	if len(data) > MaxTorrentFileSize {
		return ParsedTorrentFile{}, fmt.Errorf("bittorrent: torrent file too large (>%d bytes)", MaxTorrentFileSize)
	}
	mi, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return ParsedTorrentFile{}, fmt.Errorf("bittorrent: parse torrent file: %w", err)
	}
	if len(mi.InfoBytes) == 0 {
		return ParsedTorrentFile{}, errors.New("bittorrent: torrent file has no info dictionary")
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return ParsedTorrentFile{}, fmt.Errorf("bittorrent: decode torrent info: %w", err)
	}
	return ParsedTorrentFile{
		Name:      info.BestName(),
		Total:     info.TotalLength(),
		InfoBytes: append([]byte(nil), mi.InfoBytes...),
	}, nil
}

// TorrentFileInfo 解析 .torrent 文件内容,返回种子名与总字节数。
// 供「新建任务」对话框在下载前预览体积,以及 UI 推导默认任务目录名。
func TorrentFileInfo(data []byte) (name string, total int64, err error) {
	mi, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return "", 0, fmt.Errorf("bittorrent: parse torrent file: %w", err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return "", 0, fmt.Errorf("bittorrent: decode torrent info: %w", err)
	}
	return info.BestName(), info.TotalLength(), nil
}

// TorrentFileEntry 是种子文件列表预览中的单个文件条目。
// Path 是种子内相对路径（不含种子名目录），Length 是文件字节数。
type TorrentFileEntry struct {
	Path   string
	Length int64
}

// TorrentFileList 解析 .torrent 字节，返回种子名与文件列表（相对路径）
// 以及总字节数。供新建任务弹窗在提交前预览并勾选要下载的文件。
func TorrentFileList(data []byte) (name string, files []TorrentFileEntry, total int64, err error) {
	mi, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return "", nil, 0, fmt.Errorf("bittorrent: parse torrent file: %w", err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return "", nil, 0, fmt.Errorf("bittorrent: decode torrent info: %w", err)
	}
	name = info.BestName()
	if len(info.Files) == 0 {
		if info.Length > 0 || name != "" {
			files = append(files, TorrentFileEntry{Path: name, Length: info.Length})
			total = info.Length
		}
		return name, files, total, nil
	}
	files = make([]TorrentFileEntry, 0, len(info.Files))
	for _, f := range info.Files {
		p := filepath.ToSlash(filepath.Join(f.Path...))
		if p == "" || p == "." {
			continue
		}
		files = append(files, TorrentFileEntry{Path: p, Length: f.Length})
		total += f.Length
	}
	return name, files, total, nil
}

// MetaInfoSummary 是从落库种子元数据解析出的静态信息,供句柄已经关闭
// (完成但不再做种、分享率达标、程序重启等)后仍能展示任务详情。
type MetaInfoSummary struct {
	Name        string
	InfoHash    string
	Trackers    []string
	PieceLength int64
	Pieces      int
	Total       int64
	// Files 的 Path 与 FileProgress.Path 同口径:单文件种子为 <种子名>,
	// 多文件种子为 <种子名>/<种子内相对路径>。
	Files []TorrentFileEntry
}

// ParseStoredMeta 解析持久化的种子元数据(完整 .torrent 字节或仅 info
// 字典)。fullMeta 优先;两者都为空时返回错误。用于详情面板的离线回退。
// MetainfoBytesFromStored 把缓存的种子元数据还原成可导出的 .torrent 字节：
// 优先完整 metainfo（保留 announce-list / url-list / piece layers），只有
// info 字典时合成最小种子。缓存损坏或为空时返回错误。
func MetainfoBytesFromStored(fullMeta, infoBytes []byte) ([]byte, error) {
	var mi *metainfo.MetaInfo
	switch {
	case len(fullMeta) > 0:
		loaded, err := metainfo.Load(bytes.NewReader(fullMeta))
		if err != nil {
			return nil, fmt.Errorf("bittorrent: parse stored torrent: %w", err)
		}
		if _, err := loaded.UnmarshalInfo(); err != nil {
			return nil, fmt.Errorf("bittorrent: decode stored torrent info: %w", err)
		}
		mi = loaded
	case len(infoBytes) > 0:
		mi = &metainfo.MetaInfo{InfoBytes: append([]byte(nil), infoBytes...)}
		if _, err := mi.UnmarshalInfo(); err != nil {
			return nil, fmt.Errorf("bittorrent: decode stored torrent info: %w", err)
		}
	default:
		return nil, errors.New("bittorrent: no stored torrent metadata")
	}
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		return nil, fmt.Errorf("bittorrent: encode torrent: %w", err)
	}
	return buf.Bytes(), nil
}

func ParseStoredMeta(fullMeta, infoBytes []byte) (MetaInfoSummary, error) {
	var mi *metainfo.MetaInfo
	switch {
	case len(fullMeta) > 0:
		loaded, err := metainfo.Load(bytes.NewReader(fullMeta))
		if err != nil {
			return MetaInfoSummary{}, fmt.Errorf("bittorrent: parse stored torrent: %w", err)
		}
		mi = loaded
	case len(infoBytes) > 0:
		mi = &metainfo.MetaInfo{InfoBytes: infoBytes}
	default:
		return MetaInfoSummary{}, errors.New("bittorrent: empty stored torrent metadata")
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return MetaInfoSummary{}, fmt.Errorf("bittorrent: decode stored torrent info: %w", err)
	}
	name := info.BestName()
	s := MetaInfoSummary{
		Name:        name,
		PieceLength: info.PieceLength,
		Pieces:      info.NumPieces(),
		Total:       info.TotalLength(),
	}
	if len(mi.InfoBytes) > 0 {
		s.InfoHash = mi.HashInfoBytes().HexString()
	}
	for _, tier := range mi.UpvertedAnnounceList() {
		s.Trackers = append(s.Trackers, tier...)
	}
	s.Trackers = sanitizeTrackerList(s.Trackers)
	if len(info.Files) == 0 {
		if name != "" {
			s.Files = []TorrentFileEntry{{Path: name, Length: info.Length}}
		}
		return s, nil
	}
	for _, f := range info.Files {
		rel := strings.TrimPrefix(filepath.ToSlash(filepath.Join(f.Path...)), "./")
		if rel == "" || rel == "." {
			continue
		}
		p := rel
		if name != "" {
			p = strings.TrimSuffix(name, "/") + "/" + rel
		}
		s.Files = append(s.Files, TorrentFileEntry{Path: p, Length: f.Length})
	}
	return s, nil
}

// CompleteBuckets 返回数据全部完成时的分片桶:桶数与实时采样一致
// (不超过 maxPieceBuckets),每个桶都是完整值 255。
func CompleteBuckets(numPieces int) []uint8 {
	if numPieces <= 0 {
		return nil
	}
	n := numPieces
	if n > maxPieceBuckets {
		n = maxPieceBuckets
	}
	out := make([]uint8, n)
	for i := range out {
		out[i] = 255
	}
	return out
}

// InfoBytesFromTorrentFile 抽出 .torrent 里的 info 字典原始字节,
// 供调用方缓存/复用(见 AddInfoBytes)。用做种端已知的种子文件直接
// 恢复任务时很有用。
func InfoBytesFromTorrentFile(data []byte) ([]byte, error) {
	mi, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("bittorrent: parse torrent file: %w", err)
	}
	return mi.InfoBytes, nil
}

// mergeMetaInfoWithWebseedLimit 与上游默认的 MetainfoSourcesMerger 相同，
// 但把元数据里带的 webseed 挂到该种子自己的下载限速器上，而不是用可能
// 为 nil 的客户端级下载限速器。
func mergeMetaInfoWithWebseedLimit(dlFor func(*torrent.Torrent) *rate.Limiter) func(*torrent.Torrent, *metainfo.MetaInfo) error {
	return func(t *torrent.Torrent, mi *metainfo.MetaInfo) error {
		spec, err := torrent.TorrentSpecFromMetaInfoErr(mi)
		if err != nil {
			return err
		}
		webseeds := append([]string(nil), spec.Webseeds...)
		spec.Webseeds = nil
		if err := t.MergeSpec(spec); err != nil {
			return err
		}
		if len(webseeds) > 0 {
			var dl *rate.Limiter
			if dlFor != nil {
				dl = dlFor(t)
			}
			t.AddWebSeeds(webseeds, torrent.WebSeedResponseBodyRateLimiter(dl))
		}
		return nil
	}
}

// sanitizeTrackerList 清理 tracker 地址列表：去掉首尾空白/控制字符
// （常见的 CRLF 污染）并丢弃空项，避免上游 url.Parse 因 "\r" 丢弃 tracker。
func sanitizeTrackerList(trackers []string) []string {
	if len(trackers) == 0 {
		return nil
	}
	out := make([]string, 0, len(trackers))
	for _, raw := range trackers {
		if tr := strings.TrimSpace(raw); tr != "" {
			out = append(out, tr)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// trackerSchemeAllowed 判断 tracker URL 的协议是否被当前开关允许。
// 非 HTTP(S)/UDP 的未知协议放行，由上游按既有规则处理。
func trackerSchemeAllowed(raw string, allowHTTP, allowUDP bool) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return true
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return allowHTTP
	case "udp", "udp4", "udp6":
		return allowUDP
	default:
		return true
	}
}

// filterTrackerList 按 HTTP/UDP 协议开关过滤 tracker 列表。
func filterTrackerList(trackers []string, allowHTTP, allowUDP bool) []string {
	if allowHTTP && allowUDP {
		return trackers
	}
	out := make([]string, 0, len(trackers))
	for _, tr := range trackers {
		if trackerSchemeAllowed(tr, allowHTTP, allowUDP) {
			out = append(out, tr)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// filterTrackerTiers 按 HTTP/UDP 协议开关过滤 announce-list 分层列表，
// 并丢弃过滤后变空的层。
func filterTrackerTiers(tiers [][]string, allowHTTP, allowUDP bool) [][]string {
	if allowHTTP && allowUDP {
		return tiers
	}
	out := make([][]string, 0, len(tiers))
	for _, tier := range tiers {
		if filtered := filterTrackerList(tier, allowHTTP, allowUDP); len(filtered) > 0 {
			out = append(out, filtered)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// sanitizeTrackerTiers 对 announce-list 的分层结构逐层清理，并丢弃清理后
// 变空的层。
func sanitizeTrackerTiers(tiers [][]string) [][]string {
	if len(tiers) == 0 {
		return nil
	}
	out := make([][]string, 0, len(tiers))
	for _, tier := range tiers {
		if clean := sanitizeTrackerList(tier); len(clean) > 0 {
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// addSpec 是把 TorrentSpec 落到客户端的唯一路径。添加本身是同步且快速的
// (不等待元数据/peer),ctx 只用于在调用方已经取消时快速失败。
func (m *Manager) addSpec(ctx context.Context, spec *torrent.TorrentSpec, dir string) (*Handle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if dir == "" {
		return nil, errors.New("bittorrent: empty data dir")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("bittorrent: create data dir: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cl, err := m.clientLocked()
	if err != nil {
		return nil, err
	}
	// 每个任务一份存储:数据落在 <dir>/<种子名>/ 之下,而 .part 文件
	// 与正式文件同目录,因此任务目录自解释、可整体搬迁。
	st := newFileStorage(storage.NewFileClientOpts{ClientBaseDir: dir})
	spec.Storage = st
	// 部分站点生成的 announce-list 带尾随 \r/\n（CRLF 换行），上游用
	// url.Parse 会直接判为非法并把整个 tracker 丢掉。进入客户端前统一
	// 清理首尾空白与控制字符，保证 tracker 公告能正常启动。
	spec.Trackers = sanitizeTrackerTiers(spec.Trackers)
	for _, tr := range m.cfg.ExtraTrackers {
		for _, clean := range sanitizeTrackerList([]string{tr}) {
			spec.Trackers = append(spec.Trackers, []string{clean})
		}
	}
	spec.Trackers = filterTrackerTiers(spec.Trackers,
		!m.cfg.DisableHTTPTracker, !m.cfg.DisableUDPTracker)
	// webseed 先不交给 AddTorrentSpec：它内部会用客户端下载限速器（nil）
	// 添加 webseed，绕过全局限速；添加成功后单独挂共享下载限速器。
	webseeds := append([]string(nil), spec.Webseeds...)
	spec.Webseeds = nil
	t, isNew, err := cl.AddTorrentSpec(spec)
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("bittorrent: add torrent: %w", err)
	}
	if !isNew {
		_ = st.Close()
		return nil, ErrAlreadyAdded
	}
	dl := newLimiter(m.cfg.DownloadLimit, 1<<20)
	ul := newLimiter(m.cfg.UploadLimit, 1<<17)
	t.SetRateLimiters(dl, ul)
	m.limMu.Lock()
	if m.torrentLimiters == nil {
		m.torrentLimiters = map[*torrent.Torrent]*torrentLimiters{}
	}
	m.torrentLimiters[t] = &torrentLimiters{dl: dl, ul: ul}
	m.limMu.Unlock()
	if len(webseeds) > 0 {
		t.AddWebSeeds(webseeds, torrent.WebSeedResponseBodyRateLimiter(dl))
	}
	m.active++
	return &Handle{
		m:              m,
		t:              t,
		dir:            dir,
		st:             st,
		dl:             dl,
		ul:             ul,
		done:           make(chan struct{}),
		wake:           make(chan struct{}, 1),
		lastSample:     time.Now(),
		lastUpSample:   time.Now(),
		lastProgressAt: time.Now(),
		trackerState:   m.trackerState,
	}, nil
}

// ---- Handle ----

// WaitInfo 等待种子元数据可用(磁力链接需要先从 peer 抓到 info 字典)。
func (h *Handle) WaitInfo(ctx context.Context) error {
	ch := h.t.GotInfo()
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// StartDownloading 让客户端开始下载种子的内容。
//
// 实际下载计划由 downloadLoop 在元数据就绪后统一应用：普通模式下载
// 全部文件（或选择性下载列表中选中的文件）；开启顺序下载时按分片窗口
// 顺序推进。磁力链接需要先抓到 info 字典，因此等待元数据在后台 goroutine
// 里完成（anacrolix 的 Torrent.DownloadAll 在 info 就绪前会解引用空 info
// 直接 panic，绝不能无条件调用）；句柄关闭时该 goroutine 会退出。
func (h *Handle) StartDownloading() {
	if h == nil || h.t == nil {
		return
	}
	h.downloadOnce.Do(func() {
		go h.downloadLoop()
	})
}

// Dir 返回任务的存储根目录。
func (h *Handle) Dir() string { return h.dir }

// Name 返回种子名(元数据未到时返回空串)。
func (h *Handle) Name() string { return h.t.Name() }

// Seeding 报告当前任务是否真正在做种:数据已完整(且通过校验)并且
// 客户端愿意上传。上游 Torrent.Seeding() 只表示「愿意上传」,下载过程中
// 同样为 true,不能直接当作做种状态展示。
func (h *Handle) Seeding() bool {
	if h == nil || h.t == nil || h.closed.Load() {
		return false
	}
	return h.Complete() && h.t.Seeding()
}

// UploadedData 返回已上传的负载字节数,供分享率控制使用。
func (h *Handle) UploadedData() int64 {
	if h == nil || h.t == nil {
		return 0
	}
	stats := h.t.Stats()
	return stats.BytesWrittenData.Int64()
}

// SwarmStats 是种子的 swarm 轻量统计,供调度器计算做种轮换权重使用。
type SwarmStats struct {
	// ActivePeers 是已建立的连接数;TotalPeers 是 tracker/DHT 报告的
	// 候选 peer 总数;ConnectedSeeders 是其中已连接的做种者。
	ActivePeers      int
	TotalPeers       int
	ConnectedSeeders int
}

// SwarmStats 读取该种子当前的 swarm 统计。与 Snapshot/Detail 不同,它只
// 读 Torrent.Stats() 的计数,不遍历文件表、不生成分片桶与 peer 列表,
// 适合按轮换周期对全部种子调用。
func (h *Handle) SwarmStats() SwarmStats {
	if h == nil || h.closed.Load() || h.t == nil {
		return SwarmStats{}
	}
	st := h.t.Stats()
	return SwarmStats{
		ActivePeers:      st.ActivePeers,
		TotalPeers:       st.TotalPeers,
		ConnectedSeeders: st.ConnectedSeeders,
	}
}

// Done 在句柄关闭后关闭,供做种监控 goroutine 退出。
func (h *Handle) Done() <-chan struct{} { return h.done }

// Closed 报告句柄是否已经释放。句柄关闭后种子已从客户端摘除,详情采样
// 只会返回空快照,调用方应改用缓存或落库元数据。
func (h *Handle) Closed() bool { return h == nil || h.closed.Load() }

// AllowUpload 允许该种子向 peer 上传数据,用于做种队列晋升。
func (h *Handle) AllowUpload() {
	if h == nil || h.t == nil {
		return
	}
	h.t.AllowDataUpload()
}

// DisallowUpload 暂停该种子的数据上传,但保留种子和连接;用于做种
// 队列超限时让出上传名额。
func (h *Handle) DisallowUpload() {
	if h == nil || h.t == nil {
		return
	}
	h.t.DisallowDataUpload()
}

// SetLimits 原地设置该任务自己的下载/上传限速（字节/秒，<=0 表示不限速）。
// 只影响当前种子，不重建客户端；并发安全，供调度器按单任务限速与全局
// 预算分配下发。
func (h *Handle) SetLimits(downloadBPS, uploadBPS int64) {
	if h == nil || h.Closed() {
		return
	}
	setLimit(h.dl, downloadBPS, 1<<20)
	setLimit(h.ul, uploadBPS, 1<<17)
}

// InfoBytes 返回种子的 info 字典(未拿到元数据时为 nil),供持久化缓存。
func (h *Handle) InfoBytes() []byte {
	mi := h.t.Metainfo()
	if len(mi.InfoBytes) == 0 {
		return nil
	}
	return mi.InfoBytes
}

// MetainfoBytes 返回完整种子元数据(bencode 的 `.torrent` 字节,含 info
// 字典、announce-list、url-list 与 piece layers)。恢复任务时用它重新
// 添加种子,可保留 tracker 与 webseed,不必再联网抓取 .torrent。元数据
// 尚未到达时返回 nil。
func (h *Handle) MetainfoBytes() []byte {
	mi := h.t.Metainfo()
	if len(mi.InfoBytes) == 0 {
		return nil
	}
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		logging.Printf("bittorrent: encode metainfo: %v", err)
		return nil
	}
	return buf.Bytes()
}

// Trackers 返回当前种子的 tracker 分层列表,供缓存后恢复时复用。
func (h *Handle) Trackers() [][]string {
	mi := h.t.Metainfo()
	return sanitizeTrackerTiers(mi.UpvertedAnnounceList())
}

// AddTrackers 为当前种子追加额外的 tracker（每个地址单独一层）。
// 对尚未拿到元数据的磁力链接同样生效，上游会在公告器启动时使用它们。
func (h *Handle) AddTrackers(trackers []string) {
	if h == nil || h.t == nil || len(trackers) == 0 {
		return
	}
	clean := sanitizeTrackerList(trackers)
	if h.m != nil {
		h.m.mu.Lock()
		allowHTTP := !h.m.cfg.DisableHTTPTracker
		allowUDP := !h.m.cfg.DisableUDPTracker
		h.m.mu.Unlock()
		clean = filterTrackerList(clean, allowHTTP, allowUDP)
	}
	if len(clean) == 0 {
		return
	}
	announce := make([][]string, 0, len(clean))
	for _, tr := range clean {
		announce = append(announce, []string{tr})
	}
	h.t.AddTrackers(announce)
}

// TorrentFiles 返回当前种子元数据里的文件列表（相对任务目录的路径与
// 字节数）。元数据尚未到达时返回空列表，供磁力链接预览使用。
func (h *Handle) TorrentFiles() (name string, files []TorrentFileEntry) {
	if h == nil || h.t == nil || h.t.Info() == nil {
		return "", nil
	}
	name = h.t.Name()
	all := h.t.Files()
	prefix := strings.TrimSuffix(filepath.ToSlash(name), "/") + "/"
	files = make([]TorrentFileEntry, 0, len(all))
	for _, f := range all {
		p := filepath.ToSlash(f.Path())
		if rel, ok := strings.CutPrefix(p, prefix); ok {
			p = rel
		}
		files = append(files, TorrentFileEntry{Path: p, Length: f.Length()})
	}
	return name, files
}

// Snapshot 采样一次进度:总字节数按「各文件长度之和」统计(不含
// anacrolix 内部的 piece 对齐填充),因此恒有 Downloaded <= Total,
// 进度条不会超过 100%。
func (h *Handle) Snapshot() Snapshot {
	// 句柄已关闭:种子已从客户端摘除,统计不再可信,直接返回空快照。
	if h.closed.Load() || h.t == nil {
		return Snapshot{}
	}
	snap := Snapshot{Name: h.t.Name()}
	// 元数据未到时 anacrolix 还没有初始化文件表(initFiles 在 info 就绪时
	// 才跑),读 Files() 会解引用空指针直接崩溃。磁力链接在找到持有该
	// 元数据的 peer 之前会长时间停在这个分支:只报告连接数与速度。
	if h.t.Info() == nil {
		snap.Peers = h.t.Stats().ActivePeers
		snap.SpeedBPS = h.measureSpeed(0)
		return snap
	}
	files, selActive, selRanges := h.selectedFilesForRead()
	snap.Files = make([]FileProgress, 0, len(files))
	for _, f := range files {
		length := f.Length()
		done := f.BytesCompleted()
		if done > length {
			done = length
		}
		snap.Total += length
		snap.Downloaded += done
		snap.Files = append(snap.Files, FileProgress{
			// File.Path() 即「相对存储根目录的落盘路径」,UI 用它拼出
			// 完成后的文件绝对路径。注意不要用 DisplayPath():它不含
			// 种子名目录(单文件种子除外),且在当前版本恒返回空串。
			Path:      filepath.ToSlash(f.Path()),
			Length:    length,
			Completed: done,
		})
	}
	if len(files) == 0 {
		// 元数据还没到:只能报告 infohash 对应的种子名(可能为空)。
		snap.Total = 0
		snap.Downloaded = 0
	}
	stats := h.t.Stats()
	snap.Peers = stats.ActivePeers
	if selActive {
		snap.Complete = allPiecesComplete(h.t, selRanges)
	} else {
		snap.Complete = h.t.Complete().Bool()
	}
	// 只有完整之后才谈得上做种;上游 Seeding() 表示「愿意上传」而非
	// 「已完成并在做种」,下载过程中也恒为 true。
	snap.Seeding = snap.Complete && h.t.Seeding()
	snap.SpeedBPS = h.measureSpeed(snap.Downloaded)
	return snap
}

// measureSpeed 用两次采样的字节差除以时间差得到瞬时速度。
// 采样由调度器按固定周期调用,首次采样速度为 0。
func (h *Handle) measureSpeed(downloaded int64) float64 {
	h.sampleMu.Lock()
	defer h.sampleMu.Unlock()
	now := time.Now()
	dt := now.Sub(h.lastSample).Seconds()
	diff := downloaded - h.lastBytes
	if diff < 0 {
		// 计数器回退(重新开始下载):重置基准。
		h.lastBytes = downloaded
		h.lastSample = now
		h.speed = 0
		return 0
	}
	if dt < minSpeedSample.Seconds() {
		// 采样太密:保留上一次的基准与结果,否则多个采样者会互相
		// 分走同一次字节增量,速度会被低估。
		return h.speed
	}
	h.lastBytes = downloaded
	h.lastSample = now
	h.speed = float64(diff) / dt
	return h.speed
}

// measureUploadSpeed 与 measureSpeed 同构,算的是上传方向的速度。
//
// 上传字节数取自 anacrolix 的 BytesWrittenData(真正发给 peer 的负载
// 字节,不含协议头),因此做种时的上传速度就是这份计数的变化率。
// 时间基准与下载方向分开记,否则两次采样紧挨着发生时,后采样的一方
// 会因为时间差≈0 而永远算出 0。
func (h *Handle) measureUploadSpeed(uploaded int64) float64 {
	h.sampleMu.Lock()
	defer h.sampleMu.Unlock()
	now := time.Now()
	dt := now.Sub(h.lastUpSample).Seconds()
	diff := uploaded - h.lastUpBytes
	if diff < 0 {
		h.lastUpBytes = uploaded
		h.lastUpSample = now
		h.upSpeed = 0
		return 0
	}
	if dt < minSpeedSample.Seconds() {
		return h.upSpeed
	}
	h.lastUpBytes = uploaded
	h.lastUpSample = now
	h.upSpeed = float64(diff) / dt
	return h.upSpeed
}

// UploadSpeed 采样并返回当前上传速度(字节/秒)。
//
// 全局速度统计需要把下载中与做种中的种子一起计入上传速率;与 Detail
// 共用同一个上传滑动基准,不会干扰下载方向的速度采样。句柄关闭或种子
// 尚未初始化时返回 0。
func (h *Handle) UploadSpeed() float64 {
	if h.closed.Load() || h.t == nil {
		return 0
	}
	stats := h.t.Stats()
	return h.measureUploadSpeed(stats.BytesWrittenData.Int64())
}

// Detail 采样一次 BT 详情:种子哈希、分片、上下行速度、peer 构成、
// tracker 与文件清单——「任务详情」窗口用它渲染 BT 专用面板。
//
// 与 Snapshot 的区别:Detail 多出 infohash、分片信息、上传量与上传速度,
// 这些只对 BT 有意义,不该塞进 store.Task(那是落库的通用快照)。
//
// 元数据未到时(磁力链接刚起步)只能给出连接数与速度,其余字段留空。
func (h *Handle) Detail() Detail {
	// 句柄已关闭:种子已从客户端摘除,此时读 Stats()/Files() 可能拿到
	// 半失效的数据甚至触发上游的 nil 解引用,直接返回空详情。
	if h.closed.Load() || h.t == nil {
		return Detail{}
	}
	d := Detail{Name: h.t.Name()}
	stats := h.t.Stats()
	d.Peers = stats.ActivePeers
	d.TotalPeers = stats.TotalPeers
	d.Seeders = stats.ConnectedSeeders
	// anacrolix 没有单独的「做种者/下载者」计数,已连接的 peer 里减去
	// 做种者即近似下载者。
	if d.Leechers = d.Peers - d.Seeders; d.Leechers < 0 {
		d.Leechers = 0
	}
	d.Uploaded = stats.BytesWrittenData.Int64()

	mi := h.t.Metainfo()
	if len(mi.InfoBytes) > 0 {
		d.InfoHash = mi.HashInfoBytes().HexString()
	}
	for _, tier := range sanitizeTrackerTiers(mi.UpvertedAnnounceList()) {
		d.Trackers = append(d.Trackers, tier...)
	}
	d.TrackerStatuses = h.trackerState.snapshot(d.InfoHash, d.Trackers)
	d.PeerList = h.peerList()
	now := time.Now()

	// 元数据未到时 anacrolix 还没有初始化文件表(见 Snapshot 的同款分支),
	// 这时读 Files() 会解引用空指针直接崩溃。
	if h.t.Info() == nil {
		d.SpeedBPS = h.measureSpeed(0)
		d.UploadBPS = h.measureUploadSpeed(d.Uploaded)
		d.State = h.detailState(&d, false, now)
		return d
	}

	info := h.t.Info()
	d.PieceLength = info.PieceLength
	d.Pieces = info.NumPieces()
	d.PiecesDone = stats.PiecesComplete
	d.PieceBuckets = h.pieceBuckets(info.PieceLength, info.TotalLength(), info.NumPieces())
	d.CompletePieceBuckets = h.completeBuckets(info.PieceLength, info.TotalLength(), info.NumPieces())

	h.optsMu.Lock()
	wantFiles := append([]string(nil), h.files...)
	h.optsMu.Unlock()
	allFiles, chosenFiles, selActive, selRanges, _ := selectTorrentFiles(h.t, wantFiles)
	chosenSet := make(map[*torrent.File]struct{}, len(chosenFiles))
	for _, f := range chosenFiles {
		chosenSet[f] = struct{}{}
	}
	d.Files = make([]FileProgress, 0, len(allFiles))
	for _, f := range allFiles {
		selected := true
		if selActive {
			_, selected = chosenSet[f]
		}
		length := f.Length()
		done := f.BytesCompleted()
		if done > length {
			done = length
		}
		if selected {
			d.Total += length
			d.Downloaded += done
		}
		d.Files = append(d.Files, FileProgress{
			Path:      filepath.ToSlash(f.Path()),
			Length:    length,
			Completed: done,
			Selected:  selected,
		})
	}

	if selActive {
		d.Complete = allPiecesComplete(h.t, selRanges)
	} else {
		d.Complete = h.t.Complete().Bool()
	}
	d.Seeding = d.Complete && h.t.Seeding()
	d.SpeedBPS = h.measureSpeed(d.Downloaded)
	d.UploadBPS = h.measureUploadSpeed(d.Uploaded)
	d.State = h.detailState(&d, true, now)
	return d
}

// detailState 计算综合状态，并维护下载停滞检测的进度基准。
func (h *Handle) detailState(d *Detail, hasInfo bool, now time.Time) string {
	if !hasInfo {
		h.progressMu.Lock()
		h.lastProgressBytes = 0
		h.lastProgressAt = now
		h.progressMu.Unlock()
		return detailStateText(false, d.Complete, d.Seeding, d.Peers, d.SpeedBPS, 0)
	}
	if d.Complete {
		return detailStateText(true, d.Complete, d.Seeding, d.Peers, d.SpeedBPS, 0)
	}
	h.progressMu.Lock()
	if h.lastProgressAt.IsZero() {
		h.lastProgressAt = now
		h.lastProgressBytes = d.Downloaded
	}
	if d.Downloaded > h.lastProgressBytes {
		h.lastProgressBytes = d.Downloaded
		h.lastProgressAt = now
	}
	idle := now.Sub(h.lastProgressAt)
	h.progressMu.Unlock()
	return detailStateText(true, false, false, d.Peers, d.SpeedBPS, idle)
}

// detailStateText 是状态判定的纯函数部分，便于单测覆盖各分支。
func detailStateText(hasInfo, complete, seeding bool, peers int, speed float64, idle time.Duration) string {
	switch {
	case complete && seeding:
		return btStateSeeding
	case complete:
		return btStateCompleted
	case !hasInfo:
		return btStateMetadata
	case peers == 0:
		return btStateSearching
	case idle >= btStallThreshold && speed <= 0:
		return btStateStalled
	default:
		return btStateDownloading
	}
}

// peerList 采样当前已连接 peer 的逐条信息。
func (h *Handle) peerList() []PeerInfo {
	conns := h.t.PeerConns()
	if len(conns) == 0 {
		return nil
	}
	out := make([]PeerInfo, 0, len(conns))
	for _, pc := range conns {
		if pc == nil {
			continue
		}
		pi := PeerInfo{
			Source:  string(pc.Discovery),
			Network: pc.Network,
		}
		if pc.RemoteAddr != nil {
			pi.Addr = pc.RemoteAddr.String()
		}
		stats := pc.Stats()
		pi.DownBPS = stats.DownloadRate
		pi.UpBPS = stats.LastWriteUploadRate
		pi.Downloaded = stats.BytesReadUsefulData.Int64()
		pi.Uploaded = stats.BytesWrittenData.Int64()
		pi.Pieces = stats.RemotePieceCount
		out = append(out, pi)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Addr < out[j].Addr })
	return out
}

// pieceBuckets 采样分片级完成度,并按等宽桶聚合。
//
// 分片是 BT 天然的进度单位:每个分片「还差多少字节」直接来自
// anacrolix 的 PieceBytesMissing(已完整的分片返回 0,未完整的返回
// 「分片长度 - 已下载的脏字节」)。桶的值是桶内已下载字节的占比(0..255),
// 也就是「这一片区域还剩多少」——正好是热力图要的量。
func (h *Handle) pieceBuckets(pieceLength, totalLength int64, numPieces int) []uint8 {
	// 用真实的分片校验状态判断「完整分片」：PieceBytesMissing 在字节写满
	// 但尚未哈希校验（或校验失败）时也可能返回 0，单看它会把未校验的
	// 分片画成已完成。
	complete := func(i int) bool {
		if i < 0 || i >= numPieces {
			return false
		}
		st := h.t.Piece(i).State()
		return st.Ok && st.Complete
	}
	return aggregatePiecesWithComplete(pieceLength, totalLength, numPieces, h.t.PieceBytesMissing, complete)
}

// completeBuckets 采样分片级「已完整校验」占比,并按等宽桶聚合。
//
// 与 pieceBuckets(按已下载字节算)互补:这里只统计通过哈希校验的分片,
// 已写满字节但还没校验(或校验失败)的分片不算,因此能看出「哪些区段
// 真正拿到了手」——正是「完整分片热力图」要画的量。
func (h *Handle) completeBuckets(pieceLength, totalLength int64, numPieces int) []uint8 {
	complete := func(i int) bool {
		if i < 0 || i >= numPieces {
			return false
		}
		st := h.t.Piece(i).State()
		return st.Ok && st.Complete
	}
	return aggregateCompletePieces(pieceLength, totalLength, numPieces, complete)
}

// aggregatePieces 按等宽桶聚合分片完成度。
//
// missingFn(piece) 返回该分片还差多少字节(已完整的分片返回 0)。抽成
// 参数是为了能脱离真实的 BT 客户端做单元测试。
//
// 分片数超过 maxPieceScan 时按等距抽样:桶内完成度用样本估算,
// 误差对一张热力图来说无所谓,但省掉了每秒钟几十万次加锁。
func aggregatePieces(pieceLength, totalLength int64, numPieces int, missingFn func(int) int64) []uint8 {
	return aggregatePiecesWithComplete(pieceLength, totalLength, numPieces, missingFn, nil)
}

// aggregatePiecesWithComplete 与 aggregatePieces 相同，但额外接受一个
// completeFn：返回 true 的分片视为「已完整校验」，直接按完整计入，
// 否则即使 missingFn 返回 0 也不会被算成完整（字节写满但未校验）。
func aggregatePiecesWithComplete(pieceLength, totalLength int64, numPieces int, missingFn func(int) int64, completeFn func(int) bool) []uint8 {
	if numPieces <= 0 || pieceLength <= 0 || missingFn == nil {
		return nil
	}
	buckets := numPieces
	if buckets > maxPieceBuckets {
		buckets = maxPieceBuckets
	}
	stride := 1
	if numPieces > maxPieceScan {
		stride = (numPieces + maxPieceScan - 1) / maxPieceScan
	}
	// 每个桶覆盖 [lo, hi) 的分片：按 b*numPieces/buckets 取等分边界，
	// 避免 ceil 步长在不能整除时把尾部分片堆进前几个桶、末尾桶留空。
	out := make([]uint8, buckets)
	for b := 0; b < buckets; b++ {
		lo := b * numPieces / buckets
		hi := (b + 1) * numPieces / buckets
		if lo >= hi {
			continue
		}
		var done, total int64
		allComplete := completeFn != nil
		for i := lo; i < hi; i += stride {
			length := pieceLength
			if last := numPieces - 1; i == last {
				// 末片通常比其它片短。
				length = totalLength - int64(last)*pieceLength
			}
			if length <= 0 {
				continue
			}
			if completeFn != nil && completeFn(i) {
				done += length
				total += length
				continue
			}
			allComplete = false
			missing := missingFn(i)
			if missing < 0 {
				missing = 0
			}
			if missing > length {
				missing = length
			}
			got := length - missing
			if completeFn != nil && got >= length {
				// 尚未通过校验：不能到满格，最多逼近完成色。
				got = length - 1
			}
			if got > 0 {
				done += got
			}
			total += length
		}
		if total > 0 {
			v := done * 255 / total
			if v > 255 {
				v = 255
			}
			if allComplete {
				v = 255
			} else if completeFn != nil && v >= 255 {
				v = 254
			}
			out[b] = uint8(v)
		}
	}
	return out
}

// aggregateCompletePieces 按等宽桶聚合「已完整校验分片」的占比。
//
// completeFn(piece) 返回该分片是否已通过哈希校验。桶的值是桶内完整分片
// (末片按真实长度折算)的字节占比(0..255),抽样策略与
// aggregatePiecesWithComplete 一致。抽成参数同样是为了可单元测试。
func aggregateCompletePieces(pieceLength, totalLength int64, numPieces int, completeFn func(int) bool) []uint8 {
	if numPieces <= 0 || pieceLength <= 0 || completeFn == nil {
		return nil
	}
	buckets := numPieces
	if buckets > maxPieceBuckets {
		buckets = maxPieceBuckets
	}
	stride := 1
	if numPieces > maxPieceScan {
		stride = (numPieces + maxPieceScan - 1) / maxPieceScan
	}
	out := make([]uint8, buckets)
	for b := 0; b < buckets; b++ {
		lo := b * numPieces / buckets
		hi := (b + 1) * numPieces / buckets
		if lo >= hi {
			continue
		}
		var done, total int64
		for i := lo; i < hi; i += stride {
			length := pieceLength
			if last := numPieces - 1; i == last {
				length = totalLength - int64(last)*pieceLength
			}
			if length <= 0 {
				continue
			}
			total += length
			if completeFn(i) {
				done += length
			}
		}
		if total > 0 {
			v := done * 255 / total
			if v > 255 {
				v = 255
			}
			out[b] = uint8(v)
		}
	}
	return out
}

// Complete 报告种子数据是否已全部完成(含做种阶段)。启用选择性下载时
// 只统计选中的文件——未选中的文件本来就不会下载，不应阻塞任务完成。
func (h *Handle) Complete() bool {
	if h == nil || h.t == nil || h.closed.Load() || h.t.Info() == nil {
		return false
	}
	_, active, ranges := h.selectedFilesForRead()
	if active {
		return allPiecesComplete(h.t, ranges)
	}
	return h.t.Complete().Bool()
}

// Close 从客户端摘除种子并释放其存储句柄(幂等)。磁盘上的数据保留,
// 下次 Start 时按 .part / 正式文件名重新识别已完成的部分。
func (h *Handle) Close() {
	h.once.Do(func() {
		// 先标记关闭:让并发的 Detail/Snapshot 采样立刻退出,再唤醒
		// 「等元数据再标记下载」的 goroutine,最后摘除种子。
		h.closed.Store(true)
		close(h.done)
		h.t.Drop()
		if h.st != nil {
			_ = h.st.Close()
		}
		h.m.release(h)
	})
}

// ---- 内部工具 ----

// newFileStorage 统一为 BT 数据文件启用 classic 文件 I/O。
//
// anacrolix 在支持的平台默认 mmap 整个下载文件,进程 RSS 会随已下载
// 字节线性增长,大种子在下载期间可能占用数 GB。普通文件读写只使用
// 小块缓冲,内存占用不再与下载体积绑定。
func newFileStorage(opts storage.NewFileClientOpts) storage.ClientImplCloser {
	opts.DisableMmap = true
	return storage.NewFileOpts(opts)
}

// newLimiter 把 bytesPerSec(<=0 表示不限速)转成 rate.Limiter。
// burst 至少能装下一个典型的 protobuf 块,避免限速把吞吐压到极低。
func newLimiter(bytesPerSec, burst int64) *rate.Limiter {
	if bytesPerSec <= 0 {
		return rate.NewLimiter(rate.Inf, int(burst))
	}
	return rate.NewLimiter(rate.Limit(bytesPerSec), int(burst))
}

// setLimit 原地调整限速器的速率与突发量。
func setLimit(l *rate.Limiter, bytesPerSec, burst int64) {
	if l == nil {
		return
	}
	if bytesPerSec <= 0 {
		l.SetLimit(rate.Inf)
		l.SetBurst(int(burst))
		return
	}
	l.SetBurst(int(burst))
	l.SetLimit(rate.Limit(bytesPerSec))
}
