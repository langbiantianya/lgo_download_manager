// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"lgo_download_manager/internal/api"
)

// bulkActionService 记录「暂停全部 / 恢复全部」实际下发的任务 ID。
type bulkActionService struct {
	nopClient
	tasks   []*api.Task
	paused  []string
	started []string
}

func (s *bulkActionService) List(api.StatusFilter, api.TaskSort) ([]*api.Task, error) {
	return s.tasks, nil
}

func (s *bulkActionService) Pause(id string) error {
	s.paused = append(s.paused, id)
	return nil
}

func (s *bulkActionService) Start(id string) error {
	s.started = append(s.started, id)
	return nil
}

// TestPauseAllTasksOnlyTargetsRunning 回归测试。
//
// 旧实现把「暂停全部」下发给列表里的每一个任务，包括已完成、失败、
// 甚至本来就暂停着的任务——它们只会返回「不在运行」的错误，既浪费
// 一串往返，也把真正的意图（别下新任务）埋在噪声里。现在只针对
// 下载中与等待中的任务。
func TestPauseAllTasksOnlyTargetsRunning(t *testing.T) {
	test.NewApp()
	defer test.NewApp()

	svc := &bulkActionService{tasks: []*api.Task{
		{ID: "run", Status: api.StatusDownloading},
		{ID: "wait", Status: api.StatusPending},
		{ID: "paused", Status: api.StatusPaused},
		{ID: "done", Status: api.StatusCompleted},
		{ID: "fail", Status: api.StatusFailed},
	}}
	m := &MainWindow{svc: svc, taskList: &taskList{rowMap: map[string]*taskRow{}}}

	m.pauseAllTasks(api.SortCreatedDesc)
	if got, want := strings.Join(svc.paused, ","), "run,wait"; got != want {
		t.Fatalf("暂停全部下发的任务 = %q, want %q", got, want)
	}

	m.resumeAllTasks(api.SortCreatedDesc)
	if got, want := strings.Join(svc.started, ","), "paused,fail"; got != want {
		t.Fatalf("恢复全部下发的任务 = %q, want %q", got, want)
	}
}

// TestDiskBar_RefreshUpdatesFillWidth 回归测试。
//
// 磁盘占用条的填充长度原先只在 Layout() 里计算,而 Layout() 只在重新
// 布局时才会跑:进度从 20% 跳到 80%,颜色变了,长度却纹丝不动(实测两种
// 情况下填充部分的像素宽度都是 156)。刷新时必须同时更新长度。
func TestDiskBar_RefreshUpdatesFillWidth(t *testing.T) {
	test.NewApp()
	defer test.NewApp()

	const barWidth = 200.0
	db := newDiskBar()
	db.Resize(fyne.NewSize(barWidth, 4))

	db.setProgress(0.2)
	if got := db.fill.Size().Width; got != 40 {
		t.Errorf("fill width at 20%% = %v, want 40", got)
	}
	db.setProgress(0.8)
	if got := db.fill.Size().Width; got != 160 {
		t.Errorf("fill width at 80%% = %v, want 160", got)
	}
	db.setProgress(0)
	if got := db.fill.Size().Width; got != 0 {
		t.Errorf("fill width at 0%% = %v, want 0", got)
	}
}

// TestDiskBar_FillNeverExceedsBar 边界:进度被夹到 [0,1] 之外时,填充
// 长度不能超出条本身,否则会画到控件外面去。
func TestDiskBar_FillNeverExceedsBar(t *testing.T) {
	test.NewApp()
	defer test.NewApp()

	db := newDiskBar()
	db.Resize(fyne.NewSize(200, 4))

	db.setProgress(2)
	if got := db.fill.Size().Width; got != 200 {
		t.Errorf("fill width at 200%% = %v, want 200 (clamped to the bar width)", got)
	}
	db.setProgress(-1)
	if got := db.fill.Size().Width; got != 0 {
		t.Errorf("fill width at -100%% = %v, want 0 (clamped to zero)", got)
	}
}
