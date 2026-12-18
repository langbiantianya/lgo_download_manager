// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"lgo_download_manager/internal/api"
)

type exitConfirmService struct {
	nopClient
	tasks []*api.Task
	saved chan api.Settings
}

func (s *exitConfirmService) List(filter api.StatusFilter, _ api.TaskSort) ([]*api.Task, error) {
	if filter == "" || filter == api.FilterAll {
		return s.tasks, nil
	}
	want := map[api.StatusFilter]api.Status{
		api.FilterPending:     api.StatusPending,
		api.FilterDownloading: api.StatusDownloading,
		api.FilterPaused:      api.StatusPaused,
	}[filter]
	var out []*api.Task
	for _, t := range s.tasks {
		if t.Status == want {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *exitConfirmService) SaveSettings(v api.Settings) error {
	if s.saved != nil {
		select {
		case s.saved <- v:
		default:
		}
	}
	return nil
}

// TestConfirmExitBeforeCloseAsksWithActiveCount 校验关闭窗口时活动任务数
// 会带入确认框；用户确认前不执行关闭，勾选不再提示后持久化开关关闭。
func TestConfirmExitBeforeCloseAsksWithActiveCount(t *testing.T) {
	oldSettings := GlobalSettings
	t.Cleanup(func() { GlobalSettings = oldSettings })
	GlobalSettings = api.Settings{ConfirmBeforeExit: true}

	svc := &exitConfirmService{
		saved: make(chan api.Settings, 1),
		tasks: []*api.Task{
			{ID: "a", Status: api.StatusDownloading},
			{ID: "b", Status: api.StatusPending},
			{ID: "c", Status: api.StatusPaused},
		},
	}
	type prompt struct {
		message string
		onAsk   func(bool)
	}
	prompted := make(chan prompt, 1)
	oldDialog := showExitConfirmDialog
	t.Cleanup(func() { showExitConfirmDialog = oldDialog })
	showExitConfirmDialog = func(_ *mygo.Window, _, message, _ string, onConfirm func(bool)) {
		prompted <- prompt{message: message, onAsk: onConfirm}
	}

	var proceeded atomic.Bool
	confirmExitBeforeClose(nil, svc, func(n int) string {
		return "N=" + strconv.Itoa(n)
	}, "close", func() { proceeded.Store(true) })

	select {
	case p := <-prompted:
		if p.message != "N=2" {
			t.Fatalf("确认框文案 = %q, want N=2", p.message)
		}
		if proceeded.Load() {
			t.Fatal("用户确认前不应执行关闭")
		}
		p.onAsk(true)
		if !proceeded.Load() {
			t.Fatal("确认后应执行关闭")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("有活动任务时没有弹出确认框")
	}

	if GlobalSettings.ConfirmBeforeExit {
		t.Error("勾选不再提示后内存设置仍为 true")
	}
	select {
	case saved := <-svc.saved:
		if saved.ConfirmBeforeExit {
			t.Error("持久化的 ConfirmBeforeExit 应为 false")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("勾选不再提示后没有持久化设置")
	}
}

// TestConfirmExitBeforeCloseSkipsWhenNoActiveTasks 没有活动任务时直接关闭。
func TestConfirmExitBeforeCloseSkipsWhenNoActiveTasks(t *testing.T) {
	oldSettings := GlobalSettings
	t.Cleanup(func() { GlobalSettings = oldSettings })
	GlobalSettings = api.Settings{ConfirmBeforeExit: true}

	svc := &exitConfirmService{tasks: []*api.Task{
		{ID: "c", Status: api.StatusPaused},
		{ID: "d", Status: api.StatusCompleted},
	}}
	oldDialog := showExitConfirmDialog
	t.Cleanup(func() { showExitConfirmDialog = oldDialog })
	prompted := make(chan struct{}, 1)
	showExitConfirmDialog = func(_ *mygo.Window, _, _, _ string, _ func(bool)) {
		prompted <- struct{}{}
	}

	done := make(chan struct{})
	confirmExitBeforeClose(nil, svc, func(int) string { return "" }, "close", func() { close(done) })
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("无活动任务时没有直接关闭")
	}
	select {
	case <-prompted:
		t.Fatal("无活动任务时不应弹确认框")
	default:
	}
}
