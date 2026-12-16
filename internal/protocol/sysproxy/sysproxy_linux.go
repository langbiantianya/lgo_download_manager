// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

//go:build linux

package sysproxy

import (
	"context"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// gnomeProbeTimeout 是单次 gsettings 探测（含 Flatpak 转宿主）的上限。
// 开机自启早期会话总线可能尚未就绪，gsettings 会一直阻塞到超时；必须
// 有明确上限，且不能随查询的 key 数量线性放大（本包只调用一次
// list-recursively）。
const gnomeProbeTimeout = 2 * time.Second

// detectLinux 实现 Linux 上的系统代理探测。
//
// 数据来源优先级按当前桌面会话分派：
//   - KDE：先读 kioslaverc，再退回 GNOME manual/auto，最后 /etc/environment。
//   - GNOME：先读 gsettings，再退回 kioslaverc 与 /etc/environment。
//   - 未知桌面：读 GNOME 但忽略其默认的 'none'（不能因为装了
//     gsettings-desktop-schemas 就跳过真正保存了代理的 kioslaverc），
//     然后读 KDE，最后 /etc/environment。
//
// Flatpak 沙箱内的 dconf 默认是应用私有空库，gsettings 读宿主 GNOME
// 代理永远返回 'none'。manifest 需放行宿主 dconf（见
// org.langbiantianya.LGDM.yml）；在旧安装包或未放行时，探测会经
// flatpak-spawn --host 到宿主执行一次 gsettings 作为兜底。
func detectLinux() (Config, bool) {
	switch currentDesktopKind() {
	case desktopKDE:
		if cfg, ok := detectKDE(); ok {
			return cfg, true
		}
		if cfg, ok := detectGNOMEWith(false); ok {
			return cfg, true
		}
		return detectEtcEnvironment()
	case desktopGNOME:
		if cfg, ok := detectGNOMEWith(true); ok {
			return cfg, true
		}
		if cfg, ok := detectKDE(); ok {
			return cfg, true
		}
		return detectEtcEnvironment()
	default:
		if cfg, ok := detectGNOMEWith(false); ok {
			return cfg, true
		}
		if cfg, ok := detectKDE(); ok {
			return cfg, true
		}
		return detectEtcEnvironment()
	}
}

type desktopKind int

const (
	desktopUnknown desktopKind = iota
	desktopGNOME
	desktopKDE
)

// currentDesktopKind 识别当前桌面家族。优先看 XDG_CURRENT_DESKTOP，其次
// XDG_SESSION_DESKTOP / DESKTOP_SESSION；两者都没设置时返回未知，由
// detectLinux 的未知分支同时检查 GNOME 与 KDE。
func currentDesktopKind() desktopKind {
	raw := strings.ToLower(strings.Join([]string{
		os.Getenv("XDG_CURRENT_DESKTOP"),
		os.Getenv("XDG_SESSION_DESKTOP"),
		os.Getenv("DESKTOP_SESSION"),
	}, ":"))
	if strings.Contains(raw, "kde") || strings.Contains(raw, "plasma") {
		return desktopKDE
	}
	if strings.Contains(raw, "gnome") || strings.Contains(raw, "ubuntu") || strings.Contains(raw, "unity") {
		return desktopGNOME
	}
	return desktopUnknown
}

// --- GNOME -----------------------------------------------------------------

// detectGNOME 读取 GNOME 代理配置；mode=none 视为明确的「未启用代理」。
func detectGNOME() (Config, bool) {
	return detectGNOMEWith(true)
}

// detectGNOMEWith 读取 GNOME 代理配置。acceptNone=false 时把 mode=none
// 视为「当前桌面没有可用的 GNOME 代理配置」，用于 KDE / 未知桌面场景，
// 避免 gsettings 的默认值掩盖其它来源。
func detectGNOMEWith(acceptNone bool) (Config, bool) {
	values, ok := readGNOMESettings()
	if !ok {
		return Config{}, false
	}
	cfg, mode, ok := buildGNOMEConfig(values)
	if !ok {
		return Config{}, false
	}
	if mode == "none" && !acceptNone {
		return Config{}, false
	}
	return cfg, true
}

// gnomeValues 保存 gsettings list-recursively 输出，键为 schema+"\x00"+key。
type gnomeValues map[string]string

func (v gnomeValues) get(schema, key string) string {
	return v[schema+"\x00"+key]
}

// readGNOMESettings 调用一次 gsettings list-recursively 读取整个
// org.gnome.system.proxy 树（含 http/https/socks 子 schema）。
//
// Flatpak 下优先经 flatpak-spawn --host 读宿主设置：dconf 沙箱隔离时本地
// gsettings 会返回默认的 'none' 而不是宿主真实配置；宿主不可达时再退回
// 沙箱内（放行了 dconf 权限的安装包本地读取即可命中）。
func readGNOMESettings() (gnomeValues, bool) {
	inFlatpak := os.Getenv("FLATPAK_ID") != ""
	if inFlatpak {
		if out, ok := runFlatpakHostGsettings(); ok {
			return parseGnomeSettingsOutput(out), true
		}
	}
	bin := gsettingsBinary()
	if bin == "" {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), gnomeProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "list-recursively", "org.gnome.system.proxy")
	cmd.Env = sessionEnv()
	out, err := cmd.Output()
	if err != nil {
		// Flatpak 内本地 gsettings 也可能因沙箱总线未就绪失败，宿主读取
		// 作为最后兜底。
		if inFlatpak {
			if hostOut, ok := runFlatpakHostGsettings(); ok {
				return parseGnomeSettingsOutput(hostOut), true
			}
		}
		return nil, false
	}
	return parseGnomeSettingsOutput(string(out)), true
}

