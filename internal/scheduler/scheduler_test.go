package scheduler

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	"lgo_download_manager/internal/bittorrent"
	"lgo_download_manager/internal/prealloc"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

// TestSchedulerEndToEnd 走完完整路径:add task、start、分块下载、complete。
// 验证 2s 的批量刷新持久化了最终状态,且目标文件与源 payload 字节级一致。
func TestSchedulerEndToEnd(t *testing.T) {
	const size = 1 * 1024 * 1024 // 1 MiB
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rng := r.Header.Get("Range"); rng != "" {
			start, end := parseBytesRange(t, rng, size)
			w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10)+"/"+strconv.FormatInt(size, 10))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[start : end+1])
			return
		}
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		_, _ = w.Write(payload)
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
		Protocol:   protocol.ProtoHTTP,
		ChunkCount: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Start(tk.ID); err != nil {
		t.Fatal(err)
	}

	// 通过事件通道等待完成。
	ch, unsub := sc.Subscribe()
	defer unsub()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case ev := <-ch:
			if ev.Task != nil && ev.Task.ID == tk.ID && (ev.Why == "completed" || ev.Why == "failed") {
				goto done
			}
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Fatal("did not reach completed in time")
done:

	// 必须已经发生过 flush(FlushInterval = 2s;我们已等待超过 2s)。
	persisted, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Status != store.TaskStatus.Completed {
		t.Fatalf("status=%s want Completed", persisted.Status)
	}
	if persisted.Downloaded != size {
		t.Fatalf("downloaded=%d want %d", persisted.Downloaded, size)
	}

	got, err := os.ReadFile(tk.SavePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("file mismatch")
	}
	if _, err := os.Stat(tk.SavePath + ".part"); !os.IsNotExist(err) {
		t.Fatalf("partial file still exists after completion: %v", err)
	}
}

func TestSchedulerAdoptsResponseFilenameAfterRedirect(t *testing.T) {
	payload := []byte("artifact payload")
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/artifacts/") {
			http.Redirect(w, r, srv.URL+"/download", http.StatusFound)
			return
		}
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Disposition", `attachment; filename*=UTF-8''actual-name.zip`)
		if rng := r.Header.Get("Range"); rng != "" {
			start, end := parseBytesRange(t, rng, int64(len(payload)))
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[start : end+1])
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc, cleanup := newTestScheduler(t, st, 1)
	defer cleanup()

	tk, err := sc.Add(AddTaskInput{
		URL:        srv.URL + "/artifacts/13298463970",
		SavePath:   filepath.Join(dir, "13298463970"),
		Protocol:   protocol.ProtoHTTP,
		ChunkCount: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Start(tk.ID); err != nil {
		t.Fatal(err)
	}

	var persisted *store.Task
	waitFor(t, 5*time.Second, func() bool {
		persisted, err = st.GetTask(tk.ID)
		return err == nil && (persisted.Status == store.TaskStatus.Completed ||
			persisted.Status == store.TaskStatus.Failed)
	})
	if persisted.Status != store.TaskStatus.Completed {
		t.Fatalf("status = %s, want Completed; error = %s", persisted.Status, persisted.ErrorMessage)
	}
	wantPath := filepath.Join(dir, "actual-name.zip")
	if persisted.SavePath != wantPath {
		t.Fatalf("SavePath = %q, want %q", persisted.SavePath, wantPath)
	}
	got, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("downloaded file mismatch: got %q, want %q", got, payload)
	}
}

func TestSchedulerPreservesCustomFilename(t *testing.T) {
	payload := []byte("payload")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="server-name.zip"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc, cleanup := newTestScheduler(t, st, 1)
	defer cleanup()

	customPath := filepath.Join(dir, "my-custom-name.bin")
	tk, err := sc.Add(AddTaskInput{
		URL:        srv.URL + "/download",
		SavePath:   customPath,
		Protocol:   protocol.ProtoHTTP,
		ChunkCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Start(tk.ID); err != nil {
		t.Fatal(err)
	}

	var persisted *store.Task
	waitFor(t, 5*time.Second, func() bool {
		persisted, err = st.GetTask(tk.ID)
		return err == nil && (persisted.Status == store.TaskStatus.Completed ||
			persisted.Status == store.TaskStatus.Failed)
	})
	if persisted.Status != store.TaskStatus.Completed {
		t.Fatalf("status = %s, want Completed; error = %s", persisted.Status, persisted.ErrorMessage)
	}
	if persisted.SavePath != customPath {
		t.Fatalf("custom SavePath was overwritten: got %q, want %q", persisted.SavePath, customPath)
	}
	if got, err := os.ReadFile(customPath); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("custom path content mismatch: got %q, err=%v", got, err)
	}
}

func TestAdoptResponseFilenameMovesPartialFile(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sc := New(st)
	tk, err := sc.Add(AddTaskInput{
		URL:      "https://example.com/artifacts/123456",
		SavePath: filepath.Join(dir, "123456"),
		Protocol: protocol.ProtoHTTPS,
	})
	if err != nil {
		t.Fatal(err)
	}
	oldPart := tk.SavePath + ".part"
	if err := os.WriteFile(oldPart, []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sc.adoptResponseFilename(tk, "artifact.tar.gz"); err != nil {
		t.Fatal(err)
	}

	wantPath := filepath.Join(dir, "artifact.tar.gz")
	if tk.SavePath != wantPath {
		t.Fatalf("SavePath = %q, want %q", tk.SavePath, wantPath)
	}
	if _, err := os.Stat(oldPart); !os.IsNotExist(err) {
		t.Fatalf("old partial file still exists: %v", err)
	}
	if got, err := os.ReadFile(wantPath + ".part"); err != nil || string(got) != "partial" {
		t.Fatalf("moved partial file = %q, err=%v", got, err)
	}
	persisted, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.SavePath != wantPath {
		t.Fatalf("persisted SavePath = %q, want %q", persisted.SavePath, wantPath)
	}
}

// TestSchedulerResume 验证一个带有部分 chunk_progress 偏移的任务
// 在恢复后可以从中断处继续完成。
func TestSchedulerResume(t *testing.T) {
	const size = 512 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rng := r.Header.Get("Range"); rng != "" {
			start, end := parseBytesRange(t, rng, size)
			w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10)+"/"+strconv.FormatInt(size, 10))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[start : end+1])
			return
		}
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		_, _ = w.Write(payload)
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
		Protocol:   protocol.ProtoHTTP,
		ChunkCount: 4,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 预填 chunk_progress 以模拟一次部分下载(chunk 0 已全部完成;
	// chunk 1 部分完成)。
	if err := st.UpdateTaskProgress(tk.ID, int64(size)/2, []int64{size / 4, size / 8, 0, 0}, store.TaskStatus.Paused, ""); err != nil {
		t.Fatal(err)
	}
	dest, err := prealloc.Preallocate(tk.SavePath, size)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dest.WriteAt(payload[:size/4], 0); err != nil {
		t.Fatal(err)
	}
	if _, err := dest.WriteAt(payload[size/4:3*size/8], size/4); err != nil {
		t.Fatal(err)
	}
	dest.Close()

	if err := sc.Start(tk.ID); err != nil {
		t.Fatal(err)
	}

	ch, unsub := sc.Subscribe()
	defer unsub()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case ev := <-ch:
			if ev.Task != nil && ev.Task.ID == tk.ID && (ev.Why == "completed" || ev.Why == "failed") {
				goto doneResume
			}
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Fatal("did not reach completed after resume")
doneResume:
	persisted, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Status != store.TaskStatus.Completed {
		t.Fatalf("status=%s want Completed", persisted.Status)
	}
	got, err := os.ReadFile(tk.SavePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("resumed file mismatch")
	}
}

