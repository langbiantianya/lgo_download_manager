// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package bittorrent

import "testing"

// TestHandleUploadSpeedZeroValue 验证未初始化的句柄（没有种子对象）
// 调用 UploadSpeed 返回 0 而不是解引用空指针。
func TestHandleUploadSpeedZeroValue(t *testing.T) {
	var h Handle
	if got := h.UploadSpeed(); got != 0 {
		t.Fatalf("UploadSpeed() = %v, want 0", got)
	}
	h.closed.Store(true)
	if got := h.UploadSpeed(); got != 0 {
		t.Fatalf("关闭句柄的 UploadSpeed() = %v, want 0", got)
	}
}
