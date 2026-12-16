// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package engine

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"lgo_download_manager/internal/protocol"
)

func TestContiguousPrefix(t *testing.T) {
	j := makeJob(4<<20, Options{ChunkCount: 4})
	if len(j.chunks) != 4 {
		t.Fatalf("chunks = %d, want 4", len(j.chunks))
	}
	if got := j.contiguousPrefix(); got != 0 {
		t.Fatalf("no progress prefix = %d, want 0", got)
	}
	c0, c1, c2, c3 := &j.chunks[0], &j.chunks[1], &j.chunks[2], &j.chunks[3]
	c0.progress = c0.end + 1
	c1.progress = c1.start + 100
	c2.progress = c2.end + 1
	c3.progress = c3.end + 1
	want := c1.start + 100
	if got := j.contiguousPrefix(); got != want {
		t.Fatalf("prefix = %d, want %d", got, want)
	}
}

func TestKeepVerifiedPrefix(t *testing.T) {
	j := makeJob(4<<20, Options{ChunkCount: 4})
	for i := range j.chunks {
		j.chunks[i].progress = j.chunks[i].end + 1
	}
	prefix := j.chunks[0].end + 1 + 100
	var bytesDone, resumed atomic.Int64
	var chunksDone atomic.Int32
	j.keepVerifiedPrefix(prefix, &bytesDone, &chunksDone, &resumed)
	if bytesDone.Load() != 0 {
		t.Errorf("bytesDone = %d, want 0", bytesDone.Load())
	}
	if chunksDone.Load() != 1 {
		t.Errorf("chunksDone = %d, want 1", chunksDone.Load())
	}
	if resumed.Load() != prefix {
		t.Errorf("resumed = %d, want %d", resumed.Load(), prefix)
	}
	if got := j.chunks[0].progress; got != j.chunks[0].end+1 {
		t.Errorf("chunk0 progress = %d, want complete", got)
	}
	if got := j.chunks[1].progress; got != j.chunks[1].start+100 {
		t.Errorf("chunk1 progress = %d, want %d", got, j.chunks[1].start+100)
	}
	if got := j.chunks[1].initialResumed; got != 100 {
		t.Errorf("chunk1 initialResumed = %d, want 100", got)
	}
	if got := j.chunks[2].progress; got != j.chunks[2].start {
		t.Errorf("chunk2 progress = %d, want %d", got, j.chunks[2].start)
	}
	if j.contiguousPrefix() != prefix {
		t.Errorf("contiguousPrefix after keep = %d, want %d", j.contiguousPrefix(), prefix)
	}
}

// prefixTestServer 提供一个支持 Range 且在每个区间响应上声明该区间
// sha-256 的 HTTP 服务；served 是来源当前内容。
func prefixTestServer(t *testing.T, payload []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		size := int64(len(payload))
		w.Header().Set("ETag", `"v2"`)
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
			w.WriteHeader(http.StatusOK)
			return
		}
		rng := r.Header.Get("Range")
		if rng == "" {
			w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
			return
		}
		var start, end int64
		if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &start, &end); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if end >= size {
			end = size - 1
		}
		if start < 0 || start > end {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		chunk := payload[start : end+1]
		sum := sha256.Sum256(chunk)
		w.Header().Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(sum[:])+":")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(chunk)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func makePrefixJob(t *testing.T, srvURL string, local, total []byte) *Job {
	t.Helper()
	payload := local
	if payload == nil {
		payload = total
	}
	path := filepath.Join(t.TempDir(), "dest.bin")
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	dest, err := os.OpenFile(path, os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dest.Close() })
	driver, err := protocol.New(srvURL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	totalSize := int64(len(total))
	j := NewJob(driver, totalSize, dest, Options{ChunkCount: 4})
	if len(j.chunks) == 0 {
		t.Fatal("empty chunk plan")
	}
	return j
}

func TestTryPreservePrefix(t *testing.T) {
	payload := make([]byte, 2<<20)
	for i := range payload {
		payload[i] = byte((i*13 + 5) % 251)
	}
	srv := prefixTestServer(t, payload)

	j := makePrefixJob(t, srv.URL, payload, payload)
	prefix := j.chunks[0].end + 1
	j.chunks[0].progress = j.chunks[0].end + 1

	kept, ok := j.tryPreservePrefix(context.Background())
	if !ok || kept != prefix {
		t.Fatalf("tryPreservePrefix = (%d, %v), want (%d, true)", kept, ok, prefix)
	}
	// 只允许尝试一次：再次调用必须直接失败。
	if kept, ok := j.tryPreservePrefix(context.Background()); ok || kept != 0 {
		t.Fatalf("second tryPreservePrefix = (%d, %v), want (0, false)", kept, ok)
	}
}

func TestTryPreservePrefixRejectsChangedContent(t *testing.T) {
	payload := make([]byte, 2<<20)
	for i := range payload {
		payload[i] = byte((i*17 + 1) % 251)
	}
	newPayload := append([]byte(nil), payload...)
	for i := range newPayload[:1<<20] {
		newPayload[i] ^= 0xff
	}
	srv := prefixTestServer(t, newPayload)

	j := makePrefixJob(t, srv.URL, payload, newPayload)
	j.chunks[0].progress = j.chunks[0].end + 1
	if kept, ok := j.tryPreservePrefix(context.Background()); ok || kept != 0 {
		t.Fatalf("changed content tryPreservePrefix = (%d, %v), want (0, false)", kept, ok)
	}
}

func TestTryPreservePrefixRejectsDifferentTotal(t *testing.T) {
	payload := make([]byte, 2<<20)
	shrunk := payload[:1<<20]
	srv := prefixTestServer(t, shrunk)
	j := makePrefixJob(t, srv.URL, payload, shrunk)
	// 构造时用 shrunk 总长度，但把总长度改成旧大小模拟来源大小变化。
	j.total = int64(len(payload))
	j.chunks[0].progress = j.chunks[0].end + 1
	if kept, ok := j.tryPreservePrefix(context.Background()); ok || kept != 0 {
		t.Fatalf("different total tryPreservePrefix = (%d, %v), want (0, false)", kept, ok)
	}
}

func TestKeepVerifiedPrefixResetsChunkSources(t *testing.T) {
	j := makeJob(4<<20, Options{ChunkCount: 4})
	for i := range j.chunks {
		j.chunks[i].src = 1
		j.chunks[i].srcFails = 2
		j.chunks[i].deadSrcs = []int{2}
		j.chunks[i].progress = j.chunks[i].end + 1
	}
	prefix := j.chunks[0].end + 1 + 100
	j.keepVerifiedPrefix(prefix, nil, nil, nil)
	for i := range j.chunks {
		c := &j.chunks[i]
		if c.src != 0 || c.srcFails != 0 || c.deadSrcs != nil {
			t.Fatalf("chunk %d 源状态未复位: src=%d fails=%d dead=%v", i, c.src, c.srcFails, c.deadSrcs)
		}
	}
}
