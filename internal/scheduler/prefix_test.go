// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"lgo_download_manager/internal/prealloc"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

func TestContiguousResumePrefix(t *testing.T) {
	cases := []struct {
		name     string
		ranges   []int64
		progress []int64
		want     int64
	}{
		{
			name:     "all complete",
			ranges:   []int64{0, 9, 10, 19, 20, 29},
			progress: []int64{10, 10, 10},
			want:     30,
		},
		{
			name:     "partial middle chunk",
			ranges:   []int64{0, 9, 10, 19, 20, 29},
			progress: []int64{10, 4, 10},
			want:     14,
		},
		{
			name:     "gap stops prefix",
			ranges:   []int64{0, 9, 10, 19, 20, 29},
			progress: []int64{10, 0, 10},
			want:     10,
		},
		{
			name:     "non-contiguous ranges returns zero",
			ranges:   []int64{0, 9, 15, 24},
			progress: []int64{10, 10},
			want:     0,
		},
		{
			name:     "mismatched lengths returns zero",
			ranges:   []int64{0, 9, 10, 19},
			progress: []int64{10},
			want:     0,
		},
		{
			name:     "empty returns zero",
			ranges:   nil,
			progress: nil,
			want:     0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := contiguousResumePrefix(tc.ranges, tc.progress); got != tc.want {
				t.Errorf("contiguousResumePrefix = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestProgressWithinPrefix(t *testing.T) {
	ranges := []int64{0, 9, 10, 19, 20, 29}
	old := []int64{10, 10, 10}

	if got := progressWithinPrefix(ranges, old, 14); !reflect.DeepEqual(got, []int64{10, 4, 0}) {
		t.Errorf("prefix 14 => %v, want [10 4 0]", got)
	}
	if got := progressWithinPrefix(ranges, old, 10); !reflect.DeepEqual(got, []int64{10, 0, 0}) {
		t.Errorf("prefix 10 => %v, want [10 0 0]", got)
	}
	if got := progressWithinPrefix(ranges, old, 0); !reflect.DeepEqual(got, []int64{0, 0, 0}) {
		t.Errorf("prefix 0 => %v, want [0 0 0]", got)
	}
	if got := progressWithinPrefix(ranges, old, 30); !reflect.DeepEqual(got, []int64{10, 10, 10}) {
		t.Errorf("prefix 30 => %v, want [10 10 10]", got)
	}
	// 长度不匹配返回全零。
	if got := progressWithinPrefix(ranges, []int64{1}, 14); !reflect.DeepEqual(got, []int64{0}) {
		t.Errorf("mismatched => %v, want [0]", got)
	}
}

func TestNormalizeBTFiles(t *testing.T) {
	got, err := normalizeBTFiles([]string{" docs/a.bin ", "./docs/a.bin", "docs\\b.bin", "docs/a.bin", " "})
	if err != nil {
		t.Fatalf("normalizeBTFiles: %v", err)
	}
	want := []string{"docs/a.bin", "docs/b.bin"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("normalized = %v, want %v", got, want)
	}
	if got, err := normalizeBTFiles(nil); err != nil || got != nil {
		t.Errorf("nil input = %v/%v, want nil/nil", got, err)
	}
	for _, bad := range []string{"/etc/passwd", "../secret", "docs/../../secret"} {
		if _, err := normalizeBTFiles([]string{bad}); err == nil {
			t.Errorf("path %q should be rejected", bad)
		}
	}
}

// TestSchedulerPreservesPrefixOnSourceChange 验证源 ETag 变化但总大小
// 未变、且已下载前缀与新资源一致时，调度器保留前缀、只重下后缀。
func TestSchedulerPreservesPrefixOnSourceChange(t *testing.T) {
	const size = 2 << 20
	const chunk = size / 4
	newPayload := make([]byte, size)
	if _, err := rand.Read(newPayload); err != nil {
		t.Fatal(err)
	}
	oldPayload := make([]byte, size)
	// 新旧内容前一半相同、后一半不同。
	copy(oldPayload, newPayload[:size/2])

	var chunkRequests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v2"`)
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.Itoa(size))
			w.WriteHeader(http.StatusOK)
			return
		}
		rng := r.Header.Get("Range")
		if rng == "" {
			w.Header().Set("Content-Length", strconv.Itoa(size))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(newPayload)
			return
		}
		start, end := parseBytesRange(t, rng, size)
		if end-start+1 == chunk {
			chunkRequests.Add(1)
		}
		slice := newPayload[start : end+1]
		sum := sha256.Sum256(slice)
		w.Header().Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(sum[:])+":")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.Header().Set("Content-Length", strconv.FormatInt(int64(len(slice)), 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(slice)
	}))
	defer srv.Close()

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc := New(st)
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		sc.Run(ctx)
		close(runDone)
	}()
	defer func() {
		cancel()
		<-runDone
	}()

	tk, err := sc.Add(AddTaskInput{
		URL: srv.URL, SavePath: filepath.Join(dir, "out.bin"),
		Protocol: protocol.ProtoHTTP, ChunkCount: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskMeta(tk.ID, size, true, true, 4); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskValidators(tk.ID, `"v1"`, ""); err != nil {
		t.Fatal(err)
	}
	ranges := []int64{0, chunk - 1, chunk, 2*chunk - 1, 2 * chunk, 3*chunk - 1, 3 * chunk, size - 1}
	if err := st.UpdateTaskChunkRanges(tk.ID, ranges); err != nil {
		t.Fatal(err)
	}
	progress := []int64{chunk, chunk, 0, 0}
	if err := st.UpdateTaskProgress(tk.ID, 2*chunk, progress, store.TaskStatus.Paused, ""); err != nil {
		t.Fatal(err)
	}
	part, err := prealloc.Preallocate(tk.SavePath+".part", size)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.WriteAt(oldPayload, 0); err != nil {
		t.Fatal(err)
	}
	part.Close()

	ch, unsub := sc.Subscribe()
	defer unsub()
	if err := sc.Start(tk.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	done := false
	for time.Now().Before(deadline) && !done {
		select {
		case ev := <-ch:
			if ev.Task != nil && ev.Task.ID == tk.ID && (ev.Why == "completed" || ev.Why == "failed") {
				if ev.Why != "completed" {
					t.Fatalf("任务未成功完成: %s err=%s", ev.Why, ev.Task.ErrorMessage)
				}
				done = true
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
	if !done {
		t.Fatal("源变化前缀保留下载未完成")
	}
	got, err := os.ReadFile(tk.SavePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, newPayload) {
		t.Fatal("最终文件内容与新资源不一致")
	}
	// 已保留前一半，只应请求后两个分片（每片 chunk 字节）。
	if n := chunkRequests.Load(); n != 2 {
		t.Errorf("分片请求数 = %d, want 2（前一半应被保留）", n)
	}
	persisted, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.ETag != `"v2"` {
		t.Errorf("persisted ETag = %q, want v2", persisted.ETag)
	}
	if persisted.Downloaded != size {
		t.Errorf("Downloaded = %d, want %d", persisted.Downloaded, size)
	}
}
