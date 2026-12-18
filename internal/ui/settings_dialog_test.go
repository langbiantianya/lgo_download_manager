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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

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

	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil) }, 900, 700)
	tt.Frame()

	for _, label := range []func() string{
		locales.SettingsTabGeneral,
		locales.SettingsTabDownload,
		locales.SettingsTabLimit,
		locales.SettingsTabNetwork,
		locales.SettingsTabBittorrent,
		locales.SettingsTabAdaptive,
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

// TestBuildSettingsContent_BTConcurrencyTogether 锁定 BT 页签不再出现
// 与下载页重复的“同时下载任务数”,也不承载已迁往「限速」页的限速项;
// BT 页只保留 BT 专属配置（同时做种、连接数、DHT/PEX、Tracker 等）。
func TestBuildSettingsContent_BTConcurrencyTogether(t *testing.T) {
	settingsTestLocale(t, "zh-Hans")
	settingsTestSettings(t, api.Settings{DefaultSaveDir: "/tmp"})

	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil) }, 900, 900)
	if err := tt.Click(locales.SettingsTabBittorrent()); err != nil {
		t.Fatalf("click bittorrent tab: %v", err)
	}
	tt.Frame()

	for _, label := range []func() string{
		locales.SettingsLabelBtMaxSeeding,
		locales.SettingsLabelBtPeers,
		locales.SettingsLabelBtDHT,
		locales.SettingsLabelBtSeeding,
		locales.SettingsLabelBtTrackers,
	} {
		if !tt.HasText(label()) {
			t.Errorf("BT pane is missing %q", label())
		}
	}
	for _, label := range []func() string{
		locales.SettingsLabelMaxConcurrent,
		locales.SettingsLabelBtDownloadLimit,
		locales.SettingsLabelBtUploadLimit,
	} {
		if tt.HasText(label()) {
			t.Errorf("BT pane still shows moved/merged setting %q", label())
		}
	}
	for _, text := range tt.Texts() {
		if strings.HasPrefix(text, "BT ") || strings.HasPrefix(text, "BT-") {
			t.Errorf("BT settings label %q still carries the BT prefix", text)
		}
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
		api.SortCreatedDesc:  locales.SettingsSortCreatedDesc,
		api.SortCreatedAsc:   locales.SettingsSortCreatedAsc,
		api.SortNameAsc:      locales.SettingsSortNameAsc,
		api.SortNameDesc:     locales.SettingsSortNameDesc,
		api.SortSizeDesc:     locales.SettingsSortSizeDesc,
		api.SortSizeAsc:      locales.SettingsSortSizeAsc,
		api.SortProgressDesc: locales.SettingsSortProgressDesc,
		api.SortProgressAsc:  locales.SettingsSortProgressAsc,
		api.SortSpeedDesc:    locales.SettingsSortSpeedDesc,
		api.SortSpeedAsc:     locales.SettingsSortSpeedAsc,
		api.SortPriorityDesc: locales.SettingsSortPriorityDesc,
		api.SortStatusAsc:    locales.SettingsSortStatusAsc,
		api.SortStatusDesc:   locales.SettingsSortStatusDesc,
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
