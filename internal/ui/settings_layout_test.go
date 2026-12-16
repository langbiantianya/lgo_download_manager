// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// renderSettingsTab 构造设置内容并切到指定页签,返回测试器。
func renderSettingsTab(t *testing.T, s api.Settings, tab func() string) *ui.Tester {
	t.Helper()
	settingsTestLocale(t, "zh-Hans")
	settingsTestSettings(t, s)
	tt := ui.NewTester(func() { buildSettingsContent(nil, nil, nil) }, 1000, 1200)
	tt.Frame()
	if err := tt.Click(tab()); err != nil {
		t.Fatalf("click tab %q: %v", tab(), err)
	}
	tt.Frame()
	return tt
}

// TestSettingsTabs_ClassifyLimitsAndAdaptive 锁定设置页的新分类：
//   - 「下载」页保留通用下载项与合并后的同时下载任务数；
//   - 「限速」页集中所有 HTTP/BT 限速与带宽预算参数；
//   - 「BitTorrent」页只保留 BT 专属配置；
//   - 「自适应」页集中自适应总开关与各阶段选项。
func TestSettingsTabs_ClassifyLimitsAndAdaptive(t *testing.T) {
	s := api.Settings{
		DefaultSaveDir:      "/tmp",
		AdaptiveEnabled:     true,
		AdaptiveConcurrency: true,
		BandwidthBroker:     true,
	}

	download := renderSettingsTab(t, s, locales.SettingsTabDownload)
	for _, label := range []func() string{
		locales.SettingsLabelSaveDir,
		locales.SettingsLabelThreads,
		locales.SettingsLabelMaxConcurrent,
		locales.SettingsLabelMinChunk,
	} {
		if !download.HasText(label()) {
			t.Errorf("download pane is missing %q", label())
		}
	}
	if download.HasText(locales.SettingsLabelDownloadLimit()) {
		t.Errorf("download pane still shows %q", locales.SettingsLabelDownloadLimit())
	}
	if download.HasText(locales.SettingsLabelAdaptiveEnabled()) {
		t.Errorf("download pane still shows %q", locales.SettingsLabelAdaptiveEnabled())
	}

	limit := renderSettingsTab(t, s, locales.SettingsTabLimit)
	for _, label := range []func() string{
		locales.SettingsLabelDownloadLimit,
		locales.SettingsLabelBandwidthBroker,
		locales.SettingsLabelBandwidthBTDownloadWeight,
		locales.SettingsLabelBandwidthBTUploadWeight,
		locales.SettingsLabelBandwidthSchedule,
	} {
		if !limit.HasText(label()) {
			t.Errorf("limit pane is missing %q", label())
		}
	}
	// 三类限速已合并为单一「全局限速」，旧的独立 BT 限速入口不再出现。
	for _, label := range []func() string{
		locales.SettingsLabelBtDownloadLimit,
		locales.SettingsLabelBtUploadLimit,
	} {
		if limit.HasText(label()) {
			t.Errorf("limit pane still shows merged limit option %q", label())
		}
	}

	bt := renderSettingsTab(t, s, locales.SettingsTabBittorrent)
	for _, label := range []func() string{
		locales.SettingsLabelBtPort,
		locales.SettingsLabelBtMaxSeeding,
		locales.SettingsLabelBtPeers,
	} {
		if !bt.HasText(label()) {
			t.Errorf("BT pane is missing %q", label())
		}
	}
	for _, label := range []func() string{
		locales.SettingsLabelMaxConcurrent,
		locales.SettingsLabelBtDownloadLimit,
		locales.SettingsLabelBtUploadLimit,
	} {
		if bt.HasText(label()) {
			t.Errorf("BT pane still shows merged/moved setting %q", label())
		}
	}

	adaptive := renderSettingsTab(t, s, locales.SettingsTabAdaptive)
	for _, label := range []func() string{
		locales.SettingsLabelAdaptiveEnabled,
		locales.SettingsLabelAdaptiveConcurrency,
		locales.SettingsLabelAdaptiveMinConcurrency,
		locales.SettingsLabelAdaptiveMaxConcurrency,
		locales.SettingsLabelAdaptiveRetry,
		locales.SettingsLabelMultiSource,
		locales.SettingsLabelResetSourceProfiles,
	} {
		if !adaptive.HasText(label()) {
			t.Errorf("adaptive pane is missing %q", label())
		}
	}
}

