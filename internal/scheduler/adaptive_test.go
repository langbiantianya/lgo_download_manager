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
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"lgo_download_manager/internal/adaptive"
	"lgo_download_manager/internal/engine"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

func newAdaptiveTestScheduler(t *testing.T) (*Scheduler, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(st), st
}

func TestAdaptiveConfigFromMapsSettings(t *testing.T) {
	s := store.Settings{
		AdaptiveEnabled:        true,
		AdaptiveConcurrency:    false,
		AdaptiveRetry:          true,
		MultiSource:            false,
		BandwidthBroker:        true,
		AdaptiveMinConcurrency: 3,
		AdaptiveMaxConcurrency: 10,
	}
	cfg := AdaptiveConfigFrom(s)
	if !cfg.Enabled || cfg.Concurrency || !cfg.Retry || cfg.MultiSource || !cfg.BandwidthBroker {
		t.Errorf("开关映射不一致: %+v", cfg)
	}
	if cfg.MinConcurrency != 3 || cfg.MaxConcurrency != 10 {
		t.Errorf("边界映射不一致: %d/%d", cfg.MinConcurrency, cfg.MaxConcurrency)
	}

	// min > max 时以 Effective* 归一（min 夹到 max）。
	s.AdaptiveMinConcurrency = 20
	s.AdaptiveMaxConcurrency = 8
	cfg = AdaptiveConfigFrom(s)
	if cfg.MinConcurrency != 8 || cfg.MaxConcurrency != 8 {
		t.Errorf("越界边界未归一: %d/%d", cfg.MinConcurrency, cfg.MaxConcurrency)
	}

	// 零值走默认边界。
	cfg = AdaptiveConfigFrom(store.Settings{})
	if cfg.MinConcurrency != store.DefaultAdaptiveMinConcurrency ||
		cfg.MaxConcurrency != store.DefaultAdaptiveMaxConcurrency {
		t.Errorf("零值边界 = %d/%d", cfg.MinConcurrency, cfg.MaxConcurrency)
	}
}

func TestSetAdaptiveConfigDefaults(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	cfg := sc.adaptiveConfig()
	if !cfg.Enabled || !cfg.Concurrency || !cfg.Retry || !cfg.MultiSource || !cfg.BandwidthBroker {
		t.Errorf("新调度器自适应应默认开启: %+v", cfg)
	}
	if cfg.MinConcurrency != store.DefaultAdaptiveMinConcurrency ||
		cfg.MaxConcurrency != store.DefaultAdaptiveMaxConcurrency {
		t.Errorf("新调度器默认边界 = %d/%d", cfg.MinConcurrency, cfg.MaxConcurrency)
	}

	sc.SetAdaptiveConfig(AdaptiveConfig{Enabled: true, MinConcurrency: 0, MaxConcurrency: 0})
	cfg = sc.adaptiveConfig()
	if cfg.MinConcurrency != store.DefaultAdaptiveMinConcurrency {
		t.Errorf("MinConcurrency 兜底 = %d", cfg.MinConcurrency)
	}
	if cfg.MaxConcurrency < cfg.MinConcurrency {
		t.Errorf("MaxConcurrency 应不小于下限: %d/%d", cfg.MinConcurrency, cfg.MaxConcurrency)
	}

	sc.SetAdaptiveConfig(AdaptiveConfig{Enabled: true, MinConcurrency: 10, MaxConcurrency: 4})
	cfg = sc.adaptiveConfig()
	if cfg.MinConcurrency != 10 || cfg.MaxConcurrency != 10 {
		t.Errorf("max < min 时应收敛到 min: %d/%d", cfg.MinConcurrency, cfg.MaxConcurrency)
	}
}

func TestApplyAdaptiveOptionsRespectsSwitches(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	tk := &store.Task{ID: "t1", URL: "https://cdn.example.com/a.bin"}

	// 总开关关闭：三个字段都不挂。
	sc.SetAdaptiveConfig(AdaptiveConfig{Enabled: false, Concurrency: true, MinConcurrency: 1, MaxConcurrency: 32})
	var opts engine.Options
	sc.applyAdaptiveOptions(&opts, tk, 20<<20)
	if opts.Telemetry != nil || opts.ConcurrencyController != nil || opts.OnConcurrencyChanged != nil {
		t.Fatalf("自适应关闭时不应挂载任何引擎钩子: %+v", opts)
	}

	// 仅关并发：只挂遥测，不挂控制器。
	sc.SetAdaptiveConfig(AdaptiveConfig{Enabled: true, Concurrency: false, MinConcurrency: 1, MaxConcurrency: 32})
	opts = engine.Options{}
	sc.applyAdaptiveOptions(&opts, tk, 20<<20)
	if opts.Telemetry == nil {
		t.Error("总开关开启但并发关闭时仍应采集遥测")
	}
	if opts.ConcurrencyController != nil || opts.OnConcurrencyChanged != nil {
		t.Error("并发开关关闭时不应挂控制器/回调")
	}
}

