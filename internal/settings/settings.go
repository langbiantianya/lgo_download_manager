// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package settings 提供下载引擎进程对 store.Settings 的加载/保存封装：
// 首次运行默认值、--light 强制与进程级代理配置同步。登录自启由托盘主进程
// 通过 mygo.App 同步到系统，本包只负责持久化 AutoStart 开关位。
package settings

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"

	"github.com/egoist/mygo/i18n"

	"lgo_download_manager/internal/adaptive"
	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/downloaddir"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/store"
	"lgo_download_manager/locales"
)

const mib = int64(1 << 20)

// normalizeLanguage 把持久化的语言标签按 mygo i18n 的 CLDR 距离折到
// locales 目录里真实存在的一种语言(zh-TW → zh-Hant、en-US → en、
// zh-CN → zh-Hans)。
//
// 空值、非法标签、以及匹配不到的语言都返回 "",mygo 把它解释为
// 「跟随系统语言」:mygo.App.Locale 在运行时按用户读得最好的语言从目录
// 里挑一门。所以这里不需要自己去读 OS 语言——那正是以前 jeandeaual/go-locale
// 在做、现在由 mygo 接管的事。
func normalizeLanguage(tag string) string {
	if strings.TrimSpace(tag) == "" {
		return ""
	}
	return i18n.Match([]string{tag}, locales.Catalog.Languages())
}

// pickBTPort 可在测试中替换,避免依赖沙箱是否允许监听回环端口。
var pickBTPort = pickAvailableBTPort