// runFlatpakHostGsettings 在 Flatpak 沙箱内经 flatpak-spawn 到宿主执行
// gsettings。没有权限或宿主不可达时返回 false，不影响本地探测。
func runFlatpakHostGsettings() (string, bool) {
	spawn := flatpakSpawnBinary()
	if spawn == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), gnomeProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, spawn, "--host", "gsettings", "list-recursively", "org.gnome.system.proxy")
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return string(out), true
}

// parseGnomeSettingsOutput 解析 `gsettings list-recursively
// org.gnome.system.proxy` 的逐行输出：每行是 "schema key value"，value
// 可以是带引号字符串、布尔、整数或数组。
func parseGnomeSettingsOutput(out string) gnomeValues {
	values := make(gnomeValues)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		schema, rest, ok := cutSpace(line)
		if !ok {
			continue
		}
		key, val, ok := cutSpace(strings.TrimSpace(rest))
		if !ok {
			continue
		}
		values[schema+"\x00"+key] = strings.TrimSpace(val)
	}
	return values
}

func cutSpace(s string) (before, after string, ok bool) {
	idx := strings.IndexByte(s, ' ')
	if idx <= 0 {
		return "", "", false
	}
	return s[:idx], s[idx+1:], true
}

// buildGNOMEConfig 把原始 gsettings 值转换成 Config，同时返回归一化后的
// mode。无法识别 mode 时 ok=false。
func buildGNOMEConfig(values gnomeValues) (cfg Config, mode string, ok bool) {
	mode = strings.ToLower(parseGVariantString(values.get("org.gnome.system.proxy", "mode")))
	switch mode {
	case "manual":
		httpProxy := gnomeProxyURL(values, "org.gnome.system.proxy.http", "http")
		httpsProxy := gnomeProxyURL(values, "org.gnome.system.proxy.https", "http")
		socksProxy := gnomeProxyURL(values, "org.gnome.system.proxy.socks", "socks5")
		bypass := parseGVariantStringArray(values.get("org.gnome.system.proxy", "ignore-hosts"))

		cfg = Config{
			HTTPProxyURL:  httpProxy,
			HTTPSProxyURL: httpsProxy,
			Bypass:        NormalizeBypass(strings.Join(bypass, ",")),
			Source:        "gnome",
		}
		switch {
		case httpProxy != "":
			cfg.ProxyURL = httpProxy
		case httpsProxy != "":
			cfg.ProxyURL = httpsProxy
		case socksProxy != "":
			cfg.ProxyURL = socksProxy
		}
		if socksProxy != "" && httpProxy == "" {
			cfg.HTTPProxyURL = socksProxy
		}
		if socksProxy != "" && httpsProxy == "" {
			cfg.HTTPSProxyURL = socksProxy
		}
		return cfg, mode, true
	case "auto":
		pacURL := parseGVariantString(values.get("org.gnome.system.proxy", "autoconfig-url"))
		return Config{Source: "gnome-pac", AutoConfigURL: pacURL, AutoDiscover: pacURL == ""}, mode, true
	case "none":
		return Config{Source: "gnome"}, mode, true
	default:
		return Config{}, mode, false
	}
}

