// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package configcli 提供 `lgdm config` 子命令，让没有 GUI 的环境也能查看与
// 修改全部设置项。
//
// 如果 <config>/engine.json 发现文件指向一个正在运行的 lgdm-engine，CLI 会
// 通过 RPC 读取并保存设置，修改立即生效；发现文件缺失、过期或连接失败时，
// 回退到离线模式直接读写 <config>/lgdm.sqlite 的 settings 表（以及远程服务
// 内置用户所在的 auth.sqlite），修改会在下次启动 lgdm / 引擎时生效。
package configcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/engineinfo"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/remoteauth"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/settings"
	"lgo_download_manager/internal/store"
)

const (
	backupFormatVersion = 1
	backupFileMaxBytes  = 16 << 20
	defaultDBFile       = "lgdm.sqlite"
	defaultAuthDBFile   = "auth.sqlite"
	restartHint         = "提示: 未检测到正在运行的引擎，修改已写入配置数据库，将在下次启动 lgdm 时生效。"
	usageText           = `用法:
  lgdm config [选项] <命令> [参数...]

选项:
  -config DIR        运行时目录（默认与 lgdm 一致）
  --json             以 JSON 输出
  --show-secrets     查看时显示敏感字段明文（如 remote_oauth_config 的 client_secret）
  -y, --yes          确认执行恢复默认设置
  -h, --help         显示帮助

命令:
  list                             查看全部配置项
  get <key>...                     查看指定配置项
  set <key>=<value>...             修改配置项，可一次修改多个
                                   也支持: set <key> <value>
  keys                             列出所有可用的配置项、类型与说明
  reset -y                         恢复默认设置
  export [file]                    导出配置 JSON（缺省输出到 stdout，- 表示 stdout）
  import <file>                    从配置 JSON 导入设置（- 表示 stdin）
  reset-source-profiles            清空自适应学习到的源画像
  oauth-bindings                   查看远程服务的 OAuth 身份绑定
  unbind-oauth <provider> <subject>  解绑一条 OAuth 身份
  tui                              打开交互式配置界面（也可用 lgdm tui）

示例:
  lgdm config list
  lgdm config get default_save_dir max_concurrent
  lgdm config set default_save_dir=/data/downloads max_concurrent=6
  lgdm config set download_limit_kib 1024 limit_enabled true
  lgdm config set proxy_mode=manual proxy_url=http://127.0.0.1:7890
  lgdm config set min_chunk_size=8MiB
  lgdm config --json get bt_port
  lgdm config --config /srv/lgdm list
  lgdm config tui
  lgdm tui

如果 <config>/engine.json 发现文件指向正在运行的引擎，修改会通过 RPC
立即生效；否则直接读写 <config>/lgdm.sqlite，并在下次启动 lgdm 时生效。
`
)

type options struct {
	configDir   string
	jsonOut     bool
	yes         bool
	showSecrets bool
	help        bool
}

type env struct {
	opts      options
	stdin     io.Reader
	stdout    io.Writer
	stderr    io.Writer
	configDir string

	st   *store.Store
	auth *remoteauth.DB
	cur  store.Settings

	liveCli   rpc.Client
	liveTried bool
	live      bool

	// autoStartApp 仅在 TUI 会话打开：发现文件缺失或失效时拉起同目录完整
	// lgdm 主程序，由主程序启动并监督引擎；退出 TUI 后主程序继续运行。
	// CLI 子命令保持纯观察/离线语义。
	autoStartApp bool
	appStartErr  error

	remoteUsername *string
	remotePassword *string
	remoteDisabled *bool
}

// Main 是 lgdm-engine config 的入口，返回进程退出码。
func Main(args []string) int {
	// Windows 上 lgdm / lgdm-engine 用 -H windowsgui 构建：从终端调用时先挂到
	// 父进程控制台，否则输出不会显示在 cmd/PowerShell 里。
	logging.AttachParentConsole()
	return Run(args, os.Stdin, os.Stdout, os.Stderr)
}

