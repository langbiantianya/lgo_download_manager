// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package configcli

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/remoteauth"
	"lgo_download_manager/internal/store"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut strings.Builder
	code := Run(args, strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

func runCLIIn(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	full := append([]string{"--config", dir}, args...)
	return runCLI(t, full...)
}

func decodeJSONMap(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("JSON 解析失败: %v\n%s", err, raw)
	}
	return m
}

func TestListAndGetAllSettings(t *testing.T) {
	dir := t.TempDir()
	code, out, errOut := runCLIIn(t, dir, "list", "--json")
	if code != 0 {
		t.Fatalf("list exit=%d stderr=%s", code, errOut)
	}
	got := decodeJSONMap(t, out)
	for _, key := range []string{
		"language", "default_save_dir", "min_chunk_size", "max_concurrent",
		"limit_enabled", "download_limit_kib", "proxy_mode", "proxy_url",
		"bt_port", "bt_encryption", "bt_ipv6_mode", "bt_seed_ratio",
		"adaptive_enabled", "bandwidth_schedule", "remote_enabled",
		"remote_oauth_config", "remote_username", "remote_password", "remote_user_disabled",
	} {
		if _, ok := got[key]; !ok {
			t.Errorf("list --json 缺少配置项 %q", key)
		}
	}
	if got["min_chunk_size"].(float64) != 10*1024*1024 {
		t.Errorf("min_chunk_size 默认值 = %v", got["min_chunk_size"])
	}
	if got["default_save_dir"].(string) == "" {
		t.Error("default_save_dir 不应为空")
	}
	if got["light_mode"] != true {
		t.Errorf("light_mode 默认值 = %v, want true", got["light_mode"])
	}
	if _, err := os.Stat(filepath.Join(dir, "auth.sqlite")); !os.IsNotExist(err) {
		t.Errorf("仅查看设置不应创建 auth.sqlite: stat err=%v", err)
	}

	code, out, _ = runCLIIn(t, dir, "get", "max_concurrent", "default-save-dir")
	if code != 0 {
		t.Fatalf("get exit=%d", code)
	}
	if !strings.Contains(out, "max_concurrent = 3") {
		t.Errorf("get 输出缺少 max_concurrent: %s", out)
	}
	if !strings.Contains(out, "default_save_dir = ") {
		t.Errorf("get 输出缺少 default_save_dir（kebab-case 别名）: %s", out)
	}

	code, _, errOut = runCLIIn(t, dir, "get", "not_a_key")
	if code == 0 || !strings.Contains(errOut, "未知配置项") {
		t.Errorf("未知配置项应报错: code=%d stderr=%s", code, errOut)
	}
}

func TestSetViewAndPersist(t *testing.T) {
	dir := t.TempDir()
	code, out, errOut := runCLIIn(t, dir,
		"set",
		"default_save_dir=/data/downloads",
		"max_concurrent=6",
		"min_chunk_size=8MiB",
		"proxy_mode=manual",
		"proxy_url=http://127.0.0.1:7890",
		"proxy_bypass=localhost,127.0.0.1",
		"limit_enabled=true",
		"download_limit_kib=1024",
		"bt_seed_ratio=1.5",
		"task_sort=name_asc",
		"bt_ipv6_mode=ipv4",
		"post_download_action=open_folder",
		"log_level=warning",
		"language=zh-CN",
		"bandwidth_schedule="+`[{"start_hour":22,"end_hour":8,"limit_kib":512}]`,
	)
	if code != 0 {
		t.Fatalf("set exit=%d stdout=%s stderr=%s", code, out, errOut)
	}

	code, out, errOut = runCLIIn(t, dir, "get", "--json",
		"default_save_dir", "max_concurrent", "min_chunk_size", "proxy_mode", "proxy_url",
		"proxy_bypass", "limit_enabled", "download_limit_kib", "bt_seed_ratio",
		"task_sort", "bt_ipv6_mode", "post_download_action", "log_level", "language",
		"bandwidth_schedule")
	if code != 0 {
		t.Fatalf("get exit=%d stderr=%s", code, errOut)
	}
	got := decodeJSONMap(t, out)
	want := map[string]any{
		"default_save_dir":     "/data/downloads",
		"max_concurrent":       float64(6),
		"min_chunk_size":       float64(8 * 1024 * 1024),
		"proxy_mode":           "manual",
		"proxy_url":            "http://127.0.0.1:7890",
		"proxy_bypass":         "localhost,127.0.0.1",
		"limit_enabled":        true,
		"download_limit_kib":   float64(1024),
		"bt_seed_ratio":        1.5,
		"task_sort":            "name_asc",
		"bt_ipv6_mode":         "ipv4",
		"post_download_action": "open_folder",
		"log_level":            "warn",
		"language":             "zh-Hans",
		"bandwidth_schedule":   `[{"start_hour":22,"end_hour":8,"limit_kib":512}]`,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}

	// key value 形式与 --json 输出变更项。
	code, out, errOut = runCLIIn(t, dir, "set", "upload_limit_kib", "512", "--json")
	if code != 0 {
		t.Fatalf("set key value exit=%d stderr=%s", code, errOut)
	}
	chg := decodeJSONMap(t, out)
	if chg["upload_limit_kib"] != float64(512) {
		t.Errorf("set --json 输出 = %v", chg)
	}
}