// gnomeProxyURL 读取一个 GNOME 代理子 schema 的 host/port/认证信息。host
// 或 port 缺失/为 0 表示该协议未单独配置，返回空串。
func gnomeProxyURL(values gnomeValues, schema, scheme string) string {
	host := parseGVariantString(values.get(schema, "host"))
	port := parseGVariantString(values.get(schema, "port"))
	if host == "" || port == "" || port == "0" {
		return ""
	}
	auth := parseGVariantString(values.get(schema, "authentication-user"))
	pass := parseGVariantString(values.get(schema, "authentication-password"))
	u := &url.URL{Scheme: scheme, Host: net.JoinHostPort(host, port)}
	if auth != "" {
		u.User = url.UserPassword(auth, pass)
	}
	return u.String()
}

// parseGVariantString 解析 gsettings 输出的 GVariant 字符串/标量：带单引号
// 的字符串去引号并反转义，其余（整数、true/false）原样返回去空白值。
func parseGVariantString(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		return unescapeGVariantString(raw[1 : len(raw)-1])
	}
	return raw
}

func unescapeGVariantString(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// parseGVariantStringArray 解析 ['a', 'b'] / @as [] 形式的字符串数组。
func parseGVariantStringArray(raw string) []string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "@as ") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "@as "))
	}
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		s = s[1 : len(s)-1]
	}
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var (
		out    []string
		buf    strings.Builder
		quoted bool
		escape bool
	)
	flush := func() {
		if item := strings.TrimSpace(buf.String()); item != "" {
			out = append(out, item)
		}
		buf.Reset()
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escape {
			buf.WriteByte(c)
			escape = false
			continue
		}
		if quoted && c == '\\' {
			escape = true
			continue
		}
		if c == '\'' {
			quoted = !quoted
			continue
		}
		if !quoted && c == ',' {
			flush()
			continue
		}
		buf.WriteByte(c)
	}
	flush()
	return out
}

// gsettingsGet 在 timeout 内执行 `gsettings get SCHEMA KEY`，返回原始字符串。
// 当 gsettings 不可用、超时或 key 缺失时返回 ( "", false )。
//
// 保留给测试与诊断使用；实际探测走一次 list-recursively 以避免多次
// 子进程调用把超时线性放大。
func gsettingsGet(schema, key string, timeout time.Duration) (string, bool) {
	bin := gsettingsBinary()
	if bin == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "get", schema, key)
	cmd.Env = sessionEnv()
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

// gsettingsBinary 定位 gsettings。开机自启/服务化环境下 PATH 可能被裁剪，
// 因此 LookPath 失败后再检查常见绝对路径。
func gsettingsBinary() string {
	if p, err := exec.LookPath("gsettings"); err == nil && p != "" {
		return p
	}
	for _, p := range []string{"/usr/bin/gsettings", "/bin/gsettings", "/usr/local/bin/gsettings"} {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

// flatpakSpawnBinary 定位 flatpak-spawn；仅 Flatpak 沙箱内会用到。
func flatpakSpawnBinary() string {
	if p, err := exec.LookPath("flatpak-spawn"); err == nil && p != "" {
		return p
	}
	for _, p := range []string{"/usr/bin/flatpak-spawn"} {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

// stripQuotes 去掉 gsettings 单引号包裹，例如 '127.0.0.1' → 127.0.0.1。
func stripQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return s[1 : len(s)-1]
	}
	return s
}

// stripQuotesAndBrackets 把 GNOME 的 ['a','b'] 形式转换成 a,b。
func stripQuotesAndBrackets(s string) string {
	s = strings.TrimSpace(s)
	// gsettings 对空数组会输出 "@as []"；普通数组通常输出 "['a', 'b']"。
	if strings.HasPrefix(s, "@as ") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "@as "))
	}
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		s = s[1 : len(s)-1]
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = stripQuotes(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, ",")
}

// --- 会话环境修复 -----------------------------------------------------------