// Run 执行一次配置 CLI，便于测试注入 stdin/stdout/stderr。
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	opts, cmd, rest, err := parseArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "错误: %v\n\n%s", err, usageText)
		return 2
	}
	if opts.help || cmd == "" || cmd == "help" {
		fmt.Fprint(stdout, usageText)
		return 0
	}
	if opts.configDir == "" {
		opts.configDir = defaultConfigPath()
	}
	e := &env{
		opts:      opts,
		stdin:     stdin,
		stdout:    stdout,
		stderr:    stderr,
		configDir: opts.configDir,
	}
	defer e.close()

	code, err := e.dispatch(cmd, rest)
	if err != nil {
		fmt.Fprintf(stderr, "错误: %v\n", err)
		if code == 0 {
			code = 1
		}
		return code
	}
	return code
}

func (e *env) dispatch(cmd string, rest []string) (int, error) {
	switch cmd {
	case "list", "ls":
		return e.cmdList(rest)
	case "get":
		return e.cmdGet(rest)
	case "set":
		return e.cmdSet(rest)
	case "keys":
		return e.cmdKeys(rest)
	case "reset":
		return e.cmdReset(rest)
	case "export":
		return e.cmdExport(rest)
	case "import":
		return e.cmdImport(rest)
	case "reset-source-profiles":
		return e.cmdResetSourceProfiles(rest)
	case "oauth-bindings":
		return e.cmdOAuthBindings(rest)
	case "unbind-oauth":
		return e.cmdUnbindOAuth(rest)
	case "tui":
		return e.cmdTUI(rest)
	default:
		return 2, fmt.Errorf("未知命令 %q（可用命令见 `lgdm config --help`）", cmd)
	}
}

func parseArgs(args []string) (options, string, []string, error) {
	var opts options
	var pos []string
	flagsDone := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if flagsDone {
			pos = append(pos, a)
			continue
		}
		switch {
		case a == "--":
			flagsDone = true
		case a == "-config" || a == "--config":
			if i+1 >= len(args) {
				return opts, "", nil, errors.New("-config 需要一个目录参数")
			}
			opts.configDir = args[i+1]
			i++
		case strings.HasPrefix(a, "-config="):
			opts.configDir = strings.TrimPrefix(a, "-config=")
		case strings.HasPrefix(a, "--config="):
			opts.configDir = strings.TrimPrefix(a, "--config=")
		case a == "--json" || a == "-json":
			opts.jsonOut = true
		case a == "--yes" || a == "-yes" || a == "-y":
			opts.yes = true
		case a == "--show-secrets":
			opts.showSecrets = true
		case a == "-h" || a == "--help" || a == "-help":
			opts.help = true
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) == 0 {
		return opts, "", nil, nil
	}
	return opts, pos[0], pos[1:], nil
}

func defaultConfigPath() string {
	if runtime.GOOS == "windows" {
		if dir := os.Getenv("LOCALAPPDATA"); dir != "" {
			return filepath.Join(dir, "lgo_download_manager")
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "lgo_download_manager")
	}
	return "."
}

func (e *env) dir() string {
	if e.configDir == "" {
		return "."
	}
	return e.configDir
}

func (e *env) openStore() error {
	if e.st != nil {
		return nil
	}
	dir := e.dir()
	if dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建配置目录: %w", err)
		}
	}
	st, err := store.Open(filepath.Join(dir, defaultDBFile))
	if err != nil {
		return fmt.Errorf("打开数据库: %w", err)
	}
	e.st = st
	return nil
}

// engineClient 尝试读取发现文件并连接正在运行的引擎。发现文件缺失、
// 已过期或握手失败时返回 nil，由调用方回退到离线模式。
func (e *env) engineClient() rpc.Client {
	if e.liveCli != nil {
		return e.liveCli
	}
	if e.liveTried {
		return nil
	}
	e.liveTried = true
	if cli := e.connectDiscoveredEngine(); cli != nil {
		return cli
	}
	if !e.autoStartApp {
		return nil
	}
	if err := e.startFullApp(); err != nil {
		e.appStartErr = err
		return nil
	}
	if e.liveCli != nil {
		return e.liveCli
	}
	return e.connectDiscoveredEngine()
}

