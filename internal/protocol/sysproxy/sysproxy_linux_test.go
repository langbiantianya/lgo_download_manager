// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

//go:build linux

package sysproxy

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestParseINI(t *testing.T) {
	const content = `# comment
[General]
foo=bar

[Proxy Settings]
ProxyType=1
httpProxy=http://127.0.0.1 7890
httpsProxy=https://127.0.0.1:7891
socksProxy=socks5://127.0.0.1:1080
NoProxyFor=localhost,127.0.0.1
`
	section, ok := parseINI(content, "Proxy Settings")
	if !ok {
		t.Fatal("parseINI: section not found")
	}
	if section["ProxyType"] != "1" {
		t.Errorf("ProxyType = %q, want 1", section["ProxyType"])
	}
	if section["httpProxy"] != "http://127.0.0.1 7890" {
		t.Errorf("httpProxy = %q", section["httpProxy"])
	}
	if section["NoProxyFor"] != "localhost,127.0.0.1" {
		t.Errorf("NoProxyFor = %q", section["NoProxyFor"])
	}
	// 不存在的 section 必须返回 ok=false
	if _, ok := parseINI(content, "Nonexistent"); ok {
		t.Error("parseINI returned ok=true for missing section")
	}
}

func TestParseKDEHostPort(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		wantHost string
		wantPort string
	}{
		{"scheme-space", "http://127.0.0.1 7890", "127.0.0.1", "7890"},
		{"scheme-colon", "http://127.0.0.1:7890", "127.0.0.1", "7890"},
		{"bare", "127.0.0.1:7890", "127.0.0.1", "7890"},
		{"https", "https://proxy.example.com:443", "proxy.example.com", "443"},
		{"empty", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, p := parseKDEHostPort(tt.in)
			if h != tt.wantHost || p != tt.wantPort {
				t.Errorf("parseKDEHostPort(%q) = (%q,%q), want (%q,%q)",
					tt.in, h, p, tt.wantHost, tt.wantPort)
			}
		})
	}
}

func TestDetectKDEMissingFile(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)
	// kioslaverc 不存在应返回 (Config{}, false)
	cfg, ok := detectKDE()
	if ok {
		t.Errorf("detectKDE returned ok=true with no file: %+v", cfg)
	}
}

// writeFakeGsettings 在临时目录写一个只响应 list-recursively 的假
// gsettings，输出 body。
func writeFakeGsettings(t *testing.T, body string) string {
	t.Helper()
	binDir := t.TempDir()
	script := "#!/bin/sh\n" +
		`if [ "$1" = "list-recursively" ] && [ "$2" = "org.gnome.system.proxy" ]; then` + "\n" +
		"/bin/cat <<'EOF'\n" + body + "\nEOF\n" +
		"exit 0\nfi\nexit 1\n"
	path := filepath.Join(binDir, "gsettings")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return binDir
}

func TestDetectGNOMEManualModeWithQuotedOutput(t *testing.T) {
	binDir := writeFakeGsettings(t, `org.gnome.system.proxy mode 'manual'
org.gnome.system.proxy ignore-hosts @as []
org.gnome.system.proxy.http host '127.0.0.1'
org.gnome.system.proxy.http port 7890
org.gnome.system.proxy.https host ''
org.gnome.system.proxy.https port 0
org.gnome.system.proxy.socks host ''
org.gnome.system.proxy.socks port 0`)
	t.Setenv("PATH", binDir)
	t.Setenv("FLATPAK_ID", "")

	cfg, ok := detectGNOME()
	if !ok {
		t.Fatal("detectGNOME rejected quoted manual mode")
	}
	if cfg.HTTPProxyURL != "http://127.0.0.1:7890" {
		t.Fatalf("HTTPProxyURL = %q, want quoted manual proxy", cfg.HTTPProxyURL)
	}
	if cfg.ProxyForScheme("https") != cfg.HTTPProxyURL {
		t.Fatalf("HTTPS should fall back to the shared HTTP proxy, got %q", cfg.ProxyForScheme("https"))
	}
}

