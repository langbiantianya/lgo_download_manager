// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件已随 internal/ui 从 Fyne 迁移到 mygo。迁移时删掉了以下无法等价
// 表达的用例:
//   - 直接断言 *container.AppTabs / *widget.Form 的内部结构:mygo 没有
//     对应的可检查控件树,改成用 ui.NewTester 断言可见文案与页签惰性构建。
//   - TestApplyLanguage_SuppressesSettingsPersistDuringRebuild:它依赖
//     NewMainWindow 建出 Fyne 窗口后再重建设置页,而 mygo.NewWindow 只能在
//     App 就绪后调用,单元测试里没有 App。抑制语义由 settingsPersist 的
//     纯函数用例覆盖。

package ui

import (
	"errors"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// recordingSvc 统计 SaveSettings 调用次数。其余 rpc.Client 方法由
// nopClient 给出无害默认值。
type recordingSvc struct {
	nopClient
	saved atomic.Int32
}

func (r *recordingSvc) SaveSettings(_ api.Settings) error {
	r.saved.Add(1)
	return nil
}

// settingsTestLocale 固定 i18n.Locale() 返回的语言并在用例结束后还原,
// 避免污染其它用例。
func settingsTestLocale(t *testing.T, tag string) {
	t.Helper()
	i18n.SetLocaleFunc(func() string { return tag })
	t.Cleanup(func() { i18n.SetLocaleFunc(nil) })
}

// settingsTestSettings 保存并还原 GlobalSettings。
func settingsTestSettings(t *testing.T, s api.Settings) {
	t.Helper()
	prev := GlobalSettings
	GlobalSettings = s
	t.Cleanup(func() { GlobalSettings = prev })
}

// exactTextCount 统计当前画面中完全匹配的文案节点数量：部分设置项在
// 移除「BT」前缀后与其它页签的文案相同，只能靠出现次数区分是否重复。
func exactTextCount(tt *ui.Tester, s string) int {
	n := 0
	for _, text := range tt.Texts() {
		if text == s {
			n++
		}
	}
	return n
}

// TestSettingsPersist_SuppressBlocks 回归测试。
//
// 切语言后 applyLanguage 重建设置页期间,persist 收到 suppressPersist()==true
// 时必须直接返回,否则 SaveSettings → SetLanguage → MsgLanguage →
// applyLanguage → SaveSettings 会形成无限循环。
func TestSettingsPersist_SuppressBlocks(t *testing.T) {
	svc := &recordingSvc{}
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp"})

	var onChangeCalls atomic.Int32
	settingsPersist(svc, func() { onChangeCalls.Add(1) }, func() bool { return true })
	if got := svc.saved.Load(); got != 0 {
		t.Fatalf("SaveSettings called %d times while suppressed (would loop)", got)
	}
	if got := onChangeCalls.Load(); got != 0 {
		t.Fatalf("onChange called %d times while suppressed", got)
	}
}

// TestSettingsPersist_NilSuppressAllowsWrites 边界:suppressPersist 为 nil
// 时 persist 必须正常落盘——suppress 不能成为永远屏蔽的副作用。
func TestSettingsPersist_NilSuppressAllowsWrites(t *testing.T) {
	svc := &recordingSvc{}
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp"})

	settingsPersist(svc, nil, nil)
	if got := svc.saved.Load(); got != 1 {
		t.Fatalf("SaveSettings called %d times with nil suppress, want 1", got)
	}

	settingsPersist(svc, nil, func() bool { return true })
	if got := svc.saved.Load(); got != 1 {
		t.Fatalf("SaveSettings called %d times after setting suppress, want still 1", got)
	}

	settingsPersist(svc, nil, func() bool { return false })
	if got := svc.saved.Load(); got != 2 {
		t.Fatalf("SaveSettings called %d times after clearing suppress, want 2", got)
	}
}

// TestSettingsPersist_NilSvcIsSafe 防御:svc=nil 时不能 panic。
func TestSettingsPersist_NilSvcIsSafe(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("settingsPersist panicked with nil svc: %v", r)
		}
	}()
	settingsPersist(nil, nil, nil)
}

