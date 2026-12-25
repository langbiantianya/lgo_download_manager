// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package configcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/egoist/mygo/i18n"

	"lgo_download_manager/internal/adaptive"
	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
	"lgo_download_manager/locales"
)

const (
	catGeneral    = "通用"
	catDownload   = "下载"
	catLimit      = "限速"
	catNetwork    = "网络"
	catBT         = "BitTorrent"
	catAdaptive   = "自适应"
	catRemote     = "远程服务"
	catRemoteUser = "远程服务（内置用户）"
)

// 下列上限与 internal/ui/settings_dialog.go 的手工输入边界保持一致。
const (
	cliMaxThreads           = 64
	cliMaxChunkMiB          = 1024
	cliMaxConcurrent        = 64
	cliMaxBTSeeding         = 64
	cliMaxBTPeers           = 1000
	cliMaxDownloadKiB       = 10 * 1024 * 1024
	cliMaxBTSeedTimeLimit   = 365 * 24 * 60
	chunkMiB                = int64(1 << 20)
	cliMaxBTMaxUnverified   = 4096
	cliMaxBTMaxPeerReqKiB   = 65536
	cliMaxBTPeersHighWater  = 10000
	cliMaxAdaptiveConc      = 64
	cliMaxBandwidthWeight   = 16
	cliLegacyLimitDescExtra = "（旧版兼容字段，不再独立生效；优先设置 download_limit_kib / upload_limit_kib）"
)

type fieldKind string

const (
	kindString fieldKind = "string"
	kindBool   fieldKind = "bool"
	kindInt    fieldKind = "int"
	kindInt64  fieldKind = "int64"
	kindFloat  fieldKind = "float"
	kindEnum   fieldKind = "enum"
)

// fieldSpec 描述一个可从 CLI 读写的配置项。
type fieldSpec struct {
	Key          string
	Kind         fieldKind
	Category     string
	Desc         string
	FromSettings bool // 是否属于 lgdm.sqlite 的 settings 表（备份导入导出只包含这类）
	ReadOnly     bool
	Sensitive    bool
	Choices      []string // 仅 kindEnum：可选值，供 TUI 列表选择
	Get          func(*env) (any, error)
	Set          func(*env, string) error
}

func intField(key, category, desc string, ptr func(*store.Settings) *int, lo, hi int) fieldSpec {
	return fieldSpec{
		Key: key, Kind: kindInt, Category: category, Desc: desc, FromSettings: true,
		Get: func(e *env) (any, error) { return *ptr(&e.cur), nil },
		Set: func(e *env, raw string) error {
			v, err := parseIntValue(raw)
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			if v < lo || v > hi {
				return fmt.Errorf("%s: 取值范围 %d..%d，收到 %d", key, lo, hi, v)
			}
			*ptr(&e.cur) = v
			return nil
		},
	}
}

func boolField(key, category, desc string, ptr func(*store.Settings) *bool) fieldSpec {
	return fieldSpec{
		Key: key, Kind: kindBool, Category: category, Desc: desc, FromSettings: true,
		Get: func(e *env) (any, error) { return *ptr(&e.cur), nil },
		Set: func(e *env, raw string) error {
			v, err := parseBoolValue(raw)
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			*ptr(&e.cur) = v
			return nil
		},
	}
}

func stringField(key, category, desc string, ptr func(*store.Settings) *string, trim bool) fieldSpec {
	return fieldSpec{
		Key: key, Kind: kindString, Category: category, Desc: desc, FromSettings: true,
		Get: func(e *env) (any, error) { return *ptr(&e.cur), nil },
		Set: func(e *env, raw string) error {
			if trim {
				raw = strings.TrimSpace(raw)
			}
			*ptr(&e.cur) = raw
			return nil
		},
	}
}

func enumField(
	key, category, desc string,
	get func(*store.Settings) string,
	set func(*store.Settings, string),
	allowed []string,
) fieldSpec {
	quoted := make([]string, 0, len(allowed))
	for _, a := range allowed {
		if a == "" {
			quoted = append(quoted, `""`)
		} else {
			quoted = append(quoted, a)
		}
	}
	if len(quoted) > 0 {
		desc = fmt.Sprintf("%s（可选：%s）", desc, strings.Join(quoted, " / "))
	}
	return fieldSpec{
		Key: key, Kind: kindEnum, Category: category, Desc: desc, FromSettings: true,
		Choices: append([]string(nil), allowed...),
		Get:     func(e *env) (any, error) { return get(&e.cur), nil },
		Set: func(e *env, raw string) error {
			v := strings.ToLower(strings.TrimSpace(raw))
			for _, a := range allowed {
				if v == a {
					set(&e.cur, v)
					return nil
				}
			}
			return fmt.Errorf("%s: 无效取值 %q（可选：%s）", key, raw, strings.Join(quoted, " / "))
		},
	}
}