func (e *env) connectDiscoveredEngine() rpc.Client {
	info, err := engineinfo.Read(e.dir())
	if err != nil {
		return nil
	}
	if info.Version != engineinfo.Version || info.Addr == "" || info.Token == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cli, err := rpc.Dial(ctx, info.Transport, info.Addr, info.Token)
	if err != nil {
		return nil
	}
	e.liveCli = cli
	e.live = true
	e.appStartErr = nil
	return cli
}

func (e *env) loadSettings() error {
	if cli := e.engineClient(); cli != nil {
		apiSet, err := cli.GetSettings()
		if err != nil {
			return fmt.Errorf("读取设置: %w", err)
		}
		e.cur = settings.FromAPISettings(apiSet)
		return nil
	}
	if err := e.openStore(); err != nil {
		return err
	}
	cur, err := settings.Load(e.st, false)
	if err != nil {
		return fmt.Errorf("读取设置: %w", err)
	}
	e.cur = cur
	return nil
}

func (e *env) saveSettings() error {
	if e.liveCli != nil {
		if err := e.liveCli.SaveSettings(settings.ToAPISettings(e.cur)); err != nil {
			return fmt.Errorf("保存设置: %w", err)
		}
		return nil
	}
	if err := settings.Save(e.st, e.cur); err != nil {
		return fmt.Errorf("保存设置: %w", err)
	}
	return nil
}

func (e *env) printRestartHint() {
	if !e.live {
		fmt.Fprintln(e.stderr, restartHint)
	}
}

// dropLiveClient 断开当前发现的引擎连接并清除连接标记，使下一次
// loadSettings 重新读取发现文件；引擎重启或 TUI 手动刷新时使用。
func (e *env) dropLiveClient() {
	if e.liveCli != nil {
		_ = e.liveCli.Close()
		e.liveCli = nil
	}
	e.liveTried = false
	e.live = false
}

func (e *env) close() {
	e.dropLiveClient()
	if e.auth != nil {
		_ = e.auth.Close()
		e.auth = nil
	}
	if e.st != nil {
		_ = e.st.Close()
		e.st = nil
	}
}

func (e *env) authPath() string {
	return filepath.Join(e.dir(), defaultAuthDBFile)
}

func (e *env) authDB(create bool) (*remoteauth.DB, error) {
	if e.auth != nil {
		return e.auth, nil
	}
	if !create {
		if _, err := os.Stat(e.authPath()); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil
			}
			return nil, fmt.Errorf("检查认证库: %w", err)
		}
	}
	db, err := remoteauth.Open(e.authPath())
	if err != nil {
		return nil, fmt.Errorf("打开认证库: %w", err)
	}
	e.auth = db
	return db, nil
}

func (e *env) builtinUser(create bool) (*remoteauth.User, error) {
	if cli := e.engineClient(); cli != nil {
		cfg, err := cli.RemoteBuiltinGet()
		if err != nil {
			return nil, err
		}
		if cfg.Username == "" {
			return nil, nil
		}
		// 密码哈希不越过 RPC 边界；这里的占位只用于让「是否已设置密码」
		// 的展示逻辑返回 ***。
		return &remoteauth.User{
			Username:     cfg.Username,
			Disabled:     cfg.Disabled,
			PasswordHash: "remote",
		}, nil
	}
	db, err := e.authDB(create)
	if err != nil || db == nil {
		return nil, err
	}
	return db.GetBuiltinUser()
}

func (e *env) displayValue(key string, v any) any {
	if !e.opts.showSecrets && key == "remote_oauth_config" {
		if s, ok := v.(string); ok {
			return maskOAuthConfig(s)
		}
	}
	return v
}