func TestSetValidationAndAtomicity(t *testing.T) {
	dir := t.TempDir()
	// 先初始化一次默认设置。
	if code, _, errOut := runCLIIn(t, dir, "get", "max_concurrent"); code != 0 {
		t.Fatalf("init failed: %s", errOut)
	}

	badCases := []struct {
		name string
		args []string
		want string
	}{
		{"未知配置项", []string{"set", "bogus=1"}, "未知配置项"},
		{"整数越界", []string{"set", "max_retries=999"}, "取值范围"},
		{"布尔值非法", []string{"set", "prealloc=maybe"}, "无效布尔值"},
		{"分块过小", []string{"set", "min_chunk_size=100"}, "取值范围"},
		{"分块非 MiB 整数倍", []string{"set", "min_chunk_size=1500000"}, "MiB 的整数倍"},
		{"枚举非法", []string{"set", "proxy_mode=auto"}, "无效取值"},
		{"语言非法", []string{"set", "language=klingon"}, "不支持的语言"},
		{"自适应上下界颠倒", []string{"set", "adaptive_min_concurrency=10", "adaptive_max_concurrency=5"}, "不能大于"},
		{"TLS 只填一项", []string{"set", "remote_tls_cert=/tmp/cert.pem"}, "必须同时设置"},
		{"OAuth 非法 JSON", []string{"set", "remote_oauth_config={bad"}, "不是合法"},
		{"OAuth 缺少 client_id", []string{"set", `remote_oauth_config={"issuer":"https://id.example.com"}`}, "client_id"},
		{"保存目录为空", []string{"set", "default_save_dir=  "}, "不能为空"},
		{"静音时段表非法", []string{"set", `bandwidth_schedule=[{"start_hour":24}]`}, "out of range"},
	}
	for _, c := range badCases {
		t.Run(c.name, func(t *testing.T) {
			code, _, errOut := runCLIIn(t, dir, c.args...)
			if code == 0 {
				t.Fatalf("%v 应失败，但退出码为 0", c.args)
			}
			if !strings.Contains(errOut, c.want) {
				t.Errorf("错误信息 = %q, want contains %q", errOut, c.want)
			}
		})
	}

	// 同一批里前一个合法、后一个非法时不得落库。
	code, _, _ := runCLIIn(t, dir, "set", "max_concurrent=6", "bt_port=99999")
	if code == 0 {
		t.Fatal("包含非法值的批量 set 应失败")
	}
	code, out, _ := runCLIIn(t, dir, "get", "max_concurrent")
	if code != 0 || !strings.Contains(out, "max_concurrent = 3") {
		t.Errorf("失败的批量 set 不应修改已有配置: %s", out)
	}
}

func TestAllSettingsFieldsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := map[string]any{
		"language":                     "en",
		"rpc_transport":                "http",
		"auto_start":                   true,
		"start_minimized":              true,
		"light_mode":                   false,
		"resume_on_startup":            false,
		"confirm_before_exit":          false,
		"desktop_notifications":        false,
		"clipboard_watch":              true,
		"post_download_action":         "run_script",
		"post_download_script":         "/tmp/hook.sh",
		"log_level":                    "debug",
		"task_sort":                    "completed_asc",
		"default_save_dir":             "/data/dl",
		"default_threads":              float64(8),
		"min_chunk_size":               float64(4 * 1024 * 1024),
		"max_concurrent":               float64(5),
		"max_retries":                  float64(5),
		"stall_timeout_sec":            float64(120),
		"ftp_passive":                  false,
		"prealloc":                     false,
		"limit_enabled":                true,
		"download_limit_kib":           float64(2048),
		"upload_limit_kib":             float64(1024),
		"bandwidth_broker":             false,
		"bandwidth_bt_download_weight": float64(4),
		"bandwidth_bt_upload_weight":   float64(3),
		"bandwidth_schedule":           `[{"start_hour":1,"end_hour":2,"limit_kib":100}]`,
		"bt_download_limit_kib":        float64(111),
		"bt_upload_limit_kib":          float64(222),
		"user_agent":                   "TestUA/1.0",
		"cookies":                      "a=b; c=d",
		"proxy_mode":                   "manual",
		"proxy_url":                    "http://127.0.0.1:8080",
		"proxy_bypass":                 "localhost",
		"proxy_auto_config_url":        "http://127.0.0.1/pac",
		"bt_port":                      float64(51413),
		"bt_max_concurrent":            float64(3),
		"bt_max_seeding":               float64(4),
		"bt_max_uploading":             float64(5),
		"bt_seed_rotate_min":           float64(15),
		"bt_seed_min_dwell_min":        float64(6),
		"bt_max_peers":                 float64(80),
		"bt_max_unverified_mib":        float64(64),
		"bt_max_peer_req_kib":          float64(512),
		"bt_peers_high_water":          float64(300),
		"bt_dht":                       false,
		"bt_pex":                       false,
		"bt_encryption":                "required",
		"bt_ipv6_mode":                 "ipv6",
		"bt_http_tracker":              false,
		"bt_udp_tracker":               false,
		"bt_local_discovery":           false,
		"bt_utp":                       false,
		"bt_upnp":                      false,
		"bt_seed_ratio":                3.5,
		"bt_seed_time_limit_min":       float64(90),
		"bt_trackers":                  "udp://t.example.com:1337/announce",
		"adaptive_enabled":             false,
		"adaptive_concurrency":         false,
		"adaptive_min_concurrency":     float64(2),
		"adaptive_max_concurrency":     float64(16),
		"adaptive_retry":               false,
		"multi_source":                 false,
		"remote_enabled":               true,
		"remote_mode":                  "api_static",
		"remote_host":                  "0.0.0.0",
		"remote_port":                  float64(19000),
		"remote_static_dir":            "/srv/static",
		"remote_tls_cert":              "/etc/tls/cert.pem",
		"remote_tls_key":               "/etc/tls/key.pem",
		"remote_oauth_config":          `{"issuer":"https://id.example.com","client_id":"cid","client_secret":"sec"}`,
	}

	// 覆盖检查：settings 表里的每个字段都必须在表里出现。
	covered := map[string]bool{}
	for _, spec := range settingsField {
		covered[spec.Key] = true
	}
	for key := range covered {
		if _, ok := want[key]; !ok {
			t.Errorf("round-trip 测试缺少字段 %q", key)
		}
	}

	args := []string{"set"}
	for key, val := range want {
		if f, ok := val.(float64); ok && f == math.Trunc(f) {
			args = append(args, key+"="+strconv.FormatInt(int64(f), 10))
			continue
		}
		args = append(args, key+"="+formatValue(val))
	}
	if code, _, errOut := runCLIIn(t, dir, args...); code != 0 {
		t.Fatalf("set all exit=%d stderr=%s", code, errOut)
	}
	code, out, errOut := runCLIIn(t, dir, "list", "--json", "--show-secrets")
	if code != 0 {
		t.Fatalf("get exit=%d stderr=%s", code, errOut)
	}
	got := decodeJSONMap(t, out)
	for key, v := range want {
		if key == "remote_oauth_config" {
			var wantObj, gotObj map[string]any
			if err := json.Unmarshal([]byte(v.(string)), &wantObj); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(got[key].(string)), &gotObj); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotObj, wantObj) {
				t.Errorf("%s = %#v, want %#v", key, gotObj, wantObj)
			}
			continue
		}
		if got[key] != v {
			t.Errorf("%s = %#v, want %#v", key, got[key], v)
		}
	}
}

