// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"context"
	"crypto/sha1"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

func makeTestTorrentFile(t *testing.T, name string, content []byte, pieceLen int64, webseeds []string) string {
	t.Helper()
	info := metainfo.Info{Name: name, Length: int64(len(content)), PieceLength: pieceLen}
	for off := int64(0); off < int64(len(content)); off += pieceLen {
		end := off + pieceLen
		if end > int64(len(content)) {
			end = int64(len(content))
		}
		sum := sha1.Sum(content[off:end])
		info.Pieces = append(info.Pieces, sum[:]...)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := &metainfo.MetaInfo{InfoBytes: infoBytes, UrlList: webseeds}
	data, err := bencode.Marshal(mi)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), name+".torrent")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// newBTRestoreFixture 起一个本地 webseed 服务（支持 Range）与带全局限速的
// 调度器，用于暂停/恢复 BT 任务测试。webseed 模拟真实种子的 tracker/webseed
// 来源：恢复时如果只从缓存的 info 字典重建种子而丢掉 webseed，下载会停在 0。
func newBTRestoreFixture(t *testing.T, size int, pieceLen int64, limitKiB int) (payload []byte, torrentPath string, st *store.Store, sch *Scheduler, dir string, cleanup func()) {
	t.Helper()
	payload = make([]byte, size)
	for i := range payload {
		payload[i] = byte((i*31 + 7) % 251)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		if rng == "" {
			w.Header().Set("Content-Length", strconv.Itoa(size))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
			return
		}
		start, end := parseBytesRange(t, rng, int64(size))
		w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10)+"/"+strconv.Itoa(size))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	// payload 是函数内分配的，闭包已捕获；handler 只读它。
	torrentPath = makeTestTorrentFile(t, "resume.bin", payload, pieceLen, []string{srv.URL + "/resume.bin"})

	dir = t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	sch = New(st)
	sch.SetDownloadLimitKiB(limitKiB)
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		sch.Run(ctx)
		close(runDone)
	}()
	cleanup = func() {
		cancel()
		<-runDone
		pauseCtx, pauseCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer pauseCancel()
		_ = sch.PauseAll(pauseCtx)
		sch.CloseBittorrent()
		_ = st.Close()
		srv.Close()
	}
	return payload, torrentPath, st, sch, dir, cleanup
}

// TestBTPauseResumeCompletes 覆盖普通与顺序下载两种模式：暂停 BT 任务后
// 恢复必须续传并最终完成。恢复优先使用完整 metainfo 缓存（含 webseed /
// tracker），旧版仅 info 缓存则重新读取原始 .torrent 补全来源。
func TestBTPauseResumeCompletes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sequential bool
	}{
		{name: "plain"},
		{name: "sequential", sequential: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const size = 4 << 20
			payload, torrentPath, st, sch, dir, cleanup := newBTRestoreFixture(t, size, 64<<10, 512)
			defer cleanup()

			taskDir := filepath.Join(dir, "task")
			tk, err := sch.Add(AddTaskInput{
				URL:          torrentPath,
				SavePath:     taskDir,
				Protocol:     protocol.ProtoBT,
				BTSequential: tc.sequential,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := sch.Start(tk.ID); err != nil {
				t.Fatalf("start: %v", err)
			}
			waitFor(t, 20*time.Second, func() bool {
				cur, err := st.GetTask(tk.ID)
				return err == nil && cur.Downloaded >= 512<<10
			})
			if err := sch.Pause(tk.ID); err != nil {
				t.Fatalf("pause: %v", err)
			}
			waitFor(t, 5*time.Second, func() bool {
				cur, err := st.GetTask(tk.ID)
				return err == nil && cur.Status == store.TaskStatus.Paused && !sch.running(tk.ID)
			})
			paused, err := st.GetTask(tk.ID)
			if err != nil {
				t.Fatal(err)
			}
			if paused.TotalSize != size {
				t.Errorf("paused TotalSize = %d, want %d (metadata must persist across pause)", paused.TotalSize, size)
			}
			if len(paused.ChunkRanges) != 2 {
				t.Errorf("paused ChunkRanges = %v, want one range for the single file", paused.ChunkRanges)
			}

			if err := sch.Start(tk.ID); err != nil {
				t.Fatalf("resume: %v", err)
			}
			waitFor(t, 20*time.Second, func() bool {
				cur, err := st.GetTask(tk.ID)
				return err == nil && (cur.Status == store.TaskStatus.Completed || cur.Status == store.TaskStatus.Failed)
			})
			final, err := st.GetTask(tk.ID)
			if err != nil {
				t.Fatal(err)
			}
			if final.Status != store.TaskStatus.Completed {
				t.Fatalf("after resume status=%s downloaded=%d err=%s", final.Status, final.Downloaded, final.ErrorMessage)
			}
			got, err := os.ReadFile(filepath.Join(taskDir, "resume.bin"))
			if err != nil {
				t.Fatalf("read downloaded file: %v", err)
			}
			if len(got) != size {
				t.Fatalf("downloaded size=%d want %d", len(got), size)
			}
			for i := range got {
				if got[i] != payload[i] {
					t.Fatalf("downloaded content differs at byte %d", i)
				}
			}
		})
	}
}

// TestBTImmediateResumeAfterPause 模拟用户暂停后立刻点恢复：旧会话可能
// 还在收尾（关闭 BT 句柄/落盘 Paused），Start 不能把它误判为「已在运行」，
// 而应等待旧会话退出后正常恢复下载。
func TestBTImmediateResumeAfterPause(t *testing.T) {
	const size = 4 << 20
	payload, torrentPath, st, sch, dir, cleanup := newBTRestoreFixture(t, size, 64<<10, 512)
	defer cleanup()

	taskDir := filepath.Join(dir, "task")
	tk, err := sch.Add(AddTaskInput{URL: torrentPath, SavePath: taskDir, Protocol: protocol.ProtoBT})
	if err != nil {
		t.Fatal(err)
	}
	if err := sch.Start(tk.ID); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 10*time.Second, func() bool {
		cur, err := st.GetTask(tk.ID)
		return err == nil && cur.Downloaded >= 64<<10
	})
	if err := sch.Pause(tk.ID); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if err := sch.Start(tk.ID); err != nil {
		t.Fatalf("immediate resume after pause: %v", err)
	}
	waitFor(t, 20*time.Second, func() bool {
		cur, err := st.GetTask(tk.ID)
		return err == nil && (cur.Status == store.TaskStatus.Completed || cur.Status == store.TaskStatus.Failed)
	})
	final, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != store.TaskStatus.Completed {
		t.Fatalf("status=%s downloaded=%d err=%s", final.Status, final.Downloaded, final.ErrorMessage)
	}
	got, err := os.ReadFile(filepath.Join(taskDir, "resume.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(payload) {
		t.Fatalf("downloaded size=%d want %d", len(got), len(payload))
	}
}
