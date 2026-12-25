// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package configcli

import (
	"os"
	"strings"
	"sync/atomic"

	"github.com/egoist/mygo/i18n"

	"lgo_download_manager/locales"
)

// TUI 进程没有运行 mygo.App，因此用官方的 i18n.SetLocaleFunc 把当前语言
// 注入 locales.* 生成函数，语义与 mygo UI 保持一致。
var tuiLocaleValue atomic.Value

func tuiT(key string) string {
	return locales.Catalog.Format(i18n.Locale(), key, nil)
}

func tuiTF(key string, args map[string]any) string {
	return locales.Catalog.Format(i18n.Locale(), key, args)
}

func tuiResolveLocale(configured string) string {
	langs := locales.Catalog.Languages()
	if strings.TrimSpace(configured) != "" {
		if matched := i18n.Match([]string{configured}, langs); matched != "" {
			return matched
		}
	}
	if preferred := tuiPreferredLocales(); len(preferred) > 0 {
		if matched := i18n.Match(preferred, langs); matched != "" {
			return matched
		}
	}
	if src := locales.Catalog.Source(); src != "" {
		return src
	}
	return ""
}

func tuiPreferredLocales() []string {
	var out []string
	for _, name := range []string{"MYGO_LOCALE", "LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG"} {
		raw := strings.TrimSpace(os.Getenv(name))
		if raw == "" {
			continue
		}
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
			return r == ':' || r == ';'
		}) {
			tag := strings.TrimSpace(part)
			if i := strings.IndexAny(tag, ".@"); i >= 0 {
				tag = tag[:i]
			}
			tag = strings.ReplaceAll(tag, "_", "-")
			if tag == "" || strings.EqualFold(tag, "C") || strings.EqualFold(tag, "POSIX") {
				continue
			}
			if normalized := i18n.Normalize(tag); normalized != "" {
				out = append(out, normalized)
			}
		}
	}
	return out
}

func tuiInstallLocale(tag string) {
	tuiLocaleValue.Store(tag)
	i18n.SetLocaleFunc(func() string {
		if v := tuiLocaleValue.Load(); v != nil {
			return v.(string)
		}
		return ""
	})
}

// ---------------------------------------------------------------- 配置项文案
// 优先复用 mygo UI 的设置页 key；只有 TUI 独有的少量文案才使用 locales 新 key。

