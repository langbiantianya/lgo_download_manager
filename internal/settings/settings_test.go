// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package settings

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"testing"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/downloaddir"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

// TestNormalizeRemoteSettings 守住远程服务配置的归一规则：非法模式、
// 空地址、越界端口与坏 JSON 都要被夹到安全值，避免服务启动期反复报错。
func TestNormalizeRemoteSettings(t *testing.T) {
	cases := []struct {
		name      string
		in        store.Settings
		wantMode  string
		wantHost  string
		wantPort  int
		wantOAuth string
	}{
		{"非法模式落 api", store.Settings{RemoteMode: "oauth", RemoteHost: "0.0.0.0", RemotePort: 8080}, api.RemoteModeAPI, "0.0.0.0", 8080, ""},
		{"空地址落回环", store.Settings{RemoteMode: "api_static", RemoteHost: "   ", RemotePort: 0}, api.RemoteModeAPIStatic, store.DefaultRemoteHost, store.DefaultRemotePort, ""},
		{"越界端口落默认", store.Settings{RemoteMode: "api", RemoteHost: "127.0.0.1", RemotePort: 70000}, api.RemoteModeAPI, "127.0.0.1", store.DefaultRemotePort, ""},
		{"坏 JSON 落空", store.Settings{RemoteMode: "api", RemoteHost: "127.0.0.1", RemotePort: 1234, RemoteOAuthConfig: "{bad"}, api.RemoteModeAPI, "127.0.0.1", 1234, ""},
		{"合法 JSON 保留", store.Settings{RemoteMode: "api", RemoteHost: "127.0.0.1", RemotePort: 1234, RemoteOAuthConfig: `{"issuer":"x"}`}, api.RemoteModeAPI, "127.0.0.1", 1234, `{"issuer":"x"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Normalize(c.in)
			if got.RemoteMode != c.wantMode {
				t.Errorf("RemoteMode = %q, want %q", got.RemoteMode, c.wantMode)
			}
			if got.RemoteHost != c.wantHost {
				t.Errorf("RemoteHost = %q, want %q", got.RemoteHost, c.wantHost)
			}
			if got.RemotePort != c.wantPort {
				t.Errorf("RemotePort = %d, want %d", got.RemotePort, c.wantPort)
			}
			if got.RemoteOAuthConfig != c.wantOAuth {
				t.Errorf("RemoteOAuthConfig = %q, want %q", got.RemoteOAuthConfig, c.wantOAuth)
			}
		})
	}
}

// TestLoad_FirstRunDefaults 验证首次运行的默认值——尤其是 LightMode
// 默认开启:点击主窗口 X 直接退出 UI 子进程,符合用户对窗口关闭按钮的
// 直觉预期;想要「关闭即隐藏」的用户可以在「设置」里手动取消。
func TestLoad_FirstRunDefaults(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !got.LightMode {
		t.Errorf("LightMode default = %v, want true (so X on main window exits the UI child)", got.LightMode)
	}
	if want := downloaddir.Default(); got.DefaultSaveDir != want {
		t.Errorf("DefaultSaveDir = %q, want system default %q", got.DefaultSaveDir, want)
	}
	if !got.ResumeOnStartup {
		t.Error("ResumeOnStartup default = false, want true")
	}
	if !got.ConfirmBeforeExit {
		t.Error("ConfirmBeforeExit default = false, want true")
	}
	if !got.DesktopNotifications {
		t.Error("DesktopNotifications default = false, want true")
	}
	if got.LogLevel != "info" {
		t.Errorf("LogLevel default = %q, want info", got.LogLevel)
	}
	if got.StartMinimized {
		t.Error("StartMinimized default = true, want false")
	}
	if got.LimitEnabled {
		t.Error("LimitEnabled default = true, want false")
	}
	if got.ClipboardWatch {
		t.Error("ClipboardWatch default = true, want false")
	}
	if got.MaxRetries != store.DefaultMaxRetries {
		t.Errorf("MaxRetries default = %d, want %d", got.MaxRetries, store.DefaultMaxRetries)
	}
	if got.StallTimeoutSec != store.DefaultStallTimeoutSec {
		t.Errorf("StallTimeoutSec default = %d, want %d", got.StallTimeoutSec, store.DefaultStallTimeoutSec)
	}
}

// TestLoad_BittorrentDefaults 锁定 BT 的首次运行默认值:自动选一个可用
// 监听端口、不限速、DHT/PEX 开启(磁力链接没有 tracker 时几乎只能靠
// 它们找 peer)、分享率 2、BT 同时下载上限 2。这些值会随首次运行一起落盘。
func TestLoad_BittorrentDefaults(t *testing.T) {
	oldPicker := pickBTPort
	pickBTPort = func() int { return 51413 }
	defer func() { pickBTPort = oldPicker }()

	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.BTPort != 51413 {
		t.Errorf("BTPort = %d, want 51413 (picked on first run)", got.BTPort)
	}
	if got.EffectiveBTMaxPeers() != store.DefaultBTMaxPeers {
		t.Errorf("EffectiveBTMaxPeers = %d, want %d", got.EffectiveBTMaxPeers(), store.DefaultBTMaxPeers)
	}
	if got.BTDownloadLimitKiB != 0 || got.BTUploadLimitKiB != 0 {
		t.Errorf("limits = %d/%d, want 0/0 (unlimited)", got.BTDownloadLimitKiB, got.BTUploadLimitKiB)
	}
	if !got.BTDHT {
		t.Error("BTDHT default = false, want true (magnet links need DHT)")
	}
	if !got.BTPEX {
		t.Error("BTPEX default = false, want true")
	}
	if got.BTSeedRatio != store.DefaultBTSeedRatio {
		t.Errorf("BTSeedRatio = %v, want %v", got.BTSeedRatio, store.DefaultBTSeedRatio)
	}
	if got.BTMaxSeeding != store.DefaultBTMaxSeeding {
		t.Errorf("BTMaxSeeding = %d, want %d", got.BTMaxSeeding, store.DefaultBTMaxSeeding)
	}
	if got.BTMaxConcurrent != store.DefaultBTMaxConcurrent {
		t.Errorf("BTMaxConcurrent = %d, want %d", got.BTMaxConcurrent, store.DefaultBTMaxConcurrent)
	}
	if got.BTSeedTimeLimitMin != 0 {
		t.Errorf("BTSeedTimeLimitMin = %d, want 0 (unlimited)", got.BTSeedTimeLimitMin)
	}
	if got.BTMaxUnverifiedMiB != store.DefaultBTMaxUnverifiedMiB ||
		got.BTMaxPeerReqKiB != store.DefaultBTMaxPeerReqKiB ||
		got.BTPeersHighWater != store.DefaultBTPeersHighWater {
		t.Errorf("bt memory defaults = %d/%d/%d, want %d/%d/%d",
			got.BTMaxUnverifiedMiB, got.BTMaxPeerReqKiB, got.BTPeersHighWater,
			store.DefaultBTMaxUnverifiedMiB, store.DefaultBTMaxPeerReqKiB, store.DefaultBTPeersHighWater)
	}

	// 再次加载必须从库里读回同一份默认值(首启落盘过一次)。
	again, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load (second): %v", err)
	}
	if again.BTPort != 51413 {
		t.Errorf("persisted BTPort = %d, want 51413", again.BTPort)
	}
	if !again.BTDHT || !again.BTPEX || again.BTSeedRatio != store.DefaultBTSeedRatio ||
		again.BTMaxSeeding != store.DefaultBTMaxSeeding ||
		again.BTMaxConcurrent != store.DefaultBTMaxConcurrent {
		t.Errorf("persisted BT flags = %v/%v/%v/%d/%d, want true/true/%v/%d/%d",
			again.BTDHT, again.BTPEX, again.BTSeedRatio, again.BTMaxSeeding, again.BTMaxConcurrent,
			store.DefaultBTSeedRatio, store.DefaultBTMaxSeeding, store.DefaultBTMaxConcurrent)
	}
}

// TestLoad_BittorrentPersistedWins 验证用户改过的 BT 设置不会被默认值
// 覆盖:关掉 DHT/PEX、开启做种、设端口与限速后重新加载必须原样返回。
func TestLoad_BittorrentPersistedWins(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cur, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cur.BTPort = 51413
	cur.BTMaxPeers = 30
	cur.BTDownloadLimitKiB = 4096
	cur.BTUploadLimitKiB = 256
	cur.BTDHT = false
	cur.BTPEX = false
	cur.BTSeedRatio = 1.5
	cur.BTSeedTimeLimitMin = 120
	cur.StartMinimized = true
	cur.ClipboardWatch = true
	cur.MaxRetries = 5
	cur.StallTimeoutSec = 120
	cur.PostDownloadAction = "open_folder"
	cur.PostDownloadScript = "/tmp/hook.sh"
	cur.BTMaxSeeding = 3
	cur.BTMaxUploading = 5
	cur.BTSeedRotateMin = 0
	cur.BTSeedMinDwellMin = 7
	cur.BTMaxConcurrent = 4
	cur.BTTrackers = "udp://tracker.example.com:6969/announce"
	if err := Save(st, cur); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load (after save): %v", err)
	}
	if got.BTPort != 51413 || got.BTMaxPeers != 30 {
		t.Errorf("BTPort/BTMaxPeers = %d/%d, want 51413/30", got.BTPort, got.BTMaxPeers)
	}
	if got.BTDownloadLimitKiB != 4096 || got.BTUploadLimitKiB != 256 {
		t.Errorf("limits = %d/%d, want 4096/256", got.BTDownloadLimitKiB, got.BTUploadLimitKiB)
	}
	if got.BTDHT || got.BTPEX || got.BTSeedRatio != 1.5 || got.BTSeedTimeLimitMin != 120 ||
		got.BTMaxSeeding != 3 || got.BTMaxConcurrent != 4 {
		t.Errorf("BT flags = %v/%v/%v/%d/%d/%d, want false/false/1.5/120/3/4",
			got.BTDHT, got.BTPEX, got.BTSeedRatio, got.BTSeedTimeLimitMin, got.BTMaxSeeding, got.BTMaxConcurrent)
	}
	if got.BTMaxUploading != 5 || got.BTSeedRotateMin != 0 || got.BTSeedMinDwellMin != 7 {
		t.Errorf("seed rotation = %d/%d/%d, want 5/0/7",
			got.BTMaxUploading, got.BTSeedRotateMin, got.BTSeedMinDwellMin)
	}
	if !got.StartMinimized {
		t.Error("StartMinimized did not persist")
	}
	if !got.ClipboardWatch {
		t.Error("ClipboardWatch did not persist")
	}
	if got.MaxRetries != 5 || got.StallTimeoutSec != 120 {
		t.Errorf("tuning = %d/%d, want 5/120", got.MaxRetries, got.StallTimeoutSec)
	}
	if got.PostDownloadAction != "open_folder" || got.PostDownloadScript != "/tmp/hook.sh" {
		t.Errorf("post action = %q/%q, want open_folder//tmp/hook.sh", got.PostDownloadAction, got.PostDownloadScript)
	}
	if got.BTTrackers != "udp://tracker.example.com:6969/announce" {
		t.Errorf("BTTrackers = %q", got.BTTrackers)
	}
}

// TestNormalizeDownloadTuning 校验重试与超时策略的默认值/夹取。
func TestNormalizeDownloadTuning(t *testing.T) {
	got := Normalize(store.Settings{MaxRetries: 999, StallTimeoutSec: 1})
	if got.MaxRetries != store.MaxMaxRetries {
		t.Fatalf("MaxRetries = %d, want %d", got.MaxRetries, store.MaxMaxRetries)
	}
	if got.StallTimeoutSec != store.MinStallTimeoutSec {
		t.Fatalf("StallTimeoutSec = %d, want %d", got.StallTimeoutSec, store.MinStallTimeoutSec)
	}
	got = Normalize(store.Settings{})
	if got.MaxRetries != store.DefaultMaxRetries || got.StallTimeoutSec != store.DefaultStallTimeoutSec {
		t.Fatalf("zero tuning = %d/%d, want %d/%d",
			got.MaxRetries, got.StallTimeoutSec, store.DefaultMaxRetries, store.DefaultStallTimeoutSec)
	}
	got = Normalize(store.Settings{MaxRetries: 4, StallTimeoutSec: 180})
	if got.MaxRetries != 4 || got.StallTimeoutSec != 180 {
		t.Fatalf("valid tuning = %d/%d, want 4/180", got.MaxRetries, got.StallTimeoutSec)
	}
}

// TestNormalizePostDownloadAction 校验未知动作回落为无动作、脚本路径去空白。
func TestNormalizePostDownloadAction(t *testing.T) {
	got := Normalize(store.Settings{PostDownloadAction: "bogus", PostDownloadScript: "  /tmp/a.sh  "})
	if got.PostDownloadAction != "" {
		t.Fatalf("unknown action = %q, want empty", got.PostDownloadAction)
	}
	if got.PostDownloadScript != "/tmp/a.sh" {
		t.Fatalf("script = %q, want trimmed", got.PostDownloadScript)
	}
	got = Normalize(store.Settings{PostDownloadAction: " open_file "})
	if got.PostDownloadAction != "open_file" {
		t.Fatalf("action = %q, want open_file", got.PostDownloadAction)
	}
}

// TestNormalizeClampsNegativeSeedTimeLimit 校验负数做种时长被归一为不限制。
func TestNormalizeClampsNegativeSeedTimeLimit(t *testing.T) {
	if got := Normalize(store.Settings{BTSeedTimeLimitMin: -5}).BTSeedTimeLimitMin; got != 0 {
		t.Fatalf("Normalize(-5).BTSeedTimeLimitMin = %d, want 0", got)
	}
	if got := Normalize(store.Settings{BTSeedTimeLimitMin: 30}).BTSeedTimeLimitMin; got != 30 {
		t.Fatalf("Normalize(30).BTSeedTimeLimitMin = %d, want 30", got)
	}
}

// TestNormalizeSeedRotationSettings 校验做种上传轮换相关设置的默认值、
// 零值保留与越界夹取。
func TestNormalizeSeedRotationSettings(t *testing.T) {
	def := Defaults()
	if def.BTMaxUploading != store.DefaultBTMaxUploading ||
		def.BTSeedRotateMin != store.DefaultBTSeedRotateMin ||
		def.BTSeedMinDwellMin != store.DefaultBTSeedMinDwellMin {
		t.Fatalf("defaults = %d/%d/%d, want %d/%d/%d",
			def.BTMaxUploading, def.BTSeedRotateMin, def.BTSeedMinDwellMin,
			store.DefaultBTMaxUploading, store.DefaultBTSeedRotateMin, store.DefaultBTSeedMinDwellMin)
	}
	got := Normalize(store.Settings{BTMaxUploading: -3, BTSeedRotateMin: -2, BTSeedMinDwellMin: -1})
	if got.BTMaxUploading != store.DefaultBTMaxUploading ||
		got.BTSeedRotateMin != store.DefaultBTSeedRotateMin ||
		got.BTSeedMinDwellMin != store.DefaultBTSeedMinDwellMin {
		t.Fatalf("negative values = %d/%d/%d, want defaults %d/%d/%d",
			got.BTMaxUploading, got.BTSeedRotateMin, got.BTSeedMinDwellMin,
			store.DefaultBTMaxUploading, store.DefaultBTSeedRotateMin, store.DefaultBTSeedMinDwellMin)
	}
	got = Normalize(store.Settings{BTMaxUploading: 1000, BTSeedRotateMin: 0, BTSeedMinDwellMin: 0})
	if got.BTMaxUploading != store.MaxBTMaxUploading {
		t.Fatalf("BTMaxUploading clamp = %d, want %d", got.BTMaxUploading, store.MaxBTMaxUploading)
	}
	if got.BTSeedRotateMin != 0 || got.BTSeedMinDwellMin != 0 {
		t.Fatalf("zero values must be preserved (0 = disabled/no protection), got %d/%d",
			got.BTSeedRotateMin, got.BTSeedMinDwellMin)
	}
}

// TestPickAvailableBTPort 验证探测结果确实能同时绑定 TCP 与 UDP。
// 受限沙箱不允许监听端口时跳过,不影响其余默认值测试。
func TestPickAvailableBTPort(t *testing.T) {
	port := pickAvailableBTPort()
	if port == 0 {
		t.Skip("sandbox does not allow binding TCP/UDP ports")
	}
	if port < 1 || port > 65535 {
		t.Fatalf("picked port = %d, want 1..65535", port)
	}
	tcpLn, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		t.Fatalf("picked TCP port %d is not available: %v", port, err)
	}
	defer tcpLn.Close()
	udpLn, err := net.ListenPacket("udp", fmt.Sprintf(":%d", port))
	if err != nil {
		t.Fatalf("picked UDP port %d is not available: %v", port, err)
	}
	defer udpLn.Close()
}

// TestLoad_ForceLightOverridesDefault 验证 --light flag 强制开启 LightMode。
func TestLoad_ForceLightOverridesDefault(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	got, err := Load(st, true)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !got.LightMode {
		t.Errorf("LightMode = %v, want true (forceLight override)", got.LightMode)
	}
}

// TestLoad_PersistedLightModeHonored 验证已持久化的 LightMode 设置在后续启动时被尊重,
// 不会因为 --light=false 而被覆盖为 false。
func TestLoad_PersistedLightModeHonored(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// 第一次: 用户在设置里勾上了 LightMode=true 并保存。
	if _, err := Load(st, false); err != nil {
		t.Fatalf("first Load: %v", err)
	}
	if err := st.SaveSettings(store.Settings{
		DefaultSaveDir: t.TempDir(), // 已存在的用户——firstRun=false
		LightMode:      true,
	}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	// 第二次启动: 应该读取到 LightMode=true,不应用默认覆盖。
	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("second Load: %v", err)
	}
	if !got.LightMode {
		t.Errorf("LightMode = %v, want true (user explicitly set it)", got.LightMode)
	}
}

// TestAutoStart_DefaultOff 验证首次运行 AutoStart 默认关闭——
// 「默认不打扰用户」原则;用户在「设置」里显式开启才会注册。
func TestAutoStart_DefaultOff(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.AutoStart {
		t.Errorf("AutoStart default = %v, want false (do not bother users on first run)", got.AutoStart)
	}
}

// TestAutoStart_PersistedRoundTrip 验证用户开启 AutoStart 后,
// 后续 Load 能读到持久化的 true 值;使用 store.SaveSettings 直接落盘
// 以避免在测试里实际写注册表/.desktop/LaunchAgent。
func TestAutoStart_PersistedRoundTrip(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// 首次运行后,模拟用户在 UI 中勾选 AutoStart=true 并提交。
	if _, err := Load(st, false); err != nil {
		t.Fatalf("first Load: %v", err)
	}
	if err := st.SaveSettings(store.Settings{
		DefaultSaveDir: t.TempDir(), // firstRun=false
		AutoStart:      true,
	}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("second Load: %v", err)
	}
	if !got.AutoStart {
		t.Errorf("AutoStart = %v, want true (user explicitly toggled it on)", got.AutoStart)
	}
}

// TestLoad_Language_PersistedWinsOverSystem 验证用户在设置里显式选过的
// 语言在后续启动时被尊重,不再被系统语言覆盖。这是 i18n 选型契约的核心:
// 用户显式偏好优先于 OS 推断,否则每次系统语言变化都会让 UI 跟着跳。
func TestLoad_Language_PersistedWinsOverSystem(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// 模拟一次首启,触发默认值落盘。
	if _, err := Load(st, false); err != nil {
		t.Fatalf("first Load: %v", err)
	}
	// 随后用户在「设置 → 语言」里选了日语,保存。
	if err := st.SaveSettings(store.Settings{
		DefaultSaveDir: t.TempDir(), // firstRun=false
		Language:       "ja",
	}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	// 再次启动:即便 OS 是英文(测试运行环境可能也是英文),Load 仍然
	// 返回 ja——持久化值优先。
	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("second Load: %v", err)
	}
	if got.Language != "ja" {
		t.Errorf("Language = %q, want %q (persisted value must win over OS detection)", got.Language, "ja")
	}
}

// TestLoad_Language_UnsetFollowsSystem 验证 DB 里 Language 为空时保持为空。
//
// 空字符串在 mygo 的语义里是「跟随系统语言」:mygo.App.Locale 运行时按用户
// 读得最好的语言从 locales 目录里挑一门。所以这里不再自己探测 OS 语言
// (以前由 jeandeaual/go-locale 做),也不需要把探测结果写进设置。
func TestLoad_Language_UnsetFollowsSystem(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Language != "" {
		t.Errorf("Language = %q, want \"\" (unset must follow the system language)", got.Language)
	}
}

// TestLoad_Language_InvalidPersistedNormalized 验证持久化的无效标签
// (例如旧版本残留的脏值,或用户从外部修改了 db)会被归一成「跟随系统」,
// 而不是以原始字符串进入 mygo.App.SetLocale——后者对非法标签会 panic。
func TestLoad_Language_InvalidPersistedNormalized(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	if _, err := Load(st, false); err != nil {
		t.Fatalf("first Load: %v", err)
	}
	if err := st.SaveSettings(store.Settings{
		DefaultSaveDir: t.TempDir(),
		Language:       "totally-invalid-tag", // 不在 Supported 也不在 BCP-47
	}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("second Load: %v", err)
	}
	if got.Language != "" {
		t.Errorf("Language = %q, want \"\" (invalid persisted value must normalize)", got.Language)
	}
}

// TestLoad_EmptySaveDirKeepsOtherSettings 回归测试。
//
// 旧版用「下载目录为空」判定首次运行,于是目录一旦被清空,线程数/分块/
// UA/BT 端口/DHT/PEX/分享率等一整套设置都会被重置成默认值。
// 现在首次运行只看「用户有没有保存过设置」(store 的 initialized 标记),
// 目录为空时只补目录本身,其余设置原样保留。
func TestLoad_EmptySaveDirKeepsOtherSettings(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// 一次首启,让默认值落盘(initialized=1)。
	if _, err := Load(st, false); err != nil {
		t.Fatalf("first Load: %v", err)
	}

	// 用户改过一堆设置,其中下载目录被清空。
	if err := st.SaveSettings(store.Settings{
		DefaultSaveDir:     "",
		DefaultThreads:     16,
		MinChunkSize:       32 * 1024 * 1024,
		UserAgent:          "my-agent/1.0",
		Cookies:            "a=b",
		MaxConcurrent:      7,
		BTPort:             51413,
		BTMaxPeers:         42,
		BTDownloadLimitKiB: 4096,
		BTUploadLimitKiB:   256,
		BTDHT:              false,
		BTPEX:              false,
		BTSeedRatio:        1.5,
		BTMaxSeeding:       3,
		BTMaxConcurrent:    4,
		BTTrackers:         "udp://tracker.example.com:6969/announce",
	}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load (after save): %v", err)
	}

	// 其余设置必须原样保留。
	if got.DefaultThreads != 16 {
		t.Errorf("DefaultThreads = %d, want 16 (must not be reset)", got.DefaultThreads)
	}
	if got.MinChunkSize != 32*1024*1024 {
		t.Errorf("MinChunkSize = %d, want %d (must not be reset)", got.MinChunkSize, 32*1024*1024)
	}
	if got.UserAgent != "my-agent/1.0" {
		t.Errorf("UserAgent = %q, want %q (must not be reset)", got.UserAgent, "my-agent/1.0")
	}
	if got.MaxConcurrent != 7 {
		t.Errorf("MaxConcurrent = %d, want 7 (must not be reset)", got.MaxConcurrent)
	}
	if got.BTPort != 51413 || got.BTMaxPeers != 42 {
		t.Errorf("BTPort/BTMaxPeers = %d/%d, want 51413/42 (must not be reset)", got.BTPort, got.BTMaxPeers)
	}
	if got.BTDownloadLimitKiB != 4096 || got.BTUploadLimitKiB != 256 {
		t.Errorf("BT limits = %d/%d, want 4096/256 (must not be reset)",
			got.BTDownloadLimitKiB, got.BTUploadLimitKiB)
	}
	if got.BTDHT || got.BTPEX {
		t.Errorf("BTDHT/BTPEX = %v/%v, want false/false (must not be reset)", got.BTDHT, got.BTPEX)
	}
	if got.BTSeedRatio != 1.5 || got.BTMaxSeeding != 3 || got.BTMaxConcurrent != 4 {
		t.Errorf("BT ratio/seeding/concurrent = %v/%d/%d, want 1.5/3/4 (must not be reset)",
			got.BTSeedRatio, got.BTMaxSeeding, got.BTMaxConcurrent)
	}
	if got.BTTrackers != "udp://tracker.example.com:6969/announce" {
		t.Errorf("BTTrackers = %q (must not be reset)", got.BTTrackers)
	}

	// 目录为空只补这一个字段:给出一个可用的默认位置。
	if got.DefaultSaveDir == "" {
		t.Errorf("DefaultSaveDir = %q, want a non-empty fallback", got.DefaultSaveDir)
	}
}

// TestResetDefaultsRestoresDefaultsAndPersists 验证「恢复默认设置」会
// 覆盖用户自定义值、落盘并返回默认快照。
func TestResetDefaultsRestoresDefaultsAndPersists(t *testing.T) {
	oldPicker := pickBTPort
	pickBTPort = func() int { return 51413 }
	defer func() { pickBTPort = oldPicker }()

	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	if err := st.SaveSettings(store.Settings{
		DefaultSaveDir:  t.TempDir(),
		DefaultThreads:  16,
		MaxConcurrent:   9,
		BTMaxConcurrent: 5,
		UserAgent:       "custom-ua",
		Language:        "en",
		AutoStart:       true,
		LightMode:       false,
	}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	got, err := ResetDefaults(st)
	if err != nil {
		t.Fatalf("ResetDefaults: %v", err)
	}
	if got.MaxConcurrent != store.DefaultMaxConcurrent ||
		got.BTMaxConcurrent != store.DefaultBTMaxConcurrent ||
		got.DefaultThreads != 4 || got.UserAgent != "Wget/1.21.3" ||
		got.Language != "" || got.AutoStart || !got.LightMode ||
		got.BTPort != 51413 {
		t.Fatalf("ResetDefaults returned unexpected defaults: %+v", got)
	}

	persisted, saved, err := st.LoadSettingsEx()
	if err != nil {
		t.Fatalf("LoadSettingsEx: %v", err)
	}
	if !saved {
		t.Fatal("ResetDefaults did not mark settings initialized")
	}
	if persisted.MaxConcurrent != got.MaxConcurrent ||
		persisted.BTMaxConcurrent != got.BTMaxConcurrent ||
		persisted.DefaultThreads != got.DefaultThreads ||
		persisted.UserAgent != got.UserAgent ||
		persisted.Language != "" || persisted.AutoStart || !persisted.LightMode {
		t.Fatalf("persisted settings = %+v, want reset defaults %+v", persisted, got)
	}
}

// TestLogLevelNormalizeAndApply 验证日志级别落库前归一，并立即作用于当前
// 进程日志门面（运行期切换无需重启）。
func TestLogLevelNormalizeAndApply(t *testing.T) {
	if err := logging.InitLevel(slog.LevelInfo, ""); err != nil {
		t.Fatalf("InitLevel: %v", err)
	}
	defer func() {
		logging.SetLevel(slog.LevelInfo)
		_ = logging.Close()
	}()

	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	got := Normalize(store.Settings{LogLevel: "WARNING"})
	if got.LogLevel != "warn" {
		t.Fatalf("Normalize(WARNING).LogLevel = %q, want warn", got.LogLevel)
	}
	if err := Save(st, store.Settings{DefaultSaveDir: t.TempDir(), LogLevel: "debug"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if !logging.L().Enabled(context.Background(), slog.LevelDebug) {
		t.Fatal("Save debug 后当前进程日志级别没有切到 Debug")
	}
	if err := Save(st, store.Settings{DefaultSaveDir: t.TempDir(), LogLevel: "bogus"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	persisted, _, err := st.LoadSettingsEx()
	if err != nil {
		t.Fatalf("LoadSettingsEx: %v", err)
	}
	if persisted.LogLevel != "info" {
		t.Fatalf("非法日志级别归一后 = %q, want info", persisted.LogLevel)
	}
	if logging.L().Enabled(context.Background(), slog.LevelDebug) {
		t.Fatal("回落到 info 后不应再放行 Debug")
	}
}

func TestNormalizeBTNetworkOptions(t *testing.T) {
	got := Normalize(store.Settings{
		BTEncryption: "REQUIRED",
		BTIPv6Mode:   " IPv6 ",
	})
	if got.BTEncryption != store.BTEncryptionRequired || got.BTIPv6Mode != store.BTIPv6Only {
		t.Fatalf("normalize valid = %q / %q", got.BTEncryption, got.BTIPv6Mode)
	}
	got = Normalize(store.Settings{BTEncryption: "bogus", BTIPv6Mode: "ipv5"})
	if got.BTEncryption != store.DefaultBTEncryption || got.BTIPv6Mode != store.DefaultBTIPv6Mode {
		t.Fatalf("normalize invalid = %q / %q, want defaults", got.BTEncryption, got.BTIPv6Mode)
	}
	var def store.Settings
	applyDefaults(&def)
	if def.BTEncryption != store.DefaultBTEncryption || !def.BTHTTPTracker || !def.BTUDPTracker ||
		def.BTIPv6Mode != store.DefaultBTIPv6Mode || !def.BTLocalDiscovery || !def.BTUTP || !def.BTUPnP {
		t.Fatalf("first-run defaults = %+v", def)
	}
}

// TestSaveLoadProxyFields 守住代理地址/绕过列表的持久化往返：曾经
// LoadSettingsEx 读取了这两列却漏在返回结构里，导致保存后重启即丢失。
func TestSaveLoadProxyFields(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cur, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cur.ProxyMode = protocol.ProxyModeManual
	cur.ProxyURL = "http://127.0.0.1:7890"
	cur.ProxyBypass = "localhost,127.0.0.1"
	cur.ProxyAutoConfigURL = "http://127.0.0.1/pac"
	if err := Save(st, cur); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := Load(st, false)
	if err != nil {
		t.Fatalf("Load (after save): %v", err)
	}
	if got.ProxyMode != protocol.ProxyModeManual || got.ProxyURL != cur.ProxyURL ||
		got.ProxyBypass != cur.ProxyBypass || got.ProxyAutoConfigURL != cur.ProxyAutoConfigURL {
		t.Fatalf("proxy round-trip = %v %q %q %q", got.ProxyMode, got.ProxyURL, got.ProxyBypass, got.ProxyAutoConfigURL)
	}
}