// TestSettingsTabs_HideIneffectiveAdaptiveOptions 锁定自适应配置的显隐：
// 总开关关闭时所有子选项/带宽预算配置都隐藏；自适应并发关闭时并发
// 上下限隐藏；带宽预算关闭时权重与时段限速表隐藏。
func TestSettingsTabs_HideIneffectiveAdaptiveOptions(t *testing.T) {
	t.Run("adaptive off", func(t *testing.T) {
		s := api.Settings{DefaultSaveDir: "/tmp"}
		adaptive := renderSettingsTab(t, s, locales.SettingsTabAdaptive)
		if !adaptive.HasText(locales.SettingsLabelAdaptiveEnabled()) {
			t.Error("adaptive total switch should stay visible when off")
		}
		for _, label := range []func() string{
			locales.SettingsLabelAdaptiveConcurrency,
			locales.SettingsLabelAdaptiveMinConcurrency,
			locales.SettingsLabelAdaptiveMaxConcurrency,
			locales.SettingsLabelAdaptiveRetry,
			locales.SettingsLabelMultiSource,
			locales.SettingsLabelResetSourceProfiles,
		} {
			if adaptive.HasText(label()) {
				t.Errorf("adaptive pane shows ineffective option %q while adaptive is off", label())
			}
		}

		limit := renderSettingsTab(t, s, locales.SettingsTabLimit)
		if !limit.HasText(locales.SettingsLabelDownloadLimit()) {
			t.Errorf("fixed limit %q should stay visible while adaptive is off", locales.SettingsLabelDownloadLimit())
		}
		for _, label := range []func() string{
			locales.SettingsLabelBandwidthBroker,
			locales.SettingsLabelBandwidthBTDownloadWeight,
			locales.SettingsLabelBandwidthBTUploadWeight,
			locales.SettingsLabelBandwidthSchedule,
		} {
			if limit.HasText(label()) {
				t.Errorf("limit pane shows ineffective option %q while adaptive is off", label())
			}
		}
	})

	t.Run("adaptive on concurrency off broker off", func(t *testing.T) {
		s := api.Settings{
			DefaultSaveDir:      "/tmp",
			AdaptiveEnabled:     true,
			AdaptiveConcurrency: false,
			BandwidthBroker:     false,
		}
		adaptive := renderSettingsTab(t, s, locales.SettingsTabAdaptive)
		for _, label := range []func() string{
			locales.SettingsLabelAdaptiveConcurrency,
			locales.SettingsLabelAdaptiveRetry,
			locales.SettingsLabelMultiSource,
			locales.SettingsLabelResetSourceProfiles,
		} {
			if !adaptive.HasText(label()) {
				t.Errorf("adaptive pane is missing %q", label())
			}
		}
		for _, label := range []func() string{
			locales.SettingsLabelAdaptiveMinConcurrency,
			locales.SettingsLabelAdaptiveMaxConcurrency,
		} {
			if adaptive.HasText(label()) {
				t.Errorf("adaptive pane shows %q while adaptive concurrency is off", label())
			}
		}

		limit := renderSettingsTab(t, s, locales.SettingsTabLimit)
		if !limit.HasText(locales.SettingsLabelBandwidthBroker()) {
			t.Error("limit pane should show bandwidth broker switch when adaptive is on")
		}
		for _, label := range []func() string{
			locales.SettingsLabelBandwidthBTDownloadWeight,
			locales.SettingsLabelBandwidthBTUploadWeight,
			locales.SettingsLabelBandwidthSchedule,
		} {
			if limit.HasText(label()) {
				t.Errorf("limit pane shows %q while bandwidth broker is off", label())
			}
		}
	})
}