// TestSchedulerDisabledPreallocKeepsPartialSmall 验证关闭预分配后，暂停时
// 的 .part 只保留实际写入到的高低水位，而不是提前占满完整文件大小。
func TestSchedulerDisabledPreallocKeepsPartialSmall(t *testing.T) {
	const size = 4 * 1024 * 1024
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.Itoa(size))
		rng := r.Header.Get("Range")
		if rng == "" {
			if r.Method == http.MethodHead {
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		start, end := parseBytesRange(t, rng, size)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		flusher, _ := w.(http.Flusher)
		for off := start; off <= end; off += 16 * 1024 {
			next := min(off+16*1024, end+1)
			if _, err := w.Write(make([]byte, next-off)); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(4 * time.Millisecond)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc := New(st)
	sc.SetPrealloc(false)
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
		Protocol: protocol.ProtoHTTP, ChunkCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Start(tk.ID); err != nil {
		t.Fatal(err)
	}
	ch, unsub := sc.Subscribe()
	defer unsub()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case ev := <-ch:
			if ev.Task != nil && ev.Task.ID == tk.ID && ev.Why == "progress" && ev.Task.Downloaded > 0 {
				goto pause
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Fatal("did not observe download progress")

pause:
	pauseCtx, pauseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer pauseCancel()
	if err := sc.PauseAll(pauseCtx); err != nil {
		t.Fatalf("PauseAll: %v", err)
	}
	part, err := os.Stat(tk.SavePath + ".part")
	if err != nil {
		t.Fatalf("partial file: %v", err)
	}
	if part.Size() <= 0 || part.Size() >= size {
		t.Fatalf("partial size=%d, want between 1 and %d with preallocation disabled", part.Size(), size-1)
	}
	if _, err := os.Stat(tk.SavePath); !os.IsNotExist(err) {
		t.Fatalf("final path exists before completion: %v", err)
	}
}

// TestSchedulerResetsChangedSourceSize 验证远端大小变化时不会将新旧版本
// 按旧 chunk 偏移拼接，而是清零后重新下载。
func TestSchedulerResetsChangedSourceSize(t *testing.T) {
	const oldSize = 4 * 1024 * 1024
	const newSize = 2 * 1024 * 1024
	payload := make([]byte, newSize)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	var sawSecondChunk atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.Itoa(newSize))
		if rng := r.Header.Get("Range"); rng != "" {
			start, end := parseBytesRange(t, rng, newSize)
			if start == newSize/2 {
				sawSecondChunk.Store(true)
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, newSize))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.WriteHeader(http.StatusPartialContent)
			if r.Method != http.MethodHead {
				_, _ = w.Write(payload[start : end+1])
			}
			return
		}
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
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
	if err := st.UpdateTaskMeta(tk.ID, oldSize, true, true, 4); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskProgress(tk.ID, oldSize/2, []int64{oldSize / 4, oldSize / 4, 0, 0}, store.TaskStatus.Paused, ""); err != nil {
		t.Fatal(err)
	}
	part, err := prealloc.Preallocate(tk.SavePath+".part", oldSize)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.WriteAt(bytes.Repeat([]byte{0xee}, oldSize), 0); err != nil {
		t.Fatal(err)
	}
	part.Close()

	ch, unsub := sc.Subscribe()
	defer unsub()
	if err := sc.Start(tk.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case ev := <-ch:
			if ev.Task != nil && ev.Task.ID == tk.ID && (ev.Why == "completed" || ev.Why == "failed") {
				goto doneChanged
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatal("resize download did not finish")

doneChanged:
	got, err := os.ReadFile(tk.SavePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("resized output mismatch: len=%d want=%d", len(got), len(payload))
	}
	if !sawSecondChunk.Load() {
		t.Fatal("engine did not request the fresh second chunk after source size changed")
	}
}

func TestSchedulerResetsChangedETagWithSameSize(t *testing.T) {
	const size = 2 * 1024 * 1024
	oldPayload := bytes.Repeat([]byte{0xaa}, size)
	newPayload := make([]byte, size)
	if _, err := rand.Read(newPayload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v2"`)
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.Itoa(size))
		if rng := r.Header.Get("Range"); rng != "" {
			start, end := parseBytesRange(t, rng, size)
			if r.Header.Get("If-Range") != "" && r.Header.Get("If-Range") != `"v2"` {
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(newPayload)
				}
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.WriteHeader(http.StatusPartialContent)
			if r.Method != http.MethodHead {
				_, _ = w.Write(newPayload[start : end+1])
			}
			return
		}
		if r.Method != http.MethodHead {
			_, _ = w.Write(newPayload)
		}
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
	if err := st.UpdateTaskProgress(tk.ID, size, []int64{size / 2, size / 2}, store.TaskStatus.Paused, ""); err != nil {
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
	for time.Now().Before(deadline) {
		select {
		case ev := <-ch:
			if ev.Task != nil && ev.Task.ID == tk.ID && (ev.Why == "completed" || ev.Why == "failed") {
				goto doneETag
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatal("ETag-reset download did not finish")

doneETag:
	got, err := os.ReadFile(tk.SavePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, newPayload) {
		t.Fatal("output reused bytes from the old ETag")
	}
	persisted, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.ETag != `"v2"` {
		t.Fatalf("persisted ETag=%q, want v2", persisted.ETag)
	}
}

func TestSchedulerResetsProgressWhenPartFileWasDeleted(t *testing.T) {
	const size = 2 * 1024 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.Itoa(size))
		if rng := r.Header.Get("Range"); rng != "" {
			start, end := parseBytesRange(t, rng, size)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.WriteHeader(http.StatusPartialContent)
			if r.Method != http.MethodHead {
				_, _ = w.Write(payload[start : end+1])
			}
			return
		}
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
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
	if err := st.UpdateTaskProgress(tk.ID, size, []int64{size / 2, size / 2}, store.TaskStatus.Paused, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskChunkRanges(tk.ID, []int64{0, size/2 - 1, size / 2, size - 1}); err != nil {
		t.Fatal(err)
	}
	// .part 被用户或清理工具删除，但数据库仍记录旧分片已完成。

	ch, unsub := sc.Subscribe()
	defer unsub()
	if err := sc.Start(tk.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case ev := <-ch:
			if ev.Task != nil && ev.Task.ID == tk.ID && (ev.Why == "completed" || ev.Why == "failed") {
				goto doneMissingPart
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatal("missing-part download did not finish")

doneMissingPart:
	got, err := os.ReadFile(tk.SavePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("resume after deleting .part produced holes or stale bytes")
	}
}

func TestValidateFileExistenceMarksPausedMissingPart(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tk := &store.Task{
		ID: "paused-missing", URL: "https://example/file",
		SavePath: filepath.Join(dir, "out.bin"), Protocol: string(protocol.ProtoHTTP),
		ChunkCount: 1, TotalSize: 1024, Downloaded: 512,
		ChunkProgress: []int64{512}, IsAllocated: true,
		Status: store.TaskStatus.Paused,
	}
	if err := st.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskProgress(tk.ID, tk.Downloaded, tk.ChunkProgress, tk.Status, ""); err != nil {
		t.Fatal(err)
	}
	sc := New(st)
	sc.ValidateFileExistence()
	got, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.TaskStatus.FileLost {
		t.Fatalf("status=%s, want FileLost", got.Status)
	}
}

func TestResourceValidatorsChanged(t *testing.T) {
	tests := []struct {
		name           string
		oldETag, oldLM string
		newETag, newLM string
		want           bool
	}{
		{"no old validator", "", "", `"v1"`, "", false},
		{"same etag", `"v1"`, "a", `"v1"`, "b", false},
		{"changed etag", `"v1"`, "a", `"v2"`, "a", true},
		{"same last modified", "", "a", `"v1"`, "a", false},
		{"changed last modified", "", "a", "", "b", true},
		{"old validator disappeared", `"v1"`, "", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resourceValidatorsChanged(tt.oldETag, tt.oldLM, tt.newETag, tt.newLM); got != tt.want {
				t.Fatalf("resourceValidatorsChanged()=%v, want %v", got, tt.want)
			}
		})
	}
}

func TestMigrateLegacyDownloadToPart(t *testing.T) {
	t.Run("partial task", func(t *testing.T) {
		dir := t.TempDir()
		final := filepath.Join(dir, "out.bin")
		payload := []byte("legacy partial bytes")
		if err := os.WriteFile(final, payload, 0o644); err != nil {
			t.Fatal(err)
		}
		tk := &store.Task{SavePath: final, IsAllocated: true, Downloaded: int64(len(payload))}
		if err := migrateLegacyDownloadToPart(tk); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(final + ".part")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("migrated bytes=%q, want %q", got, payload)
		}
		if _, err := os.Stat(final); !os.IsNotExist(err) {
			t.Fatalf("legacy final path still exists: %v", err)
		}
	})

	t.Run("unrelated file", func(t *testing.T) {
		dir := t.TempDir()
		final := filepath.Join(dir, "keep.bin")
		if err := os.WriteFile(final, []byte("user data"), 0o644); err != nil {
			t.Fatal(err)
		}
		tk := &store.Task{SavePath: final}
		if err := migrateLegacyDownloadToPart(tk); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(final); err != nil {
			t.Fatalf("unrelated final file was moved: %v", err)
		}
	})

	t.Run("target collision", func(t *testing.T) {
		dir := t.TempDir()
		final := filepath.Join(dir, "out.bin")
		for _, path := range []string{final, final + ".part"} {
			if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := migrateLegacyDownloadToPart(&store.Task{SavePath: final, Downloaded: 1}); err == nil {
			t.Fatal("target collision was not reported")
		}
	})
}

// TestStartIsAsync 验证 Start 在探测/预分配期间不会阻塞调用方。
// 用一个立即关闭的 HTTP 服务模拟探测失败（连接被拒），Start 必须
// 立即返回 nil；随后任务被标记为 Failed，并通过事件通道发布。
//
// 这是 UI 不卡死的核心保证：探测超时（最长 30s）发生在后台 goroutine。
func TestStartIsAsync(t *testing.T) {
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

	// Add 一个指向不存在端口的任务；探测会失败（连接被拒）。
	tk, err := sc.Add(AddTaskInput{
		URL:        "http://127.0.0.1:1/never.bin", // 端口 1 通常无监听
		SavePath:   filepath.Join(dir, "out.bin"),
		Protocol:   protocol.ProtoHTTP,
		ChunkCount: 4,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start 必须立即返回 nil —— 不能因探测阻塞。
	startReturned := make(chan time.Duration, 1)
	startStart := time.Now()
	if err := sc.Start(tk.ID); err != nil {
		t.Fatalf("Start returned error: %v", err)
	}
	startReturned <- time.Since(startStart)

	const startBudget = 500 * time.Millisecond
	select {
	case d := <-startReturned:
		if d > startBudget {
			t.Fatalf("Start blocked for %v, want < %v (probe must be async)", d, startBudget)
		}
	case <-time.After(startBudget):
		t.Fatalf("Start did not return within %v", startBudget)
	}

	// 等待任务变为 Failed。
	ch, unsub := sc.Subscribe()
	defer unsub()
	deadline := time.Now().Add(10 * time.Second)
	failed := false
	for time.Now().Before(deadline) && !failed {
		select {
		case ev := <-ch:
			if ev.Task != nil && ev.Task.ID == tk.ID && ev.Task.Status == store.TaskStatus.Failed {
				failed = true
			}
		case <-time.After(100 * time.Millisecond):
			cur, _ := st.GetTask(tk.ID)
			if cur != nil && cur.Status == store.TaskStatus.Failed {
				failed = true
			}
		}
	}
	if !failed {
		cur, _ := st.GetTask(tk.ID)
		t.Fatalf("task did not reach Failed status; current=%v", cur)
	}

	// 失败时 ErrorMessage 必须非空，UI 才能展示原因。
	persisted, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.ErrorMessage == "" {
		t.Error("Failed task has empty ErrorMessage; UI cannot show reason")
	}
}

func TestSchedulerRetriesRateLimitedProbe(t *testing.T) {
	const size = 256 * 1024
	payload := bytes.Repeat([]byte{0x5a}, size)
	var headCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead && headCalls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("ETag", `"rate-test"`)
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.Itoa(size))
		if rng := r.Header.Get("Range"); rng != "" {
			start, end := parseBytesRange(t, rng, size)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.WriteHeader(http.StatusPartialContent)
			if r.Method != http.MethodHead {
				_, _ = w.Write(payload[start : end+1])
			}
			return
		}
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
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
	ch, unsub := sc.Subscribe()
	defer unsub()
	if err := sc.Start(tk.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case ev := <-ch:
			if ev.Task != nil && ev.Task.ID == tk.ID && (ev.Why == "completed" || ev.Why == "failed") {
				goto doneRateLimit
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Fatal("rate-limited probe was not retried")

doneRateLimit:
	persisted, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Status != store.TaskStatus.Completed {
		t.Fatalf("status=%s, want Completed", persisted.Status)
	}
	if headCalls.Load() < 2 {
		t.Fatalf("HEAD calls=%d, want at least 2", headCalls.Load())
	}
}

func parseBytesRange(t *testing.T, rng string, size int64) (int64, int64) {
	t.Helper()
	if !strings.HasPrefix(rng, "bytes=") {
		t.Fatalf("bad range %q", rng)
	}
	body := strings.TrimPrefix(rng, "bytes=")
	dash := strings.IndexByte(body, '-')
	if dash < 0 {
		t.Fatalf("no dash in %q", rng)
	}
	s, err := strconv.ParseInt(body[:dash], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	e, err := strconv.ParseInt(body[dash+1:], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if e >= size {
		e = size - 1
	}
	return s, e
}

// TestReclaimDownloadingTasks 模拟上次进程崩溃留下的 Downloading 任务
// (store 中仍是 Downloading,但 engine 已经没在跑了)。
// ReclaimDownloadingTasks 必须把它们回收成 Paused,保留 chunk_progress
// 和 downloaded 字节数,并发出 "paused" 事件供 UI 同步行状态。
func TestReclaimDownloadingTasks(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mkTask := func(id string, status store.Status, downloaded int64, chunkProg []int64) {
		tk := &store.Task{
			ID:            id,
			URL:           "http://example/" + id,
			SavePath:      filepath.Join(dir, id+".bin"),
			Protocol:      string(protocol.ProtoHTTP),
			ChunkCount:    4,
			ChunkProgress: chunkProg,
			Status:        status,
			Downloaded:    downloaded,
		}
		if err := st.CreateTask(tk); err != nil {
			t.Fatal(err)
		}
		if status != store.TaskStatus.Pending {
			if err := st.UpdateTaskProgress(id, downloaded, chunkProg, status, ""); err != nil {
				t.Fatal(err)
			}
		}
	}

	// 4 个任务覆盖各状态。Downloading 的那个是关键——模拟崩溃残留。
	mkTask("dl-stuck", store.TaskStatus.Downloading, 4096, []int64{1024, 1024, 1024, 1024})
	mkTask("paused", store.TaskStatus.Paused, 2048, []int64{512, 512, 512, 512})
	mkTask("pending", store.TaskStatus.Pending, 0, []int64{0, 0, 0, 0})
	mkTask("completed", store.TaskStatus.Completed, 8192, []int64{2048, 2048, 2048, 2048})

	sc := New(st)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 订阅事件,确认 ReclaimDownloadingTasks 为每个被回收任务发 "paused"。
	ch, unsub := sc.Subscribe()
	defer unsub()

	reclaimed, err := sc.ReclaimDownloadingTasks()
	if err != nil {
		t.Fatalf("ReclaimDownloadingTasks: %v", err)
	}
	if len(reclaimed) != 1 || reclaimed[0] != "dl-stuck" {
		t.Errorf("reclaimed = %v, want [dl-stuck]", reclaimed)
	}

	// 1) dl-stuck 现在是 Paused,且字节进度完整保留。
	got, err := st.GetTask("dl-stuck")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.TaskStatus.Paused {
		t.Errorf("dl-stuck status = %s, want Paused", got.Status)
	}
	if got.Downloaded != 4096 {
		t.Errorf("dl-stuck downloaded = %d, want 4096 (preserved)", got.Downloaded)
	}
	wantCP := []int64{1024, 1024, 1024, 1024}
	if len(got.ChunkProgress) != len(wantCP) {
		t.Fatalf("dl-stuck chunk_progress len = %d, want %d", len(got.ChunkProgress), len(wantCP))
	}
	for i, v := range wantCP {
		if got.ChunkProgress[i] != v {
			t.Errorf("dl-stuck chunk_progress[%d] = %d, want %d", i, got.ChunkProgress[i], v)
		}
	}

	// 2) 其他状态的任务不应被改动。
	for _, id := range []string{"paused", "pending", "completed"} {
		got, err := st.GetTask(id)
		if err != nil {
			t.Fatal(err)
		}
		switch id {
		case "paused":
			if got.Status != store.TaskStatus.Paused {
				t.Errorf("%s status = %s, want Paused (unchanged)", id, got.Status)
			}
		case "pending":
			if got.Status != store.TaskStatus.Pending {
				t.Errorf("%s status = %s, want Pending (unchanged)", id, got.Status)
			}
		case "completed":
			if got.Status != store.TaskStatus.Completed {
				t.Errorf("%s status = %s, want Completed (unchanged)", id, got.Status)
			}
		}
	}

	// 3) 收到了一条 "paused" 事件,目标是 dl-stuck。
	select {
	case ev := <-ch:
		if ev.Task == nil || ev.Task.ID != "dl-stuck" {
			t.Errorf("event task id = %v, want dl-stuck", ev.Task)
		}
		if ev.Task.Status != store.TaskStatus.Paused {
			t.Errorf("event task status = %s, want Paused", ev.Task.Status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("did not receive paused event within 2s")
	}

	// 4) 幂等:再调一次不会报错也不会留下任何 Downloading。
	if _, err := sc.ReclaimDownloadingTasks(); err != nil {
		t.Fatalf("second ReclaimDownloadingTasks: %v", err)
	}
	tasks, _ := st.ListTasks(store.FilterDownloading, store.SortCreatedDesc)
	if len(tasks) != 0 {
		t.Errorf("found %d Downloading tasks after idempotent reclaim, want 0", len(tasks))
	}

	_ = ctx
}

// TestPauseAll 验证正常退出路径:scheduler 在下载中途被要求全部暂停,
// 每个正在运行的 job 都会被 cancel 并落盘 Paused,chunk_progress 保留,
// 且 wg.Wait() 在所有 job goroutine 退出后才返回——避免"已 cancel 但
// DB 仍是 Downloading"的窗口。
func TestPauseAll(t *testing.T) {
	// 单 chunk 32 KiB 让 probe 一次性返回;其余字节按字节流式推,每字节
	// 10us,使 engine 在短时间内能持续推进但远跑不完整个文件——
	// 足以让 PauseAll 命中 Downloading+有进度的窗口。
	const size = 8 * 1024 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.Itoa(size))
		if rng := r.Header.Get("Range"); rng != "" {
			start, end := parseBytesRange(t, rng, size)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.WriteHeader(http.StatusPartialContent)
			// 慢推：每个 chunk 拉长到 ~100ms，让 PauseAll 有充裕窗口。
			flusher, _ := w.(http.Flusher)
			for i := start; i <= end; i++ {
				if _, err := w.Write(payload[i : i+1]); err != nil {
					return
				}
				if flusher != nil && (i-start)%4096 == 0 {
					flusher.Flush()
				}
				if i%64 == 0 {
					time.Sleep(time.Millisecond)
				}
			}
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write(payload[:4096])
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
	if err := sc.Start(tk.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// 等任务进入 Downloading(server 慢推,引擎一启动就会处于 Downloading
	// 一段时间)。要验证 PauseAll 保留下载字节,得继续等到至少有一个
	// progress 事件携带非零 chunk_progress。
	ch, unsub := sc.Subscribe()
	defer unsub()
	deadline := time.Now().Add(10 * time.Second)
	seenProgress := false
	for time.Now().Before(deadline) {
		select {
		case ev := <-ch:
			if ev.Task != nil && ev.Task.ID == tk.ID && ev.Why == "progress" {
				for _, v := range ev.Task.ChunkProgress {
					if v > 0 {
						seenProgress = true
					}
				}
			}
		case <-time.After(5 * time.Millisecond):
		}
		if seenProgress {
			break
		}
	}

	if !seenProgress {
		t.Fatal("did not see any progress event with non-zero chunk_progress before deadline")
	}

	// PauseAll 必须阻塞至 DB 反映 Paused;用 5s 超时——足够正常退出,
	pauseCtx, pauseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer pauseCancel()
	if err := sc.PauseAll(pauseCtx); err != nil {
		t.Fatalf("PauseAll: %v", err)
	}

	cur, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Paused {
		t.Errorf("status after PauseAll = %s, want Paused", cur.Status)
	}
	// chunk_progress 必须保留(下载过的字节不应丢失)。
	var hasProgress bool
	for _, v := range cur.ChunkProgress {
		if v > 0 {
			hasProgress = true
			break
		}
	}
	if !hasProgress {
		t.Errorf("chunk_progress all zero after PauseAll; want partial progress preserved: %v", cur.ChunkProgress)
	}

	// scheduler.jobs 在 PauseAll 返回后应清空。
	sc.mu.Lock()
	jobsLeft := len(sc.jobs)
	sc.mu.Unlock()
	if jobsLeft != 0 {
		t.Errorf("scheduler.jobs has %d entries after PauseAll, want 0", jobsLeft)
	}

	// 再次 PauseAll 是幂等的,不会阻塞或报错。
	if err := sc.PauseAll(pauseCtx); err != nil {
		t.Errorf("second PauseAll: %v", err)
	}
}

// TestPauseAll_Timeout 验证 ctx 取消时 PauseAll 立即返回 ctx.Err(),
// 不再无止境阻塞;残余 Downloading 任务由下次冷启动的
// ReclaimDownloadingTasks 兜底,不在本测试的关注范围内。
func TestPauseAll_Timeout(t *testing.T) {
	// 一个在 ctx 取消前不会退出循环的"挂起 job":模拟 engine 收到 cancel
	// 但 goroutine 因某些原因(如 GC、I/O 卡顿)在 ctx 触发后仍未跑完
	// markStatusFromJob。我们用 sync.WaitGroup 模拟一个故意延迟 wg.Done()
	// 的 per-job goroutine,绕过真实的 engine 路径,只验证 PauseAll 的
	// 超时契约。
	sc := &Scheduler{
		jobs: map[string]*runningJob{},
	}

	released := make(chan struct{})
	sc.wg.Add(1)
	go func() {
		<-released
		sc.wg.Done()
	}()

	// ctx 已超时:即使 wg 还没归零,PauseAll 也必须返回 DeadlineExceeded。
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := sc.PauseAll(ctx)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("PauseAll returned nil; want context.DeadlineExceeded")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("PauseAll err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Errorf("PauseAll blocked for %v; want close to ctx deadline (50ms)", elapsed)
	}

	// 释放挂起 goroutine 防止测试 goroutine 泄漏。
	close(released)
}

// TestPauseDuringPrepare 验证「Start 已预留 slot、但 engine 还没接管」
// 的准备阶段中,scheduler.Pause 必须能立即中止任务并把状态落盘为
// Paused,而不是只能等 startAsync 自然跑完探测/预分配。
func TestPauseDuringPrepare(t *testing.T) {
	// 一个故意在 probe 阶段挂住的 server：handler 阻塞直到测试主动
	// 关闭 channel,确保 Start 在探测返回前一直处于准备阶段。
	releaseProbe := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-releaseProbe:
		case <-r.Context().Done():
		}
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
	if err := sc.Start(tk.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// 等到「准备阶段」真的命中：scheduler.jobs 出现 slot,且 IsPreparing 为 true。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sc.IsPreparing(tk.ID) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !sc.IsPreparing(tk.ID) {
		close(releaseProbe)
		t.Fatal("task did not enter prepare phase within deadline")
	}

	// 订阅事件,验证 abortPrepare 会发出 paused 通知。
	ch, unsub := sc.Subscribe()
	defer unsub()

	if err := sc.Pause(tk.ID); err != nil {
		t.Fatalf("Pause: %v", err)
	}

	// 必须阻塞到准备阶段退出；2s 足够正常路径。
	pauseCtx, pauseCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer pauseCancel()
	if err := sc.PauseAll(pauseCtx); err != nil {
		t.Fatalf("PauseAll: %v", err)
	}

	// 让挂住的 probe handler 收尾,避免 server 协程泄漏。
	close(releaseProbe)

	cur, err := st.GetTask(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Paused {
		t.Errorf("status after prepare-phase Pause = %s, want Paused", cur.Status)
	}

	// scheduler.jobs 必须清空。
	sc.mu.Lock()
	jobsLeft := len(sc.jobs)
	sc.mu.Unlock()
	if jobsLeft != 0 {
		t.Errorf("scheduler.jobs has %d entries, want 0", jobsLeft)
	}

	// 收到至少一条 paused 事件。
	select {
	case ev := <-ch:
		if ev.Task == nil || ev.Task.ID != tk.ID || ev.Why != "paused" {
			t.Errorf("event = %+v, want Why=paused for task %s", ev, tk.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("did not receive paused event")
	}
}

// TestPauseAllDuringPrepare 验证「暂停全部」同样能命中准备中的任务，
// 而不是被 wg.Wait() 提前绕过。
func TestPauseAllDuringPrepare(t *testing.T) {
	releaseProbe := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-releaseProbe:
		case <-r.Context().Done():
		}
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

	var ids []string
	for i := range 3 {
		tk, err := sc.Add(AddTaskInput{
			URL: srv.URL, SavePath: filepath.Join(dir, fmt.Sprintf("out-%d.bin", i)),
			Protocol: protocol.ProtoHTTP, ChunkCount: 2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := sc.Start(tk.ID); err != nil {
			t.Fatalf("Start %d: %v", i, err)
		}
		ids = append(ids, tk.ID)
		// newID 基于毫秒级时间戳,串行添加之间留出 2ms 防止 UNIQUE 冲突。
		time.Sleep(2 * time.Millisecond)
	}

	// 等所有任务都进入 prepare。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ready := true
		for _, id := range ids {
			if !sc.IsPreparing(id) {
				ready = false
				break
			}
		}
		if ready {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, id := range ids {
		if !sc.IsPreparing(id) {
			close(releaseProbe)
			t.Fatalf("task %s not in prepare phase", id)
		}
	}

	pauseCtx, pauseCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer pauseCancel()
	if err := sc.PauseAll(pauseCtx); err != nil {
		t.Fatalf("PauseAll: %v", err)
	}
	close(releaseProbe)

	for _, id := range ids {
		cur, err := st.GetTask(id)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Status != store.TaskStatus.Paused {
			t.Errorf("task %s status = %s, want Paused", id, cur.Status)
		}
	}
	sc.mu.Lock()
	jobsLeft := len(sc.jobs)
	sc.mu.Unlock()
	if jobsLeft != 0 {
		t.Errorf("scheduler.jobs has %d entries, want 0", jobsLeft)
	}
}

// blockingServer 返回一个 HTTP handler,会一直等到 releaseProbe 关闭
// 才向客户端回写响应——用于让 task 稳定停留在 sc.jobs 的 prepare slot 里。
func blockingServer(t *testing.T, releaseProbe <-chan struct{}) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-releaseProbe:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Length", "1")
		w.WriteHeader(200)
		_, _ = w.Write([]byte{0})
	}))
	t.Cleanup(srv.Close)
	return srv, srv.URL
}

// newTestScheduler 创建一个由 st 支撑的 scheduler 与已激活的 Run loop。
// 返回的 cleanup 函数 stop Run 并等所有 job 落盘后返回——必须在 defer st.Close()
// 之前调用,否则 worker 写 store 时 DB 已关闭,导致 TempDir 清理失败。
func newTestScheduler(t *testing.T, st *store.Store, cap int) (sc *Scheduler, cleanup func()) {
	t.Helper()
	sc = New(st)
	sc.SetMaxConcurrent(cap)
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		sc.Run(ctx)
		close(runDone)
	}()
	return sc, func() {
		cancel()
		<-runDone
		sc.PauseAll(context.Background())
	}
}

// TestMaxConcurrent_QueuesNewTasksBeyondCap 验证:占住 slot 后,新加入的
// Start 在 cap 已达时静默排队,不报错、不占 slot,任务保持 Pending。
func TestMaxConcurrent_QueuesNewTasksBeyondCap(t *testing.T) {
	releaseProbe := make(chan struct{})
	_, url := blockingServer(t, releaseProbe)

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sc := New(st)
	sc.SetMaxConcurrent(1) // 单 slot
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

	a, err := sc.Add(AddTaskInput{
		URL: url, SavePath: filepath.Join(dir, "a.bin"),
		Protocol: protocol.ProtoHTTP, ChunkCount: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := sc.Add(AddTaskInput{
		URL: url, SavePath: filepath.Join(dir, "b.bin"),
		Protocol: protocol.ProtoHTTP, ChunkCount: 2,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 启动 A;等其占住 slot。
	if err := sc.Start(a.ID); err != nil {
		t.Fatalf("Start A: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return sc.IsPreparing(a.ID) })

	// 关键断言:Start B 在 cap 已达时必须返回 nil 且 B 不进入 prepare。
	if err := sc.Start(b.ID); err != nil {
		t.Fatalf("Start B at cap should silently queue, got %v", err)
	}
	if sc.IsPreparing(b.ID) {
		t.Fatalf("B should not be in prepare phase; cap should have queued it")
	}
	cur, err := st.GetTask(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != store.TaskStatus.Pending {
		t.Fatalf("B status = %s, want Pending", cur.Status)
	}

	// 收尾:先解锁 probe 让 HTTP handler 退出,再 PauseAll 让 worker 落盘。
	close(releaseProbe)
	pauseCtx, pauseCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer pauseCancel()
	if err := sc.PauseAll(pauseCtx); err != nil {
		t.Fatalf("PauseAll: %v", err)
	}
}

// TestMaxConcurrent_PromotesFIFOOnCompletion 验证:有多个 Pending 排队时,
// 提升顺序按 created_at 升序(FIFO),不是后进先出。
func TestMaxConcurrent_PromotesFIFOOnCompletion(t *testing.T) {
	releaseProbe := make(chan struct{})
	_, url := blockingServer(t, releaseProbe)

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sc := New(st)
	sc.SetMaxConcurrent(1)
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

	// 创建 A、B、C,串行调用 newID 需要至少 1ms 间隔,避免 ts- 同。
	mk := func(name string) string {
		t.Helper()
		tk, err := sc.Add(AddTaskInput{
			URL: url, SavePath: filepath.Join(dir, name),
			Protocol: protocol.ProtoHTTP, ChunkCount: 2,
		})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
		return tk.ID
	}
	a, b, c := mk("a.bin"), mk("b.bin"), mk("c.bin")

	if err := sc.Start(a); err != nil {
		t.Fatalf("Start A: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return sc.IsPreparing(a) })

	// B、C 直接超 cap 排队。
	if err := sc.Start(b); err != nil {
		t.Fatalf("Start B at cap: %v", err)
	}
	if err := sc.Start(c); err != nil {
		t.Fatalf("Start C at cap: %v", err)
	}
	// 解锁 probe: A 完成/失败 → promotePending 应按 FIFO 拉 B 而不是 C。
	close(releaseProbe)

	// 订阅事件流;等 B 收到 started,而不是 C——证明 FIFO 顺序。
	ch, unsub := sc.Subscribe()
	defer unsub()
	bStartedFirst := false
	timeoutCh := time.After(3 * time.Second)
	for !bStartedFirst {
		select {
		case ev := <-ch:
			if ev.Task == nil {
				continue
			}
			if ev.Task.ID == c && ev.Why == "started" {
				t.Fatalf("C was promoted before B — promote is not FIFO")
			}
			if ev.Task.ID == b && ev.Why == "started" {
				bStartedFirst = true
			}
		case <-timeoutCh:
			t.Fatalf("B was never promoted within 3s; FIFO broken")
		}
	}

	// 收尾。
	pauseCtx, pauseCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer pauseCancel()
	if err := sc.PauseAll(pauseCtx); err != nil {
		t.Fatalf("PauseAll: %v", err)
	}
}

// TestMaxConcurrent_RaiseCapPromotesPending 验证:用户在设置里把
// MaxConcurrent 调大时,SetMaxConcurrent 立即把超额期间累积的 Pending
// 任务提升到 Downloading,直到达到新上限。
func TestMaxConcurrent_RaiseCapPromotesPending(t *testing.T) {
	releaseProbe := make(chan struct{})
	_, url := blockingServer(t, releaseProbe)

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sc := New(st)
	sc.SetMaxConcurrent(1)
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

	mk := func(name string) string {
		t.Helper()
		tk, err := sc.Add(AddTaskInput{
			URL: url, SavePath: filepath.Join(dir, name),
			Protocol: protocol.ProtoHTTP, ChunkCount: 2,
		})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
		return tk.ID
	}
	a, b, c := mk("a.bin"), mk("b.bin"), mk("c.bin")

	// A 占用 slot;B、C 在 cap=1 下保持 Pending。
	if err := sc.Start(a); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return sc.IsPreparing(a) })
	if err := sc.Start(b); err != nil {
		t.Fatal(err)
	}
	if err := sc.Start(c); err != nil {
		t.Fatal(err)
	}

	// 把 cap 从 1 调到 2;SetMaxConcurrent 内部应当触发 promotePending,
	// 提升一个排队任务(预期 B,FIFO)。
	sc.SetMaxConcurrent(2)

	promoted := waitForPick(t, 3*time.Second, func() string {
		if sc.IsPreparing(b) {
			return "B"
		}
		if sc.IsPreparing(c) {
			return "C"
		}
		return ""
	})
	if promoted != "B" {
		t.Fatalf("after raising cap, expected B to be promoted first, got %q", promoted)
	}
	// C 仍应是 Pending(没那么多 slot)。
	if sc.IsPreparing(c) {
		t.Fatalf("C should remain Pending; cap is 2 with A and B using both slots")
	}

	// 收尾。
	close(releaseProbe)
	pauseCtx, pauseCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer pauseCancel()
	if err := sc.PauseAll(pauseCtx); err != nil {
		t.Fatalf("PauseAll: %v", err)
	}
}

// waitFor 轮询 cond,直到返回 true 或 timeout。失败时调用 t.Fatal。
func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v", timeout)
}

// waitForPick 等 cond 返回非空字符串,返回该字符串;否则超时 fatal。
func waitForPick(t *testing.T, timeout time.Duration, cond func() string) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if s := cond(); s != "" {
			return s
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no pick within %v", timeout)
	return ""
}

// TestSubscribeUnsubscribeRace 回归测试:退订与广播并发时不得 panic。
//
// 旧实现把订阅者快照复制到锁外再发送,退订正好落在那个窗口里把通道
// close 掉,广播就会撞出 "send on closed channel" —— 整个业务进程崩掉。
// 现在发送与关闭都在 subMu 保护下互斥。
func TestSubscribeUnsubscribeRace(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc := New(st)

	const (
		subscribers = 32
		rounds      = 200
	)
	for round := 0; round < rounds; round++ {
		unsubAll := make([]func(), 0, subscribers)
		for i := 0; i < subscribers; i++ {
			_, unsub := sc.Subscribe()
			unsubAll = append(unsubAll, unsub)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				sc.publish(Event{Why: "race"})
			}
		}()
		go func() {
			defer wg.Done()
			for _, u := range unsubAll {
				u()
			}
		}()
		wg.Wait()
	}
}

// TestStartupResumeTaskIDs 校验冷启动自动恢复的候选任务：被回收的残留
// Downloading 任务与库里残留的 Pending 任务都要恢复，已完成/暂停任务不动。
func TestStartupResumeTaskIDs(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mk := func(id string, status store.Status) {
		tk := &store.Task{
			ID:            id,
			URL:           "http://example/" + id,
			SavePath:      filepath.Join(dir, id+".bin"),
			Protocol:      string(protocol.ProtoHTTP),
			ChunkCount:    1,
			ChunkProgress: []int64{0},
			Status:        status,
		}
		if err := st.CreateTask(tk); err != nil {
			t.Fatal(err)
		}
		if status != store.TaskStatus.Pending {
			if err := st.UpdateTaskProgress(id, 0, tk.ChunkProgress, status, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("dl", store.TaskStatus.Downloading)
	mk("pending", store.TaskStatus.Pending)
	mk("paused", store.TaskStatus.Paused)
	mk("done", store.TaskStatus.Completed)

	sc := New(st)
	reclaimed, err := sc.ReclaimDownloadingTasks()
	if err != nil {
		t.Fatalf("ReclaimDownloadingTasks: %v", err)
	}
	ids, err := sc.StartupResumeTaskIDs(reclaimed)
	if err != nil {
		t.Fatalf("StartupResumeTaskIDs: %v", err)
	}
	got := map[string]bool{}
	for _, id := range ids {
		got[id] = true
	}
	if !got["dl"] || !got["pending"] {
		t.Errorf("StartupResumeTaskIDs = %v, want dl and pending", ids)
	}
	if got["paused"] || got["done"] {
		t.Errorf("StartupResumeTaskIDs 不应包含暂停/已完成任务: %v", ids)
	}
	if len(ids) != 2 {
		t.Errorf("StartupResumeTaskIDs 数量 = %d, want 2 (%v)", len(ids), ids)
	}
}

// TestSetPriority 校验设置任务优先级会写库、夹取到 0..2、发布 updated
// 事件，且不存在的任务返回错误。
func TestSetPriority(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	tk := &store.Task{
		ID:            "p",
		URL:           "http://example/p",
		SavePath:      filepath.Join(dir, "p.bin"),
		Protocol:      string(protocol.ProtoHTTP),
		ChunkCount:    1,
		ChunkProgress: []int64{0},
		Status:        store.TaskStatus.Pending,
	}
	if err := st.CreateTask(tk); err != nil {
		t.Fatal(err)
	}
	sc := New(st)
	ch, unsub := sc.Subscribe()
	defer unsub()

	waitUpdated := func(want int) {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case ev := <-ch:
				if ev.Why == "updated" && ev.Task != nil && ev.Task.ID == "p" {
					if ev.Task.Priority != want {
						t.Fatalf("updated 事件优先级 = %d, want %d", ev.Task.Priority, want)
					}
					return
				}
			case <-deadline:
				t.Fatalf("没有收到 priority=%d 的 updated 事件", want)
			}
		}
	}

	if err := sc.SetPriority("p", 1); err != nil {
		t.Fatalf("SetPriority: %v", err)
	}
	if got, _ := st.GetTask("p"); got.Priority != 1 {
		t.Fatalf("库内优先级 = %d, want 1", got.Priority)
	}
	waitUpdated(1)

	if err := sc.SetPriority("p", 99); err != nil {
		t.Fatalf("SetPriority 上越界: %v", err)
	}
	if got, _ := st.GetTask("p"); got.Priority != 2 {
		t.Fatalf("上越界夹取 = %d, want 2", got.Priority)
	}
	waitUpdated(2)

	if err := sc.SetPriority("p", -3); err != nil {
		t.Fatalf("SetPriority 下越界: %v", err)
	}
	if got, _ := st.GetTask("p"); got.Priority != 0 {
		t.Fatalf("下越界夹取 = %d, want 0", got.Priority)
	}
	waitUpdated(0)

	if err := sc.SetPriority("missing", 1); err == nil {
		t.Fatal("不存在的任务应返回错误")
	}
}

// TestEditTask 校验编辑任务：可修改路径/线程数/优先级/镜像/认证，
// 已有进度或运行中/做种中时按约束拒绝，BT 任务保持线程数不变。
func TestEditTask(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mk := func(id, protocolName string, chunks int) *store.Task {
		tk := &store.Task{
			ID: id, URL: "https://example.com/" + id + ".bin",
			SavePath: filepath.Join(dir, id+".bin"), Protocol: protocolName,
			ChunkCount: chunks, ChunkProgress: make([]int64, chunks),
			Status: store.TaskStatus.Pending,
		}
		if err := st.CreateTask(tk); err != nil {
			t.Fatal(err)
		}
		return tk
	}
	mk("e1", string(protocol.ProtoHTTPS), 2)
	mk("bt", string(protocol.ProtoBT), 7)
	sc := New(st)
	ch, unsub := sc.Subscribe()
	defer unsub()

	auth := protocol.AuthOptions{UserAgent: "UA/2", Cookies: "sid=1"}
	if err := sc.EditTask("e1", EditTaskInput{
		SavePath:   filepath.Join(dir, "edited.bin"),
		ChunkCount: 4,
		Priority:   9,
		Mirrors:    []string{"https://mirror.example.com/e1.bin"},
		Auth:       auth,
	}); err != nil {
		t.Fatalf("EditTask: %v", err)
	}
	got, err := st.GetTask("e1")
	if err != nil {
		t.Fatal(err)
	}
	if got.SavePath != filepath.Join(dir, "edited.bin") || got.ChunkCount != 4 || got.Priority != 2 {
		t.Fatalf("编辑后的字段 = %+v", got)
	}
	if len(got.Mirrors) != 1 || got.Mirrors[0] != "https://mirror.example.com/e1.bin" {
		t.Fatalf("Mirrors = %v", got.Mirrors)
	}
	if decodeAuth(got.AuthData) != auth {
		t.Fatalf("AuthData = %q", got.AuthData)
	}
	select {
	case ev := <-ch:
		if ev.Why != "updated" || ev.Task == nil || ev.Task.ID != "e1" {
			t.Fatalf("updated event = %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("编辑后没有发布 updated 事件")
	}

	// 已有下载进度后不能再改路径/线程数，但优先级/认证仍可改。
	if err := st.UpdateTaskProgress("e1", 10, []int64{10, 0, 0, 0}, store.TaskStatus.Paused, ""); err != nil {
		t.Fatal(err)
	}
	if err := sc.EditTask("e1", EditTaskInput{
		SavePath: filepath.Join(dir, "other.bin"), ChunkCount: 4,
		Auth: auth,
	}); err == nil {
		t.Fatal("已有进度时修改保存路径应失败")
	}
	if err := sc.EditTask("e1", EditTaskInput{
		SavePath: filepath.Join(dir, "edited.bin"), ChunkCount: 8,
		Auth: auth,
	}); err == nil {
		t.Fatal("已有进度时修改线程数应失败")
	}
	if err := sc.EditTask("e1", EditTaskInput{
		SavePath: filepath.Join(dir, "edited.bin"), ChunkCount: 4,
		Priority: 1, Auth: auth,
	}); err != nil {
		t.Fatalf("已有进度时改优先级应成功: %v", err)
	}

	// BT 任务保持原线程数，路径可改（尚无进度），并可维护任务级 tracker。
	if err := sc.EditTask("bt", EditTaskInput{
		SavePath: filepath.Join(dir, "bt-dir"), ChunkCount: 99,
		BTTrackers: []string{" udp://task.example:6969/announce ", "udp://task.example:6969/announce", "http://task2.example/announce"},
		Auth:       auth,
	}); err != nil {
		t.Fatalf("BT EditTask: %v", err)
	}
	gotBT, err := st.GetTask("bt")
	if err != nil {
		t.Fatal(err)
	}
	if gotBT.ChunkCount != 7 || gotBT.SavePath != filepath.Join(dir, "bt-dir") {
		t.Fatalf("BT 编辑结果 = %+v", gotBT)
	}
	if len(gotBT.BTTrackers) != 2 || gotBT.BTTrackers[0] != "udp://task.example:6969/announce" || gotBT.BTTrackers[1] != "http://task2.example/announce" {
		t.Fatalf("BT BTTrackers = %v", gotBT.BTTrackers)
	}

	// 运行中与做种中的任务可保存可编辑字段，但不能改保存路径/线程数，
	// 且编辑不会改变当前状态。
	sc.mu.Lock()
	rj := &runningJob{task: gotBT}
	sc.jobs["bt"] = rj
	sc.mu.Unlock()
	if err := sc.EditTask("bt", EditTaskInput{SavePath: filepath.Join(dir, "x"), ChunkCount: 1}); err == nil {
		t.Fatal("运行中的任务修改保存路径应失败")
	}
	if err := sc.EditTask("bt", EditTaskInput{
		SavePath: gotBT.SavePath, ChunkCount: 7,
		Priority: 2, Group: "Running", DownloadLimitKiB: 128,
		BTTrackers: append([]string(nil), gotBT.BTTrackers...),
	}); err != nil {
		t.Fatalf("运行中的任务保存编辑应成功: %v", err)
	}
	gotRunning, err := st.GetTask("bt")
	if err != nil {
		t.Fatal(err)
	}
	if gotRunning.Status != gotBT.Status || gotRunning.Priority != 2 ||
		gotRunning.Group != "Running" || gotRunning.DownloadLimitKiB != 128 {
		t.Fatalf("运行中编辑结果 = %+v", gotRunning)
	}
	rj.dirtyMu.Lock()
	if rj.task.Priority != 2 || rj.task.DownloadLimitKiB != 128 || rj.task.Group != "Running" {
		t.Fatalf("运行中内存快照未同步: priority=%d limit=%d group=%q",
			rj.task.Priority, rj.task.DownloadLimitKiB, rj.task.Group)
	}
	rj.dirtyMu.Unlock()
	sc.mu.Lock()
	delete(sc.jobs, "bt")
	sc.mu.Unlock()

	seed := &seedEntry{}
	sc.seedsMu.Lock()
	sc.btSeeds["bt"] = seed
	sc.seedsMu.Unlock()
	if err := st.UpdateTaskProgress("bt", 0, []int64{0}, store.TaskStatus.Seeding, ""); err != nil {
		t.Fatal(err)
	}
	if err := sc.EditTask("bt", EditTaskInput{SavePath: filepath.Join(dir, "y"), ChunkCount: 7}); err == nil {
		t.Fatal("做种中的任务修改保存路径应失败")
	}
	if err := sc.EditTask("bt", EditTaskInput{
		SavePath: gotBT.SavePath, ChunkCount: 7,
		Priority: 1, Group: "Seeding", UploadLimitKiB: 64,
		BTTrackers: append([]string(nil), gotBT.BTTrackers...),
	}); err != nil {
		t.Fatalf("做种中的任务保存编辑应成功: %v", err)
	}
	gotSeeding, err := st.GetTask("bt")
	if err != nil {
		t.Fatal(err)
	}
	if gotSeeding.Status != store.TaskStatus.Seeding || gotSeeding.Group != "Seeding" || gotSeeding.UploadLimitKiB != 64 {
		t.Fatalf("做种中编辑结果 = %+v", gotSeeding)
	}
	sc.seedsMu.Lock()
	seedUpload := seed.uploadLimitKiB
	sc.seedsMu.Unlock()
	if seedUpload != 64 {
		t.Fatalf("做种句柄限速未同步: %d, want 64", seedUpload)
	}
	sc.seedsMu.Lock()
	delete(sc.btSeeds, "bt")
	sc.seedsMu.Unlock()
	// 清理做种状态，避免影响后续校验用例。
	if err := st.UpdateTaskProgress("bt", 0, []int64{0}, store.TaskStatus.Pending, ""); err != nil {
		t.Fatal(err)
	}

	// 其它状态编辑后保持原状态不变。
	for _, status := range []store.Status{
		store.TaskStatus.Pending, store.TaskStatus.Paused, store.TaskStatus.Completed,
		store.TaskStatus.Failed, store.TaskStatus.FileLost,
	} {
		id := "keep-" + string(status)
		mk(id, string(protocol.ProtoHTTPS), 2)
		if err := st.UpdateTaskProgress(id, 0, []int64{0, 0}, status, ""); err != nil {
			t.Fatal(err)
		}
		if err := sc.EditTask(id, EditTaskInput{
			SavePath: filepath.Join(dir, id+".bin"), ChunkCount: 2, Group: "G-" + string(status),
		}); err != nil {
			t.Fatalf("%s EditTask: %v", status, err)
		}
		got, err := st.GetTask(id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != status || got.Group != "G-"+string(status) {
			t.Fatalf("%s 编辑后状态/分组 = %s/%q, want %s/G-%s",
				status, got.Status, got.Group, status, status)
		}
	}

	// 参数校验。
	if err := sc.EditTask("e1", EditTaskInput{SavePath: "  ", ChunkCount: 4}); err == nil {
		t.Fatal("空保存路径应失败")
	}
	if err := sc.EditTask("e1", EditTaskInput{SavePath: "/x", ChunkCount: 0}); err == nil {
		t.Fatal("非法线程数应失败")
	}
	if err := sc.EditTask("e1", EditTaskInput{SavePath: "/x", ChunkCount: 4, Mirrors: []string{"http://mirror.example.com/x"}}); err == nil {
		t.Fatal("跨协议镜像应失败")
	}
	if err := sc.EditTask("missing", EditTaskInput{SavePath: "/x", ChunkCount: 1}); err == nil {
		t.Fatal("不存在的任务应失败")
	}
	// 非法 tracker 应被拒绝，不覆盖已保存列表。
	if err := sc.EditTask("bt", EditTaskInput{SavePath: gotBT.SavePath, ChunkCount: 7, BTTrackers: []string{"not a url"}}); err == nil {
		t.Fatal("非法 tracker 应失败")
	}
	gotBT, _ = st.GetTask("bt")
	if len(gotBT.BTTrackers) != 2 {
		t.Fatalf("非法 tracker 不应改动已有列表: %v", gotBT.BTTrackers)
	}
}

// TestExportTorrent 校验导出 .torrent：优先落库完整元数据（保留 tracker /
// webseed），只有 info 字典时合成最小种子，未缓存的本机 .torrent 来源
// 可回退原文件；非 BT 任务与尚无元数据的磁力任务返回错误。
func TestExportTorrent(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lgdm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	payload := []byte("export torrent payload bytes")
	torrentPath := makeTestTorrentFile(t, "export.bin", payload, 8<<10, []string{"https://webseed.example/export.bin"})
	full, err := os.ReadFile(torrentPath)
	if err != nil {
		t.Fatal(err)
	}
	info, err := bittorrent.InfoBytesFromTorrentFile(full)
	if err != nil {
		t.Fatal(err)
	}
	wantSum, err := bittorrent.ParseStoredMeta(full, info)
	if err != nil {
		t.Fatal(err)
	}

	mk := func(id, url, protocol string, status store.Status) *store.Task {
		tk := &store.Task{
			ID: id, URL: url, SavePath: filepath.Join(dir, id),
			Protocol: protocol, Status: status,
		}
		if err := st.CreateTask(tk); err != nil {
			t.Fatal(err)
		}
		return tk
	}
	stored := mk("bt-stored", "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", "BT", store.TaskStatus.Completed)
	if err := st.SaveTorrentMeta(stored.ID, info, full); err != nil {
		t.Fatal(err)
	}
	infoOnly := mk("bt-info", "magnet:?xt=urn:btih:89abcdef0123456789abcdef0123456789abcdef", "BT", store.TaskStatus.Paused)
	if err := st.SaveTorrentMeta(infoOnly.ID, info, nil); err != nil {
		t.Fatal(err)
	}
	fromFile := mk("bt-file", torrentPath, "BT", store.TaskStatus.Pending)
	httpTask := mk("http", "https://example.com/a.bin", "HTTPS", store.TaskStatus.Pending)
	noMeta := mk("bt-nometa", "magnet:?xt=urn:btih:fedcba9876543210fedcba9876543210fedcba98", "BT", store.TaskStatus.Pending)

	sc := New(st)
	check := func(id string, wantTrackers bool) {
		t.Helper()
		data, err := sc.ExportTorrent(context.Background(), id)
		if err != nil {
			t.Fatalf("ExportTorrent(%s): %v", id, err)
		}
		sum, err := bittorrent.ParseStoredMeta(data, nil)
		if err != nil {
			t.Fatalf("ParseStoredMeta(%s export): %v", id, err)
		}
		if sum.Name != "export.bin" || sum.InfoHash != wantSum.InfoHash || sum.Total != int64(len(payload)) {
			t.Fatalf("%s exported summary = %+v, want name/hash/total from original", id, sum)
		}
		if wantTrackers {
			mi, err := metainfo.Load(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("parse %s exported torrent: %v", id, err)
			}
			if len(mi.UrlList) == 0 || mi.UrlList[0] != "https://webseed.example/export.bin" {
				t.Fatalf("%s exported webseeds = %v, want original webseed", id, mi.UrlList)
			}
		}
	}
	check(stored.ID, true)
	check(infoOnly.ID, false)
	check(fromFile.ID, true)

	if _, err := sc.ExportTorrent(context.Background(), httpTask.ID); err == nil {
		t.Fatal("非 BT 任务不应导出 .torrent")
	}
	if _, err := sc.ExportTorrent(context.Background(), noMeta.ID); err == nil {
		t.Fatal("尚无元数据的磁力任务不应导出成功")
	}
	if _, err := sc.ExportTorrent(context.Background(), "missing"); err == nil {
		t.Fatal("不存在的任务应返回错误")
	}
}
