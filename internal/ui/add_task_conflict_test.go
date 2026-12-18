// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo"

	"lgo_download_manager/internal/api"
)

func stubFileConflictPrompt(t *testing.T, action fileConflictAction) *[]string {
	t.Helper()
	old := promptFileConflictAction
	var seen []string
	promptFileConflictAction = func(_ *mygo.Window, path string, isDir bool) fileConflictAction {
		if isDir {
			t.Errorf("普通文件冲突不应报告 isDir=true: %s", path)
		}
		seen = append(seen, path)
		return action
	}
	t.Cleanup(func() { promptFileConflictAction = old })
	return &seen
}

func stubDuplicatePrompt(t *testing.T, action duplicateAction) *[]string {
	t.Helper()
	old := promptDuplicateAction
	var seen []string
	promptDuplicateAction = func(_ *mygo.Window, _ string, existingName string) duplicateAction {
		seen = append(seen, existingName)
		return action
	}
	t.Cleanup(func() { promptDuplicateAction = old })
	return &seen
}

// TestAddTaskDialog_FileConflictRename 文件已存在时不再静默改名，而是提示后
// 按用户选择自动改名。
func TestAddTaskDialog_FileConflictRename(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})
	const rawURL = "https://example.com/out.bin"
	existing := filepath.Join(saveDir, "out.bin")
	if err := os.WriteFile(existing, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: rawURL})
	if got := f.savePath.Peek(); got != existing {
		t.Fatalf("表单保存路径 = %q, want 原始路径 %q（不能在打开时就静默改名）", got, existing)
	}
	seen := stubFileConflictPrompt(t, fileConflictRename)

	f.startDownload()
	if len(*seen) != 1 || (*seen)[0] != existing {
		t.Fatalf("冲突提示路径 = %v, want [%s]", *seen, existing)
	}
	adds, starts := svc.recorded()
	if len(adds) != 1 || len(starts) != 1 {
		t.Fatalf("AddTask/Start = %d/%d, want 1/1", len(adds), len(starts))
	}
	if want := filepath.Join(saveDir, "out(1).bin"); adds[0].SavePath != want {
		t.Errorf("改名后的保存路径 = %q, want %q", adds[0].SavePath, want)
	}
}

// TestAddTaskDialog_FileConflictOverwrite 选择覆盖时删除旧文件与残留 .part。
func TestAddTaskDialog_FileConflictOverwrite(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})
	const rawURL = "https://example.com/out.bin"
	existing := filepath.Join(saveDir, "out.bin")
	if err := os.WriteFile(existing, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existing+".part", []byte("part"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: rawURL})
	stubFileConflictPrompt(t, fileConflictOverwrite)

	f.startDownload()
	for _, p := range []string{existing, existing + ".part"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("覆盖后 %s 仍存在: %v", p, err)
		}
	}
	adds, starts := svc.recorded()
	if len(adds) != 1 || len(starts) != 1 {
		t.Fatalf("AddTask/Start = %d/%d, want 1/1", len(adds), len(starts))
	}
	if adds[0].SavePath != existing {
		t.Errorf("覆盖后的保存路径 = %q, want %q", adds[0].SavePath, existing)
	}
}

// TestAddTaskDialog_FileConflictSkip 选择跳过时不创建任务，也不算失败。
func TestAddTaskDialog_FileConflictSkip(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})
	const rawURL = "https://example.com/out.bin"
	existing := filepath.Join(saveDir, "out.bin")
	if err := os.WriteFile(existing, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: rawURL})
	stubFileConflictPrompt(t, fileConflictSkip)

	f.startDownload()
	adds, starts := svc.recorded()
	if len(adds) != 0 || len(starts) != 0 {
		t.Fatalf("跳过冲突后 AddTask/Start = %d/%d, want 0/0", len(adds), len(starts))
	}
	if _, err := os.Stat(existing); err != nil {
		t.Errorf("跳过时不应删除已有文件: %v", err)
	}
}