// Load 从存储读取持久化设置，应用首次运行默认值与 forceLight 覆盖，
// 并把代理配置同步到 protocol 包。首次运行时自动保存默认值行。
//
// 「首次运行」的判定依据是「用户有没有保存过设置」(store 的 initialized
// 标记),而不是「下载目录是否为空」——后者会把「目录被清空」这种
// 单字段异常误判成首次运行,把线程数/分块/UA/BT 端口等一整套设置
// 全部重置成默认值。
func Load(st *store.Store, forceLight bool) (store.Settings, error) {
	persisted, saved, err := st.LoadSettingsEx()
	if err != nil {
		return store.Settings{}, err
	}
	// OAuth client_secret 在库里是密文；内存快照使用明文（旧库明文兼容）。
	storedOAuthRaw := persisted.RemoteOAuthConfig
	persisted.RemoteOAuthConfig = decryptOAuthConfigFromStore(storedOAuthRaw, st)
	firstRun := !saved
	// 旧库若还是明文 secret，加载时顺手加密回写，避免用户不手动保存就一直明文躺着。
	needMigrateSecret := !firstRun && legacyPlaintextSecret(storedOAuthRaw)
	if firstRun {
		applyDefaults(&persisted)
	}
	if forceLight {
		persisted.LightMode = true
	}
	// 自适应并发边界归一：<=0 落到默认值，越界值夹到 [1, MaxAdaptiveConcurrencyLimit]，
	// 并保证 min <= max。
	persisted.MaxRetries = persisted.EffectiveMaxRetries()
	persisted.StallTimeoutSec = persisted.EffectiveStallTimeoutSec()
	persisted.AdaptiveMaxConcurrency = persisted.EffectiveAdaptiveMaxConcurrency()
	persisted.AdaptiveMinConcurrency = persisted.EffectiveAdaptiveMinConcurrency()
	persisted.BandwidthBTDownloadWeight = persisted.EffectiveBandwidthBTDownloadWeight()
	persisted.BandwidthBTUploadWeight = persisted.EffectiveBandwidthBTUploadWeight()
	persisted.BandwidthSchedule = normalizeBandwidthSchedule(persisted.BandwidthSchedule)
	// BT 专用并发/做种上限 <=0 视为未配置,统一落到默认值;这样 UI 和
	// 持久化都不会显示/保存 0 这种需要 scheduler 再兜底的值。
	if persisted.BTMaxSeeding <= 0 {
		persisted.BTMaxSeeding = store.DefaultBTMaxSeeding
	}
	if persisted.BTMaxUploading <= 0 {
		persisted.BTMaxUploading = store.DefaultBTMaxUploading
	}
	persisted.BTMaxUploading = persisted.EffectiveBTMaxUploading()
	persisted.BTSeedRotateMin = persisted.EffectiveBTSeedRotateMin()
	persisted.BTSeedMinDwellMin = persisted.EffectiveBTSeedMinDwellMin()
	if persisted.BTMaxConcurrent <= 0 {
		persisted.BTMaxConcurrent = store.DefaultBTMaxConcurrent
	}
	// 内存相关参数同理:走 store 的 Effective*(含 [Min, Max] 夹取),
	// UI/库里都不留 0 或越界值。
	persisted.BTMaxUnverifiedMiB = persisted.EffectiveBTMaxUnverifiedMiB()
	persisted.BTMaxPeerReqKiB = persisted.EffectiveBTMaxPeerReqKiB()
	persisted.BTPeersHighWater = persisted.EffectiveBTPeersHighWater()
	persisted.BTEncryption = normalizeBTEncryption(persisted.BTEncryption)
	persisted.BTIPv6Mode = normalizeBTIPv6Mode(persisted.BTIPv6Mode)
	// Language 归一:非空值折叠到目录里的一种语言,空值/非法值/匹配不到
	// 的都归一成 "「跟随系统」"(mygo.App.SetLocale 对 "" 就是这么解释的)。
	// 归一还顺手把过期/未知标签替换成有效值,旧用户升级后不会因 db 里
	// 残留的非法值而崩溃——mygo.App.SetLocale 对非法标签是会 panic 的。
	persisted.Language = normalizeLanguage(persisted.Language)
	// 连接协议归一:只认 grpc / http,其余(含空值)落到 grpc——那是改动前
	// 的默认行为。放在这里而不是 store 层:UI 与库里的值都可能不合规,
	// 归一逻辑只该有一处。
	persisted.RpcTransport = NormalizeRPCTransport(persisted.RpcTransport)
	persisted.PostDownloadAction = normalizePostDownloadAction(persisted.PostDownloadAction)
	persisted.PostDownloadScript = strings.TrimSpace(persisted.PostDownloadScript)
	persisted.LogLevel = logging.NormalizeLevel(persisted.LogLevel)
	// 非首次运行、但下载目录为空时的兜底:只补这一个字段,其余设置是
	// 用户自己配的,一个字都不能动。旧版本把「目录为空」当成首次运行,
	// 一旦目录被清空就会把整套设置重置——这里只做最小修复。
	dirFallback := false
	if persisted.DefaultSaveDir == "" {
		persisted.DefaultSaveDir = downloaddir.Default()
		dirFallback = true
		logging.Printf("settings: save dir was empty, fallback to %q", persisted.DefaultSaveDir)
	}
	ApplyProxy(persisted)
	ApplyLogLevel(persisted)
	if firstRun {
		if err := Save(st, persisted); err != nil {
			logging.Printf("settings: save first-run defaults: %v", err)
		}
	} else if dirFallback || needMigrateSecret {
		// 只回写需要修复/迁移的字段,用 store 直写避免触发与本字段无关的副作用；
		// 回写副本必须保持 client_secret 加密，不能把内存明文写回库里。
		toStore := persisted
		enc, err := encryptOAuthConfigForStore(persisted.RemoteOAuthConfig, st)
		if err != nil {
			logging.Printf("settings: 加密 OAuth client_secret 失败，跳过回写: %v", err)
		} else {
			toStore.RemoteOAuthConfig = enc
			if err := st.SaveSettings(toStore); err != nil {
				logging.Printf("settings: persist load repair: %v", err)
			}
		}
	}
	return persisted, nil
}

