// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"slices"
	"testing"

	"lgo_download_manager/locales"
)

// TestApplyConfiguredLanguageHandsOverToMygo 锁定「设置里的语言交给
// mygo.App.SetLocale」这条链路,包括空字符串。
//
// 空字符串是 mygo 的「跟随系统语言」,它和「还没设置过」长得一样,所以
// 去重必须能区分这两者:第一次调用即使目标是 "" 也必须真的调 SetLocale,
// 否则 mygo 会继续用它自己持久化的文件里的旧语言。
func TestApplyConfiguredLanguageHandsOverToMygo(t *testing.T) {
	prev := setAppLocale
	t.Cleanup(func() {
		setAppLocale = prev
		appliedLocale.Store(nil)
	})

	var got []string
	setAppLocale = func(tag string) { got = append(got, tag) }
	appliedLocale.Store(nil)

	// 首次调用:即使目标是空字符串(跟随系统)也要真的交出去。
	applyConfiguredLanguage("")
	if len(got) != 1 || got[0] != "" {
		t.Fatalf("首次 SetLocale 调用 = %v, want [\"\"](跟随系统也必须交出去)", got)
	}

	// 重复调用同一语言:去重,不再写 mygo 的持久化文件。
	applyConfiguredLanguage("")
	if len(got) != 1 {
		t.Fatalf("重复调用后 SetLocale 调用 = %v, want 仍然只有 1 次", got)
	}

	// 语种简写折叠到目录里的规范标签。
	applyConfiguredLanguage("en-US")
	if len(got) != 2 || got[1] != "en" {
		t.Fatalf("SetLocale 调用 = %v, want 第二次为 en", got)
	}

	// 目录里没有的语言:退回「跟随系统」,而不是把非法标签丢给 SetLocale
	// (它对非法标签会 panic)。
	applyConfiguredLanguage("totally-invalid-tag")
	if len(got) != 3 || got[2] != "" {
		t.Fatalf("SetLocale 调用 = %v, want 第三次为 \"\"(跟随系统)", got)
	}
}

// TestOrderedLanguages 锁定语言下拉框的展示顺序:源语言 zh-Hans 在最前,
// 其余按 languageOrder 的固定次序,不跟着目录文件的嵌入顺序
// (i18n.Languages() 实际返回的 zh-Hans, de, en, ja, ru, zh-Hant)。
func TestOrderedLanguages(t *testing.T) {
	got := orderedLanguages()
	want := []string{"zh-Hans", "zh-Hant", "en", "ja", "de", "ru"}
	if !slices.Equal(got, want) {
		t.Fatalf("orderedLanguages() = %v, want %v", got, want)
	}
	// 顺序应与目录语言集合一一对应,不多不少。
	have := locales.Catalog.Languages()
	a, b := slices.Clone(got), slices.Clone(have)
	slices.Sort(a)
	slices.Sort(b)
	if !slices.Equal(a, b) {
		t.Fatalf("orderedLanguages() 与目录语言集合不一致: %v vs %v", got, have)
	}
}