func TestApplyAdaptiveOptionsWiresTelemetryAndAIMD(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	const rawURL = "https://cdn.example.com/a.bin"
	const total int64 = 20 << 20
	tk := &store.Task{ID: "t1", URL: rawURL}

	opts := engine.Options{}
	sc.applyAdaptiveOptions(&opts, tk, total)
	if opts.Telemetry == nil || opts.ConcurrencyController == nil || opts.OnConcurrencyChanged == nil {
		t.Fatalf("默认配置应挂满自适应钩子: %+v", opts)
	}
	if got := opts.ConcurrencyController.InitialTarget(16); got != 16 {
		t.Errorf("没有历史画像时 InitialTarget(16) = %d, want 16（跑满引擎上限）", got)
	}

	// 遥测样本写入画像。
	opts.Telemetry.RecordChunk(engine.ChunkSample{
		TaskID: "t1", Index: 0, Bytes: 1 << 20, Dur: 2 * time.Second, TTFB: 50 * time.Millisecond,
	})
	p, ok := sc.profiles.Lookup(rawURL, total)
	if !ok {
		t.Fatal("RecordChunk 后应生成源画像")
	}
	if p.Host != "cdn.example.com" || p.SizeBucket != 1 {
		t.Errorf("画像键不对: %+v", p)
	}
	if p.ThroughputEWMA <= 0 || p.TTFBMsEWMA <= 0 {
		t.Errorf("遥测样本未更新吞吐/TTFB: %+v", p)
	}
	if p.VerifiedAt.IsZero() {
		t.Error("成功样本应刷新 VerifiedAt")
	}

	// 只有收敛型原因才回写并发上界；试探性上调不写。
	opts.OnConcurrencyChanged(16, 8, "stagnation_backoff")
	p, _ = sc.profiles.Lookup(rawURL, total)
	if p.MaxConcurrencySeen != 8 {
		t.Fatalf("stagnation_backoff 应回写 MaxConcurrencySeen=8, got %d", p.MaxConcurrencySeen)
	}
	opts.OnConcurrencyChanged(8, 12, "ceiling_probe")
	p, _ = sc.profiles.Lookup(rawURL, total)
	if p.MaxConcurrencySeen != 8 {
		t.Errorf("ceiling_probe 不应回写并发上界, got %d", p.MaxConcurrencySeen)
	}
	opts.OnConcurrencyChanged(8, 4, "error_backoff")
	p, _ = sc.profiles.Lookup(rawURL, total)
	if p.MaxConcurrencySeen != 4 {
		t.Errorf("error_backoff 应回写 MaxConcurrencySeen=4, got %d", p.MaxConcurrencySeen)
	}

	// 新鲜画像应作为下一个任务的初始并发/上界。
	opts2 := engine.Options{}
	sc.applyAdaptiveOptions(&opts2, tk, total)
	if got := opts2.ConcurrencyController.InitialTarget(32); got != 4 {
		t.Errorf("有新鲜画像时 InitialTarget(32) = %d, want 4", got)
	}
}

func TestRecordProbeProfileStoresCapabilitiesAndFreshness(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	const rawURL = "https://probe.example.com/file.bin"
	const total int64 = 20 << 20

	sc.recordProbeProfile(rawURL, nil) // nil 不应 panic 也不产生画像
	if _, ok := sc.profiles.Lookup(rawURL, total); ok {
		t.Fatal("nil caps 不应生成画像")
	}

	sc.recordProbeProfile(rawURL, &protocol.DriverCapabilities{
		TotalSize:       total,
		SupportRange:    true,
		ServerInfo:      "nginx",
		TTFB:            120 * time.Millisecond,
		ProbeThroughput: 2 << 20,
		HTTP2Only:       true,
	})
	p, ok := sc.profiles.Lookup(rawURL, total)
	if !ok {
		t.Fatal("探测后应生成画像")
	}
	if p.Host != "probe.example.com" || p.SizeBucket != 1 {
		t.Errorf("画像键不对: %+v", p)
	}
	if !p.SupportsRange || !p.H2Only || p.ServerInfo != "nginx" {
		t.Errorf("探测能力未写入: %+v", p)
	}
	if p.ThroughputEWMA != float64(2<<20) || p.TTFBMsEWMA != 120 {
		t.Errorf("探测测速/TTFB 未写入: %+v", p)
	}
	if !adaptive.Fresh(p, time.Now()) {
		t.Error("刚写入的画像应视为新鲜")
	}
}