func TestDetectGNOMEManualSeparateProtocolsAndBypass(t *testing.T) {
	binDir := writeFakeGsettings(t, `org.gnome.system.proxy mode 'manual'
org.gnome.system.proxy ignore-hosts ['localhost', '127.0.0.1', '192.168.0.0/16']
org.gnome.system.proxy.http host '10.0.0.1'
org.gnome.system.proxy.http port 8080
org.gnome.system.proxy.https host '10.0.0.2'
org.gnome.system.proxy.https port 8443
org.gnome.system.proxy.http authentication-user 'alice'
org.gnome.system.proxy.http authentication-password 'p@ss'
org.gnome.system.proxy.socks host '127.0.0.1'
org.gnome.system.proxy.socks port 1080`)
	t.Setenv("PATH", binDir)
	t.Setenv("FLATPAK_ID", "")

	cfg, ok := detectGNOME()
	if !ok {
		t.Fatal("detectGNOME returned ok=false")
	}
	if cfg.HTTPProxyURL != "http://alice:p%40ss@10.0.0.1:8080" {
		t.Errorf("HTTPProxyURL = %q", cfg.HTTPProxyURL)
	}
	if cfg.HTTPSProxyURL != "http://10.0.0.2:8443" {
		t.Errorf("HTTPSProxyURL = %q", cfg.HTTPSProxyURL)
	}
	if cfg.ProxyURL != cfg.HTTPProxyURL {
		t.Errorf("ProxyURL should prefer HTTP endpoint, got %q", cfg.ProxyURL)
	}
	if cfg.Bypass != "localhost,127.0.0.1,192.168.0.0/16" {
		t.Errorf("Bypass = %q", cfg.Bypass)
	}
}

func TestDetectGNOMEAutoAndNone(t *testing.T) {
	t.Setenv("FLATPAK_ID", "")
	t.Setenv("PATH", writeFakeGsettings(t, `org.gnome.system.proxy mode 'auto'
org.gnome.system.proxy autoconfig-url 'http://pac.example/proxy.pac'`))
	cfg, ok := detectGNOME()
	if !ok || cfg.AutoConfigURL != "http://pac.example/proxy.pac" || cfg.Source != "gnome-pac" {
		t.Fatalf("auto config = %+v ok=%v", cfg, ok)
	}

	t.Setenv("PATH", writeFakeGsettings(t, `org.gnome.system.proxy mode 'none'`))
	cfg, ok = detectGNOME()
	if !ok || cfg.ProxyURL != "" || cfg.Source != "gnome" {
		t.Fatalf("none config = %+v ok=%v", cfg, ok)
	}
	// acceptNone=false 时 'none' 不能当作有效桌面代理来源。
	if _, ok := detectGNOMEWith(false); ok {
		t.Fatal("detectGNOMEWith(false) accepted mode=none")
	}
}