func (e *env) outputSpecs(specs []fieldSpec) (int, error) {
	values := make(map[string]any, len(specs))
	unique := make([]fieldSpec, 0, len(specs))
	seen := make(map[string]bool, len(specs))
	for _, spec := range specs {
		if seen[spec.Key] {
			continue
		}
		seen[spec.Key] = true
		v, err := spec.Get(e)
		if err != nil {
			return 0, fmt.Errorf("读取 %s: %w", spec.Key, err)
		}
		v = e.displayValue(spec.Key, v)
		values[spec.Key] = v
		unique = append(unique, spec)
	}
	if e.opts.jsonOut {
		return 0, writeJSON(e.stdout, values)
	}
	for _, spec := range unique {
		fmt.Fprintf(e.stdout, "%s = %s\n", spec.Key, formatValue(values[spec.Key]))
	}
	return 0, nil
}

func (e *env) cmdList(rest []string) (int, error) {
	if len(rest) > 0 {
		return 2, errors.New("list 不接受参数")
	}
	if err := e.loadSettings(); err != nil {
		return 1, err
	}
	return e.outputSpecs(allFields)
}

func (e *env) cmdGet(rest []string) (int, error) {
	if len(rest) == 0 {
		return 2, errors.New("get 需要至少一个配置项名称")
	}
	specs := make([]fieldSpec, 0, len(rest))
	for _, key := range rest {
		spec, ok := lookupField(key)
		if !ok {
			return 1, unknownKeyError(key)
		}
		specs = append(specs, *spec)
	}
	if err := e.loadSettings(); err != nil {
		return 1, err
	}
	return e.outputSpecs(specs)
}

type keyValuePair struct {
	key   string
	value string
}

func parseSetArgs(args []string) ([]keyValuePair, error) {
	if len(args) == 0 {
		return nil, errors.New("set 需要至少一个 key=value")
	}
	var out []keyValuePair
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if key, val, ok := strings.Cut(tok, "="); ok {
			key = strings.TrimSpace(key)
			if key == "" {
				return nil, errors.New("设置项名称不能为空")
			}
			out = append(out, keyValuePair{key: key, value: val})
			continue
		}
		key := strings.TrimSpace(tok)
		if key == "" {
			return nil, errors.New("设置项名称不能为空")
		}
		if i+1 >= len(args) {
			return nil, fmt.Errorf("设置项 %q 缺少值（使用 key=value 或 key value）", tok)
		}
		out = append(out, keyValuePair{key: key, value: args[i+1]})
		i++
	}
	return out, nil
}

func (e *env) cmdSet(rest []string) (int, error) {
	pairs, err := parseSetArgs(rest)
	if err != nil {
		return 2, err
	}
	if err := e.loadSettings(); err != nil {
		return 1, err
	}
	touched := make(map[string]bool, len(pairs))
	order := make([]fieldSpec, 0, len(pairs))
	seen := make(map[string]bool, len(pairs))
	settingsTouched := false
	for _, p := range pairs {
		spec, ok := lookupField(p.key)
		if !ok {
			return 1, unknownKeyError(p.key)
		}
		if spec.ReadOnly {
			return 1, fmt.Errorf("配置项 %s 是只读的", spec.Key)
		}
		if err := spec.Set(e, p.value); err != nil {
			return 1, err
		}
		touched[spec.Key] = true
		if spec.FromSettings {
			settingsTouched = true
		}
		if !seen[spec.Key] {
			seen[spec.Key] = true
			order = append(order, *spec)
		}
	}
	if err := validateCrossFields(&e.cur, touched); err != nil {
		return 1, err
	}
	if err := e.validateRemoteChanges(); err != nil {
		return 1, err
	}
	// 实时模式下只改内置用户时不必重走一遍 SaveSettings，避免无谓触发
	// 引擎侧的设置变更回调与远程服务重载。
	if settingsTouched || !e.live {
		if err := e.saveSettings(); err != nil {
			return 1, err
		}
	}
	if err := e.applyRemoteChanges(); err != nil {
		return 1, fmt.Errorf("保存远程服务内置用户: %w", err)
	}
	if err := e.loadSettings(); err != nil {
		return 1, err
	}
	if e.opts.jsonOut {
		values := make(map[string]any, len(order))
		for _, spec := range order {
			v, err := spec.Get(e)
			if err != nil {
				return 1, fmt.Errorf("读取 %s: %w", spec.Key, err)
			}
			values[spec.Key] = e.displayValue(spec.Key, v)
		}
		if err := writeJSON(e.stdout, values); err != nil {
			return 1, err
		}
	} else {
		for _, spec := range order {
			v, err := spec.Get(e)
			if err != nil {
				return 1, fmt.Errorf("读取 %s: %w", spec.Key, err)
			}
			fmt.Fprintf(e.stdout, "%s = %s\n", spec.Key, formatValue(e.displayValue(spec.Key, v)))
		}
	}
	e.printRestartHint()
	return 0, nil
}