// sessionEnv 返回启动 gsettings 等桌面工具时使用的环境。开机自启/服务化
// 启动时进程可能缺少 XDG_RUNTIME_DIR 或 DBUS_SESSION_BUS_ADDRESS，导致
// gsettings 连不上会话总线而表现为「读不到系统代理」；这里在缺失或地址
// 失效时按 /run/user/<uid> 补齐。
func sessionEnv() []string {
	return repairSessionEnv(os.Environ(), defaultRuntimeDir())
}

func defaultRuntimeDir() string {
	uid := os.Getuid()
	if uid <= 0 {
		return ""
	}
	return filepath.Join("/run/user", strconv.Itoa(uid))
}

func repairSessionEnv(env []string, runtimeDirCandidate string) []string {
	runtimeDir := envLookup(env, "XDG_RUNTIME_DIR")
	if runtimeDir == "" && runtimeDirCandidate != "" {
		if info, err := os.Stat(runtimeDirCandidate); err == nil && info.IsDir() {
			runtimeDir = runtimeDirCandidate
			env = setEnvVar(env, "XDG_RUNTIME_DIR", runtimeDir)
		}
	}
	if runtimeDir == "" {
		return env
	}
	bus := envLookup(env, "DBUS_SESSION_BUS_ADDRESS")
	if bus != "" && !staleBusAddress(bus) {
		return env
	}
	sock := filepath.Join(runtimeDir, "bus")
	if info, err := os.Stat(sock); err != nil || info.Mode()&os.ModeSocket == 0 {
		return env
	}
	return setEnvVar(env, "DBUS_SESSION_BUS_ADDRESS", "unix:path="+sock)
}

// staleBusAddress 判断 unix:path=... 形式的会话总线地址是否指向已不存在
// 的 socket；其它形式（autolaunch、tcp 等）一律视为有效。
func staleBusAddress(addr string) bool {
	const prefix = "unix:path="
	if !strings.HasPrefix(addr, prefix) {
		return false
	}
	path := strings.TrimPrefix(addr, prefix)
	if idx := strings.IndexAny(path, ",;"); idx >= 0 {
		path = path[:idx]
	}
	if path == "" {
		return true
	}
	_, err := os.Stat(path)
	return err != nil
}

func envLookup(env []string, key string) string {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return kv[len(prefix):]
		}
	}
	return ""
}

func setEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}

// userHomeDir 返回当前用户家目录。os.UserHomeDir 只读 $HOME，在自启 /
// 服务环境里可能未设置，此时退回 os/user（纯 Go 构建下读 /etc/passwd）。
func userHomeDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	if current, err := user.Current(); err == nil && current.HomeDir != "" {
		return current.HomeDir
	}
	return ""
}

// --- KDE -------------------------------------------------------------------

func detectKDE() (Config, bool) {
	path := kioslavercPath()
	if path == "" {
		return Config{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, false
	}
	section, ok := parseINI(string(data), "Proxy Settings")
	if !ok {
		return Config{}, false
	}
	proxyType := strings.TrimSpace(section["ProxyType"])
	switch proxyType {
	case "0":
		return Config{Source: "kde"}, true
	case "1":
		// 手动。和 GNOME 一样保留 HTTP/HTTPS 各自独立的代理地址；
		// SOCKS 仅在对应协议未单独配置时兜底。
		var httpProxy, httpsProxy, socksProxy string
		for _, kv := range []struct {
			key    string
			scheme string
		}{
			{"httpProxy", "http"},
			{"httpsProxy", "http"},
			{"socksProxy", "socks5"},
		} {
			raw := strings.TrimSpace(section[kv.key])
			if raw == "" {
				continue
			}
			host, port := parseKDEHostPort(raw)
			if host == "" || port == "" {
				continue
			}
			proxyURL := (&url.URL{
				Scheme: kv.scheme,
				Host:   net.JoinHostPort(host, port),
			}).String()
			switch kv.key {
			case "httpProxy":
				httpProxy = proxyURL
			case "httpsProxy":
				httpsProxy = proxyURL
			case "socksProxy":
				socksProxy = proxyURL
			}
		}
		cfg := Config{
			HTTPProxyURL:  httpProxy,
			HTTPSProxyURL: httpsProxy,
			Bypass:        NormalizeBypass(section["NoProxyFor"]),
			Source:        "kde",
		}
		if httpProxy != "" {
			cfg.ProxyURL = httpProxy
		} else if httpsProxy != "" {
			cfg.ProxyURL = httpsProxy
		} else {
			cfg.ProxyURL = socksProxy
		}
		if socksProxy != "" && httpProxy == "" {
			cfg.HTTPProxyURL = socksProxy
		}
		if socksProxy != "" && httpsProxy == "" {
			cfg.HTTPSProxyURL = socksProxy
		}
		return cfg, true
	default:
		switch proxyType {
		case "2":
			return Config{
				Source:        "kde-pac",
				AutoConfigURL: strings.TrimSpace(section["Proxy Config Script"]),
			}, true
		case "3":
			return Config{Source: "kde-wpad", AutoDiscover: true}, true
		case "4":
			// 使用环境变量；上层 httpproxy 已单独处理。
			return Config{}, false
		default:
			return Config{}, false
		}
	}
}

func kioslavercPath() string {
	// Flatpak 把 XDG_CONFIG_HOME 改写到应用私有目录，而 finish-args
	// 通过 --filesystem=home 保留了宿主 ~/.config。必须直接读宿主
	// 路径，否则 KDE 用户系统里明明有代理，沙箱内却永远探测不到。
	if os.Getenv("FLATPAK_ID") != "" {
		if home := userHomeDir(); home != "" {
			return filepath.Join(home, ".config", "kioslaverc")
		}
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "kioslaverc")
	}
	if home := userHomeDir(); home != "" {
		return filepath.Join(home, ".config", "kioslaverc")
	}
	return ""
}