func parseBoolValue(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "y", "on":
		return true, nil
	case "0", "false", "no", "n", "off":
		return false, nil
	}
	return false, fmt.Errorf("无效布尔值 %q（可用 true/false、yes/no、on/off、1/0）", raw)
}

func parseIntValue(raw string) (int, error) {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("无效整数 %q", raw)
	}
	return v, nil
}

func parseFloatValue(raw string) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("无效数字 %q", raw)
	}
	return v, nil
}

func parseByteSize(raw string) (int64, error) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return 0, errors.New("值不能为空")
	}
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, fmt.Errorf("无效容量 %q", raw)
	}
	n, err := strconv.ParseInt(t[:i], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("无效容量 %q", raw)
	}
	unit := strings.ToLower(strings.TrimSpace(t[i:]))
	var mult int64
	switch unit {
	case "", "b":
		mult = 1
	case "k", "kb", "kib":
		mult = 1 << 10
	case "m", "mb", "mib":
		mult = 1 << 20
	case "g", "gb", "gib":
		mult = 1 << 30
	default:
		return 0, fmt.Errorf("未知容量单位 %q（支持 B / KiB / MiB / GiB）", t[i:])
	}
	if n > math.MaxInt64/mult {
		return 0, fmt.Errorf("容量过大: %q", raw)
	}
	return n * mult, nil
}

func languageField() fieldSpec {
	langs := locales.Catalog.Languages()
	supported := strings.Join(langs, " / ")
	return fieldSpec{
		Key: "language", Kind: kindEnum, Category: catGeneral, FromSettings: true,
		Desc:    "界面语言；留空表示跟随系统（" + supported + "）",
		Choices: append([]string{""}, langs...),
		Get:     func(e *env) (any, error) { return e.cur.Language, nil },
		Set: func(e *env, raw string) error {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				e.cur.Language = ""
				return nil
			}
			matched := i18n.Match([]string{raw}, langs)
			if matched == "" {
				return fmt.Errorf("language: 不支持的语言 %q（可选：%s，留空为跟随系统）", raw, supported)
			}
			e.cur.Language = matched
			return nil
		},
	}
}

func logLevelField() fieldSpec {
	return fieldSpec{
		Key: "log_level", Kind: kindEnum, Category: catGeneral, FromSettings: true,
		Desc:    "运行期日志级别（可选：debug / info / warn / error）",
		Choices: []string{"debug", "info", "warn", "error"},
		Get:     func(e *env) (any, error) { return e.cur.LogLevel, nil },
		Set: func(e *env, raw string) error {
			v := strings.ToLower(strings.TrimSpace(raw))
			if v == "warning" {
				v = "warn"
			}
			switch v {
			case "debug", "info", "warn", "error":
				e.cur.LogLevel = v
				return nil
			default:
				return fmt.Errorf("log_level: 无效取值 %q（可选：debug / info / warn / error）", raw)
			}
		},
	}
}

func postDownloadActionField() fieldSpec {
	allowed := api.AllPostDownloadActions()
	return fieldSpec{
		Key: "post_download_action", Kind: kindEnum, Category: catGeneral, FromSettings: true,
		Desc:    "任务完成后动作（空串或 none 表示无动作；可选：open_file / open_folder / run_script / play_sound / exit_app / shutdown）",
		Choices: append([]string{""}, allowed...),
		Get:     func(e *env) (any, error) { return e.cur.PostDownloadAction, nil },
		Set: func(e *env, raw string) error {
			v := strings.ToLower(strings.TrimSpace(raw))
			if v == "none" {
				v = ""
			}
			for _, a := range allowed {
				if v == a {
					e.cur.PostDownloadAction = v
					return nil
				}
			}
			return fmt.Errorf("post_download_action: 无效取值 %q（可选：none / open_file / open_folder / run_script / play_sound / exit_app / shutdown）", raw)
		},
	}
}