// TestBuildSettingsContent_CategorizedTabs 锁定设置页的分类结构:页签
// 各自独立,且页签内容惰性创建——切换页签之前下载页的控件根本不存在。
func TestBuildSettingsContent_CategorizedTabs(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp"})

	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil, nil) }, 900, 700)
	tt.Frame()

	for _, label := range []func() string{
		locales.SettingsTabGeneral,
		locales.SettingsTabDownload,
		locales.SettingsTabLimit,
		locales.SettingsTabNetwork,
		locales.SettingsTabBittorrent,
		locales.SettingsTabAdaptive,
		locales.SettingsTabAbout,
	} {
		if !tt.HasText(label()) {
			t.Errorf("tab %q is not shown", label())
		}
	}

	// 初始只构建「通用」页:下载页的控件还没被创建。
	if !tt.HasText(locales.SettingsLabelLanguage()) {
		t.Error("general pane is not the initially built one")
	}
	if tt.HasText(locales.SettingsLabelSaveDir()) {
		t.Error("download pane was built before its tab was chosen")
	}

	// 切到下载页:控件此时才创建并可见。
	if err := tt.Click(locales.SettingsTabDownload()); err != nil {
		t.Fatalf("click download tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText(locales.SettingsLabelSaveDir()) {
		t.Error("download pane was not built after choosing its tab")
	}
}

// TestBuildSettingsContent_BTConcurrencyTogether 锁定 BT 页签承载独立的
// BT 并发上限，不承载普通全局并发上限与已迁往「限速」页的限速项；
// BT 页只保留 BT 专属配置（并发、同时做种、连接数、DHT/PEX、Tracker 等）。
func TestBuildSettingsContent_BTConcurrencyTogether(t *testing.T) {
	settingsTestLocale(t, "zh-Hans")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp"})

	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil, nil) }, 900, 900)
	if err := tt.Click(locales.SettingsTabBittorrent()); err != nil {
		t.Fatalf("click bittorrent tab: %v", err)
	}
	tt.Frame()

	for _, label := range []func() string{
		locales.SettingsLabelBtMaxConcurrent,
		locales.SettingsLabelBtMaxSeeding,
		locales.SettingsLabelBtPeers,
		locales.SettingsLabelBtDHT,
		locales.SettingsLabelBtSeeding,
		locales.SettingsLabelBtTrackers,
	} {
		if !tt.HasExactText(label()) {
			t.Errorf("BT pane is missing %q", label())
		}
	}
	for _, label := range []func() string{
		locales.SettingsLabelBtDownloadLimit,
		locales.SettingsLabelBtUploadLimit,
	} {
		if tt.HasExactText(label()) {
			t.Errorf("BT pane still shows moved/merged setting %q", label())
		}
	}
	// BT 并发上限去掉了「BT」前缀，与全局并发上限文案相同；每个字段的
	// 文案在渲染树中出现次数相同，因此与其它 BT 独占字段比较次数，
	// 确认 BT 页只有 BT 字段、没有混入全局字段。
	want := exactTextCount(tt, locales.SettingsLabelBtPeers())
	if got := exactTextCount(tt, locales.SettingsLabelMaxConcurrent()); got != want {
		t.Errorf("BT pane shows %q %d times, want %d (single field)", locales.SettingsLabelMaxConcurrent(), got, want)
	}
}

// limitSwitchChecked 从无障碍树读取设置页「启用限速」开关的勾选状态。
// Field 的标签是独立文本节点，tester.Checked 会先命中文本而不是开关。
func limitSwitchChecked(t *testing.T, tt *ui.Tester) bool {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleSwitch, locales.TrayMenuLimit())
	if !ok {
		t.Fatalf("找不到启用限速开关，现有无障碍节点: %+v", tt.AccessAll())
	}
	return info.Checked
}

