// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"slices"
	"testing"

	"lgo_download_manager/internal/api"
)

func TestParseMirrorURLs(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{"空", " \n\t ", nil},
		{
			"按行与空白分隔并去重保序",
			" https://m1.example/a.bin\nhttps://m2.example/a.bin, https://m1.example/a.bin;https://m3.example/a.bin ",
			[]string{"https://m1.example/a.bin", "https://m2.example/a.bin", "https://m3.example/a.bin"},
		},
		{"多个逗号", ",,https://m1.example/a.bin,,", []string{"https://m1.example/a.bin"}},
	}
	for _, tc := range cases {
		got := parseMirrorURLs(tc.raw)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: parseMirrorURLs = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAddTaskDialogPassesMirrorsAndHidesForBatchOrBT(t *testing.T) {
	saveDir := t.TempDir()
	withAddTaskTestSettings(t, api.Settings{
		DefaultSaveDir: saveDir,
		DefaultThreads: 2,
		MinChunkSize:   1 << 20,
	})

	svc := &addTaskTestSvc{}
	f := newAddTaskTestForm(t, svc, addTaskPreset{URL: "https://example.com/a.bin"})
	if !f.showMirrors.Peek() {
		t.Fatal("普通单文件任务应显示镜像输入框")
	}
	f.mirrors.Set(" https://m1.example/a.bin\nhttps://m1.example/a.bin,https://m2.example/a.bin ")
	f.startDownload()
	adds, _ := svc.recorded()
	if len(adds) != 1 {
		t.Fatalf("AddTask 调用 %d 次, want 1", len(adds))
	}
	want := []string{"https://m1.example/a.bin", "https://m2.example/a.bin"}
	if !slices.Equal(adds[0].Mirrors, want) {
		t.Errorf("Mirrors = %v, want %v", adds[0].Mirrors, want)
	}

	// 批量链接不显示镜像字段，也不提交镜像。
	svcBatch := &addTaskTestSvc{}
	fb := newAddTaskTestForm(t, svcBatch, addTaskPreset{
		URL: "https://example.com/a.bin\nhttps://example.com/b.bin",
	})
	if fb.showMirrors.Peek() {
		t.Error("批量任务不应显示镜像输入框")
	}
	fb.mirrors.Set("https://m1.example/a.bin")
	fb.startDownload()
	batchAdds, _ := svcBatch.recorded()
	if len(batchAdds) != 2 {
		t.Fatalf("批量 AddTask 调用 %d 次, want 2", len(batchAdds))
	}
	for i, a := range batchAdds {
		if len(a.Mirrors) != 0 {
			t.Errorf("批量任务 %d 不应携带镜像: %v", i, a.Mirrors)
		}
	}

	// BT 磁力链接不显示镜像字段，也不提交镜像。
	svcBT := &addTaskTestSvc{}
	fbt := newAddTaskTestForm(t, svcBT, addTaskPreset{URL: testMagnetURL})
	if fbt.showMirrors.Peek() {
		t.Error("BT 任务不应显示镜像输入框")
	}
	fbt.mirrors.Set("https://m1.example/a.bin")
	fbt.startDownload()
	btAdds, _ := svcBT.recorded()
	if len(btAdds) != 1 {
		t.Fatalf("BT AddTask 调用 %d 次, want 1", len(btAdds))
	}
	if len(btAdds[0].Mirrors) != 0 {
		t.Errorf("BT 任务不应携带镜像: %v", btAdds[0].Mirrors)
	}
}