func TestFlushAllPersistsDirtyProfiles(t *testing.T) {
	sc, st := newAdaptiveTestScheduler(t)
	const rawURL = "https://flush.example.com/file.bin"
	const total int64 = 20 << 20
	sc.profiles.ObserveChunk(rawURL, total, 1<<20, 2*time.Second, 30*time.Millisecond, nil)
	sc.profiles.RecordConcurrency(rawURL, total, 5)

	sc.flushAll()

	loaded, err := st.LoadSourceProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 {
		t.Fatalf("flushAll 后应落盘 1 条画像, got %d", len(loaded))
	}
	p := loaded[0]
	if p.Host != "flush.example.com" || p.SizeBucket != 1 || p.MaxConcurrencySeen != 5 {
		t.Errorf("落盘画像字段不对: %+v", p)
	}
	if p.ThroughputEWMA <= 0 || p.TTFBMsEWMA <= 0 {
		t.Errorf("吞吐/TTFB 未落盘: %+v", p)
	}
	// 没有新的观测时再次刷盘不应重复产生 dirty。
	if dirty := sc.profiles.DrainDirty(); len(dirty) != 0 {
		t.Errorf("刷盘后仍有 %d 条 dirty", len(dirty))
	}
}

func TestFlushProfilesRequeuesOnPersistFailure(t *testing.T) {
	sc, st := newAdaptiveTestScheduler(t)
	const rawURL = "https://requeue.example.com/file.bin"
	const total int64 = 20 << 20
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	sc.profiles.ObserveChunk(rawURL, total, 1<<20, time.Second, 10*time.Millisecond, nil)

	sc.flushProfiles()

	// 落盘失败后画像应重新标脏，等待下一个刷盘节拍。
	dirty := sc.profiles.DrainDirty()
	if len(dirty) != 1 || dirty[0].Host != "requeue.example.com" {
		t.Fatalf("落盘失败后应 Requeue 画像, got %+v", dirty)
	}
}

func TestResetSourceProfilesClearsMemoryAndStore(t *testing.T) {
	sc, st := newAdaptiveTestScheduler(t)
	const rawURL = "https://reset.example.com/file.bin"
	const total int64 = 20 << 20
	sc.profiles.ObserveChunk(rawURL, total, 1<<20, time.Second, 10*time.Millisecond, nil)
	sc.flushAll()
	loaded, err := st.LoadSourceProfiles()
	if err != nil || len(loaded) != 1 {
		t.Fatalf("重置前应已落盘 1 条画像: %v / %v", loaded, err)
	}

	if err := sc.ResetSourceProfiles(); err != nil {
		t.Fatalf("ResetSourceProfiles: %v", err)
	}
	if got, err := st.LoadSourceProfiles(); err != nil || len(got) != 0 {
		t.Fatalf("重置后持久化表应为空: %v / %v", got, err)
	}
	if got := sc.profiles.Snapshot(); len(got) != 0 {
		t.Fatalf("重置后内存画像应为空: %+v", got)
	}
}

// TestSchedulerEndToEndAdaptiveRecordsProfile 验证默认开启的自适应链路在
// 真实调度器上确实接通：探测画像与分片遥测都会进入注册表并最终落盘。
func TestSchedulerEndToEndAdaptiveRecordsProfile(t *testing.T) {
	const size = 1 * 1024 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rng := r.Header.Get("Range"); rng != "" {
			start, end := parseBytesRange(t, rng, size)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[start : end+1])
			return
		}
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.Itoa(size))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.db"))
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
		URL:        srv.URL,
		SavePath:   filepath.Join(dir, "out.bin"),
		Protocol:   protocol.ProtoHTTP,
		ChunkCount: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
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
					t.Fatalf("任务未成功完成: %s", ev.Why)
				}
				done = true
			}
		case <-time.After(200 * time.Millisecond):
		}
	}
	if !done {
		t.Fatal("等待任务完成超时")
	}
	got, err := os.ReadFile(tk.SavePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("文件内容不一致")
	}

	// 主动刷盘，避免依赖 2s 定时器。
	sc.flushAll()
	profiles, err := st.LoadSourceProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) == 0 {
		t.Fatal("自适应链路未产生任何源画像")
	}
	p := profiles[0]
	if !p.SupportsRange {
		t.Errorf("画像应记录源支持 Range: %+v", p)
	}
	if p.ThroughputEWMA <= 0 {
		t.Errorf("分片遥测未写入吞吐画像: %+v", p)
	}
}