func writeKioslavercManual(t *testing.T, dir string) {
	t.Helper()
	const content = `[Proxy Settings]
ProxyType=1
httpProxy=http://127.0.0.1 8888
NoProxyFor=localhost
`
	if err := os.WriteFile(filepath.Join(dir, "kioslaverc"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// 桌面环境明确是 KDE 时，即使系统装了 gsettings-desktop-schemas（返回默认
// 'none'），也必须继续读 kioslaverc；否则 KDE 的系统代理会永远为空。
func TestDetectLinuxPrefersKDEOverGNOMENone(t *testing.T) {
	configDir := t.TempDir()
	writeKioslavercManual(t, configDir)
	t.Setenv("XDG_CONFIG_HOME", configDir)
	t.Setenv("XDG_CURRENT_DESKTOP", "KDE")
	t.Setenv("XDG_SESSION_DESKTOP", "plasma")
	t.Setenv("DESKTOP_SESSION", "plasma")
	t.Setenv("FLATPAK_ID", "")
	t.Setenv("PATH", writeFakeGsettings(t, `org.gnome.system.proxy mode 'none'`))

	cfg, ok := detectLinux()
	if !ok || cfg.Source != "kde" || cfg.ProxyURL != "http://127.0.0.1:8888" {
		t.Fatalf("detectLinux = %+v ok=%v, want KDE manual proxy", cfg, ok)
	}
}

func TestDetectLinuxUnknownDesktopIgnoresGNOMENone(t *testing.T) {
	configDir := t.TempDir()
	writeKioslavercManual(t, configDir)
	t.Setenv("XDG_CONFIG_HOME", configDir)
	t.Setenv("XDG_CURRENT_DESKTOP", "")
	t.Setenv("XDG_SESSION_DESKTOP", "")
	t.Setenv("DESKTOP_SESSION", "")
	t.Setenv("FLATPAK_ID", "")
	t.Setenv("PATH", writeFakeGsettings(t, `org.gnome.system.proxy mode 'none'`))

	cfg, ok := detectLinux()
	if !ok || cfg.Source != "kde" || cfg.ProxyURL != "http://127.0.0.1:8888" {
		t.Fatalf("detectLinux = %+v ok=%v, want KDE manual proxy", cfg, ok)
	}
}

func TestDetectLinuxGNOMEAcceptsExplicitNone(t *testing.T) {
	noKiosk := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", noKiosk)
	t.Setenv("XDG_CURRENT_DESKTOP", "ubuntu:GNOME")
	t.Setenv("XDG_SESSION_DESKTOP", "ubuntu")
	t.Setenv("DESKTOP_SESSION", "ubuntu")
	t.Setenv("FLATPAK_ID", "")
	t.Setenv("PATH", writeFakeGsettings(t, `org.gnome.system.proxy mode 'none'`))

	cfg, ok := detectLinux()
	if !ok || cfg.Source != "gnome" || cfg.ProxyURL != "" {
		t.Fatalf("detectLinux = %+v ok=%v, want explicit gnome none", cfg, ok)
	}
}

// Flatpak 沙箱内的 gsettings 读的是应用私有空 dconf，返回 'none'；必须经
// flatpak-spawn 到宿主再读一次，拿到宿主真实配置。
func TestDetectGNOMEFlatpakUsesHostSettings(t *testing.T) {
	binDir := t.TempDir()
	local := "#!/bin/sh\nif [ \"$1\" = \"list-recursively\" ]; then\necho \"org.gnome.system.proxy mode 'none'\"\nexit 0\nfi\nexit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "gsettings"), []byte(local), 0o755); err != nil {
		t.Fatal(err)
	}
	host := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--host\" ] && [ \"$2\" = \"gsettings\" ]; then\n" +
		"/bin/cat <<'EOF'\n" +
		"org.gnome.system.proxy mode 'manual'\n" +
		"org.gnome.system.proxy ignore-hosts ['localhost']\n" +
		"org.gnome.system.proxy.http host '127.0.0.1'\n" +
		"org.gnome.system.proxy.http port 7893\n" +
		"org.gnome.system.proxy.https host ''\n" +
		"org.gnome.system.proxy.https port 0\n" +
		"org.gnome.system.proxy.socks host ''\n" +
		"org.gnome.system.proxy.socks port 0\n" +
		"EOF\n" +
		"exit 0\nfi\nexit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "flatpak-spawn"), []byte(host), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("FLATPAK_ID", "org.langbiantianya.LGDM")

	cfg, ok := detectGNOME()
	if !ok {
		t.Fatal("detectGNOME failed in flatpak")
	}
	if cfg.ProxyURL != "http://127.0.0.1:7893" {
		t.Fatalf("ProxyURL = %q, want host setting http://127.0.0.1:7893", cfg.ProxyURL)
	}

	// 宿主不可达时退回沙箱内 gsettings 的结果，不能直接判空。
	if err := os.WriteFile(filepath.Join(binDir, "flatpak-spawn"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	localManual := "#!/bin/sh\n/bin/cat <<'EOF'\norg.gnome.system.proxy mode 'manual'\norg.gnome.system.proxy.http host '127.0.0.1'\norg.gnome.system.proxy.http port 7894\norg.gnome.system.proxy.https host ''\norg.gnome.system.proxy.https port 0\norg.gnome.system.proxy.socks host ''\norg.gnome.system.proxy.socks port 0\nEOF\n"
	if err := os.WriteFile(filepath.Join(binDir, "gsettings"), []byte(localManual), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, ok = detectGNOME()
	if !ok || cfg.HTTPProxyURL != "http://127.0.0.1:7894" {
		t.Fatalf("local fallback = %+v ok=%v", cfg, ok)
	}
}

func TestParseGVariantStringAndArray(t *testing.T) {
	if got := parseGVariantString("'a\\'b'"); got != "a'b" {
		t.Errorf("escaped quote = %q", got)
	}
	if got := parseGVariantString("'127.0.0.1'"); got != "127.0.0.1" {
		t.Errorf("plain string = %q", got)
	}
	if got := parseGVariantString("7890"); got != "7890" {
		t.Errorf("int = %q", got)
	}
	for _, tt := range []struct {
		raw  string
		want []string
	}{
		{"['localhost', '127.0.0.1']", []string{"localhost", "127.0.0.1"}},
		{"@as []", nil},
		{"[]", nil},
		{"['a, b', 'c']", []string{"a, b", "c"}},
	} {
		got := parseGVariantStringArray(tt.raw)
		if len(got) != len(tt.want) {
			t.Errorf("parseGVariantStringArray(%q) = %v, want %v", tt.raw, got, tt.want)
			continue
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("parseGVariantStringArray(%q)[%d] = %q, want %q", tt.raw, i, got[i], tt.want[i])
			}
		}
	}
}

func TestParseGnomeSettingsOutputKeepsSpacesInValues(t *testing.T) {
	values := parseGnomeSettingsOutput(`org.gnome.system.proxy mode 'manual'
org.gnome.system.proxy.http authentication-password 'a b c'
org.gnome.system.proxy.http host '127.0.0.1'
`)
	if got := values.get("org.gnome.system.proxy.http", "authentication-password"); got != "'a b c'" {
		t.Fatalf("password raw = %q", got)
	}
	if got := parseGVariantString(values.get("org.gnome.system.proxy.http", "authentication-password")); got != "a b c" {
		t.Fatalf("password = %q", got)
	}
}

func TestRepairSessionEnvFillsRuntimeAndBus(t *testing.T) {
	runtimeDir := t.TempDir()
	sock := filepath.Join(runtimeDir, "bus")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix socket unavailable: %v", err)
	}
	defer ln.Close()

	env := repairSessionEnv([]string{"HOME=/home/u"}, runtimeDir)
	if got := envLookup(env, "XDG_RUNTIME_DIR"); got != runtimeDir {
		t.Errorf("XDG_RUNTIME_DIR = %q, want %q", got, runtimeDir)
	}
	wantBus := "unix:path=" + sock
	if got := envLookup(env, "DBUS_SESSION_BUS_ADDRESS"); got != wantBus {
		t.Errorf("DBUS_SESSION_BUS_ADDRESS = %q, want %q", got, wantBus)
	}

	// 已存在但指向不存在 socket 的地址应被替换。
	stale := repairSessionEnv([]string{
		"HOME=/home/u",
		"XDG_RUNTIME_DIR=" + runtimeDir,
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/nonexistent/bus",
	}, runtimeDir)
	if got := envLookup(stale, "DBUS_SESSION_BUS_ADDRESS"); got != wantBus {
		t.Errorf("stale bus not repaired: %q", got)
	}

	// 有效地址保持不变；空 runtime 目录不凭空注入。
	otherSock := filepath.Join(runtimeDir, "other-bus")
	ln2, err := net.Listen("unix", otherSock)
	if err != nil {
		t.Skipf("second unix socket unavailable: %v", err)
	}
	defer ln2.Close()
	keep := "unix:path=" + otherSock
	kept := repairSessionEnv([]string{
		"HOME=/home/u",
		"XDG_RUNTIME_DIR=" + runtimeDir,
		"DBUS_SESSION_BUS_ADDRESS=" + keep,
	}, runtimeDir)
	if got := envLookup(kept, "DBUS_SESSION_BUS_ADDRESS"); got != keep {
		t.Errorf("valid bus was overwritten: %q", got)
	}
	none := repairSessionEnv([]string{"HOME=/home/u"}, filepath.Join(runtimeDir, "missing"))
	if got := envLookup(none, "XDG_RUNTIME_DIR"); got != "" {
		t.Errorf("missing runtime dir should not be injected: %q", got)
	}
}

func TestKioslavercPathUsesHostConfigInFlatpak(t *testing.T) {
	home := t.TempDir()
	privateConfig := filepath.Join(home, ".var", "app", "org.langbiantianya.LGDM", "config")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", privateConfig)
	t.Setenv("FLATPAK_ID", "org.langbiantianya.LGDM")
	t.Cleanup(func() {
		os.Unsetenv("FLATPAK_ID")
	})

	want := filepath.Join(home, ".config", "kioslaverc")
	if got := kioslavercPath(); got != want {
		t.Fatalf("kioslavercPath() = %q, want host path %q", got, want)
	}
}

func TestDetectKDEWithManualHTTP(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)
	path := filepath.Join(tmp, "kioslaverc")
	const content = `[Proxy Settings]
ProxyType=1
httpProxy=http://127.0.0.1 7890
NoProxyFor=localhost,127.0.0.1
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, ok := detectKDE()
	if !ok {
		t.Fatal("detectKDE returned ok=false")
	}
	if cfg.ProxyURL != "http://127.0.0.1:7890" {
		t.Errorf("ProxyURL = %q, want http://127.0.0.1:7890", cfg.ProxyURL)
	}
	if cfg.Source != "kde" {
		t.Errorf("Source = %q, want kde", cfg.Source)
	}
	if cfg.Bypass != "localhost,127.0.0.1" {
		t.Errorf("Bypass = %q, want localhost,127.0.0.1", cfg.Bypass)
	}
}

func TestDetectKDEType0MeansDisabled(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)
	path := filepath.Join(tmp, "kioslaverc")
	if err := os.WriteFile(path, []byte("[Proxy Settings]\nProxyType=0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, ok := detectKDE()
	if !ok {
		t.Fatal("detectKDE returned ok=false")
	}
	if cfg.ProxyURL != "" {
		t.Errorf("KDE disabled should yield empty ProxyURL, got %q", cfg.ProxyURL)
	}
}

func TestDetectKDEPACAndWPAD(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)
	path := filepath.Join(tmp, "kioslaverc")
	if err := os.WriteFile(path, []byte("[Proxy Settings]\nProxyType=2\nProxy Config Script=http://config.example/proxy.pac\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, ok := detectKDE()
	if !ok || cfg.AutoConfigURL != "http://config.example/proxy.pac" || cfg.AutoDiscover {
		t.Fatalf("KDE PAC config = %+v, ok=%v", cfg, ok)
	}

	if err := os.WriteFile(path, []byte("[Proxy Settings]\nProxyType=3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, ok = detectKDE()
	if !ok || !cfg.AutoDiscover || cfg.AutoConfigURL != "" {
		t.Fatalf("KDE WPAD config = %+v, ok=%v", cfg, ok)
	}
}

func TestStripQuotes(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"'127.0.0.1'", "127.0.0.1"},
		{"'a'", "a"},
		{"unquoted", "unquoted"},
		{"''", ""},
		{"", ""},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			if got := stripQuotes(tt.in); got != tt.want {
				t.Errorf("stripQuotes(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestStripQuotesAndBrackets(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"['localhost', '127.0.0.0/8']", "localhost,127.0.0.0/8"},
		{"['a']", "a"},
		{"[]", ""},
		{"@as []", ""},
		{"@as ['a', 'b']", "a,b"},
		{"nothing", "nothing"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			if got := stripQuotesAndBrackets(tt.in); got != tt.want {
				t.Errorf("stripQuotesAndBrackets(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestDetectEtcEnvironmentMissing(t *testing.T) {
	// /etc/environment 在大多数 CI 中不存在；不报错即可。
	_, _ = detectEtcEnvironment()
}