func minChunkSizeField() fieldSpec {
	const maxBytes = cliMaxChunkMiB * chunkMiB
	return fieldSpec{
		Key: "min_chunk_size", Kind: kindInt64, Category: catDownload, FromSettings: true,
		Desc: "分片尺寸下限（字节；支持 KiB/MiB/GiB 后缀，如 10MiB；范围 1MiB..1024MiB，须为 MiB 整数倍）",
		Get:  func(e *env) (any, error) { return e.cur.MinChunkSize, nil },
		Set: func(e *env, raw string) error {
			v, err := parseByteSize(raw)
			if err != nil {
				return fmt.Errorf("min_chunk_size: %w", err)
			}
			if v < chunkMiB || v > maxBytes {
				return fmt.Errorf("min_chunk_size: 取值范围 %d..%d 字节（1MiB..1024MiB），收到 %d", chunkMiB, maxBytes, v)
			}
			if v%chunkMiB != 0 {
				return fmt.Errorf("min_chunk_size: 必须是 MiB 的整数倍，收到 %d 字节", v)
			}
			e.cur.MinChunkSize = v
			return nil
		},
	}
}

func defaultSaveDirField() fieldSpec {
	return fieldSpec{
		Key: "default_save_dir", Kind: kindString, Category: catDownload, FromSettings: true,
		Desc: "默认保存目录（不能为空）",
		Get:  func(e *env) (any, error) { return e.cur.DefaultSaveDir, nil },
		Set: func(e *env, raw string) error {
			v := strings.TrimSpace(raw)
			if v == "" {
				return errors.New("default_save_dir: 保存目录不能为空")
			}
			e.cur.DefaultSaveDir = v
			return nil
		},
	}
}

func proxyModeField() fieldSpec {
	return enumField(
		"proxy_mode", catNetwork, "代理模式",
		func(s *store.Settings) string { return s.ProxyMode.String() },
		func(s *store.Settings, v string) { s.ProxyMode = protocol.ParseProxyMode(v) },
		[]string{"system", "disabled", "manual"},
	)
}

func taskSortField() fieldSpec {
	allowed := make([]string, 0, len(api.AllTaskSorts()))
	for _, s := range api.AllTaskSorts() {
		allowed = append(allowed, string(s))
	}
	return enumField(
		"task_sort", catGeneral, "任务列表默认排序",
		func(s *store.Settings) string { return string(s.TaskSort) },
		func(s *store.Settings, v string) { s.TaskSort = store.TaskSort(v) },
		allowed,
	)
}

func btSeedRatioField() fieldSpec {
	return fieldSpec{
		Key: "bt_seed_ratio", Kind: kindFloat, Category: catBT, FromSettings: true,
		Desc: "做种分享率上限；上传量达到下载量的该倍数后停止做种，0 表示下载完成后不做种",
		Get:  func(e *env) (any, error) { return e.cur.BTSeedRatio, nil },
		Set: func(e *env, raw string) error {
			v, err := parseFloatValue(raw)
			if err != nil {
				return fmt.Errorf("bt_seed_ratio: %w", err)
			}
			if v < 0 {
				return fmt.Errorf("bt_seed_ratio: 必须 >= 0，收到 %v", v)
			}
			e.cur.BTSeedRatio = v
			return nil
		},
	}
}

func bandwidthScheduleField() fieldSpec {
	return fieldSpec{
		Key: "bandwidth_schedule", Kind: kindString, Category: catLimit, FromSettings: true,
		Desc: "时段限速表 JSON，如 [{\"start_hour\":22,\"end_hour\":8,\"limit_kib\":512}]；留空表示不启用",
		Get:  func(e *env) (any, error) { return e.cur.BandwidthSchedule, nil },
		Set: func(e *env, raw string) error {
			v := strings.TrimSpace(raw)
			if v == "" {
				e.cur.BandwidthSchedule = ""
				return nil
			}
			if _, err := adaptive.ParseBandwidthSchedule(v); err != nil {
				return fmt.Errorf("bandwidth_schedule: %w", err)
			}
			e.cur.BandwidthSchedule = v
			return nil
		},
	}
}