// TestSettingsLimitSwitchMatchesTray 验证设置页的「启用限速」开关只切换
// 是否应用限速配置：开启/关闭都不改动上下行限速数值，且每次只落盘一次。
func TestSettingsLimitSwitchMatchesTray(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{
		DefaultSaveDir:   "/tmp",
		LimitEnabled:     false,
		DownloadLimitKiB: 500,
		UploadLimitKiB:   200,
	})
	svc := &recordingSvc{}
	tt := ui.NewTester(func() { buildSettingsContent(svc, nil, nil, nil) }, 1000, 1200)
	tt.Frame()
	if err := tt.Click(locales.SettingsTabLimit()); err != nil {
		t.Fatalf("click limit tab: %v", err)
	}
	tt.Frame()
	if limitSwitchChecked(t, tt) {
		t.Fatal("LimitEnabled=false 时开关应为未勾选")
	}

	// 开启限速：保留已配置的数值不变，只打开开关。
	if err := tt.Click(locales.TrayMenuLimit()); err != nil {
		t.Fatalf("click limit switch on: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if !GlobalSettings.LimitEnabled {
		t.Fatal("开启限速后 LimitEnabled 应为 true")
	}
	if GlobalSettings.DownloadLimitKiB != 500 || GlobalSettings.UploadLimitKiB != 200 {
		t.Fatalf("开关不应改动限速配置: %d/%d, want 500/200",
			GlobalSettings.DownloadLimitKiB, GlobalSettings.UploadLimitKiB)
	}
	if got := svc.saved.Load(); got != 1 {
		t.Fatalf("SaveSettings calls = %d, want 1", got)
	}
	if !limitSwitchChecked(t, tt) {
		t.Fatal("开启后开关应勾选")
	}

	// 关闭限速：数值仍保留，只关闭开关。
	if err := tt.Click(locales.TrayMenuLimit()); err != nil {
		t.Fatalf("click limit switch off: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if GlobalSettings.LimitEnabled {
		t.Fatal("关闭限速后 LimitEnabled 应为 false")
	}
	if GlobalSettings.DownloadLimitKiB != 500 || GlobalSettings.UploadLimitKiB != 200 {
		t.Fatalf("关闭开关不应清零限速配置: %d/%d, want 500/200",
			GlobalSettings.DownloadLimitKiB, GlobalSettings.UploadLimitKiB)
	}
	if got := svc.saved.Load(); got != 2 {
		t.Fatalf("SaveSettings calls = %d, want 2", got)
	}
	if limitSwitchChecked(t, tt) {
		t.Fatal("关闭后开关应取消勾选")
	}
}

// TestSaveDirEntryRejectsEmpty 回归测试:下载目录输入框不接受空值。
//
// 空目录会让业务进程拿不到有效保存位置,所以清空输入时必须弹回上一个
// 有效值,并且不产生一次落盘。这里驱动的是输入框背后的信号,等价于用户
// 清空输入框。
func TestSaveDirEntryRejectsEmpty(t *testing.T) {
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp/dl"})

	var persisted atomic.Int32
	var dir *ui.Signal[string]
	tt := ui.NewTester(func() {
		_, d := newSaveDirEntry(func() { persisted.Add(1) })
		dir = d
	}, 320, 80)
	tt.Frame()
	if dir == nil {
		t.Fatal("save dir signal was not created")
	}
	if got := persisted.Load(); got != 0 {
		t.Fatalf("persist called %d times while building, want 0", got)
	}

	// 清空输入框。
	dir.Set("")
	tt.Frame()
	tt.Frame()
	if GlobalSettings.DefaultSaveDir != "/tmp/dl" {
		t.Fatalf("save dir = %q, want the previous value kept", GlobalSettings.DefaultSaveDir)
	}
	if dir.Peek() != "/tmp/dl" {
		t.Fatalf("entry text = %q, want the previous value restored", dir.Peek())
	}
	if got := persisted.Load(); got != 0 {
		t.Fatalf("persist called %d times for an empty dir, want 0", got)
	}

	// 合法的新值照常生效并落盘。
	dir.Set("/tmp/other")
	tt.Frame()
	if GlobalSettings.DefaultSaveDir != "/tmp/other" {
		t.Fatalf("save dir = %q, want /tmp/other", GlobalSettings.DefaultSaveDir)
	}
	if got := persisted.Load(); got != 1 {
		t.Fatalf("persist called %d times, want 1", got)
	}
}

// TestBuildLanguageSelect_DoesNotOverrideLocaleOnInit 回归测试。
//
// 构建下拉框只是「摆成当前语言」,不是用户操作:初始化阶段不得改动
// mygo 当前语言,否则「已切成英文的设置页打开后又变回中文」。
func TestBuildLanguageSelect_DoesNotOverrideLocaleOnInit(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{}) // 语言为空:匹配会落到 zh-Hans

	tt := ui.NewTester(func() { buildLanguageSelect(func() {}) }, 320, 120)
	tt.Frame()

	if got := i18n.Locale(); got != "en" {
		t.Fatalf("构建语言下拉框后 i18n.Locale() = %q，want en（初始化不得覆盖当前语言）", got)
	}
}