// parseINI 是极简的 INI 解析器，仅支持 [Section] + key=value 行，
// 用于解析 kioslaverc；不处理引号转义（kioslaverc 也不需要）。
func parseINI(content, section string) (map[string]string, bool) {
	inSection := false
	out := make(map[string]string)
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inSection = strings.TrimSpace(line[1:len(line)-1]) == section
			continue
		}
		if !inSection {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		out[key] = val
	}
	return out, len(out) > 0
}

// parseKDEHostPort 解析 kioslaverc 中的代理条目：
//
//	http://127.0.0.1 7890   → 127.0.0.1, 7890
//	http://127.0.0.1:7890  → 127.0.0.1, 7890
//	127.0.0.1:7890          → 127.0.0.1, 7890
func parseKDEHostPort(raw string) (host, port string) {
	raw = strings.TrimSpace(raw)
	if i := strings.Index(raw, "://"); i >= 0 {
		raw = raw[i+3:]
	}
	// 先尝试 host:port，再尝试 "host port"。
	if strings.Contains(raw, ":") {
		parts := strings.SplitN(raw, ":", 2)
		return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	}
	parts := strings.Fields(raw)
	if len(parts) >= 2 {
		return parts[0], parts[1]
	}
	return "", ""
}

// --- /etc/environment ------------------------------------------------------

func detectEtcEnvironment() (Config, bool) {
	// Flatpak 沙箱里的 /etc/environment 是运行时自己的；宿主的配置在
	// /run/host/etc/environment。后者存在时优先读取宿主文件。
	path := "/etc/environment"
	if os.Getenv("FLATPAK_ID") != "" {
		if info, err := os.Stat("/run/host/etc/environment"); err == nil && !info.IsDir() {
			path = "/run/host/etc/environment"
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, false
	}
	lines := strings.Split(string(data), "\n")
	var httpURL, httpsURL, bypass string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		switch strings.ToLower(key) {
		case "http_proxy", "httpproxy":
			httpURL = val
		case "https_proxy", "httpsproxy":
			httpsURL = val
		case "no_proxy", "noproxy":
			bypass = val
		}
	}
	if httpURL == "" && httpsURL == "" {
		return Config{}, false
	}
	cfg := Config{
		HTTPProxyURL:  normalizeScheme(httpURL, "http"),
		HTTPSProxyURL: normalizeScheme(httpsURL, "http"),
		Bypass:        NormalizeBypass(bypass),
		Source:        path,
	}
	if httpURL != "" {
		cfg.ProxyURL = cfg.HTTPProxyURL
	} else {
		cfg.ProxyURL = cfg.HTTPSProxyURL
	}
	return cfg, true
}

func normalizeScheme(raw, defaultScheme string) string {
	if raw == "" {
		return ""
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "socks5://") || strings.HasPrefix(lower, "socks://") {
		return raw
	}
	return defaultScheme + "://" + raw
}