// TestAddTaskDialog_DuplicateURLResume 重复 URL 选择续传时启动已有任务，不新建。
func TestAddTaskDialog_DuplicateURLResume(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})
	const rawURL = "https://example.com/dup.bin"
	svc := &addTaskTestSvc{tasks: []*api.Task{
		{ID: "old-1", URL: rawURL, SavePath: filepath.Join(saveDir, "dup.bin"), Status: api.StatusPaused},
	}}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: rawURL})
	seen := stubDuplicatePrompt(t, duplicateResume)

	f.startDownload()
	if len(*seen) != 1 {
		t.Fatalf("重复提示调用 %d 次, want 1", len(*seen))
	}
	adds, starts := svc.recorded()
	if len(adds) != 0 {
		t.Fatalf("续传已有任务时不应新建: %d 次 AddTask", len(adds))
	}
	if len(starts) != 1 || starts[0] != "old-1" {
		t.Fatalf("续传 Start = %v, want [old-1]", starts)
	}
}

// TestAddTaskDialog_DuplicateSkipAndOverwrite 覆盖/跳过重复任务的不同结果。
func TestAddTaskDialog_DuplicateSkipAndOverwrite(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})
	const rawURL = "https://example.com/dup.bin"
	savePath := filepath.Join(saveDir, "dup.bin")

	// 跳过：不新建也不删除。
	svc := &addTaskTestSvc{tasks: []*api.Task{
		{ID: "old-1", URL: rawURL, SavePath: savePath, Status: api.StatusDownloading},
	}}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: rawURL})
	stubDuplicatePrompt(t, duplicateSkip)
	f.startDownload()
	if adds, starts := svc.recorded(); len(adds) != 0 || len(starts) != 0 || len(svc.deletes) != 0 {
		t.Fatalf("跳过重复任务产生调用: adds=%d starts=%d deletes=%d", len(adds), len(starts), len(svc.deletes))
	}

	// 覆盖：删除旧任务及文件，再新建并启动。
	svc2 := &addTaskTestSvc{tasks: []*api.Task{
		{ID: "old-2", URL: rawURL, SavePath: savePath, Status: api.StatusDownloading},
	}}
	f2 := newAddTaskTestForm(t, svc2, addTaskPreset{URL: rawURL})
	stubDuplicatePrompt(t, duplicateOverwrite)
	f2.startDownload()
	if len(svc2.deletes) != 1 || svc2.deletes[0] != "old-2" || !svc2.deleteWithFiles[0] {
		t.Fatalf("覆盖重复任务删除调用 = %v / %v", svc2.deletes, svc2.deleteWithFiles)
	}
	adds, starts := svc2.recorded()
	if len(adds) != 1 || len(starts) != 1 {
		t.Fatalf("覆盖后 AddTask/Start = %d/%d, want 1/1", len(adds), len(starts))
	}
}

// TestAddTaskDialog_DuplicateInfoHash 不同磁力链接但 infohash 相同也视为重复。
func TestAddTaskDialog_DuplicateInfoHash(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})
	const ih = "0123456789abcdef0123456789abcdef01234567"
	oldURL := "magnet:?xt=urn:btih:" + ih + "&dn=old"
	newURL := "magnet:?xt=urn:btih:" + ih + "&dn=new"
	svc := &addTaskTestSvc{tasks: []*api.Task{
		{ID: "bt-1", URL: oldURL, SavePath: filepath.Join(saveDir, "old"), Status: api.StatusPaused},
	}}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: newURL})
	seen := stubDuplicatePrompt(t, duplicateSkip)

	f.startDownload()
	if len(*seen) != 1 {
		t.Fatalf("同 infohash 未触发重复提示: %v", *seen)
	}
	if adds, _ := svc.recorded(); len(adds) != 0 {
		t.Fatalf("同 infohash 跳过时仍新建了 %d 个任务", len(adds))
	}
}