var tuiFieldLabelFuncs = map[string]func() string{
	"language":                     locales.SettingsLabelLanguage,
	"rpc_transport":                locales.SettingsLabelRpcTransport,
	"auto_start":                   locales.SettingsLabelAutoStart,
	"start_minimized":              locales.SettingsLabelStartMinimized,
	"light_mode":                   locales.SettingsLabelLightMode,
	"resume_on_startup":            locales.SettingsLabelResumeOnStartup,
	"confirm_before_exit":          locales.SettingsLabelConfirmBeforeExit,
	"desktop_notifications":        locales.SettingsLabelDesktopNotifications,
	"clipboard_watch":              locales.SettingsLabelClipboardWatch,
	"post_download_action":         locales.SettingsLabelPostDownloadAction,
	"post_download_script":         locales.SettingsLabelPostDownloadScript,
	"log_level":                    locales.SettingsLogLevelLabel,
	"task_sort":                    locales.SettingsLabelSort,
	"default_save_dir":             locales.SettingsLabelSaveDir,
	"default_threads":              locales.SettingsLabelThreads,
	"min_chunk_size":               locales.SettingsLabelMinChunk,
	"max_concurrent":               locales.SettingsLabelMaxConcurrent,
	"max_retries":                  locales.SettingsLabelMaxRetries,
	"stall_timeout_sec":            locales.SettingsLabelStallTimeout,
	"ftp_passive":                  locales.SettingsLabelFtp,
	"prealloc":                     locales.SettingsLabelPrealloc,
	"limit_enabled":                func() string { return tuiT("tuiSettingsLabelLimitEnabled") },
	"download_limit_kib":           locales.SettingsLabelDownloadLimit,
	"upload_limit_kib":             locales.SettingsLabelUploadLimit,
	"bandwidth_broker":             locales.SettingsLabelBandwidthBroker,
	"bandwidth_bt_download_weight": locales.SettingsLabelBandwidthBTDownloadWeight,
	"bandwidth_bt_upload_weight":   locales.SettingsLabelBandwidthBTUploadWeight,
	"bandwidth_schedule":           locales.SettingsLabelBandwidthSchedule,
	"bt_download_limit_kib":        locales.SettingsLabelBtDownloadLimit,
	"bt_upload_limit_kib":          locales.SettingsLabelBtUploadLimit,
	"user_agent":                   locales.SettingsLabelUa,
	"cookies":                      locales.SettingsLabelCookies,
	"proxy_mode":                   locales.SettingsLabelProxyMode,
	"proxy_url":                    locales.SettingsLabelProxyURL,
	"proxy_bypass":                 locales.SettingsLabelProxyBypass,
	"proxy_auto_config_url":        locales.SettingsLabelProxyPAC,
	"bt_port":                      locales.SettingsLabelBtPort,
	"bt_max_concurrent":            locales.SettingsLabelBtMaxConcurrent,
	"bt_max_seeding":               locales.SettingsLabelBtMaxSeeding,
	"bt_max_uploading":             locales.SettingsLabelBtMaxUploading,
	"bt_seed_rotate_min":           locales.SettingsLabelBtSeedRotate,
	"bt_seed_min_dwell_min":        locales.SettingsLabelBtSeedMinDwell,
	"bt_max_peers":                 locales.SettingsLabelBtPeers,
	"bt_max_unverified_mib":        locales.SettingsLabelBtMaxUnverified,
	"bt_max_peer_req_kib":          locales.SettingsLabelBtMaxPeerReq,
	"bt_peers_high_water":          locales.SettingsLabelBtPeersHighWater,
	"bt_dht":                       locales.SettingsLabelBtDHT,
	"bt_pex":                       locales.SettingsLabelBtPEX,
	"bt_encryption":                locales.SettingsLabelBtEncryption,
	"bt_ipv6_mode":                 locales.SettingsLabelBtIPv6Mode,
	"bt_http_tracker":              locales.SettingsLabelBtHTTPTracker,
	"bt_udp_tracker":               locales.SettingsLabelBtUDPTracker,
	"bt_local_discovery":           locales.SettingsLabelBtLSD,
	"bt_utp":                       locales.SettingsLabelBtUTP,
	"bt_upnp":                      locales.SettingsLabelBtUPnP,
	"bt_seed_ratio":                locales.SettingsLabelBtSeeding,
	"bt_seed_time_limit_min":       locales.SettingsLabelBtSeedTimeLimit,
	"bt_trackers":                  locales.SettingsLabelBtTrackers,
	"adaptive_enabled":             locales.SettingsLabelAdaptiveEnabled,
	"adaptive_concurrency":         locales.SettingsLabelAdaptiveConcurrency,
	"adaptive_min_concurrency":     locales.SettingsLabelAdaptiveMinConcurrency,
	"adaptive_max_concurrency":     locales.SettingsLabelAdaptiveMaxConcurrency,
	"adaptive_retry":               locales.SettingsLabelAdaptiveRetry,
	"multi_source":                 locales.SettingsLabelMultiSource,
	"remote_enabled":               locales.SettingsRemoteEnableLabel,
	"remote_mode":                  locales.SettingsRemoteModeLabel,
	"remote_host":                  locales.SettingsRemoteHostLabel,
	"remote_port":                  locales.SettingsRemotePortLabel,
	"remote_static_dir":            locales.SettingsRemoteStaticDirLabel,
	"remote_tls_cert":              locales.SettingsRemoteTLSCertLabel,
	"remote_tls_key":               locales.SettingsRemoteTLSKeyLabel,
	"remote_oauth_config":          locales.SettingsRemoteOAuthConfigLabel,
	"remote_username":              locales.SettingsRemoteUsernameLabel,
	"remote_password":              locales.SettingsRemotePasswordLabel,
	"remote_user_disabled":         func() string { return tuiT("tuiSettingsLabelRemoteUserDisabled") },
}