func TestResetAndExportImport(t *testing.T) {
	dir := t.TempDir()
	if code, _, errOut := runCLIIn(t, dir, "set",
		"default_save_dir=/data/downloads",
		"max_concurrent=6",
		"proxy_url=http://127.0.0.1:7890",
	); code != 0 {
		t.Fatalf("set failed: %s", errOut)
	}

	code, _, errOut := runCLIIn(t, dir, "reset")
	if code == 0 || !strings.Contains(errOut, "--yes") {
		t.Errorf("reset 未带 -y 应提示确认: code=%d stderr=%s", code, errOut)
	}

	backupPath := filepath.Join(dir, "backup.json")
	code, out, errOut := runCLIIn(t, dir, "export", backupPath)
	if code != 0 || !strings.Contains(out, backupPath) {
		t.Fatalf("export exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	data, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version  int            `json:"version"`
		Settings map[string]any `json:"settings"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("export JSON: %v", err)
	}
	if doc.Version != 1 {
		t.Errorf("export version = %d, want 1", doc.Version)
	}
	if doc.Settings["proxy_url"] != "http://127.0.0.1:7890" {
		t.Errorf("export proxy_url = %v", doc.Settings["proxy_url"])
	}
	if _, ok := doc.Settings["remote_username"]; ok {
		t.Error("export 不应包含 auth.sqlite 里的内置用户配置")
	}

	code, out, _ = runCLIIn(t, dir, "reset", "-y")
	if code != 0 || !strings.Contains(out, "已恢复默认设置") {
		t.Fatalf("reset -y exit=%d stdout=%s", code, out)
	}
	code, out, _ = runCLIIn(t, dir, "get", "proxy_url", "default_save_dir")
	if strings.Contains(out, "http://127.0.0.1:7890") || strings.Contains(out, "/data/downloads") {
		t.Fatalf("reset 后配置未恢复默认: %s", out)
	}

	code, out, errOut = runCLIIn(t, dir, "import", backupPath)
	if code != 0 || !strings.Contains(out, "已导入配置") {
		t.Fatalf("import exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	code, out, _ = runCLIIn(t, dir, "get", "proxy_url", "max_concurrent", "default_save_dir")
	if !strings.Contains(out, "http://127.0.0.1:7890") || !strings.Contains(out, "max_concurrent = 6") ||
		!strings.Contains(out, "/data/downloads") {
		t.Errorf("import 后配置未恢复: %s", out)
	}

	// 从 stdin 导入并忽略未知字段。
	stdinJSON := `{"version":1,"settings":{"max_concurrent":7,"future_option":true}}`
	var outB, errB strings.Builder
	code = Run([]string{"--config", dir, "import", "-", "--json"}, strings.NewReader(stdinJSON), &outB, &errB)
	if code != 0 {
		t.Fatalf("stdin import exit=%d stderr=%s", code, errB.String())
	}
	if !strings.Contains(errB.String(), "忽略未知配置项") {
		t.Errorf("未知配置项应告警: %s", errB.String())
	}
	if decodeJSONMap(t, outB.String())["max_concurrent"] != float64(7) {
		t.Errorf("stdin import max_concurrent = %v", outB.String())
	}

	// 非法备份版本。
	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"version":99,"settings":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLIIn(t, dir, "import", badPath); code == 0 || !strings.Contains(errOut, "不支持的配置备份版本") {
		t.Errorf("非法备份版本应失败: code=%d stderr=%s", code, errOut)
	}
}

func TestOAuthConfigMasking(t *testing.T) {
	dir := t.TempDir()
	secret := "super-secret-value"
	raw := `{"provider":"oidc","issuer":"https://id.example.com","client_id":"cid","client_secret":"` + secret + `","scopes":["openid"],"username_claim":"preferred_username"}`
	code, _, errOut := runCLIIn(t, dir, "set", "remote_oauth_config="+raw)
	if code != 0 {
		t.Fatalf("set oauth: %s", errOut)
	}

	code, out, _ := runCLIIn(t, dir, "get", "remote_oauth_config")
	if code != 0 {
		t.Fatalf("get oauth exit=%d", code)
	}
	if strings.Contains(out, secret) {
		t.Fatalf("默认输出不应泄露 client_secret: %s", out)
	}
	if !strings.Contains(out, `"client_secret":"***"`) {
		t.Errorf("client_secret 应打码: %s", out)
	}

	code, out, _ = runCLIIn(t, dir, "--show-secrets", "get", "--json", "remote_oauth_config")
	if code != 0 {
		t.Fatalf("get --show-secrets exit=%d", code)
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m["remote_oauth_config"], secret) {
		t.Errorf("--show-secrets 应显示明文: %s", out)
	}

	// list 同样打码。
	code, out, _ = runCLIIn(t, dir, "list")
	if code != 0 || strings.Contains(out, secret) {
		t.Errorf("list 不应泄露 client_secret: code=%d", code)
	}
}

func TestRemoteBuiltinUserAndBindings(t *testing.T) {
	dir := t.TempDir()

	// 首次只给用户名不给密码应被拒绝。
	code, _, errOut := runCLIIn(t, dir, "set", "remote_username=admin")
	if code == 0 || !strings.Contains(errOut, "需同时提供") {
		t.Fatalf("首次配置缺少密码应失败: code=%d stderr=%s", code, errOut)
	}

	code, out, errOut := runCLIIn(t, dir, "set", "remote_username=admin", "remote_password=pass1234")
	if code != 0 {
		t.Fatalf("set remote user exit=%d stderr=%s", code, errOut)
	}
	if strings.Contains(out, "pass1234") || strings.Contains(errOut, "pass1234") {
		t.Fatalf("设置输出不应回显明文密码: stdout=%s stderr=%s", out, errOut)
	}

	code, out, _ = runCLIIn(t, dir, "get", "--json", "remote_username", "remote_password", "remote_user_disabled")
	if code != 0 {
		t.Fatalf("get remote user exit=%d", code)
	}
	got := decodeJSONMap(t, out)
	if got["remote_username"] != "admin" || got["remote_password"] != "***" || got["remote_user_disabled"] != false {
		t.Errorf("remote user = %v", got)
	}

	// 只改用户名保留密码。
	code, _, errOut = runCLIIn(t, dir, "set", "remote_username=root")
	if code != 0 {
		t.Fatalf("rename user: %s", errOut)
	}

	// 再用数据库确认密码哈希仍然匹配旧密码。
	db, err := remoteauth.Open(filepath.Join(dir, "auth.sqlite"))
	if err != nil {
		t.Fatalf("open auth: %v", err)
	}
	u, err := db.GetBuiltinUser()
	if err != nil || u == nil {
		t.Fatalf("builtin user: %v %v", u, err)
	}
	if u.Username != "root" {
		t.Errorf("username = %q, want root", u.Username)
	}
	if !remoteauth.VerifyPassword(u.PasswordHash, "pass1234") {
		t.Error("仅改用户名不应改变密码")
	}
	if err := db.BindIdentity("oidc", "sub-1", u.ID); err != nil {
		t.Fatalf("bind identity: %v", err)
	}
	_ = db.Close()

	code, out, errOut = runCLIIn(t, dir, "oauth-bindings", "--json")
	if code != 0 {
		t.Fatalf("oauth-bindings exit=%d stderr=%s", code, errOut)
	}
	var list struct {
		Bindings []oauthBindingView `json:"bindings"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Bindings) != 1 || list.Bindings[0].Provider != "oidc" ||
		list.Bindings[0].Subject != "sub-1" || list.Bindings[0].Username != "root" {
		t.Errorf("bindings = %+v", list.Bindings)
	}

	code, out, _ = runCLIIn(t, dir, "unbind-oauth", "oidc", "sub-1", "--json")
	if code != 0 || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("unbind-oauth exit=%d stdout=%s", code, out)
	}
	code, out, _ = runCLIIn(t, dir, "oauth-bindings", "--json")
	if code != 0 || !strings.Contains(out, `"bindings": []`) {
		t.Errorf("解绑后列表应为空数组: %s", out)
	}

	// 禁用用户后 get 应反映出来；恢复默认设置不影响内置用户。
	code, _, errOut = runCLIIn(t, dir, "set", "remote_user_disabled=true")
	if code != 0 {
		t.Fatalf("disable user: %s", errOut)
	}
	if code, _, _ := runCLIIn(t, dir, "reset", "-y"); code != 0 {
		t.Fatal("reset failed")
	}
	code, out, _ = runCLIIn(t, dir, "get", "--json", "remote_username", "remote_user_disabled")
	got = decodeJSONMap(t, out)
	if got["remote_username"] != "root" || got["remote_user_disabled"] != true {
		t.Errorf("reset 不应清除内置用户: %v", got)
	}
}

