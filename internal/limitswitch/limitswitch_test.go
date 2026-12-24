// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package limitswitch

import (
	"testing"

	"lgo_download_manager/internal/api"
)

func TestToggleKeepsConfiguredLimits(t *testing.T) {
	cur := api.Settings{DownloadLimitKiB: 500, UploadLimitKiB: 200, BTDownloadLimitKiB: 11, BTUploadLimitKiB: 22}
	on := Toggle(cur)
	if !Enabled(on) || on.DownloadLimitKiB != 500 || on.UploadLimitKiB != 200 {
		t.Fatalf("启用限速不应改动配置: %+v", on)
	}
	if on.BTDownloadLimitKiB != 11 || on.BTUploadLimitKiB != 22 {
		t.Fatalf("启用限速不应清零旧 BT 字段: %+v", on)
	}
	off := Toggle(on)
	if Enabled(off) || off.DownloadLimitKiB != 500 || off.UploadLimitKiB != 200 {
		t.Fatalf("关闭限速后配置应原样保留: %+v", off)
	}
}

func TestSetEnabledAndEnabled(t *testing.T) {
	cur := api.Settings{}
	if Enabled(cur) {
		t.Fatal("默认 LimitEnabled 应为 false")
	}
	on := SetEnabled(cur, true)
	if !Enabled(on) {
		t.Fatal("SetEnabled(true) 后应处于启用状态")
	}
	off := SetEnabled(on, false)
	if Enabled(off) {
		t.Fatal("SetEnabled(false) 后应处于关闭状态")
	}
}