// TestLanguageSelectSwitchPersistsChosenLanguage 守住「用户切语言」这条
// 路径的语义:选中项写回 GlobalSettings.Language,且 persist 恰好调用一次。
// 通过点击下拉框选项驱动真实回调,而不是直接调内部函数。
//
// 本进程的语言切换由回调里的 mygo.App.SetLocale 完成——它需要真实的
// App 与主线程,无头单元测试里观察不到,这里不断言;此处只守设置写回
// 与「一次点击只落盘一次」。
func TestLanguageSelectSwitchPersistsChosenLanguage(t *testing.T) {
	settingsTestLocale(t, "zh-Hans")
	settingsTestSettings(t, api.Settings{Language: "zh-Hans"})

	var persists int
	tt := ui.NewTester(func() { buildLanguageSelect(func() { persists++ }) }, 320, 240)

	if err := tt.Click(i18n.Autonym("zh-Hans")); err != nil {
		t.Fatalf("open language select: %v", err)
	}
	enLbl := i18n.Autonym("en")
	if enLbl == "" {
		t.Fatal("前置条件不成立: 找不到英文的自描述标签")
	}
	if err := tt.Click(enLbl); err != nil {
		t.Fatalf("choose English: %v", err)
	}
	tt.Frame()

	if GlobalSettings.Language != "en" {
		t.Fatalf("GlobalSettings.Language = %q，期望 en", GlobalSettings.Language)
	}
	if persists != 1 {
		t.Fatalf("persist 调用 %d 次，期望恰好 1 次", persists)
	}
}

// TestBuildSettingsContent_RemotePaneFields 锁定「远程服务」页签的配置项：
// 开关、模式、监听地址/端口、TLS、状态、内置用户、OAuth 配置与绑定、
// 反代信任状态行都要在。
func TestBuildSettingsContent_RemotePaneFields(t *testing.T) {
	settingsTestLocale(t, "en")
	settingsTestSettings(t, api.Settings{
		DefaultSaveDir: "/tmp", RemoteHost: api.DefaultRemoteHost, RemotePort: api.DefaultRemotePort,
	})
	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil, nil) }, 1000, 1400)
	if err := tt.Click(locales.SettingsTabRemote()); err != nil {
		t.Fatalf("click remote tab: %v", err)
	}
	tt.Frame()

	for _, label := range []func() string{
		locales.SettingsRemoteEnableLabel,
		locales.SettingsRemoteModeLabel,
		locales.SettingsRemoteHostLabel,
		locales.SettingsRemotePortLabel,
		locales.SettingsRemoteTLSCertLabel,
		locales.SettingsRemoteTLSKeyLabel,
		locales.SettingsRemoteStatusLabel,
		locales.SettingsRemoteUserGroup,
		locales.SettingsRemoteUsernameLabel,
		locales.SettingsRemotePasswordLabel,
		locales.SettingsRemoteOAuthConfigLabel,
		locales.SettingsRemoteOAuthEnableLabel,
		locales.SettingsRemoteSaveOAuthBtn,
		locales.SettingsRemoteBindingsLabel,
		locales.SettingsRemoteBindingNone,
	} {
		if !tt.HasExactText(label()) {
			t.Errorf("remote pane is missing %q", label())
		}
	}
	// 未启用 OAuth 时不展开 client_id 等表单字段。
	if tt.HasExactText(locales.SettingsRemoteOAuthClientIDLabel()) {
		t.Error("oauth client_id field should be hidden when OAuth is disabled")
	}
	// 非 api_static 模式不显示静态目录输入。
	if tt.HasExactText(locales.SettingsRemoteStaticDirLabel()) {
		t.Error("static dir field should be hidden in api mode")
	}
	// 状态行：默认未启用。
	if !tt.HasExactText(locales.SettingsRemoteStatusStopped()) {
		t.Error("remote status line should show stopped when disabled")
	}
}

// TestIsLoopbackHostUI 表驱动：回环判定与引擎侧口径一致。
func TestIsLoopbackHostUI(t *testing.T) {
	loopback := []string{"", "localhost", "127.0.0.1", "::1", "127.0.0.2"}
	for _, h := range loopback {
		if !isLoopbackHostUI(h) {
			t.Errorf("isLoopbackHostUI(%q) = false, want true", h)
		}
	}
	for _, h := range []string{"0.0.0.0", "192.168.1.10", "::", "example.com", "10.0.0.1"} {
		if isLoopbackHostUI(h) {
			t.Errorf("isLoopbackHostUI(%q) = true, want false", h)
		}
	}
}

// TestSettingsPersist_SurfacesSaveErrorOnce 验证保存失败会弹给用户，且同一
// 错误连续出现只弹一次（远程端口占用等副作用错误不能只写日志）。
func TestSettingsPersist_SurfacesSaveErrorOnce(t *testing.T) {
	prevShow := showErrorDialog
	var shown []string
	showErrorDialog = func(_ *mygo.Window, cause error) {
		if cause != nil {
			shown = append(shown, cause.Error())
		}
	}
	t.Cleanup(func() {
		showErrorDialog = prevShow
		lastPersistErr = ""
	})
	lastPersistErr = ""
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp"})

	svc := &failingSaveSvc{err: errors.New("remotehttp: 监听 127.0.0.1:18710 失败: address already in use")}
	settingsPersist(svc, nil, nil)
	settingsPersist(svc, nil, nil) // 同一条错误不重复弹
	if len(shown) != 1 {
		t.Fatalf("error dialog shown %d times, want 1 (%v)", len(shown), shown)
	}
	// 错误变化后重新弹一次。
	svc.err = errors.New("remotehttp: 静态资源目录不可用")
	settingsPersist(svc, nil, nil)
	if len(shown) != 2 {
		t.Fatalf("error dialog shown %d times after error changed, want 2", len(shown))
	}
}

