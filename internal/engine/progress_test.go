// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package engine

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"lgo_download_manager/internal/prealloc"
	"lgo_download_manager/internal/protocol"
)

// TestSpeedMeterSmoothsJitter 验证速度取滑动窗口平均：单次突发不会让
// 读数瞬间跳到峰值又瞬间掉回 0。
func TestSpeedMeterSmoothsJitter(t *testing.T) {
	m := newSpeedMeter(4)
	base := time.Unix(0, 0)

	// 第 1 个采样点：还没有任何字节。
	if got := m.sample(base, 0); got != 0 {
		t.Fatalf("首次采样速度=%v, want 0", got)
	}
	// 接下来 3 次采样各写入 1000 字节，总耗时 300ms。
	for i := 1; i <= 3; i++ {
		now := base.Add(time.Duration(i) * 100 * time.Millisecond)
		m.sample(now, int64(i*1000))
	}
	// 窗口内共 3000 字节 / 300ms = 10000 B/s。
	last := m.sample(base.Add(400*time.Millisecond), 3000)
	if last < 9000 || last > 11000 {
		t.Fatalf("窗口速度=%v, want ≈10000", last)
	}
}

// TestSpeedMeterReportsZeroWhenIdle 验证窗口内没有新字节时速度为 0，
// 而不是保留上一次的陈旧读数。
func TestSpeedMeterReportsZeroWhenIdle(t *testing.T) {
	m := newSpeedMeter(4)
	base := time.Unix(0, 0)
	m.sample(base, 1000)
	m.sample(base.Add(100*time.Millisecond), 2000)
	// 之后不再有字节到达，但采样点仍在推进。
	got := m.sample(base.Add(600*time.Millisecond), 2000)
	if got != 0 {
		t.Fatalf("空闲期速度=%v, want 0", got)
	}
}

// TestSpeedMeterReset 验证 reset 会清空窗口（流式回退时重新计数）。
func TestSpeedMeterReset(t *testing.T) {
	m := newSpeedMeter(4)
	base := time.Unix(0, 0)
	m.sample(base, 5000)
	m.reset()
	if got := m.sample(base.Add(100*time.Millisecond), 5000); got != 0 {
		t.Fatalf("reset 后速度=%v, want 0", got)
	}
}

// TestProgressHeartbeatReportsZeroWhileStalled 验证进度上报由固定节拍驱动：
// 服务端中途停顿（这一拍没有任何字节到达）时，引擎仍照常上报进度，速度
// 如实为 0，而不是保留上一次的陈旧读数。
func TestProgressHeartbeatReportsZeroWhileStalled(t *testing.T) {
	const size = 256 * 1024
	const stall = 500 * time.Millisecond
	const slice = 32 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	// 先分片慢速发一半数据（每个节拍都有字节到达），然后停顿 stall
	// （停顿期间引擎收不到任何字节），最后发完剩下的。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", itoa(size))
		for off := 0; off < size/2; off += slice {
			_, _ = w.Write(payload[off : off+slice])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(50 * time.Millisecond)
		}
		time.Sleep(stall)
		_, _ = w.Write(payload[size/2:])
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "out.bin")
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

	var (
		mu     sync.Mutex
		events []Progress
	)
	job := NewJob(driver, size, dest, Options{
		ProgressEvery: 50 * time.Millisecond,
		Progress: func(p Progress) {
			mu.Lock()
			events = append(events, p)
			mu.Unlock()
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := job.Run(ctx, false); err != nil {
		t.Fatalf("Run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	var sawPositive, sawZero bool
	for _, e := range events {
		if e.DownloadedBytes >= size {
			// 终态上报（速度归零），不是节拍心跳。
			continue
		}
		if e.SpeedBPS > 0 {
			sawPositive = true
		}
		if e.SpeedBPS == 0 {
			sawZero = true
		}
	}
	if !sawPositive {
		t.Fatalf("数据到达期间没有出现正速度事件（events=%d）", len(events))
	}
	if !sawZero {
		t.Fatalf("下载停顿期间没有出现 0 速度心跳（events=%d）", len(events))
	}
	last := events[len(events)-1]
	if last.DownloadedBytes != size {
		t.Fatalf("最后一次上报 DownloadedBytes=%d, want %d", last.DownloadedBytes, size)
	}
}
