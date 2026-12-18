// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package tray

import (
	"testing"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

// TestTaskNotification 校验完成/失败事件生成的通知内容与过滤规则。
func TestTaskNotification(t *testing.T) {
	task := &api.Task{ID: "t1", URL: "https://example.com/a.zip", SavePath: "/tmp/a.zip", Status: api.StatusCompleted}

	got, ok := TaskNotification(api.Event{Why: "completed", Task: task})
	if !ok {
		t.Fatal("completed 事件应生成通知")
	}
	if got.ID != "task-t1" {
		t.Errorf("ID = %q, want task-t1", got.ID)
	}
	if got.Title != locales.TrayNotifyCompletedTitle() {
		t.Errorf("Title = %q, want %q", got.Title, locales.TrayNotifyCompletedTitle())
	}
	if want := locales.TrayNotifyCompletedBody("a.zip"); got.Body != want {
		t.Errorf("Body = %q, want %q", got.Body, want)
	}

	// 失败且带原因时正文包含原因。
	failed := *task
	failed.Status = api.StatusFailed
	failed.ErrorMessage = "connection reset"
	got, ok = TaskNotification(api.Event{Why: "failed", Task: &failed})
	if !ok {
		t.Fatal("failed 事件应生成通知")
	}
	if got.Title != locales.TrayNotifyFailedTitle() {
		t.Errorf("失败 Title = %q, want %q", got.Title, locales.TrayNotifyFailedTitle())
	}
	if want := locales.TrayNotifyFailedReasonBody("a.zip", "connection reset"); got.Body != want {
		t.Errorf("失败 Body = %q, want %q", got.Body, want)
	}

	// 失败但没有原因时用简短正文。
	failed.ErrorMessage = ""
	got, _ = TaskNotification(api.Event{Why: "failed", Task: &failed})
	if want := locales.TrayNotifyFailedBody("a.zip"); got.Body != want {
		t.Errorf("无原因失败 Body = %q, want %q", got.Body, want)
	}

	// 无 SavePath 时退回到 URL 作为显示名。
	got, _ = TaskNotification(api.Event{Why: "completed", Task: &api.Task{ID: "t2", URL: "https://example.com/b.bin"}})
	if want := locales.TrayNotifyCompletedBody("https://example.com/b.bin"); got.Body != want {
		t.Errorf("无路径 Body = %q, want %q", got.Body, want)
	}

	// 其它事件与空任务不产生通知。
	if _, ok := TaskNotification(api.Event{Why: "progress", Task: task}); ok {
		t.Error("progress 事件不应生成通知")
	}
	if _, ok := TaskNotification(api.Event{Why: "completed"}); ok {
		t.Error("无任务载荷不应生成通知")
	}
}