// applyDefaults 把首次运行默认值写入 s。Load 的首启路径与「恢复默认
// 设置」共用这一份定义，避免两处默认值漂移。
func applyDefaults(s *store.Settings) {
	s.DefaultSaveDir = downloaddir.Default()
	s.DefaultThreads = 4
	s.MinChunkSize = 10 * mib
	s.UserAgent = "Wget/1.21.3"
	s.FTPPassive = true
	s.Prealloc = true
	s.TaskSort = store.SortCreatedDesc
	// LightMode 默认开启:点击主窗口 X 直接退出 UI 子进程,
	// 行为符合大多数用户对窗口关闭按钮的直觉。需要「关闭即隐藏、
	// 托盘随时恢复」的用户可以在「设置」里手动取消。
	s.LightMode = true
	// 启动时自动恢复上次未完成的下载，并在仍有活动任务时退出前确认。
	s.ResumeOnStartup = true
	s.ConfirmBeforeExit = true
	s.DesktopNotifications = true
	s.LogLevel = "info"
	// 首次运行:同时下载任务数默认 3,与主流下载器轻量场景对齐。
	s.MaxConcurrent = store.DefaultMaxConcurrent
	s.MaxRetries = store.DefaultMaxRetries
	s.StallTimeoutSec = store.DefaultStallTimeoutSec
	// BitTorrent 默认值:首次启动选一个当前可用的监听端口并持久化,
	// 之后每次启动沿用;不限速、DHT/PEX 开启(磁力链接没有 tracker
	// 时几乎只能靠它们找 peer)、分享率 2、同时做种 2 条、BT 同时下载 2 个。
	s.BTPort = pickBTPort()
	// 首次运行不启用限速（上下行配置默认均为 0）；用户设置限速数值并
	// 打开开关后才应用。
	s.LimitEnabled = false
	s.BTMaxPeers = store.DefaultBTMaxPeers
	s.BTDownloadLimitKiB = 0
	s.BTUploadLimitKiB = 0
	s.BTDHT = true
	s.BTPEX = true
	s.BTSeedRatio = store.DefaultBTSeedRatio
	s.BTMaxSeeding = store.DefaultBTMaxSeeding
	s.BTMaxUploading = store.DefaultBTMaxUploading
	s.BTSeedRotateMin = store.DefaultBTSeedRotateMin
	s.BTSeedMinDwellMin = store.DefaultBTSeedMinDwellMin
	s.BTMaxConcurrent = store.DefaultBTMaxConcurrent
	s.BTTrackers = ""
	s.BTMaxUnverifiedMiB = store.DefaultBTMaxUnverifiedMiB
	s.BTMaxPeerReqKiB = store.DefaultBTMaxPeerReqKiB
	s.BTPeersHighWater = store.DefaultBTPeersHighWater
	s.BTEncryption = store.DefaultBTEncryption
	s.BTHTTPTracker = true
	s.BTUDPTracker = true
	s.BTIPv6Mode = store.DefaultBTIPv6Mode
	s.BTLocalDiscovery = true
	s.BTUTP = true
	s.BTUPnP = true
	// 自适应下载策略首次运行默认开启。
	s.AdaptiveEnabled = true
	s.AdaptiveConcurrency = true
	s.AdaptiveRetry = true
	s.MultiSource = true
	s.BandwidthBroker = true
	s.AdaptiveMinConcurrency = store.DefaultAdaptiveMinConcurrency
	s.AdaptiveMaxConcurrency = store.DefaultAdaptiveMaxConcurrency
	s.BandwidthBTDownloadWeight = store.DefaultBandwidthBTDownloadWeight
	s.BandwidthBTUploadWeight = store.DefaultBandwidthBTUploadWeight
	s.BandwidthSchedule = ""
	// 远程 HTTP 服务:默认关闭,仅回环,api 模式,端口用独立端口避免与
	// 内部 RPC / BT 端口冲突。静态目录、TLS 证书与 OAuth 默认留空。
	s.RemoteEnabled = false
	s.RemoteMode = api.RemoteModeAPI
	s.RemoteHost = store.DefaultRemoteHost
	s.RemotePort = store.DefaultRemotePort
	s.RemoteStaticDir = ""
	s.RemoteTLSCert = ""
	s.RemoteTLSKey = ""
	s.RemoteOAuthConfig = ""
}

// Defaults 返回一份完整的默认设置（与首次运行落盘的默认值一致）。
func Defaults() store.Settings {
	var s store.Settings
	applyDefaults(&s)
	return Normalize(s)
}

// ResetDefaults 把持久化设置恢复为默认值并同步进程状态，返回恢复后的快照。
func ResetDefaults(st *store.Store) (store.Settings, error) {
	s := Defaults()
	if err := Save(st, s); err != nil {
		return store.Settings{}, err
	}
	return s, nil
}

// pickAvailableBTPort 返回一个 TCP 与 UDP 都能绑定的端口。BT 客户端会
// 同时用这两种协议监听,只检查 TCP 可能在真正启动时因 UDP 占用而失败。
// 返回 0 表示当前环境无法探测端口,调用方沿用旧语义交给系统随机分配。
func pickAvailableBTPort() int {
	for attempt := 0; attempt < 8; attempt++ {
		tcpLn, err := net.Listen("tcp", ":0")
		if err != nil {
			return 0
		}
		addr, ok := tcpLn.Addr().(*net.TCPAddr)
		if !ok {
			tcpLn.Close()
			return 0
		}
		udpAddr := fmt.Sprintf(":%d", addr.Port)
		udpLn, err := net.ListenPacket("udp", udpAddr)
		if err == nil {
			udpLn.Close()
			tcpLn.Close()
			return addr.Port
		}
		tcpLn.Close()
	}
	return 0
}

