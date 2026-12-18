// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"path/filepath"
	"strings"
	"testing"

	"lgo_download_manager/internal/bittorrent"
	"lgo_download_manager/internal/store"
)

func newSetBTFilesScheduler(t *testing.T) (*Scheduler, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(st), st
}

// TestSetBTFilesPersistsAndPublishes 校验运行中的 BT 任务可以更新选择性
// 下载文件列表：路径会被规范化、落库并发布 updated 事件。
func TestSetBTFilesPersistsAndPublishes(t *testing.T) {
	sc, st := newSetBTFilesScheduler(t)
	tk := &store.Task{
		ID: "bt-1", URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		SavePath: filepath.Join(t.TempDir(), "bt"), Protocol: "BT",
		Status: store.TaskStatus.Downloading,
	}
	if err := st.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	sc.registerBTHandle(tk.ID, &bittorrent.Handle{})
	ch, unsub := sc.Subscribe()
	defer unsub()

	if err := sc.SetBTFiles(tk.ID, []string{"./docs/a.bin", "docs\\a.bin", " docs/b.bin "}); err != nil {
		t.Fatalf("SetBTFiles: %v", err)
	}
	got, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"docs/a.bin", "docs/b.bin"}
	if len(got.BTFiles) != len(want) || strings.Join(got.BTFiles, ",") != strings.Join(want, ",") {
		t.Fatalf("BTFiles = %v, want %v", got.BTFiles, want)
	}
	select {
	case ev := <-ch:
		if ev.Why != "updated" || ev.Task == nil || ev.Task.ID != tk.ID {
			t.Fatalf("event = %+v, want updated for %s", ev, tk.ID)
		}
	default:
		t.Fatal("SetBTFiles 未发布 updated 事件")
	}

	// 空列表表示下载全部文件。
	if err := sc.SetBTFiles(tk.ID, nil); err != nil {
		t.Fatalf("SetBTFiles(all): %v", err)
	}
	got, _ = st.GetTask(tk.ID)
	if len(got.BTFiles) != 0 {
		t.Fatalf("BTFiles after all = %v, want empty", got.BTFiles)
	}
}

// TestSetBTFilesRejectsInvalidState 校验非法路径、非 BT 任务、已完成任务
// 以及没有活动句柄的任务都会被拒绝且不落库。
func TestSetBTFilesRejectsInvalidState(t *testing.T) {
	sc, st := newSetBTFilesScheduler(t)
	base := store.Task{
		URL:      "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		SavePath: filepath.Join(t.TempDir(), "bt"), Protocol: "BT",
	}
	btdone := base
	btdone.ID, btdone.Status = "bt-done", store.TaskStatus.Completed
	if err := st.CreateTask(&btdone); err != nil {
		t.Fatal(err)
	}
	btpaused := base
	btpaused.ID, btpaused.Status = "bt-paused", store.TaskStatus.Paused
	if err := st.CreateTask(&btpaused); err != nil {
		t.Fatal(err)
	}
	ht := base
	ht.ID, ht.URL, ht.Protocol = "http-1", "https://example.com/a.bin", "HTTPS"
	if err := st.CreateTask(&ht); err != nil {
		t.Fatal(err)
	}
	sc.registerBTHandle(btpaused.ID, &bittorrent.Handle{})
	sc.registerBTHandle(btdone.ID, &bittorrent.Handle{})

	cases := []struct {
		name string
		id   string
		in   []string
	}{
		{"非法路径", btpaused.ID, []string{"../escape.bin"}},
		{"非 BT 任务", ht.ID, []string{"a.bin"}},
		{"已完成任务", btdone.ID, []string{"a.bin"}},
		{"无活动句柄", "bt-missing", []string{"a.bin"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := sc.SetBTFiles(tc.id, tc.in); err == nil {
				t.Fatal("期望返回错误")
			}
		})
	}
	if got, _ := st.GetTask(btpaused.ID); len(got.BTFiles) != 0 {
		t.Fatalf("被拒绝的调用不应落库: %v", got.BTFiles)
	}
}