// TestSettingsPageAlignsLegacyBTConcurrencyOnOpen 锁定旧数据里的独立
// BT 并发上限在打开设置页时对齐到合并后的“同时下载任务数”，避免
// 界面显示一个值而后台仍按旧值限制 BT。
func TestSettingsPageAlignsLegacyBTConcurrencyOnOpen(t *testing.T) {
	settingsTestLocale(t, "zh-Hans")
	settingsTestSettings(t, api.Settings{
		DefaultSaveDir:  "/tmp",
		MaxConcurrent:   4,
		BTMaxConcurrent: 2,
	})

	svc := &recordingSvc{}
	tt := ui.NewTester(func() { buildSettingsContent(svc, nil, nil) }, 900, 700)
	tt.Frame()
	tt.Frame()
	if GlobalSettings.BTMaxConcurrent != 4 {
		t.Fatalf("BTMaxConcurrent = %d, want aligned to 4", GlobalSettings.BTMaxConcurrent)
	}
	if got := svc.saved.Load(); got != 1 {
		t.Fatalf("SaveSettings calls = %d, want 1 after alignment", got)
	}
}

// TestNewMaxConcurrentSignalSyncsBT 锁定合并后的“同时下载任务数”：
// 修改一个字段会同步写入 MaxConcurrent 与 BTMaxConcurrent，避免 BT
// 侧仍残留旧上限；非法输入不采纳。
func TestNewMaxConcurrentSignalSyncsBT(t *testing.T) {
	settingsTestSettings(t, api.Settings{
		DefaultSaveDir:  "/tmp",
		MaxConcurrent:   3,
		BTMaxConcurrent: 2,
	})

	var persisted atomic.Int32
	var sig *ui.Signal[string]
	tt := ui.NewTester(func() {
		sig = newMaxConcurrentSignal(func() { persisted.Add(1) })
	}, 320, 80)
	tt.Frame()
	tt.Frame()
	if got := sig.Peek(); got != "3" {
		t.Fatalf("initial max concurrent text = %q, want 3", got)
	}

	sig.Set("5")
	tt.Frame()
	tt.Frame()
	if GlobalSettings.MaxConcurrent != 5 || GlobalSettings.BTMaxConcurrent != 5 {
		t.Fatalf("max concurrent = %d/%d, want 5/5",
			GlobalSettings.MaxConcurrent, GlobalSettings.BTMaxConcurrent)
	}
	if got := persisted.Load(); got != 1 {
		t.Fatalf("persist calls = %d, want 1", got)
	}

	sig.Set("0")
	tt.Frame()
	tt.Frame()
	if GlobalSettings.MaxConcurrent != 5 || GlobalSettings.BTMaxConcurrent != 5 {
		t.Fatalf("invalid input changed concurrency to %d/%d",
			GlobalSettings.MaxConcurrent, GlobalSettings.BTMaxConcurrent)
	}
	if got := persisted.Load(); got != 1 {
		t.Fatalf("invalid input persisted, calls = %d, want 1", got)
	}
}

// TestSettingsPageAlignsLegacySpeedLimitOnOpen 锁定旧数据里分开保存的
// HTTP/FTP、BT 下载、BT 上传限速在打开设置页时迁移到唯一权威字段
// DownloadLimitKiB，并清空旧的 BT 独立限速字段。
func TestSettingsPageAlignsLegacySpeedLimitOnOpen(t *testing.T) {
	settingsTestLocale(t, "zh-Hans")
	settingsTestSettings(t, api.Settings{
		DefaultSaveDir:     "/tmp",
		MaxConcurrent:      3,
		BTMaxConcurrent:    3,
		DownloadLimitKiB:   200,
		BTDownloadLimitKiB: 100,
		BTUploadLimitKiB:   50,
	})

	svc := &recordingSvc{}
	tt := ui.NewTester(func() { buildSettingsContent(svc, nil, nil) }, 900, 700)
	tt.Frame()
	tt.Frame()
	if GlobalSettings.DownloadLimitKiB != 200 ||
		GlobalSettings.BTDownloadLimitKiB != 0 || GlobalSettings.BTUploadLimitKiB != 0 {
		t.Fatalf("limits = %d/%d/%d, want 200/0/0 migrated",
			GlobalSettings.DownloadLimitKiB, GlobalSettings.BTDownloadLimitKiB,
			GlobalSettings.BTUploadLimitKiB)
	}
	if got := svc.saved.Load(); got != 1 {
		t.Fatalf("SaveSettings calls = %d, want 1 after alignment", got)
	}
}

