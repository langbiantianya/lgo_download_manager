// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package tray

import (
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/locales"
)

// NotificationContent 是任务完成/失败通知的标题与正文。
type NotificationContent struct {
	ID    string
	Title string
	Body  string
}

// TaskNotification 把完成/失败事件转成桌面通知内容；其它事件返回 false。
func TaskNotification(ev api.Event) (NotificationContent, bool) {
	if ev.Task == nil {
		return NotificationContent{}, false
	}
	var title, body string
	switch ev.Why {
	case "completed":
		title = locales.TrayNotifyCompletedTitle()
		body = locales.TrayNotifyCompletedBody(taskDisplayName(ev.Task))
	case "failed":
		title = locales.TrayNotifyFailedTitle()
		name := taskDisplayName(ev.Task)
		if reason := strings.TrimSpace(ev.Task.ErrorMessage); reason != "" {
			body = locales.TrayNotifyFailedReasonBody(name, reason)
		} else {
			body = locales.TrayNotifyFailedBody(name)
		}
	default:
		return NotificationContent{}, false
	}
	return NotificationContent{
		ID:    "task-" + ev.Task.ID,
		Title: title,
		Body:  body,
	}, true
}

func taskDisplayName(t *api.Task) string {
	if t == nil {
		return ""
	}
	if t.SavePath != "" {
		return filepath.Base(t.SavePath)
	}
	return t.URL
}

// ShowTaskNotification 显示任务完成/失败的系统桌面通知。
func ShowTaskNotification(c NotificationContent) {
	if c.Title == "" {
		return
	}
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:    c.ID,
		Title: c.Title,
		Body:  c.Body,
	})
	if err := n.Show(); err != nil {
		logging.Printf("tray: show notification: %v", err)
	}
}