var tuiFieldDescFuncs = map[string]func() string{
	"language":                 func() string { return tuiT("tuiDescLanguage") },
	"rpc_transport":            func() string { return tuiT("tuiDescRpcTransport") },
	"auto_start":               locales.SettingsAutoStartDesc,
	"start_minimized":          func() string { return tuiT("tuiDescStartMinimized") },
	"light_mode":               locales.SettingsLightModeDesc,
	"resume_on_startup":        func() string { return tuiT("tuiDescResumeOnStartup") },
	"confirm_before_exit":      func() string { return tuiT("tuiDescConfirmBeforeExit") },
	"desktop_notifications":    func() string { return tuiT("tuiDescDesktopNotifications") },
	"clipboard_watch":          locales.SettingsClipboardWatchDesc,
	"post_download_action":     func() string { return tuiT("tuiDescPostDownloadAction") },
	"post_download_script":     locales.SettingsPostDownloadScriptPlaceholder,
	"log_level":                func() string { return tuiT("tuiDescLogLevel") },
	"task_sort":                func() string { return tuiT("tuiDescTaskSort") },
	"default_save_dir":         func() string { return tuiT("tuiDescDefaultSaveDir") },
	"default_threads":          func() string { return tuiT("tuiDescDefaultThreads") },
	"min_chunk_size":           func() string { return tuiT("tuiDescMinChunkSize") },
	"max_concurrent":           func() string { return tuiT("tuiDescMaxConcurrent") },
	"max_retries":              locales.SettingsMaxRetriesDesc,
	"stall_timeout_sec":        locales.SettingsStallTimeoutDesc,
	"ftp_passive":              func() string { return tuiT("tuiDescFtpPassive") },
	"prealloc":                 locales.SettingsPreallocDesc,
	"limit_enabled":            func() string { return tuiT("tuiDescLimitEnabled") },
	"download_limit_kib":       func() string { return tuiT("tuiDescGlobalLimit") },
	"upload_limit_kib":         func() string { return tuiT("tuiDescGlobalLimit") },
	"bandwidth_broker":         func() string { return tuiT("tuiDescBandwidthBroker") },
	"bandwidth_schedule":       locales.SettingsBandwidthScheduleHint,
	"bt_download_limit_kib":    func() string { return tuiT("tuiDescGlobalLimit") },
	"bt_upload_limit_kib":      func() string { return tuiT("tuiDescGlobalLimit") },
	"user_agent":               func() string { return tuiT("tuiDescUserAgent") },
	"cookies":                  func() string { return tuiT("tuiDescCookies") },
	"proxy_mode":               func() string { return tuiT("tuiDescProxyMode") },
	"proxy_url":                locales.SettingsProxyURLPlaceholder,
	"proxy_bypass":             locales.SettingsProxyBypassPlaceholder,
	"proxy_auto_config_url":    locales.SettingsProxyPACPlaceholder,
	"bt_port":                  locales.SettingsBtPortPlaceholder,
	"bt_max_concurrent":        func() string { return tuiT("tuiDescBtConcurrent") },
	"bt_max_seeding":           func() string { return tuiT("tuiDescBtSeeding") },
	"bt_max_uploading":         func() string { return tuiT("tuiDescBtUploading") },
	"bt_seed_rotate_min":       locales.SettingsBtSeedRotatePlaceholder,
	"bt_seed_min_dwell_min":    locales.SettingsBtSeedMinDwellPlaceholder,
	"bt_max_peers":             locales.SettingsBtPeersPlaceholder,
	"bt_max_unverified_mib":    locales.SettingsBtMaxUnverifiedPlaceholder,
	"bt_max_peer_req_kib":      locales.SettingsBtMaxPeerReqPlaceholder,
	"bt_peers_high_water":      locales.SettingsBtPeersHighWaterPlaceholder,
	"bt_dht":                   locales.SettingsBtDHTDesc,
	"bt_pex":                   locales.SettingsBtPEXDesc,
	"bt_encryption":            func() string { return tuiT("tuiDescBtEncryption") },
	"bt_ipv6_mode":             func() string { return tuiT("tuiDescBtIPv6") },
	"bt_http_tracker":          func() string { return tuiT("tuiDescBtHTTPTracker") },
	"bt_udp_tracker":           func() string { return tuiT("tuiDescBtUDPTracker") },
	"bt_utp":                   func() string { return tuiT("tuiDescBtUTP") },
	"bt_upnp":                  func() string { return tuiT("tuiDescBtUPnP") },
	"bt_seed_ratio":            func() string { return tuiT("tuiDescBtSeedRatio") },
	"bt_seed_time_limit_min":   func() string { return tuiT("tuiDescBtSeedTimeLimit") },
	"bt_trackers":              locales.SettingsBtTrackersPlaceholder,
	"adaptive_min_concurrency": locales.SettingsAdaptiveMinPlaceholder,
	"adaptive_max_concurrency": locales.SettingsAdaptiveMaxPlaceholder,
	"remote_enabled":           locales.SettingsRemoteHint,
	"remote_static_dir":        locales.SettingsRemoteStaticDirHint,
	"remote_tls_cert":          locales.SettingsRemoteTLSHint,
	"remote_tls_key":           locales.SettingsRemoteTLSHint,
	"remote_oauth_config":      locales.SettingsRemoteOAuthIssuerHint,
	"remote_username":          locales.SettingsRemoteUserGroup,
	"remote_password":          locales.SettingsRemotePasswordLabel,
	"remote_user_disabled":     func() string { return tuiT("tuiDescRemoteUserDisabled") },
}