func (e *env) cmdKeys(rest []string) (int, error) {
	if len(rest) > 0 {
		return 2, errors.New("keys 不接受参数")
	}
	type keyInfo struct {
		Key          string `json:"key"`
		Type         string `json:"type"`
		Category     string `json:"category"`
		Description  string `json:"description"`
		Writable     bool   `json:"writable"`
		FromSettings bool   `json:"from_settings"`
	}
	infos := make([]keyInfo, 0, len(allFields))
	for _, spec := range allFields {
		infos = append(infos, keyInfo{
			Key:          spec.Key,
			Type:         string(spec.Kind),
			Category:     spec.Category,
			Description:  spec.Desc,
			Writable:     !spec.ReadOnly,
			FromSettings: spec.FromSettings,
		})
	}
	if e.opts.jsonOut {
		return 0, writeJSON(e.stdout, infos)
	}
	lastCat := ""
	for _, info := range allFields {
		if info.Category != lastCat {
			if lastCat != "" {
				fmt.Fprintln(e.stdout)
			}
			fmt.Fprintf(e.stdout, "[%s]\n", info.Category)
			lastCat = info.Category
		}
		fmt.Fprintf(e.stdout, "  %-34s %-8s %s\n", info.Key, info.Kind, info.Desc)
	}
	return 0, nil
}

func (e *env) cmdReset(rest []string) (int, error) {
	if len(rest) > 0 {
		return 2, errors.New("reset 不接受参数")
	}
	if !e.opts.yes {
		return 2, errors.New("恢复默认设置会覆盖当前所有配置，请加 -y 或 --yes 确认")
	}
	if err := e.loadSettings(); err != nil {
		return 1, err
	}
	if e.liveCli != nil {
		apiSet, err := e.liveCli.ResetSettings()
		if err != nil {
			return 1, fmt.Errorf("恢复默认设置: %w", err)
		}
		e.cur = settings.FromAPISettings(apiSet)
	} else {
		if _, err := settings.ResetDefaults(e.st); err != nil {
			return 1, fmt.Errorf("恢复默认设置: %w", err)
		}
		if err := e.loadSettings(); err != nil {
			return 1, err
		}
	}
	if e.opts.jsonOut {
		return e.outputSpecs(settingsField)
	}
	fmt.Fprintln(e.stdout, "已恢复默认设置。")
	e.printRestartHint()
	return 0, nil
}

func (e *env) cmdResetSourceProfiles(rest []string) (int, error) {
	if len(rest) > 0 {
		return 2, errors.New("reset-source-profiles 不接受参数")
	}
	if err := e.clearSourceProfiles(); err != nil {
		return 1, err
	}
	if e.opts.jsonOut {
		return 0, writeJSON(e.stdout, map[string]bool{"ok": true})
	}
	fmt.Fprintln(e.stdout, "已清空源画像。")
	e.printRestartHint()
	return 0, nil
}

type configBackupExport struct {
	Version    int            `json:"version"`
	ExportedAt time.Time      `json:"exported_at"`
	Settings   map[string]any `json:"settings"`
}

type configBackupImport struct {
	Version    int                        `json:"version"`
	ExportedAt time.Time                  `json:"exported_at"`
	Settings   map[string]json.RawMessage `json:"settings"`
}