type oauthConfigLite struct {
	Issuer                string `json:"issuer"`
	ClientID              string `json:"client_id"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
}

func validateOAuthConfigJSON(raw string) error {
	var cfg oauthConfigLite
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return fmt.Errorf("不是合法的 OAuth JSON: %w", err)
	}
	if strings.TrimSpace(cfg.ClientID) == "" {
		return errors.New("缺少 client_id")
	}
	if strings.TrimSpace(cfg.Issuer) == "" &&
		(strings.TrimSpace(cfg.AuthorizationEndpoint) == "" ||
			strings.TrimSpace(cfg.TokenEndpoint) == "" ||
			strings.TrimSpace(cfg.UserinfoEndpoint) == "") {
		return errors.New("需要提供 issuer，或同时提供 authorization_endpoint / token_endpoint / userinfo_endpoint")
	}
	return nil
}

func remoteOAuthConfigField() fieldSpec {
	return fieldSpec{
		Key: "remote_oauth_config", Kind: kindString, Category: catRemote, FromSettings: true, Sensitive: true,
		Desc: "远程服务 OAuth 配置 JSON（client_id、issuer 或三个端点等；client_secret 落库前加密，查看时默认打码）",
		Get:  func(e *env) (any, error) { return e.cur.RemoteOAuthConfig, nil },
		Set: func(e *env, raw string) error {
			v := strings.TrimSpace(raw)
			if v == "" {
				e.cur.RemoteOAuthConfig = ""
				return nil
			}
			if !json.Valid([]byte(v)) {
				return errors.New("remote_oauth_config: 不是合法 JSON")
			}
			if err := validateOAuthConfigJSON(v); err != nil {
				return fmt.Errorf("remote_oauth_config: %w", err)
			}
			e.cur.RemoteOAuthConfig = v
			return nil
		},
	}
}

func remoteUsernameField() fieldSpec {
	return fieldSpec{
		Key: "remote_username", Kind: kindString, Category: catRemoteUser,
		Desc: "远程服务内置用户名（存于 auth.sqlite；首次配置需与 remote_password 一起设置）",
		Get: func(e *env) (any, error) {
			u, err := e.builtinUser(false)
			if err != nil || u == nil {
				return "", err
			}
			return u.Username, nil
		},
		Set: func(e *env, raw string) error {
			name := strings.TrimSpace(raw)
			if name == "" {
				return errors.New("remote_username: 用户名不能为空")
			}
			e.remoteUsername = &name
			return nil
		},
	}
}

func remotePasswordField() fieldSpec {
	return fieldSpec{
		Key: "remote_password", Kind: kindString, Category: catRemoteUser, Sensitive: true,
		Desc: "远程服务内置用户密码（只写；修改时会撤销该用户的全部旧会话；读取显示 *** 或空串）",
		Get: func(e *env) (any, error) {
			u, err := e.builtinUser(false)
			if err != nil || u == nil || u.PasswordHash == "" {
				return "", err
			}
			return "***", nil
		},
		Set: func(e *env, raw string) error {
			if raw == "" {
				return errors.New("remote_password: 密码不能为空")
			}
			pw := raw
			e.remotePassword = &pw
			return nil
		},
	}
}

func remoteUserDisabledField() fieldSpec {
	return fieldSpec{
		Key: "remote_user_disabled", Kind: kindBool, Category: catRemoteUser,
		Desc: "是否禁用远程服务内置用户（禁用时撤销其全部会话）",
		Get: func(e *env) (any, error) {
			u, err := e.builtinUser(false)
			if err != nil || u == nil {
				return false, err
			}
			return u.Disabled, nil
		},
		Set: func(e *env, raw string) error {
			v, err := parseBoolValue(raw)
			if err != nil {
				return fmt.Errorf("remote_user_disabled: %w", err)
			}
			e.remoteDisabled = &v
			return nil
		},
	}
}

func buildFields() []fieldSpec {
	return []fieldSpec{
		// ---- 通用 ----
		languageField(),
		enumField("rpc_transport", catGeneral, "托盘与 UI 子进程的连接协议（下次打开界面生效）",
			func(s *store.Settings) string { return s.RpcTransport },
			func(s *store.Settings, v string) { s.RpcTransport = v },
			[]string{"grpc", "http"}),
		boolField("auto_start", catGeneral, "系统登录后自动启动托盘主进程", func(s *store.Settings) *bool { return &s.AutoStart }),
		boolField("start_minimized", catGeneral, "启动时只保留托盘与后台任务，不拉起主窗口", func(s *store.Settings) *bool { return &s.StartMinimized }),
		boolField("light_mode", catGeneral, "关闭主窗口时退出 UI 子进程并释放内存", func(s *store.Settings) *bool { return &s.LightMode }),
		boolField("resume_on_startup", catGeneral, "启动时自动恢复上次未完成的下载", func(s *store.Settings) *bool { return &s.ResumeOnStartup }),
		boolField("confirm_before_exit", catGeneral, "仍有活动任务时退出前弹确认", func(s *store.Settings) *bool { return &s.ConfirmBeforeExit }),
		boolField("desktop_notifications", catGeneral, "任务完成/失败时发送系统桌面通知", func(s *store.Settings) *bool { return &s.DesktopNotifications }),
		boolField("clipboard_watch", catGeneral, "监视剪贴板中的下载链接并打开新建任务窗口", func(s *store.Settings) *bool { return &s.ClipboardWatch }),
		postDownloadActionField(),
		stringField("post_download_script", catGeneral, "run_script 动作使用的脚本路径", func(s *store.Settings) *string { return &s.PostDownloadScript }, true),
		logLevelField(),
		taskSortField(),

		// ---- 下载 ----
		defaultSaveDirField(),
		intField("default_threads", catDownload, "单任务最大并发连接数", func(s *store.Settings) *int { return &s.DefaultThreads }, 1, cliMaxThreads),
		minChunkSizeField(),
		intField("max_concurrent", catDownload, "同时下载任务数上限", func(s *store.Settings) *int { return &s.MaxConcurrent }, 1, cliMaxConcurrent),
		intField("max_retries", catDownload, "单分片/单流连续失败重试预算（含首次尝试）", func(s *store.Settings) *int { return &s.MaxRetries }, 1, store.MaxMaxRetries),
		intField("stall_timeout_sec", catDownload, "连接连续无新字节的停滞超时（秒）", func(s *store.Settings) *int { return &s.StallTimeoutSec }, store.MinStallTimeoutSec, store.MaxStallTimeoutSec),
		boolField("ftp_passive", catDownload, "FTP 被动模式；关闭后使用主动模式", func(s *store.Settings) *bool { return &s.FTPPassive }),
		boolField("prealloc", catDownload, "下载前预分配 .part 文件", func(s *store.Settings) *bool { return &s.Prealloc }),

		// ---- 限速 ----
		boolField("limit_enabled", catLimit, "启用全局限速（开关只决定是否应用已配置的上下行限速数值）", func(s *store.Settings) *bool { return &s.LimitEnabled }),
		intField("download_limit_kib", catLimit, "全局下行限速（KiB/s，0 表示不限速）", func(s *store.Settings) *int { return &s.DownloadLimitKiB }, 0, cliMaxDownloadKiB),
		intField("upload_limit_kib", catLimit, "全局上行限速（KiB/s，0 表示不限速）", func(s *store.Settings) *int { return &s.UploadLimitKiB }, 0, cliMaxDownloadKiB),
		boolField("bandwidth_broker", catLimit, "启用自适应带宽预算分配（权重与时段表）", func(s *store.Settings) *bool { return &s.BandwidthBroker }),
		intField("bandwidth_bt_download_weight", catLimit, "BT 下载在全局下行预算中的权重（普通 HTTP 任务权重为 1）", func(s *store.Settings) *int { return &s.BandwidthBTDownloadWeight }, 1, cliMaxBandwidthWeight),
		intField("bandwidth_bt_upload_weight", catLimit, "BT 上传权重（旧版兼容字段，已不再参与分配）", func(s *store.Settings) *int { return &s.BandwidthBTUploadWeight }, 1, cliMaxBandwidthWeight),
		bandwidthScheduleField(),
		intField("bt_download_limit_kib", catLimit, "BT 下载限速（KiB/s）"+cliLegacyLimitDescExtra, func(s *store.Settings) *int { return &s.BTDownloadLimitKiB }, 0, cliMaxDownloadKiB),
		intField("bt_upload_limit_kib", catLimit, "BT 上传限速（KiB/s）"+cliLegacyLimitDescExtra, func(s *store.Settings) *int { return &s.BTUploadLimitKiB }, 0, cliMaxDownloadKiB),

		// ---- 网络 ----
		stringField("user_agent", catNetwork, "默认请求 User-Agent（单个任务可在新建/编辑窗口覆盖）", func(s *store.Settings) *string { return &s.UserAgent }, false),
		stringField("cookies", catNetwork, "默认 Cookie 请求头", func(s *store.Settings) *string { return &s.Cookies }, false),
		proxyModeField(),
		stringField("proxy_url", catNetwork, "手动模式代理地址", func(s *store.Settings) *string { return &s.ProxyURL }, true),
		stringField("proxy_bypass", catNetwork, "手动模式绕过列表", func(s *store.Settings) *string { return &s.ProxyBypass }, true),
		stringField("proxy_auto_config_url", catNetwork, "系统模式 PAC/WPAD 地址；留空使用系统配置，wpad 自动发现", func(s *store.Settings) *string { return &s.ProxyAutoConfigURL }, true),

		// ---- BitTorrent ----
		intField("bt_port", catBT, "BT 监听端口（0 表示由系统随机分配）", func(s *store.Settings) *int { return &s.BTPort }, 0, 65535),
		intField("bt_max_concurrent", catBT, "BT 任务专用同时下载上限", func(s *store.Settings) *int { return &s.BTMaxConcurrent }, 1, cliMaxConcurrent),
		intField("bt_max_seeding", catBT, "自动做种可占用的上传名额上限", func(s *store.Settings) *int { return &s.BTMaxSeeding }, 1, cliMaxBTSeeding),
		intField("bt_max_uploading", catBT, "同时上传的做种任务数上限（含手动恢复做种）", func(s *store.Settings) *int { return &s.BTMaxUploading }, 1, store.MaxBTMaxUploading),
		intField("bt_seed_rotate_min", catBT, "做种上传名额轮换间隔（分钟，0 表示关闭轮换）", func(s *store.Settings) *int { return &s.BTSeedRotateMin }, 0, store.MaxBTSeedRotateMin),
		intField("bt_seed_min_dwell_min", catBT, "做种最短驻留时间（分钟，0 表示不保护）", func(s *store.Settings) *int { return &s.BTSeedMinDwellMin }, 0, store.MaxBTSeedMinDwellMin),
		intField("bt_max_peers", catBT, "单种子最大已连接 peer 数", func(s *store.Settings) *int { return &s.BTMaxPeers }, 1, cliMaxBTPeers),
		intField("bt_max_unverified_mib", catBT, "跨所有种子共享的未校验数据上限（MiB）", func(s *store.Settings) *int { return &s.BTMaxUnverifiedMiB }, store.MinBTMaxUnverifiedMiB, cliMaxBTMaxUnverified),
		intField("bt_max_peer_req_kib", catBT, "每连接请求缓冲上限（KiB）", func(s *store.Settings) *int { return &s.BTMaxPeerReqKiB }, store.MinBTMaxPeerReqKiB, cliMaxBTMaxPeerReqKiB),
		intField("bt_peers_high_water", catBT, "每种子候选 peer 地址上限", func(s *store.Settings) *int { return &s.BTPeersHighWater }, store.MinBTPeersHighWater, cliMaxBTPeersHighWater),
		boolField("bt_dht", catBT, "启用 DHT", func(s *store.Settings) *bool { return &s.BTDHT }),
		boolField("bt_pex", catBT, "启用节点交换（PEX）", func(s *store.Settings) *bool { return &s.BTPEX }),
		enumField("bt_encryption", catBT, "BT 协议混淆/加密策略",
			func(s *store.Settings) string { return s.BTEncryption },
			func(s *store.Settings, v string) { s.BTEncryption = v },
			[]string{store.DefaultBTEncryption, store.BTEncryptionRequired, store.BTEncryptionDisabled}),
		enumField("bt_ipv6_mode", catBT, "BT IP 协议模式",
			func(s *store.Settings) string { return s.BTIPv6Mode },
			func(s *store.Settings, v string) { s.BTIPv6Mode = v },
			[]string{store.DefaultBTIPv6Mode, store.BTIPv4Only, store.BTIPv6Only}),
		boolField("bt_http_tracker", catBT, "启用 HTTP(S) tracker 公告", func(s *store.Settings) *bool { return &s.BTHTTPTracker }),
		boolField("bt_udp_tracker", catBT, "启用 UDP tracker 公告", func(s *store.Settings) *bool { return &s.BTUDPTracker }),
		boolField("bt_local_discovery", catBT, "启用本地服务发现（LSD）", func(s *store.Settings) *bool { return &s.BTLocalDiscovery }),
		boolField("bt_utp", catBT, "使用 uTP 作为 peer 传输", func(s *store.Settings) *bool { return &s.BTUTP }),
		boolField("bt_upnp", catBT, "通过 UPnP/NAT-PMP 在网关开放入站端口", func(s *store.Settings) *bool { return &s.BTUPnP }),
		btSeedRatioField(),
		intField("bt_seed_time_limit_min", catBT, "单个任务自下载完成起最长做种时长（分钟，0 表示不限制）", func(s *store.Settings) *int { return &s.BTSeedTimeLimitMin }, 0, cliMaxBTSeedTimeLimit),
		stringField("bt_trackers", catBT, "附加 tracker 列表（每行一个）", func(s *store.Settings) *string { return &s.BTTrackers }, false),

		// ---- 自适应 ----
		boolField("adaptive_enabled", catAdaptive, "自适应下载策略总开关", func(s *store.Settings) *bool { return &s.AdaptiveEnabled }),
		boolField("adaptive_concurrency", catAdaptive, "启用 AIMD 自适应并发", func(s *store.Settings) *bool { return &s.AdaptiveConcurrency }),
		intField("adaptive_min_concurrency", catAdaptive, "AIMD 最小并发", func(s *store.Settings) *int { return &s.AdaptiveMinConcurrency }, 1, cliMaxAdaptiveConc),
		intField("adaptive_max_concurrency", catAdaptive, "AIMD 最大并发", func(s *store.Settings) *int { return &s.AdaptiveMaxConcurrency }, 1, cliMaxAdaptiveConc),
		boolField("adaptive_retry", catAdaptive, "启用按错误类型重试与按 host 熔断", func(s *store.Settings) *bool { return &s.AdaptiveRetry }),
		boolField("multi_source", catAdaptive, "允许镜像源参与下载", func(s *store.Settings) *bool { return &s.MultiSource }),

		// ---- 远程服务 ----
		boolField("remote_enabled", catRemote, "启用远程 HTTP 服务", func(s *store.Settings) *bool { return &s.RemoteEnabled }),
		enumField("remote_mode", catRemote, "远程服务模式",
			func(s *store.Settings) string { return s.RemoteMode },
			func(s *store.Settings, v string) { s.RemoteMode = v },
			api.AllRemoteModes()),
		stringField("remote_host", catRemote, "远程服务监听地址（默认 127.0.0.1）", func(s *store.Settings) *string { return &s.RemoteHost }, true),
		intField("remote_port", catRemote, "远程服务监听端口", func(s *store.Settings) *int { return &s.RemotePort }, 1, 65535),
		stringField("remote_static_dir", catRemote, "静态资源目录覆盖（留空托管内嵌资源；须为绝对路径）", func(s *store.Settings) *string { return &s.RemoteStaticDir }, true),
		stringField("remote_tls_cert", catRemote, "TLS 证书 PEM 路径（与私钥需同时设置或同时留空）", func(s *store.Settings) *string { return &s.RemoteTLSCert }, true),
		stringField("remote_tls_key", catRemote, "TLS 私钥 PEM 路径（与证书需同时设置或同时留空）", func(s *store.Settings) *string { return &s.RemoteTLSKey }, true),
		remoteOAuthConfigField(),

		// ---- 远程服务内置用户（auth.sqlite） ----
		remoteUsernameField(),
		remotePasswordField(),
		remoteUserDisabledField(),
	}
}

var (
	allFields     = buildFields()
	fieldByKey    = buildFieldIndex(allFields)
	settingsField []fieldSpec
)

func buildFieldIndex(specs []fieldSpec) map[string]*fieldSpec {
	idx := make(map[string]*fieldSpec, len(specs))
	for i := range specs {
		idx[normalizeKey(specs[i].Key)] = &specs[i]
		if specs[i].FromSettings {
			settingsField = append(settingsField, specs[i])
		}
	}
	return idx
}

func normalizeKey(k string) string {
	k = strings.TrimSpace(k)
	k = strings.ToLower(k)
	k = strings.ReplaceAll(k, "-", "_")
	return k
}

func lookupField(key string) (*fieldSpec, bool) {
	spec, ok := fieldByKey[normalizeKey(key)]
	return spec, ok
}

func settingsFieldByName(key string) (*fieldSpec, bool) {
	spec, ok := lookupField(key)
	if !ok || !spec.FromSettings {
		return nil, false
	}
	return spec, true
}

// maskOAuthConfig 把 remote_oauth_config JSON 里的 client_secret 替换为 ***，
// 避免 config list/get 把明文密钥打到终端或日志里。
func maskOAuthConfig(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return raw
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return raw
	}
	rawSecret, ok := obj["client_secret"]
	if !ok {
		return raw
	}
	var secret string
	if err := json.Unmarshal(rawSecret, &secret); err != nil || secret == "" {
		return raw
	}
	masked, err := json.Marshal("***")
	if err != nil {
		return raw
	}
	obj["client_secret"] = masked
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return string(out)
}

// validateCrossFields 校验只在本批次改动的字段之间才成立的约束，
// 避免旧库里已经存在的历史值阻塞与之无关的修改。
func validateCrossFields(s *store.Settings, touched map[string]bool) error {
	if touched["adaptive_min_concurrency"] || touched["adaptive_max_concurrency"] {
		if s.AdaptiveMinConcurrency > s.AdaptiveMaxConcurrency {
			return fmt.Errorf("adaptive_min_concurrency (%d) 不能大于 adaptive_max_concurrency (%d)",
				s.AdaptiveMinConcurrency, s.AdaptiveMaxConcurrency)
		}
	}
	if touched["remote_tls_cert"] || touched["remote_tls_key"] {
		hasCert := strings.TrimSpace(s.RemoteTLSCert) != ""
		hasKey := strings.TrimSpace(s.RemoteTLSKey) != ""
		if hasCert != hasKey {
			return errors.New("remote_tls_cert 与 remote_tls_key 必须同时设置或同时留空")
		}
	}
	return nil
}

func (e *env) validateRemoteChanges() error {
	if e.remoteUsername == nil && e.remotePassword == nil && e.remoteDisabled == nil {
		return nil
	}
	u, err := e.builtinUser(false)
	if err != nil {
		return err
	}
	if e.remoteUsername != nil && strings.TrimSpace(*e.remoteUsername) == "" {
		return errors.New("remote_username: 用户名不能为空")
	}
	if e.remotePassword != nil && *e.remotePassword == "" {
		return errors.New("remote_password: 密码不能为空")
	}
	if u == nil && (e.remoteUsername == nil || e.remotePassword == nil) {
		return errors.New("内置用户尚未配置：首次设置需同时提供 remote_username 和 remote_password")
	}
	return nil
}

func (e *env) applyRemoteChanges() error {
	if e.remoteUsername == nil && e.remotePassword == nil && e.remoteDisabled == nil {
		return nil
	}
	if e.liveCli != nil {
		cur, err := e.liveCli.RemoteBuiltinGet()
		if err != nil {
			return err
		}
		cfg := api.RemoteBuiltinConfig{
			Username: cur.Username,
			Disabled: cur.Disabled,
		}
		if e.remoteUsername != nil {
			cfg.Username = *e.remoteUsername
		}
		if e.remotePassword != nil {
			cfg.Password = *e.remotePassword
		}
		if e.remoteDisabled != nil {
			cfg.Disabled = *e.remoteDisabled
		}
		if err := e.liveCli.RemoteBuiltinConfigure(cfg); err != nil {
			return err
		}
		e.remoteUsername, e.remotePassword, e.remoteDisabled = nil, nil, nil
		return nil
	}
	db, err := e.authDB(true)
	if err != nil {
		return err
	}
	u, err := db.GetBuiltinUser()
	if err != nil {
		return err
	}
	switch {
	case u == nil:
		u, err = db.ConfigureBuiltinUser(*e.remoteUsername, *e.remotePassword)
	case e.remoteUsername != nil && e.remotePassword != nil:
		u, err = db.ConfigureBuiltinUser(*e.remoteUsername, *e.remotePassword)
	case e.remoteUsername != nil:
		err = db.SetBuiltinUsername(*e.remoteUsername)
	case e.remotePassword != nil:
		err = db.SetPassword(u.ID, *e.remotePassword)
	}
	if err != nil {
		return err
	}
	if e.remoteDisabled != nil {
		if err := db.SetDisabled(u.ID, *e.remoteDisabled); err != nil {
			return err
		}
	}
	e.remoteUsername, e.remotePassword, e.remoteDisabled = nil, nil, nil
	return nil
}