// Normalize 返回按当前规则归一后的设置副本：把并发/内存/权重边界夹到
// 合法范围，并把非法时段限速表归一为空串。不落库、不产生副作用，供
// Save 与调用方（appservice 的权威快照）共用同一份结果。
func Normalize(s store.Settings) store.Settings {
	s.RpcTransport = NormalizeRPCTransport(s.RpcTransport)
	s.PostDownloadAction = normalizePostDownloadAction(s.PostDownloadAction)
	s.PostDownloadScript = strings.TrimSpace(s.PostDownloadScript)
	s.LogLevel = logging.NormalizeLevel(s.LogLevel)
	// 内存相关参数夹到 [Min, Max]:UI 之外的调用方(RPC 直连、旧版本
	// 客户端)可能提交越界值,不能让它们原样落库。
	s.BTMaxUnverifiedMiB = s.EffectiveBTMaxUnverifiedMiB()
	s.BTMaxPeerReqKiB = s.EffectiveBTMaxPeerReqKiB()
	s.BTPeersHighWater = s.EffectiveBTPeersHighWater()
	s.BTEncryption = normalizeBTEncryption(s.BTEncryption)
	s.BTIPv6Mode = normalizeBTIPv6Mode(s.BTIPv6Mode)
	s.MaxRetries = s.EffectiveMaxRetries()
	s.StallTimeoutSec = s.EffectiveStallTimeoutSec()
	s.AdaptiveMaxConcurrency = s.EffectiveAdaptiveMaxConcurrency()
	s.AdaptiveMinConcurrency = s.EffectiveAdaptiveMinConcurrency()
	s.BandwidthBTDownloadWeight = s.EffectiveBandwidthBTDownloadWeight()
	s.BandwidthBTUploadWeight = s.EffectiveBandwidthBTUploadWeight()
	s.BandwidthSchedule = normalizeBandwidthSchedule(s.BandwidthSchedule)
	if s.BTSeedTimeLimitMin < 0 {
		s.BTSeedTimeLimitMin = 0
	}
	s.BTMaxUploading = s.EffectiveBTMaxUploading()
	s.BTSeedRotateMin = s.EffectiveBTSeedRotateMin()
	s.BTSeedMinDwellMin = s.EffectiveBTSeedMinDwellMin()
	s = normalizeRemoteSettings(s)
	return s
}

// normalizeBTEncryption 归一 BT 协议混淆/加密策略，未知值落到 preferred。
func normalizeBTEncryption(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case store.BTEncryptionRequired:
		return store.BTEncryptionRequired
	case store.BTEncryptionDisabled:
		return store.BTEncryptionDisabled
	default:
		return store.DefaultBTEncryption
	}
}

// normalizeBTIPv6Mode 归一 IP 协议模式，未知值落到 dual 双栈。
func normalizeBTIPv6Mode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case store.BTIPv4Only:
		return store.BTIPv4Only
	case store.BTIPv6Only:
		return store.BTIPv6Only
	default:
		return store.DefaultBTIPv6Mode
	}
}

// normalizeRemoteSettings 归一远程 HTTP 服务配置：模式只认 api/api_static，
// 监听地址空值落回环，端口夹到 [1,65535]（<=0 落默认值），OAuth 配置必须是
// 合法 JSON（否则归一为空串，避免服务启动时反复报错）。不落库、无副作用。
func normalizeRemoteSettings(s store.Settings) store.Settings {
	validMode := false
	for _, m := range api.AllRemoteModes() {
		if s.RemoteMode == m {
			validMode = true
			break
		}
	}
	if !validMode {
		s.RemoteMode = api.RemoteModeAPI
	}
	if strings.TrimSpace(s.RemoteHost) == "" {
		s.RemoteHost = store.DefaultRemoteHost
	}
	if s.RemotePort <= 0 || s.RemotePort > 65535 {
		s.RemotePort = store.DefaultRemotePort
	}
	s.RemoteStaticDir = strings.TrimSpace(s.RemoteStaticDir)
	s.RemoteTLSCert = strings.TrimSpace(s.RemoteTLSCert)
	s.RemoteTLSKey = strings.TrimSpace(s.RemoteTLSKey)
	if raw := strings.TrimSpace(s.RemoteOAuthConfig); raw != "" {
		if !json.Valid([]byte(raw)) {
			logging.Printf("settings: ignore invalid remote oauth config (not valid JSON)")
			s.RemoteOAuthConfig = ""
		} else {
			s.RemoteOAuthConfig = raw
		}
	}
	return s
}