func (e *env) cmdExport(rest []string) (int, error) {
	if len(rest) > 1 {
		return 2, errors.New("export 最多接受一个输出路径")
	}
	path := ""
	if len(rest) == 1 {
		path = rest[0]
	}
	if err := e.loadSettings(); err != nil {
		return 1, err
	}
	settingsObj := make(map[string]any, len(settingsField))
	for _, spec := range settingsField {
		v, err := spec.Get(e)
		if err != nil {
			return 1, fmt.Errorf("读取 %s: %w", spec.Key, err)
		}
		settingsObj[spec.Key] = v
	}
	doc := configBackupExport{
		Version:    backupFormatVersion,
		ExportedAt: time.Now().UTC(),
		Settings:   settingsObj,
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return 1, fmt.Errorf("编码配置: %w", err)
	}
	data = append(data, '\n')
	if path == "" || path == "-" {
		if _, err := e.stdout.Write(data); err != nil {
			return 1, err
		}
		return 0, nil
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return 1, fmt.Errorf("写入 %s: %w", path, err)
	}
	fmt.Fprintf(e.stdout, "已导出配置到 %s\n", path)
	return 0, nil
}

func (e *env) cmdImport(rest []string) (int, error) {
	if len(rest) != 1 {
		return 2, errors.New("import 需要一个配置文件路径（使用 - 读取 stdin）")
	}
	path := rest[0]
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(io.LimitReader(e.stdin, backupFileMaxBytes+1))
	} else {
		fi, statErr := os.Stat(path)
		if statErr != nil {
			return 1, fmt.Errorf("读取 %s: %w", path, statErr)
		}
		if fi.Size() > backupFileMaxBytes {
			return 1, fmt.Errorf("配置文件过大: %d 字节", fi.Size())
		}
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return 1, fmt.Errorf("读取配置: %w", err)
	}
	if len(data) > backupFileMaxBytes {
		return 1, errors.New("配置文件过大")
	}
	var doc configBackupImport
	if err := json.Unmarshal(data, &doc); err != nil {
		return 1, fmt.Errorf("解析配置 JSON: %w", err)
	}
	if doc.Version != backupFormatVersion {
		return 1, fmt.Errorf("不支持的配置备份版本: %d（期望 %d）", doc.Version, backupFormatVersion)
	}
	if doc.Settings == nil {
		return 1, errors.New("配置文件缺少 settings 字段")
	}
	if err := e.loadSettings(); err != nil {
		return 1, err
	}
	touched := make(map[string]bool, len(doc.Settings))
	var unknown []string
	for key, raw := range doc.Settings {
		spec, ok := settingsFieldByName(key)
		if !ok {
			unknown = append(unknown, key)
			continue
		}
		val, err := jsonValueToString(spec.Kind, raw)
		if err != nil {
			return 1, fmt.Errorf("%s: %w", spec.Key, err)
		}
		if err := spec.Set(e, val); err != nil {
			return 1, err
		}
		touched[spec.Key] = true
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		fmt.Fprintf(e.stderr, "警告: 忽略未知配置项: %s\n", strings.Join(unknown, ", "))
	}
	if err := validateCrossFields(&e.cur, touched); err != nil {
		return 1, err
	}
	if err := e.saveSettings(); err != nil {
		return 1, err
	}
	if err := e.loadSettings(); err != nil {
		return 1, err
	}
	if e.opts.jsonOut {
		return e.outputSpecs(settingsField)
	}
	fmt.Fprintln(e.stdout, "已导入配置。")
	e.printRestartHint()
	return 0, nil
}

type oauthBindingView struct {
	Provider string `json:"provider"`
	Subject  string `json:"subject"`
	Username string `json:"username"`
}

func (e *env) cmdOAuthBindings(rest []string) (int, error) {
	if len(rest) > 0 {
		return 2, errors.New("oauth-bindings 不接受参数")
	}
	views, err := e.oauthBindingViews()
	if err != nil {
		return 1, err
	}
	if e.opts.jsonOut {
		return 0, writeJSON(e.stdout, map[string]any{"bindings": views})
	}
	if len(views) == 0 {
		fmt.Fprintln(e.stdout, "（暂无 OAuth 绑定）")
		return 0, nil
	}
	for _, v := range views {
		fmt.Fprintf(e.stdout, "%s\t%s\t%s\n", v.Provider, v.Subject, v.Username)
	}
	return 0, nil
}