func TestResetSourceProfiles(t *testing.T) {
	dir := t.TempDir()
	code, _, errOut := runCLIIn(t, dir, "get", "max_concurrent")
	if code != 0 {
		t.Fatalf("init: %s", errOut)
	}
	st, err := store.Open(filepath.Join(dir, "lgdm.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertSourceProfiles([]store.SourceProfile{{Host: "example.com", SizeBucket: 1}}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	code, out, errOut := runCLIIn(t, dir, "reset-source-profiles")
	if code != 0 || !strings.Contains(out, "已清空源画像") {
		t.Fatalf("reset-source-profiles exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	st, err = store.Open(filepath.Join(dir, "lgdm.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	profiles, err := st.LoadSourceProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 0 {
		t.Errorf("源画像未清空: %+v", profiles)
	}
}

func TestKeysAndHelp(t *testing.T) {
	code, out, errOut := runCLI(t, "keys")
	if code != 0 {
		t.Fatalf("keys exit=%d stderr=%s", code, errOut)
	}
	for _, want := range []string{"default_save_dir", "remote_oauth_config", "remote_password", "bt_upnp"} {
		if !strings.Contains(out, want) {
			t.Errorf("keys 输出缺少 %q", want)
		}
	}

	code, out, errOut = runCLI(t, "keys", "--json")
	if code != 0 {
		t.Fatalf("keys --json exit=%d stderr=%s", code, errOut)
	}
	var infos []map[string]any
	if err := json.Unmarshal([]byte(out), &infos); err != nil {
		t.Fatal(err)
	}
	if len(infos) != len(allFields) {
		t.Errorf("keys --json 数量 = %d, want %d", len(infos), len(allFields))
	}

	code, out, _ = runCLI(t, "help")
	if code != 0 || !strings.Contains(out, "lgdm config") {
		t.Errorf("help 输出异常: code=%d out=%s", code, out)
	}
	code, _, errOut = runCLI(t, "no-such-command")
	if code == 0 || !strings.Contains(errOut, "未知命令") {
		t.Errorf("未知命令应失败: code=%d stderr=%s", code, errOut)
	}
}

func TestExportOAuthSecretIsRestorable(t *testing.T) {
	dir := t.TempDir()
	secret := "export-secret"
	raw := `{"issuer":"https://id.example.com","client_id":"cid","client_secret":"` + secret + `"}`
	if code, _, errOut := runCLIIn(t, dir, "set", "remote_oauth_config="+raw); code != 0 {
		t.Fatalf("set oauth: %s", errOut)
	}
	backupPath := filepath.Join(dir, "cfg.json")
	if code, _, errOut := runCLIIn(t, dir, "export", backupPath); code != 0 {
		t.Fatalf("export: %s", errOut)
	}
	data, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), secret) {
		t.Error("export 应保留完整配置（与 GUI 备份一致），以便导入后仍可登录")
	}
	// 导出文件包含敏感信息，权限应收紧为 0600。
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("export 文件权限 = %o, want 600", perm)
	}
}

// TestEverySettingsFieldIsExposed 确保 store.Settings / api.Settings 里的每个
// 配置字段都在 CLI 中有对应的 key，避免后续新增设置时漏掉命令行入口。
func TestEverySettingsFieldIsExposed(t *testing.T) {
	if got, want := reflect.TypeOf(store.Settings{}).NumField(), reflect.TypeOf(api.Settings{}).NumField(); got != want {
		t.Fatalf("store.Settings 字段数 %d != api.Settings 字段数 %d", got, want)
	}
	typ := reflect.TypeOf(api.Settings{})
	apiKeys := map[string]bool{}
	for i := 0; i < typ.NumField(); i++ {
		tag := typ.Field(i).Tag.Get("json")
		key := strings.Split(tag, ",")[0]
		if key == "" || key == "-" {
			t.Errorf("api.Settings 字段 %s 缺少 json tag", typ.Field(i).Name)
			continue
		}
		apiKeys[key] = true
		spec, ok := settingsFieldByName(key)
		if !ok {
			t.Errorf("api.Settings 字段 %q 未在 CLI 中暴露", key)
			continue
		}
		if spec.Get == nil || spec.Set == nil {
			t.Errorf("配置项 %q 缺少 get/set 实现", key)
		}
	}
	if len(apiKeys) != len(settingsField) {
		t.Errorf("settingsField 数量 %d 与 api.Settings 字段数 %d 不一致", len(settingsField), len(apiKeys))
	}
}
