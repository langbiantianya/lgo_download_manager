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
	"errors"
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

// testRetryController 是可编排的 RetryController 测试替身。
type testRetryController struct {
	mu          sync.Mutex
	budget      int
	acquireWait time.Duration
	acquires    int
	errors      []error
	attempts    []int
	successes   int
	dirs        []RetryDirective
	directive   func(err error, attempt int) RetryDirective
}

func (c *testRetryController) Budget(int64) int {
	if c.budget > 0 {
		return c.budget
	}
	return maxChunkRetries
}

func (c *testRetryController) Acquire() (time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.acquires++
	if c.acquireWait > 0 && c.acquires == 1 {
		return c.acquireWait, false
	}
	return 0, true
}

func (c *testRetryController) OnSuccess() {
	c.mu.Lock()
	c.successes++
	c.mu.Unlock()
}

func (c *testRetryController) OnError(err error, attempt int) RetryDirective {
	c.mu.Lock()
	c.errors = append(c.errors, err)
	c.attempts = append(c.attempts, attempt)
	cb := c.directive
	if cb == nil && len(c.dirs) > 0 {
		d := c.dirs[0]
		c.dirs = c.dirs[1:]
		c.mu.Unlock()
		return d
	}
	c.mu.Unlock()
	if cb != nil {
		return cb(err, attempt)
	}
	return RetryDirective{Action: RetryActionRetry}
}

func (c *testRetryController) snapshot() (acquires, successes int, errs []error, attempts []int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.acquires, c.successes,
		append([]error(nil), c.errors...),
		append([]int(nil), c.attempts...)
}

// retrySegmentForTest 是单源测试的简写：固定 idx=0，无换源进度扣减。
func (j *Job) retrySegmentForTest(attempt func(int) error) error {
	return j.retrySegment(context.Background(), 0, attempt, nil, nil)
}

func newRetryTestJob(ctrl RetryController, total int64) *Job {
	return &Job{
		total: total,
		opts:  Options{MaxRetries: maxChunkRetries, RetryController: ctrl},
		log:   silentLogger(),
	}
}

func TestRetrySegmentControllerBudgetExhaustionAndAbort(t *testing.T) {
	errBoom := errors.New("connection reset by peer")

	// 预算耗尽：尝试次数受 Budget 限制，每次失败都经过 OnError。
	ctrl := &testRetryController{budget: 2}
	j := newRetryTestJob(ctrl, 10<<20)
	var attempts int
	err := j.retrySegmentForTest(func(int) error {
		attempts++
		return errBoom
	})
	if !errors.Is(err, errBoom) {
		t.Fatalf("err = %v, want %v", err, errBoom)
	}
	acquires, successes, errs, att := ctrl.snapshot()
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2（预算耗尽）", attempts)
	}
	if acquires != 2 || successes != 0 || len(errs) != 2 {
		t.Fatalf("控制器调用不对: acquires=%d successes=%d errs=%d", acquires, successes, len(errs))
	}
	if len(att) != 2 || att[0] != 1 || att[1] != 2 {
		t.Fatalf("OnError attempt 序号 = %v, want [1 2]", att)
	}

	// Abort 指令：失败一次立刻上抛，不再重试。
	ctrlAbort := &testRetryController{budget: 5, dirs: []RetryDirective{{Action: RetryActionAbort}}}
	jAbort := newRetryTestJob(ctrlAbort, 10<<20)
	attempts = 0
	err = jAbort.retrySegmentForTest(func(int) error {
		attempts++
		return errBoom
	})
	if !errors.Is(err, errBoom) || attempts != 1 {
		t.Fatalf("Abort: err=%v attempts=%d, want %v/1", err, attempts, errBoom)
	}
	acquires, _, errs, _ = ctrlAbort.snapshot()
	if acquires != 1 || len(errs) != 1 {
		t.Fatalf("Abort 后不应继续请求: acquires=%d errs=%d", acquires, len(errs))
	}

	// Fallback 指令：立即返回错误交由上层回退。
	ctrlFallback := &testRetryController{budget: 5, dirs: []RetryDirective{{Action: RetryActionFallback}}}
	jFallback := newRetryTestJob(ctrlFallback, 10<<20)
	attempts = 0
	err = jFallback.retrySegmentForTest(func(int) error {
		attempts++
		return errBoom
	})
	if !errors.Is(err, errBoom) || attempts != 1 {
		t.Fatalf("Fallback: err=%v attempts=%d, want %v/1", err, attempts, errBoom)
	}
}