// TestEffectiveGlobalLimitKiB 锁定旧数据合并规则的优先级：HTTP/FTP 总限速
// 已设置时以它为准；否则取 BT 两项中的最大值，全部为 0 表示不限速。
func TestEffectiveGlobalLimitKiB(t *testing.T) {
	cases := []struct {
		name string
		s    api.Settings
		want int
	}{
		{"prefer http total", api.Settings{DownloadLimitKiB: 200, BTDownloadLimitKiB: 100, BTUploadLimitKiB: 50}, 200},
		{"fallback bt download", api.Settings{BTDownloadLimitKiB: 300, BTUploadLimitKiB: 50}, 300},
		{"fallback bt upload", api.Settings{BTUploadLimitKiB: 80}, 80},
		{"all unset", api.Settings{}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := effectiveGlobalLimitKiB(tc.s); got != tc.want {
				t.Fatalf("effectiveGlobalLimitKiB = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestGlobalSpeedLimitWritesCanonicalField 锁定「全局限速」输入只写
// 唯一权威字段 DownloadLimitKiB，并清零旧的 BT 独立限速字段（保证设为
// 0 不限速时旧数据不会把它兜底回来）；非法输入不采纳。
func TestGlobalSpeedLimitWritesCanonicalField(t *testing.T) {
	settingsTestSettings(t, api.Settings{
		DownloadLimitKiB:   128,
		BTDownloadLimitKiB: 128,
		BTUploadLimitKiB:   128,
	})

	var persisted atomic.Int32
	var sig *ui.Signal[string]
	tt := ui.NewTester(func() {
		sig = newSpeedLimitSignal(func() { persisted.Add(1) })
	}, 320, 80)
	tt.Frame()
	tt.Frame()
	if got := sig.Peek(); got != "128" {
		t.Fatalf("initial speed limit text = %q, want 128", got)
	}

	sig.Set("512")
	tt.Frame()
	tt.Frame()
	if GlobalSettings.DownloadLimitKiB != 512 ||
		GlobalSettings.BTDownloadLimitKiB != 0 || GlobalSettings.BTUploadLimitKiB != 0 {
		t.Fatalf("limits = %d/%d/%d, want 512/0/0",
			GlobalSettings.DownloadLimitKiB, GlobalSettings.BTDownloadLimitKiB,
			GlobalSettings.BTUploadLimitKiB)
	}
	if got := persisted.Load(); got != 1 {
		t.Fatalf("persist calls = %d, want 1", got)
	}

	sig.Set("0")
	tt.Frame()
	tt.Frame()
	if GlobalSettings.DownloadLimitKiB != 0 || GlobalSettings.BTDownloadLimitKiB != 0 ||
		GlobalSettings.BTUploadLimitKiB != 0 {
		t.Fatalf("zero limit = %d/%d/%d, want 0/0/0 (unlimited)",
			GlobalSettings.DownloadLimitKiB, GlobalSettings.BTDownloadLimitKiB,
			GlobalSettings.BTUploadLimitKiB)
	}
	if got := persisted.Load(); got != 2 {
		t.Fatalf("persist calls = %d, want 2", got)
	}

	sig.Set("not-a-number")
	tt.Frame()
	tt.Frame()
	if GlobalSettings.DownloadLimitKiB != 0 {
		t.Fatalf("invalid input changed limit to %d", GlobalSettings.DownloadLimitKiB)
	}
	if got := persisted.Load(); got != 2 {
		t.Fatalf("invalid input persisted, calls = %d, want 2", got)
	}
}