type failingSaveSvc struct {
	nopClient
	err error
}

func (f *failingSaveSvc) SaveSettings(api.Settings) error { return f.err }

// TestFormatSeedRatio 表驱动:分享率用最短十进制形式,不显示多余的 0。
func TestFormatSeedRatio(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{0, "0"},
		{1, "1"},
		{0.5, "0.5"},
		{2, "2"},
		{2.25, "2.25"},
		{-1, "-1"},
	}
	for _, c := range cases {
		if got := formatSeedRatio(c.in); got != c.want {
			t.Errorf("formatSeedRatio(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestProxyModeLabel 表驱动:三种模式各有标签,未知值退回 system。
func TestProxyModeLabel(t *testing.T) {
	settingsTestLocale(t, "zh-Hans")
	cases := []struct {
		mode api.ProxyMode
		want string
	}{
		{api.ProxyModeSystem, locales.SettingsProxyModeSystem()},
		{api.ProxyModeDisabled, locales.SettingsProxyModeDisabled()},
		{api.ProxyModeManual, locales.SettingsProxyModeManual()},
		{api.ProxyMode("unknown"), locales.SettingsProxyModeSystem()},
	}
	for _, c := range cases {
		if got, want := proxyModeLabel(c.mode), c.want; got != want {
			t.Errorf("proxyModeLabel(%q) = %q, want %q", c.mode, got, want)
		}
	}
}

// TestSortLabel 表驱动:每种排序都有标签,未知值退回 createdDesc。
func TestSortLabel(t *testing.T) {
	settingsTestLocale(t, "zh-Hans")
	bySort := map[api.TaskSort]func() string{
		api.SortCreatedDesc:   locales.SettingsSortCreatedDesc,
		api.SortCreatedAsc:    locales.SettingsSortCreatedAsc,
		api.SortNameAsc:       locales.SettingsSortNameAsc,
		api.SortNameDesc:      locales.SettingsSortNameDesc,
		api.SortCompletedDesc: locales.SettingsSortCompletedDesc,
		api.SortCompletedAsc:  locales.SettingsSortCompletedAsc,
	}
	for _, s := range api.AllTaskSorts() {
		want, ok := bySort[s]
		if !ok {
			t.Fatalf("no expected label for sort %q", s)
		}
		if got := sortLabel(s); got != want() {
			t.Errorf("sortLabel(%q) = %q, want %q", s, got, want())
		}
	}
	if got, want := sortLabel(api.TaskSort("unknown")), locales.SettingsSortCreatedDesc(); got != want {
		t.Errorf("sortLabel(unknown) = %q, want %q", got, want)
	}
}

// TestFormatRemainingTime 表驱动:0/负数是 "--",<60 用秒,<1h 用分,
// 再往上用「时+分」。
func TestFormatRemainingTime(t *testing.T) {
	settingsTestLocale(t, "zh-Hans")
	secs := func(n int) string {
		return locales.TimeSeconds(strconv.Itoa(n))
	}
	mins := func(n int) string {
		return locales.TimeMinutes(strconv.Itoa(n))
	}
	hours := func(h, m int) string {
		return locales.TimeHoursMinutes(strconv.Itoa(h), strconv.Itoa(m))
	}
	cases := []struct {
		in   int
		want string
	}{
		{-5, "--"},
		{0, "--"},
		{1, secs(1)},
		{59, secs(59)},
		{60, mins(1)},
		{3599, mins(59)},
		{3600, hours(1, 0)},
		{3661, hours(1, 1)},
	}
	for _, c := range cases {
		if got := formatRemainingTime(c.in); got != c.want {
			t.Errorf("formatRemainingTime(%d) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestDiskSpaceAt_EmptyPath 未设置保存目录时给出提示文案,而不是去查磁盘。
func TestDiskSpaceAt_EmptyPath(t *testing.T) {
	settingsTestLocale(t, "zh-Hans")
	if got, want := diskSpaceAt(""), locales.MainStatusDiskUnset(); got != want {
		t.Fatalf("diskSpaceAt(\"\") = %q, want %q", got, want)
	}
}
