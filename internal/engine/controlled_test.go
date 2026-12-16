// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lgo_download_manager/internal/prealloc"
	"lgo_download_manager/internal/protocol"
)

// scriptedController 是按脚本返回并发指令的测试控制器。
type scriptedController struct {
	mu           sync.Mutex
	initial      int
	updates      []ConcurrencyUpdate
	observations []ConcurrencyObservation
	idx          int
}

func (c *scriptedController) InitialTarget(maxConc int) int {
	if c.initial <= 0 || c.initial > maxConc {
		return maxConc
	}
	return c.initial
}

func (c *scriptedController) ObserveRound(obs ConcurrencyObservation) ConcurrencyUpdate {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observations = append(c.observations, obs)
	if c.idx >= len(c.updates) {
		return ConcurrencyUpdate{Target: obs.State.Target, Ceiling: obs.State.Ceiling, Reason: "hold"}
	}
	upd := c.updates[c.idx]
	c.idx++
	return upd
}

func (c *scriptedController) snapshot() []ConcurrencyObservation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]ConcurrencyObservation(nil), c.observations...)
}

// recordingTelemetry 记录所有分片样本。
type recordingTelemetry struct {
	mu      sync.Mutex
	samples []ChunkSample
}

func (r *recordingTelemetry) RecordChunk(s ChunkSample) {
	r.mu.Lock()
	r.samples = append(r.samples, s)
	r.mu.Unlock()
}

func (r *recordingTelemetry) snapshot() []ChunkSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ChunkSample(nil), r.samples...)
}

func rangeServerFor(t *testing.T, payload []byte) *httptest.Server {
	t.Helper()
	size := int64(len(payload))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end, err := parseRange(r.Header.Get("Range"), size)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	t.Cleanup(srv.Close)
	return srv
}

// failOnceDriver 在第一次 DownloadChunk 时返回预设错误，之后交给内层驱动。
// 嵌入 protocol.ProtocolDriver 后不再实现 ChunkStreamer，引擎会自然走同步下载路径。
type failOnceDriver struct {
	protocol.ProtocolDriver
	failed atomic.Bool
	err    error
}

func (d *failOnceDriver) DownloadChunk(ctx context.Context, start, end int64,
	file *os.File, onData func(n int)) error {
	if d.failed.CompareAndSwap(false, true) {
		return d.err
	}
	return d.ProtocolDriver.DownloadChunk(ctx, start, end, file, onData)
}