// 远程 HTTP 服务的保存副作用回调，由引擎进程在启动时注册。
// 与 ApplyProxy 同一模式：settings 包不知道远程服务的存在，只在设置落库
// 成功后通知一次；回调失败（例如端口被占用）会原样报给 UI，但设置已经
// 落库——下次引擎启动仍会按新配置尝试监听。
var (
	remoteApplyMu sync.Mutex
	remoteApplier func(store.Settings) error
)

// SetRemoteApplier 注册「远程设置变更」回调；传 nil 可撤销。
func SetRemoteApplier(f func(store.Settings) error) {
	remoteApplyMu.Lock()
	remoteApplier = f
	remoteApplyMu.Unlock()
}

func applyRemoteSettings(s store.Settings) error {
	remoteApplyMu.Lock()
	f := remoteApplier
	remoteApplyMu.Unlock()
	if f == nil {
		return nil
	}
	return f(s)
}

// Save 持久化设置并同步进程级代理配置。任何 UI 修改后均可安全调用。
// ProxyMode 为 System 时顺带清空系统代理缓存，使下一次探测生效。
func Save(st *store.Store, s store.Settings) error {
	// 落库前归一,库里就不会出现第三个值。
	s = Normalize(s)
	// 落库副本加密 client_secret；内存快照 s 与回调仍使用明文。
	stored := s
	encrypted, err := encryptOAuthConfigForStore(s.RemoteOAuthConfig, st)
	if err != nil {
		return err
	}
	stored.RemoteOAuthConfig = encrypted
	ApplyProxy(s)
	ApplyLogLevel(s)
	if s.ProxyMode == protocol.ProxyModeSystem {
		protocol.InvalidateProxyCache()
	}
	if err := st.SaveSettings(stored); err != nil {
		return err
	}
	// 远程监听热重启：失败不回滚落库（用户设置仍被记住），但要让 UI
	// 立刻看到端口占用等错误，并保留旧监听不动（见 remotehttp.Manager）。
	return applyRemoteSettings(s)
}

func normalizePostDownloadAction(raw string) string {
	trimmed := strings.TrimSpace(raw)
	for _, action := range api.AllPostDownloadActions() {
		if trimmed == action {
			return action
		}
	}
	return api.PostDownloadActionNone
}

// normalizeBandwidthSchedule 校验时段限速表 JSON：非法内容（坏 JSON、
// 越界小时或负数限速）归一为空串并记日志，避免一个手填错误让整个预算
// 器每个节拍都报错。合法输入原样保留（去掉首尾空白）。
func normalizeBandwidthSchedule(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if _, err := adaptive.ParseBandwidthSchedule(trimmed); err != nil {
		logging.Printf("settings: ignore invalid bandwidth schedule: %v", err)
		return ""
	}
	return trimmed
}

// NormalizeRPCTransport 把持久化值或 UI 提交的协议名归一为 grpc / http。
//
// 空值与无法识别的取值（包括旧版可能残留的 auto）一律落到 grpc：那是引入
// 「可选协议」之前的默认行为，老用户的升级路径因此不带任何变化。托盘
// 每次只启动这一种 UI 通道协议服务。
func NormalizeRPCTransport(v string) string {
	if strings.TrimSpace(v) == rpc.TransportHTTP {
		return rpc.TransportHTTP
	}
	return rpc.TransportGRPC
}

// ApplyLogLevel 把持久化日志级别同步到当前进程的日志门面，不访问磁盘。
func ApplyLogLevel(s store.Settings) {
	logging.SetLevel(logging.ParseLevel(s.LogLevel))
}

// ApplyProxy 把设置写入 protocol 包级代理配置，使新创建/恢复的下载任务
// 立即生效。不访问磁盘。
func ApplyProxy(s store.Settings) {
	protocol.SetProxyConfig(protocol.ProxyConfig{
		Mode:               s.ProxyMode,
		ProxyURL:           s.ProxyURL,
		ProxyBypass:        s.ProxyBypass,
		ProxyAutoConfigURL: s.ProxyAutoConfigURL,
	})
}
