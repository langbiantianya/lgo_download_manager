// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package store

import (
	"path/filepath"
	"testing"
)

// TestSettingsLogLevelRoundTrip 覆盖 log_level 列：旧行默认 info，保存后
// 重新打开数据库仍能读回用户设定的级别。
func TestSettingsLogLevelRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// 首次 Load 只插入占位行并返回零值；再次读取才拿到列缺省值。
	if _, err := s.LoadSettings(); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LoadSettings(); err != nil {
		t.Fatal(err)
	} else if got.LogLevel != "info" {
		t.Fatalf("default log level = %q, want info", got.LogLevel)
	}
	if err := s.SaveSettings(Settings{DefaultSaveDir: "/tmp/dl", LogLevel: "debug"}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, err := s2.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.LogLevel != "debug" {
		t.Fatalf("log level after reload = %q, want debug", got.LogLevel)
	}
}