func TestRetrySegmentControllerTerminalErrorSkipsController(t *testing.T) {
	ctrl := &testRetryController{budget: 5}
	j := newRetryTestJob(ctrl, 10<<20)
	terminal := protocol.NewStatusError(404, nil)
	var attempts int
	err := j.retrySegmentForTest(func(int) error {
		attempts++
		return terminal
	})
	if !errors.Is(err, terminal) {
		t.Fatalf("err = %v, want %v", err, terminal)
	}
	acquires, successes, errs, _ := ctrl.snapshot()
	if attempts != 1 {
		t.Fatalf("终态错误应只尝试一次, got %d", attempts)
	}
	if acquires != 1 || successes != 0 || len(errs) != 0 {
		t.Fatalf("终态错误不应交给 OnError: acquires=%d successes=%d errs=%d",
			acquires, successes, len(errs))
	}
}

func TestRetrySegmentControllerAcquireGateAndCooldownDirective(t *testing.T) {
	// Acquire 返回 false+wait：必须先等待，再重新走 Acquire。
	ctrlGate := &testRetryController{budget: 3, acquireWait: 30 * time.Millisecond}
	jGate := newRetryTestJob(ctrlGate, 10<<20)
	start := time.Now()
	attempts := 0
	if err := jGate.retrySegmentForTest(func(int) error {
		attempts++
		return nil
	}); err != nil {
		t.Fatalf("retrySegment: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 20*time.Millisecond {
		t.Fatalf("未按 Acquire 等待门控时长: elapsed=%v", elapsed)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	acquires, successes, _, _ := ctrlGate.snapshot()
	if acquires != 2 || successes != 1 {
		t.Fatalf("acquires=%d successes=%d, want 2/1", acquires, successes)
	}

	// Cooldown 指令：按指令 Wait 冷却后再试，第二次成功。
	ctrlCool := &testRetryController{
		budget: 3,
		dirs:   []RetryDirective{{Action: RetryActionCooldown, Wait: 25 * time.Millisecond}},
	}
	jCool := newRetryTestJob(ctrlCool, 10<<20)
	start = time.Now()
	attempts = 0
	errBoom := errors.New("connection reset by peer")
	if err := jCool.retrySegmentForTest(func(attempt int) error {
		attempts++
		if attempt == 1 {
			return errBoom
		}
		return nil
	}); err != nil {
		t.Fatalf("retrySegment: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 18*time.Millisecond {
		t.Fatalf("未按 Cooldown 指令等待: elapsed=%v", elapsed)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	acquires, successes, errs, att := ctrlCool.snapshot()
	if acquires != 2 || successes != 1 || len(errs) != 1 || att[0] != 1 {
		t.Fatalf("冷却后重试调用不对: acquires=%d successes=%d errs=%d att=%v",
			acquires, successes, len(errs), att)
	}
}

func TestRetrySegmentNilControllerKeepsLegacyPath(t *testing.T) {
	// 旧路径无控制器：按 opts.MaxRetries 固定预算重试。这里用 2 避免
	// 指数退避在单测里等待数十秒。
	j := &Job{
		total: 10 << 20,
		opts:  Options{MaxRetries: 2},
		log:   silentLogger(),
	}
	var attempts int
	err := j.retrySegmentForTest(func(int) error {
		attempts++
		return errors.New("connection reset by peer")
	})
	if err == nil {
		t.Fatal("应返回最后一次错误")
	}
	if attempts != 2 {
		t.Fatalf("旧路径应重试到 MaxRetries=2, got %d", attempts)
	}
}

// stubFallbackDriver 只用于测试 streaming 路径的 DownloadFallback。
type stubFallbackDriver struct {
	mu        sync.Mutex
	calls     int
	failUntil int
	payload   []byte
	err       error
}

func (d *stubFallbackDriver) Probe(context.Context) (*protocol.DriverCapabilities, error) {
	return &protocol.DriverCapabilities{TotalSize: int64(len(d.payload))}, nil
}

func (d *stubFallbackDriver) DownloadChunk(context.Context, int64, int64, *os.File, func(int)) error {
	return errors.New("unexpected chunk download")
}

func (d *stubFallbackDriver) DownloadFallback(_ context.Context, offset int64, file *os.File, onData func(int)) error {
	d.mu.Lock()
	d.calls++
	call := d.calls
	d.mu.Unlock()
	if call <= d.failUntil {
		return d.err
	}
	n, err := file.WriteAt(d.payload[offset:], offset)
	if err != nil {
		return err
	}
	if onData != nil {
		onData(n)
	}
	return nil
}

func (d *stubFallbackDriver) Close() error { return nil }

func (d *stubFallbackDriver) callCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func TestDownloadFallbackWithRetryUsesController(t *testing.T) {
	const size = 64 << 10
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	destPath := filepath.Join(t.TempDir(), "fallback.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()

	// 预算耗尽：预算 2，两次均失败后返回错误。
	alwaysFail := &stubFallbackDriver{failUntil: 100, payload: payload, err: errors.New("connection reset by peer")}
	ctrlFail := &testRetryController{budget: 2}
	jFail := &Job{
		sources: []Source{{Driver: alwaysFail, SpliceSafe: true}},
		dest:    dest,
		total:   size,
		opts:    Options{MaxRetries: maxChunkRetries, RetryController: ctrlFail},
		log:     silentLogger(),
	}
	var doneFail atomic.Int64
	cFail := &chunk{start: 0, end: size - 1}
	if err := downloadFallbackWithRetry(context.Background(), jFail, cFail, &doneFail); err == nil {
		t.Fatal("应返回最后一次错误")
	}
	if got := alwaysFail.callCount(); got != 2 {
		t.Fatalf("streaming 路径应受预算限制: calls=%d, want 2", got)
	}
	acquires, _, errs, _ := ctrlFail.snapshot()
	if acquires != 2 || len(errs) != 2 {
		t.Fatalf("streaming 路径控制器调用不对: acquires=%d errs=%d", acquires, len(errs))
	}

	// 先失败一次后成功：返回 nil、写入完整内容并回调 OnSuccess。
	flaky := &stubFallbackDriver{failUntil: 1, payload: payload, err: errors.New("connection reset by peer")}
	ctrlOK := &testRetryController{budget: 3}
	jOK := &Job{
		sources: []Source{{Driver: flaky, SpliceSafe: true}},
		dest:    dest,
		total:   size,
		opts:    Options{MaxRetries: maxChunkRetries, RetryController: ctrlOK},
		log:     silentLogger(),
	}
	var doneOK atomic.Int64
	cOK := &chunk{start: 0, end: size - 1}
	if err := downloadFallbackWithRetry(context.Background(), jOK, cOK, &doneOK); err != nil {
		t.Fatalf("downloadFallbackWithRetry: %v", err)
	}
	if got := flaky.callCount(); got != 2 {
		t.Fatalf("calls = %d, want 2", got)
	}
	if doneOK.Load() != size {
		t.Fatalf("bytesDone = %d, want %d", doneOK.Load(), size)
	}
	acquires, successes, errs, att := ctrlOK.snapshot()
	if acquires != 2 || successes != 1 || len(errs) != 1 || att[0] != 1 {
		t.Fatalf("成功路径控制器调用不对: acquires=%d successes=%d errs=%d att=%v",
			acquires, successes, len(errs), att)
	}
	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("fallback 下载内容不一致")
	}
}

// TestJobRunRetriesWithController 验证真实 Job.Run（旧并发路径）接入
// RetryController 后能对瞬时失败重试并最终成功。
func TestJobRunRetriesWithController(t *testing.T) {
	const size = 2 << 20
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

	drv := &failOnceDriver{ProtocolDriver: base, err: errors.New("connection reset by peer")}
	ctrl := &testRetryController{budget: 4}
	prefetchOff := false
	job := NewJob(drv, size, dest, Options{
		TaskID:          "retry-ctrl",
		ChunkCount:      2,
		Prefetch:        &prefetchOff,
		RetryController: ctrl,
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
	_, successes, errs, _ := ctrl.snapshot()
	if len(errs) == 0 {
		t.Fatal("控制器应观察到瞬时失败")
	}
	if successes == 0 {
		t.Fatal("重试成功后应回调 OnSuccess")
	}
}

// TestControlledPathReportsCooldownAsRoundError 验证 429 触发的源级冷却
// 会被受控并发路径计入轮次错误，从而在冷却后以更低并发重启。
func TestControlledPathReportsCooldownAsRoundError(t *testing.T) {
	const size = 4 << 20
	const chunkCount = 8
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return
		}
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
	defer srv.Close()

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

	// 429 只对首次请求生效；控制器把它转成短冷却，避免测试等 30 秒。
	ctrl := &testRetryController{
		budget: 3,
		directive: func(err error, _ int) RetryDirective {
			if protocol.HTTPStatus(err) == http.StatusTooManyRequests {
				return RetryDirective{Action: RetryActionCooldown, Wait: 30 * time.Millisecond}
			}
			return RetryDirective{Action: RetryActionRetry}
		},
	}
	conc := &scriptedController{
		initial: 2,
		updates: []ConcurrencyUpdate{
			{Target: 1, Ceiling: 1, Reason: "error_backoff"},
		},
	}
	prefetchOff := false
	job := NewJob(base, size, dest, Options{
		TaskID:                "cooldown-round",
		ChunkCount:            chunkCount,
		MinChunkSize:          64 << 10,
		Prefetch:              &prefetchOff,
		ConcurrencyController: conc,
		RetryController:       ctrl,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	_ = job.Close()

	obs := conc.snapshot()
	if len(obs) == 0 {
		t.Fatal("受控路径应产生轮次观测")
	}
	if !obs[0].HadError {
		t.Fatal("源级冷却应作为本轮 HadError 上报，使并发减半重启")
	}
	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("payload mismatch")
	}
}