func (e *env) cmdUnbindOAuth(rest []string) (int, error) {
	if len(rest) != 2 {
		return 2, errors.New("unbind-oauth 需要 <provider> <subject> 两个参数")
	}
	if err := e.deleteOAuthBinding(rest[0], rest[1]); err != nil {
		return 1, err
	}
	if e.opts.jsonOut {
		return 0, writeJSON(e.stdout, map[string]bool{"ok": true})
	}
	fmt.Fprintf(e.stdout, "已解绑 %s / %s\n", rest[0], rest[1])
	return 0, nil
}

// oauthBindingViews 读取全部 OAuth 身份绑定；实时模式走引擎 RPC，离线读 auth.sqlite。
func (e *env) oauthBindingViews() ([]oauthBindingView, error) {
	views := make([]oauthBindingView, 0)
	if cli := e.engineClient(); cli != nil {
		res, err := cli.OAuthBindingList()
		if err != nil {
			return nil, err
		}
		for _, b := range res.Bindings {
			views = append(views, oauthBindingView{
				Provider: b.Provider,
				Subject:  b.Subject,
				Username: b.Username,
			})
		}
	} else {
		db, err := e.authDB(false)
		if err != nil {
			return nil, err
		}
		if db != nil {
			ids, err := db.ListIdentities()
			if err != nil {
				return nil, err
			}
			users := make(map[string]string)
			for _, id := range ids {
				name, ok := users[id.UserID]
				if !ok {
					u, err := db.GetUserByID(id.UserID)
					if err == nil && u != nil {
						name = u.Username
					}
					users[id.UserID] = name
				}
				views = append(views, oauthBindingView{
					Provider: id.Provider,
					Subject:  id.Subject,
					Username: name,
				})
			}
		}
	}
	sort.Slice(views, func(i, j int) bool {
		if views[i].Provider != views[j].Provider {
			return views[i].Provider < views[j].Provider
		}
		return views[i].Subject < views[j].Subject
	})
	return views, nil
}

// deleteOAuthBinding 解绑一条 OAuth 身份。
func (e *env) deleteOAuthBinding(provider, subject string) error {
	if cli := e.engineClient(); cli != nil {
		return cli.OAuthBindingDelete(api.OAuthBindingDelete{
			Provider: provider,
			Subject:  subject,
		})
	}
	db, err := e.authDB(false)
	if err != nil {
		return err
	}
	if db == nil {
		return errors.New("认证库不存在（远程服务尚未配置）")
	}
	return db.DeleteIdentity(provider, subject)
}

// clearSourceProfiles 清空自适应学习到的源画像。
func (e *env) clearSourceProfiles() error {
	if cli := e.engineClient(); cli != nil {
		return cli.ResetSourceProfiles()
	}
	if err := e.openStore(); err != nil {
		return err
	}
	return e.st.ClearSourceProfiles()
}

func unknownKeyError(key string) error {
	return fmt.Errorf("未知配置项 %q（可用 `lgdm config keys` 查看全部配置项）", key)
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("输出 JSON: %w", err)
	}
	return nil
}

func formatValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		if x == "" {
			return `""`
		}
		if strings.TrimSpace(x) != x || strings.ContainsAny(x, "\n\r\t") || hasControlByte(x) {
			return strconv.Quote(x)
		}
		return x
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case json.Number:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}

func hasControlByte(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func jsonValueToString(kind fieldKind, raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	switch kind {
	case kindString, kindEnum:
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", fmt.Errorf("期望字符串，收到 %s", trimmed)
		}
		return s, nil
	case kindBool:
		var b bool
		if err := json.Unmarshal(trimmed, &b); err != nil {
			return "", fmt.Errorf("期望布尔值，收到 %s", trimmed)
		}
		return strconv.FormatBool(b), nil
	case kindInt, kindInt64, kindFloat:
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return "", fmt.Errorf("期望数字，收到 %s", trimmed)
		}
		n, ok := v.(json.Number)
		if !ok {
			return "", fmt.Errorf("期望数字，收到 %s", trimmed)
		}
		return n.String(), nil
	default:
		return "", fmt.Errorf("未知字段类型 %q", kind)
	}
}