func tuiFieldLabel(key string) string {
	if fn := tuiFieldLabelFuncs[key]; fn != nil {
		return fn()
	}
	return key
}

func tuiFieldDesc(key string) string {
	if fn := tuiFieldDescFuncs[key]; fn != nil {
		return fn()
	}
	if label := tuiFieldLabel(key); label != key {
		return label
	}
	return ""
}

func tuiCategoryLabel(name string) string {
	switch name {
	case tuiAllCategory:
		return locales.MainFilterAll()
	case catGeneral:
		return locales.SettingsTabGeneral()
	case catDownload:
		return locales.SettingsTabDownload()
	case catLimit:
		return locales.SettingsTabLimit()
	case catNetwork:
		return locales.SettingsTabNetwork()
	case catBT:
		return locales.SettingsTabBittorrent()
	case catAdaptive:
		return locales.SettingsTabAdaptive()
	case catRemote:
		return locales.SettingsTabRemote()
	case catRemoteUser:
		return tuiT("tuiCategoryRemoteUser")
	}
	return name
}

func tuiBoolLabel(v bool) string {
	if v {
		return tuiT("tuiBoolYes")
	}
	return tuiT("tuiBoolNo")
}

func tuiEnumDisplay(key, choice string) string {
	if choice == "" {
		switch key {
		case "language":
			return locales.WebThemeAuto()
		case "post_download_action":
			return locales.SettingsPostDownloadActionNone()
		}
		return tuiT("tuiChoiceEmpty")
	}
	switch key {
	case "language":
		if autonym := i18n.Autonym(choice); autonym != "" {
			return autonym
		}
	case "rpc_transport":
		switch choice {
		case "grpc":
			return locales.SettingsRpcGrpc()
		case "http":
			return locales.SettingsRpcHttp()
		}
	case "log_level":
		switch choice {
		case "debug":
			return locales.SettingsLogLevelDebug()
		case "info":
			return locales.SettingsLogLevelInfo()
		case "warn":
			return locales.SettingsLogLevelWarn()
		case "error":
			return locales.SettingsLogLevelError()
		}
	case "proxy_mode":
		switch choice {
		case "system":
			return locales.SettingsProxyModeSystem()
		case "disabled":
			return locales.SettingsProxyModeDisabled()
		case "manual":
			return locales.SettingsProxyModeManual()
		}
	case "post_download_action":
		switch choice {
		case "open_file":
			return locales.SettingsPostDownloadActionOpenFile()
		case "open_folder":
			return locales.SettingsPostDownloadActionOpenFolder()
		case "run_script":
			return locales.SettingsPostDownloadActionRunScript()
		case "play_sound":
			return locales.SettingsPostDownloadActionPlaySound()
		case "exit_app":
			return locales.SettingsPostDownloadActionExit()
		case "shutdown":
			return locales.SettingsPostDownloadActionShutdown()
		case "none":
			return locales.SettingsPostDownloadActionNone()
		}
	case "bt_encryption":
		switch choice {
		case "preferred":
			return locales.SettingsBtEncryptionPreferred()
		case "required":
			return locales.SettingsBtEncryptionRequired()
		case "disabled":
			return locales.SettingsBtEncryptionDisabled()
		}
	case "bt_ipv6_mode":
		switch choice {
		case "dual":
			return locales.SettingsBtIPv6Dual()
		case "ipv4":
			return locales.SettingsBtIPv4Only()
		case "ipv6":
			return locales.SettingsBtIPv6Only()
		}
	case "remote_mode":
		switch choice {
		case "api":
			return locales.SettingsRemoteModeAPI()
		case "api_static":
			return locales.SettingsRemoteModeStatic()
		}
	case "task_sort":
		switch choice {
		case "created_desc":
			return locales.SettingsSortCreatedDesc()
		case "created_asc":
			return locales.SettingsSortCreatedAsc()
		case "name_asc":
			return locales.SettingsSortNameAsc()
		case "name_desc":
			return locales.SettingsSortNameDesc()
		case "completed_desc":
			return locales.SettingsSortCompletedDesc()
		case "completed_asc":
			return locales.SettingsSortCompletedAsc()
		}
	}
	return choice
}

func tuiPriorityLabels() []string {
	return []string{
		locales.AddTaskPriorityNormal(),
		locales.AddTaskPriorityHigh(),
		locales.AddTaskPriorityUrgent(),
	}
}