func TestControlledDownloadCompletesAndAdaptsConcurrency(t *testing.T) {
	const size = 8 * 1024 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := rangeServerFor(t, payload)

	destPath := filepath.Join(t.TempDir(), "out.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()

	ctrl := &scriptedController{
		initial: 2,
		updates: []ConcurrencyUpdate{
			{Target: 4, Ceiling: 4, Reason: "test_grow"},
			{Target: 4, Ceiling: 4, Reason: "test_hold"},
		},
	}
	telemetry := &recordingTelemetry{}
	var (
		mu        sync.Mutex
		changes   []string
		lastProg  Progress
		progressN int
	)
	job := NewJob(driver, size, dest, Options{
		TaskID:                "controlled-1",
		ChunkCount:            16,
		MinChunkSize:          64 * 1024,
		ConcurrencyController: ctrl,
		Telemetry:             telemetry,
		Progress: func(p Progress) {
			mu.Lock()
			lastProg = p
			progressN++
			mu.Unlock()
		},
		OnConcurrencyChanged: func(old, new int, reason string) {
			mu.Lock()
			changes = append(changes, fmt.Sprintf("%d->%d:%s", old, new, reason))
			mu.Unlock()
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("payload mismatch")
	}

	mu.Lock()
	gotChanges := append([]string(nil), changes...)
	gotLast := lastProg
	gotProgressN := progressN
	mu.Unlock()
	if len(gotChanges) != 1 || gotChanges[0] != "2->4:test_grow" {
		t.Fatalf("OnConcurrencyChanged = %v, want [2->4:test_grow]", gotChanges)
	}
	if gotProgressN == 0 || gotLast.DownloadedBytes != size {
		t.Fatalf("final progress = %+v (calls=%d), want DownloadedBytes=%d", gotLast, gotProgressN, size)
	}

	observations := ctrl.snapshot()
	if len(observations) < 2 {
		t.Fatalf("ObserveRound 调用 %d 次, 需要至少 2 次来观察并发调整", len(observations))
	}
	for i, obs := range observations {
		if obs.HadError {
			t.Errorf("observation %d 不应带 HadError", i)
		}
		if obs.RoundBytes <= 0 || obs.RoundDuration <= 0 || obs.ThroughputBPS <= 0 {
			t.Errorf("observation %d 吞吐观测不完整: %+v", i, obs)
		}
		if obs.State.RemainingChunks <= 0 {
			t.Errorf("observation %d RemainingChunks=%d", i, obs.State.RemainingChunks)
		}
		if obs.State.Target <= 0 || obs.State.Floor != 1 {
			t.Errorf("observation %d 并发状态异常: %+v", i, obs.State)
		}
	}
	if observations[0].State.Target != 2 {
		t.Errorf("首轮目标并发 = %d, want 2", observations[0].State.Target)
	}
	if observations[1].State.Target != 4 {
		t.Errorf("第二轮目标并发 = %d, want 4 (控制器上调已生效)", observations[1].State.Target)
	}

	samples := telemetry.snapshot()
	if len(samples) == 0 {
		t.Fatal("Telemetry 未收到任何分片样本")
	}
	var sum int64
	for _, s := range samples {
		if s.Err != nil {
			t.Errorf("成功下载路径出现错误样本: %+v", s)
		}
		if s.TaskID != "controlled-1" {
			t.Errorf("样本 TaskID = %q", s.TaskID)
		}
		if s.Attempt != 1 {
			t.Errorf("样本 Attempt = %d, want 1", s.Attempt)
		}
		if s.Dur <= 0 || s.TTFB <= 0 {
			t.Errorf("样本缺少耗时/TTFB: %+v", s)
		}
		sum += s.Bytes
	}
	if sum != size {
		t.Fatalf("样本字节合计 %d, want %d", sum, size)
	}
}

func TestControlledPathBacksOffAndReplansOnError(t *testing.T) {
	const size = 4 * 1024 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := rangeServerFor(t, payload)

	destPath := filepath.Join(t.TempDir(), "out.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	base, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	// 1ms 的 Retry-After 让受控路径里的退避等待在测试中几乎不耗时。
	drv := &failOnceDriver{
		ProtocolDriver: base,
		err:            protocol.NewStatusErrorWithRetryAfter(http.StatusServiceUnavailable, nil, time.Millisecond),
	}

	ctrl := &scriptedController{
		initial: 4,
		updates: []ConcurrencyUpdate{
			{Target: 2, Ceiling: 2, Reason: "error_backoff"},
		},
	}
	telemetry := &recordingTelemetry{}
	type change struct {
		old, new int
		reason   string
	}
	var (
		mu           sync.Mutex
		changes      []change
		decreased    []int
		planChanged  int
		prefetchOff  = false
		lastProgress Progress
		progressMu   sync.Mutex
	)
	job := NewJob(drv, size, dest, Options{
		TaskID:                "controlled-err",
		ChunkCount:            16,
		MinChunkSize:          64 * 1024,
		MaxRetries:            1,
		Prefetch:              &prefetchOff,
		ConcurrencyController: ctrl,
		Telemetry:             telemetry,
		Progress: func(p Progress) {
			progressMu.Lock()
			lastProgress = p
			progressMu.Unlock()
		},
		OnConcurrencyChanged: func(old, new int, reason string) {
			mu.Lock()
			changes = append(changes, change{old: old, new: new, reason: reason})
			mu.Unlock()
		},
		OnChunkCountDecreased: func(newCount int) {
			mu.Lock()
			decreased = append(decreased, newCount)
			mu.Unlock()
		},
		OnPlanChanged: func(ranges []int64) {
			mu.Lock()
			planChanged++
			mu.Unlock()
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	_ = job.Close()

	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("payload mismatch")
	}
	progressMu.Lock()
	finalProgress := lastProgress
	progressMu.Unlock()
	if finalProgress.DownloadedBytes != size {
		t.Fatalf("final progress = %+v", finalProgress)
	}

	mu.Lock()
	gotChanges := append([]change(nil), changes...)
	gotDecreased := append([]int(nil), decreased...)
	gotPlan := planChanged
	mu.Unlock()
	if len(gotChanges) == 0 {
		t.Fatal("出错后应触发 OnConcurrencyChanged 降并发")
	}
	// 首轮目标并发 4；出错后按控制器指令降到 2（若剩余分片更少会被
	// clampConcurrency 进一步压到剩余数）。后续变化只能是剩余分片收尾
	// 造成的 hold 夹取，不应再出现别的原因。
	first := gotChanges[0]
	if first.old != 4 || first.reason != "error_backoff" || first.new < 1 || first.new > 2 {
		t.Fatalf("首条并发变化 = %+v, want 4->(1..2):error_backoff", first)
	}
	for i, c := range gotChanges[1:] {
		if c.reason != "hold" || c.new > c.old {
			t.Fatalf("第 %d 条并发变化不应出现: %+v", i+1, c)
		}
	}
	if len(gotDecreased) != 1 || gotDecreased[0] != first.new {
		t.Fatalf("OnChunkCountDecreased = %v, want [%d]", gotDecreased, first.new)
	}
	if gotPlan == 0 {
		t.Fatal("出错后应触发 replan 与 OnPlanChanged")
	}

	var hadErrors, clean int
	for _, obs := range ctrl.snapshot() {
		if obs.HadError {
			hadErrors++
		} else {
			clean++
		}
	}
	if hadErrors != 1 {
		t.Fatalf("HadError 观测 %d 次, want 1", hadErrors)
	}
	if clean == 0 {
		t.Fatal("降并发重规划后应继续观测到无错误的轮次")
	}
	foundErrSample := false
	for _, s := range telemetry.snapshot() {
		if s.Err != nil {
			foundErrSample = true
			if s.Attempt != 1 {
				t.Errorf("失败样本 Attempt = %d, want 1", s.Attempt)
			}
		}
	}
	if !foundErrSample {
		t.Fatal("Telemetry 应记录失败分片的样本")
	}
}

func TestClampConcurrency(t *testing.T) {
	cases := []struct {
		name      string
		n         int
		maxConc   int
		remaining int
		want      int
	}{
		{"normal", 4, 8, 10, 4},
		{"below one", 0, 8, 10, 1},
		{"above maxConc", 12, 8, 20, 8},
		{"above remaining", 6, 8, 3, 3},
		{"maxConc zero", 4, 0, 10, 1},
		{"remaining zero ignored", 4, 8, 0, 4},
	}
	for _, tc := range cases {
		if got := clampConcurrency(tc.n, tc.maxConc, tc.remaining); got != tc.want {
			t.Errorf("%s: clampConcurrency(%d,%d,%d) = %d, want %d",
				tc.name, tc.n, tc.maxConc, tc.remaining, got, tc.want)
		}
	}
}

func TestTelemetryRecordsOnLegacyPath(t *testing.T) {
	const size = 2 * 1024 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := rangeServerFor(t, payload)

	destPath := filepath.Join(t.TempDir(), "out.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()

	telemetry := &recordingTelemetry{}
	job := NewJob(driver, size, dest, Options{
		TaskID:       "legacy-1",
		ChunkCount:   4,
		MinChunkSize: 64 * 1024,
		Telemetry:    telemetry,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	_ = job.Close()

	samples := telemetry.snapshot()
	if len(samples) == 0 {
		t.Fatal("未挂控制器时 Telemetry 仍应收到分片样本")
	}
	var sum int64
	for _, s := range samples {
		if s.Err != nil {
			t.Errorf("成功路径出现错误样本: %+v", s)
		}
		sum += s.Bytes
	}
	if sum != size {
		t.Fatalf("样本字节合计 %d, want %d", sum, size)
	}
}
