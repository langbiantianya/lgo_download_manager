// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"fmt"
	"time"

	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/store"
)

// ProcessScheduledTasks 执行所有到期的定时计划：
//   - 定时开始：仅对 Pending/Paused 任务触发 Start；其它状态只清掉过期计划。
//   - 定时暂停：Downloading 任务暂停，Seeding 任务停止做种，Pending 任务转为
//     Paused 以免之后被排队提升；其它状态只清掉过期计划。
//
// 计划字段是一次性的：无论是否真正执行动作，到期后都会从库中清空，
// 避免任务完成/手动操作后被旧计划再次触发。
func (s *Scheduler) ProcessScheduledTasks(now time.Time) {
	if s == nil || s.st == nil {
		return
	}
	starts, stops, err := s.st.ListDueScheduledTasks(now)
	if err != nil {
		logging.Printf("scheduler: list due schedules: %v", err)
		return
	}
	for _, tk := range starts {
		s.applyScheduledStart(tk.ID)
	}
	for _, tk := range stops {
		s.applyScheduledStop(tk.ID)
	}
}

// clearTaskScheduleField 读取最新任务，清空指定方向的计划字段并发布
// updated 事件；调用方传 true 的字段会被清掉。
func (s *Scheduler) clearTaskScheduleField(id string, clearStart, clearStop bool) (*store.Task, error) {
	tk, err := s.st.GetTask(id)
	if err != nil {
		return nil, err
	}
	start, stop := tk.ScheduledStartAt, tk.ScheduledStopAt
	if clearStart {
		start = time.Time{}
	}
	if clearStop {
		stop = time.Time{}
	}
	if err := s.st.UpdateTaskSchedule(id, start, stop); err != nil {
		return nil, fmt.Errorf("scheduler: clear schedule %s: %w", id, err)
	}
	tk.ScheduledStartAt = start
	tk.ScheduledStopAt = stop
	s.publish(Event{Why: "updated", Task: tk.Clone()})
	return tk, nil
}

func (s *Scheduler) applyScheduledStart(taskID string) {
	cur, err := s.clearTaskScheduleField(taskID, true, false)
	if err != nil {
		logging.Printf("scheduler: scheduled start %s: %v", taskID, err)
		return
	}
	if cur.Status != store.TaskStatus.Pending && cur.Status != store.TaskStatus.Paused {
		return
	}
	if err := s.Start(taskID); err != nil {
		logging.Printf("scheduler: scheduled start %s: %v", taskID, err)
	}
}

func (s *Scheduler) applyScheduledStop(taskID string) {
	cur, err := s.clearTaskScheduleField(taskID, false, true)
	if err != nil {
		logging.Printf("scheduler: scheduled stop %s: %v", taskID, err)
		return
	}
	switch cur.Status {
	case store.TaskStatus.Downloading:
		if s.running(taskID) {
			if err := s.Pause(taskID); err != nil {
				logging.Printf("scheduler: scheduled pause %s: %v", taskID, err)
			}
			return
		}
		if err := s.markStatus(taskID, store.TaskStatus.Paused); err != nil {
			logging.Printf("scheduler: scheduled pause %s: %v", taskID, err)
		}
	case store.TaskStatus.Seeding:
		if err := s.StopSeeding(taskID); err != nil {
			logging.Printf("scheduler: scheduled stop seeding %s: %v", taskID, err)
		}
	case store.TaskStatus.Pending:
		if err := s.markStatus(taskID, store.TaskStatus.Paused); err != nil {
			logging.Printf("scheduler: scheduled stop pending %s: %v", taskID, err)
		}
	}
}
