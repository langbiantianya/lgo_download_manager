# 下载引擎速度平稳化 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 消除 HTTP/HTTPS 直链分片下载时因"新增分片慢"导致的总速忽快忽慢，同时提高总吞吐。

**Architecture:** 五处改动协同：(1) 分片规划改成细粒度且片数是并发数的倍数；(2) 驱动层新增可选接口 `protocol.ChunkStreamer`，引擎用"预取流水线"在读当前片时并行发起下一片请求，消除交接空窗；(3) 并发从第一秒起跑满；(4) 下载路径默认 HTTP/1.1，服务器只接受 h2 时自动回退；(5) 进度上报改为 ticker 驱动 + 滑动窗口测速。

**Tech Stack:** Go 1.26（`go.mod` 声明 1.26.6，工具链 go1.27.3）、标准库 `net/http`、`golang.org/x/time/rate`、`testing` + `httptest`、Fyne v2（UI 层）。

**规格书:** `docs/superpowers/specs/2026-11-19-download-engine-steady-speed-design.md`

## Global Constraints

- 协议行为约束：下载必须拿到服务器原始字节，`Accept-Encoding: identity` 与 `DisableCompression` 不得改动。
- `ChunkSizes`（持久化的 `ChunkRanges`）优先于任何自动规划；显式指定的分片区间必须原样使用。
- 旧任务续传：有持久化 `ChunkRanges` 直接沿用；只有 `ChunkProgress`（legacy 等分）的任务必须保持旧的等分切分。
- 引擎的 `Job.Close()` 只关闭 driver；目标文件由调度器关闭。
- 重规划（replan）只允许在所有写者退出之后进行。
- 新增/修改的 Go 标识符、注释一律使用中文注释，遵循仓库现有风格（MPL-2.0 头 + 包注释）。
- 不引入任何新的第三方依赖。
- 每个 Task 结束前必须 `go build ./... && go test ./internal/engine/... ./internal/protocol/...` 全绿。
- 测试命名遵循现有约定：`TestXxx` 描述行为，注释用中文说明断言意图。

---

## File Structure

**新增**
- `internal/engine/worker.go` — 分片 worker 池：共享队列 `segmentQueue`、预取流水线 `segmentWorker`、两条下载路径（预取流 / 旧同步路径）与共享重试逻辑 `retrySegment`。
- `internal/engine/worker_test.go` — worker 池与预取的单元测试。
- `internal/engine/progress_test.go` — 滑动窗口测速 `speedMeter` 的单元测试。

**修改**
- `internal/engine/plan.go` — 新增 `segmentCount`；大文件分支改用细粒度规划。
- `internal/engine/engine.go` — `Options` 新增 `SegmentLimit` / `Prefetch` / `SpeedWindow`；`Run` 改为 worker 池 + ticker 进度上报；删除 `emit` 回调。
- `internal/engine/progress.go` — 新增 `speedMeter`（滑动窗口测速）。
- `internal/engine/chunk.go` — `downloadChunk` 去掉 `emit` 参数（进度由 ticker 统一上报）。
- `internal/protocol/protocol.go` — 新增可选接口 `ChunkStreamer`。
- `internal/protocol/http.go` — 抽出 `newRangeRequest` / `chunkResponse`；新增 `OpenChunk`；`copyResponseBody` 导出为 `CopyRangeBody`；`bodyStallGuard` 惰性武装；传输池按 h1/h2 隔离 + h2 回退；新增 `tlsClientConfig` 测试注入点。
- `internal/ui/task_row.go` — 进度事件直接采用上报速度（含 0）。
- `internal/engine/engine_test.go` — 规划算法新测试（旧的断言可能需要同步更新，见 Task 1）。

---

### Task 1: 细粒度分片规划

**Files:**
- Modify: `internal/engine/plan.go:96-137`（大文件分支）
- Modify: `internal/engine/engine.go:41-78`（`Options` 与 `defaults()`）
- Test: `internal/engine/engine_test.go`

**Interfaces:**
- Consumes: 无（首个任务）。
- Produces:
  - `func segmentCount(total, minChunkSize int64, maxConc, limit int) int`（`internal/engine/plan.go`，包内可见）
  - `Options.SegmentLimit int`——每线程的分片数上限；0 表示用默认值 16。

- [ ] **Step 1: 写失败测试**

在 `internal/engine/engine_test.go` 追加：

```go
// ---------------------------------------------------------------------------
// 细粒度分片规划
// ---------------------------------------------------------------------------

// TestSegmentCount 覆盖分片数的计算规则：每片不小于最小分片大小、
// 片数是并发数的倍数（尾部仍然满并发）、片数不超过每线程上限。
func TestSegmentCount(t *testing.T) {
	const mib = int64(1 << 20)
	cases := []struct {
		name                       string
		total, minChunk            int64
		maxConc, limit             int
		want                       int
	}{
		// floor(1024/10)=102 → 向下取到 4 的倍数得 100 → 受 上限 4×16=64 约束。
		{"1GiB/10MiB/4线程", 1024 * mib, 10 * mib, 4, 16, 64},
		{"100MiB/10MiB/4线程", 100 * mib, 10 * mib, 4, 16, 8},
		{"40MiB/10MiB/4线程", 40 * mib, 10 * mib, 4, 16, 4},
		{"30MiB/10MiB/4线程-文件太小", 30 * mib, 10 * mib, 4, 16, 3},
		{"1GiB/1MiB/4线程-触发上限", 1024 * mib, mib, 4, 16, 64},
		{"1GiB/1MiB/4线程-自定义上限", 1024 * mib, mib, 4, 32, 128},
		{"零大小", 0, 10 * mib, 4, 16, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := segmentCount(tc.total, tc.minChunk, tc.maxConc, tc.limit); got != tc.want {
				t.Fatalf("segmentCount(%d,%d,%d,%d)=%d, want %d",
					tc.total, tc.minChunk, tc.maxConc, tc.limit, got, tc.want)
			}
		})
	}
}

// TestPlanFineGrainedChunks 验证大文件被切成细粒度分片，且片数是并发数的倍数。
func TestPlanFineGrainedChunks(t *testing.T) {
	const mib = int64(1 << 20)
	total := int64(256 * mib)
	j := makeJob(total, Options{
		ChunkCount:   4,
		MinChunkSize: 4 * mib,
	})
	chunks := chunksOf(j)
	if len(chunks) != 64 {
		t.Fatalf("分片数=%d, want 64", len(chunks))
	}
	if len(chunks)%4 != 0 {
		t.Fatalf("分片数=%d 不是并发数 4 的倍数", len(chunks))
	}
	for _, c := range chunks {
		size := c.End - c.Start + 1
		if size < 4*mib {
			t.Fatalf("分片 %d 大小=%d, 小于 MinChunkSize=%d", c.Index, size, 4*mib)
		}
	}
}

// TestPlanSegmentLimitCapsChunkCount 验证分片数受 SegmentLimit 上限约束。
func TestPlanSegmentLimitCapsChunkCount(t *testing.T) {
	const mib = int64(1 << 20)
	j := makeJob(1024*mib, Options{
		ChunkCount:   4,
		MinChunkSize: mib,
		SegmentLimit: 8,
	})
	if got := len(chunksOf(j)); got != 32 {
		t.Fatalf("分片数=%d, want 32（并发数 4 × 上限 8）", got)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/engine/ -run 'TestSegmentCount|TestPlanFineGrainedChunks|TestPlanSegmentLimitCapsChunkCount' -v
```
Expected: 编译失败，`undefined: segmentCount`。

- [ ] **Step 3: 实现 `segmentCount`**

在 `internal/engine/plan.go` 中，`planLocked` 之前加入：

```go
// segmentCount 根据总大小、最小分片大小与最大并发数计算逻辑分片数。
//
// 规则：
//   - 片数不超过 total/minChunkSize，保证每一片都不小于 minChunkSize；
//   - 片数向下取整到 maxConc 的倍数，使每个 worker 拿到相同数量的片，
//     下载尾部仍然保持满并发（不需要动态拆段）；
//   - 片数不超过 maxConc*limit，避免请求数随文件大小失控。
//
// 文件小到片数不足 maxConc 时返回实际片数：此时并发本来就铺不满。
func segmentCount(total, minChunkSize int64, maxConc, limit int) int {
	if maxConc < 1 {
		maxConc = 1
	}
	if limit < 1 {
		limit = 1
	}
	if minChunkSize < 1 {
		minChunkSize = 1
	}
	if total <= 0 {
		return 1
	}
	n := int(total / minChunkSize)
	if n < 1 {
		n = 1
	}
	if n < maxConc {
		return n
	}
	// 向下取整到并发的倍数：尾部也保持满并发。
	n = (n / maxConc) * maxConc
	if maxAllowed := maxConc * limit; n > maxAllowed {
		n = maxAllowed
	}
	return n
}
```

- [ ] **Step 4: 在 `planLocked` 里使用它**

把 `internal/engine/plan.go` 大文件分支（`// 文件大于等于 MinChunkSize` 那段）替换为：

```go
	// 文件大于等于 MinChunkSize：每片至少 MinChunkSize，
	// 片数取并发数的倍数（尾部满并发），并受 SegmentLimit 上限约束。
	maxConc := max(j.chunkCount, 1)
	ceilN := int((j.total + j.opts.MinChunkSize - 1) / j.opts.MinChunkSize)
	var n int
	if len(j.opts.ResumeFrom) > 0 {
		// 兼容旧版本任务：历史 ChunkProgress 是按 ChunkCount 个等分块
		// 记录的。此时保持旧切分，避免把偏移套到另一套边界上。
		n = min(ceilN, maxConc)
	} else {
		n = segmentCount(j.total, j.opts.MinChunkSize, maxConc, j.opts.SegmentLimit)
	}
	if n < 1 {
		n = 1
	}
```

同时删除文件顶部的常量：

```go
// workStealingPartsPerWorker 为每个并发 worker 规划多个逻辑切片。
// 单个连接变慢时，先完成的 worker 会直接领取后续切片，而不是陪慢连接
// 等同一个大区间。实际并发仍由 ChunkCount 限制。

const workStealingPartsPerWorker = 4
```

（该常量在新算法下不再使用；保留会触发编译错误。）

- [ ] **Step 5: 新增 `Options.SegmentLimit`**

在 `internal/engine/engine.go` 的 `Options` 结构体末尾（`Logger` 字段之后）加入：

```go
	// SegmentLimit 是每个并发线程允许规划的分片数上限；0 使用默认值 16。
	// 它限制向服务器发起的请求总数，避免超大文件产生过多分片。
	SegmentLimit int
```

在 `defaults()` 中加入：

```go
	if o.SegmentLimit <= 0 {
		o.SegmentLimit = 16
	}
```

- [ ] **Step 6: 更新既有测试的分片数断言**

新算法改变了"新任务"的片数，以下既有测试的期望值需要同步更新（**legacy 续传相关
的测试不变**）：

| 测试 | 位置 | 旧值 | 新值 | 说明 |
|---|---|---|---|---|
| `TestPlanFileAboveMinChunkSize` / `10MiB_min3MiB_chunk4` | `internal/engine/engine_test.go:243` | 4 | 3 | `floor(10/3)=3 < 4 线程`，文件太小铺不满并发 |
| `TestPlanFileAboveMinChunkSize` / `10MiB_min2MiB_chunk4_cap` | `internal/engine/engine_test.go:249` | 5 | 4 | `floor(10/2)=5` 向下取到 4 的倍数 |
| `TestPlanFileAboveMinChunkSize` / `20MiB_min1MiB_chunk4_cap` | `internal/engine/engine_test.go:264` | 16 | 20 | `floor(20/1)=20`，未触及 `4×16=64` 上限 |
| `TestPlanLargeFile` | `internal/engine/engine_test.go:392` | 64 | 128 | `floor(1024/8)=128`，`16 线程 × 16 上限 = 256` 未触及 |
| `TestReplanPreservesWorkStealingChunksAndProgress` | `internal/engine/engine_test.go:406` | 16 | 20 | `floor(20/1)=20` |

`TestPlanFileAboveMinChunkSize` 表格里每个用例的注释也要同步改成新算法的原因
（例如 `20MiB_min1MiB_chunk4_cap` 的注释改为"20 MiB / 1 MiB min = 20 片，未触及
并发数 × 16 的上限"）。

`TestPlanResumeFrom`、`TestPlanResumeFromExceedsChunk` 等**续传**用例保持不变：
它们走的是 legacy 分支（`len(ResumeFrom) > 0`），切分规则没有变化。

- [ ] **Step 7: 运行测试确认通过**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/engine/ -run 'TestSegmentCount|TestPlan' -v
```
Expected: 全部 PASS。

- [ ] **Step 8: 全量回归**

```bash
cd /home/lbty/project/github/lgo_download_manager
go build ./... && go test ./internal/engine/... ./internal/scheduler/...
```
Expected: PASS。

- [ ] **Step 9: 提交**

```bash
cd /home/lbty/project/github/lgo_download_manager
git add internal/engine/plan.go internal/engine/engine.go internal/engine/engine_test.go
git commit -m "perf(engine): 细粒度分片规划，片数取并发数倍数

分片大小由 total/(线程数×4) 改为不小于 MinChunkSize 的细粒度切片，
片数向下取整到并发数的倍数，使下载尾部仍然满并发。
新增 SegmentLimit 限制每线程的分片数上限。

Co-Authored-By: MiniMax-M3.1-Flash <noreply@minimax.io>"
```

---

### Task 2: 速度滑动窗口与心跳上报

**Files:**
- Modify: `internal/engine/progress.go`
- Modify: `internal/engine/engine.go`（`Run` 的进度上报、`Options`）
- Modify: `internal/engine/chunk.go`（去掉 `emit` 参数）
- Modify: `internal/ui/task_row.go:165-171`
- Test: `internal/engine/progress_test.go`（新建）
- Test: `internal/ui/task_row_test.go`

**Interfaces:**
- Consumes: Task 1 的 `Options.SegmentLimit`（无直接依赖，本任务可独立实现）。
- Produces:
  - `type speedMeter struct` 与 `func newSpeedMeter(window int) *speedMeter`（`internal/engine/progress.go`）
  - `func (m *speedMeter) sample(now time.Time, total int64) float64`
  - `func (m *speedMeter) reset()`
  - `Options.SpeedWindow time.Duration`——速度滑动窗口；0 表示默认 `4 × ProgressEvery`。

- [ ] **Step 1: 写失败测试（滑动窗口）**

新建 `internal/engine/progress_test.go`：

```go
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package engine

import (
	"testing"
	"time"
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
```

- [ ] **Step 2: 运行测试确认失败**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/engine/ -run 'TestSpeedMeter' -v
```
Expected: 编译失败，`undefined: newSpeedMeter`。

- [ ] **Step 3: 实现 `speedMeter`**

在 `internal/engine/progress.go` 追加：

```go
// speedMeter 用滑动窗口计算平均速度。
//
// 引擎按固定节拍采样累计字节数；速度取最近 window 个采样点内的字节
// 增量除以时间跨度。相比"相邻两次采样的瞬时差分"，滑动窗口能压掉
// 单次抖动（例如分片交接时的瞬时掉速），让界面上的速度曲线平稳。
type speedMeter struct {
	mu      sync.Mutex
	samples []speedSample
	window  int
}

// speedSample 是一个采样点：采样时刻与当时的累计字节数。
type speedSample struct {
	at    time.Time
	bytes int64
}

// newSpeedMeter 构造一个保留最近 window 个采样点的测速器。
// window 小于 1 时按 1 处理。
func newSpeedMeter(window int) *speedMeter {
	if window < 1 {
		window = 1
	}
	return &speedMeter{window: window}
}

// sample 记录一个采样点并返回窗口内的平均速度（字节/秒）。
// 窗口内没有新字节时返回 0——如实反映"此刻没有数据到达"。
func (m *speedMeter) sample(now time.Time, total int64) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.samples = append(m.samples, speedSample{at: now, bytes: total})
	if len(m.samples) > m.window {
		m.samples = m.samples[len(m.samples)-m.window:]
	}
	first := m.samples[0]
	elapsed := now.Sub(first.at)
	if elapsed <= 0 {
		return 0
	}
	delta := total - first.bytes
	if delta < 0 {
		// 字节计数被重置（流式回退）：不能报负速度。
		return 0
	}
	return float64(delta) / elapsed.Seconds()
}

// reset 清空采样窗口。引擎在切换到流式下载时调用。
func (m *speedMeter) reset() {
	m.mu.Lock()
	m.samples = m.samples[:0]
	m.mu.Unlock()
}
```

在该文件顶部补上 `"sync"` 导入。

- [ ] **Step 4: 新增 `Options.SpeedWindow`**

`internal/engine/engine.go` 的 `Options` 中加入：

```go
	// SpeedWindow 是速度滑动窗口；0 表示默认 4×ProgressEvery。
	// 窗口越长速度曲线越平滑，但对突发变化的反应越迟钝。
	SpeedWindow time.Duration
```

`defaults()` 中加入（放在 `ProgressEvery` 之后）：

```go
	if o.SpeedWindow <= 0 {
		o.SpeedWindow = 4 * o.ProgressEvery
	}
```

- [ ] **Step 5: 用 ticker 驱动进度上报**

在 `internal/engine/engine.go` 的 `Run` 中，把 `emit` 闭包（第 177-207 行）整段删除，替换为：

```go
	// 进度与速度由独立节拍驱动：即使这一拍没有任何字节到达，也照常
	// 上报（速度如实为 0），避免界面保留上一次的陈旧读数。
	resumed.Store(j.resumedBytes())
	meter := newSpeedMeter(int(j.opts.SpeedWindow / j.opts.ProgressEvery))
	stopProgress := make(chan struct{})
	var progressWG sync.WaitGroup
	progressWG.Add(1)
	go func() {
		defer progressWG.Done()
		ticker := time.NewTicker(j.opts.ProgressEvery)
		defer ticker.Stop()
		for {
			select {
			case <-stopProgress:
				return
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				j.reportProgress(now, &bytesDone, &chunksDone, &activeIdx, &meter, &resumed)
			}
		}
	}()
	defer func() {
		close(stopProgress)
		progressWG.Wait()
	}()
```

并把 `Run` 中原来的局部变量声明改为：

```go
	var (
		bytesDone  atomic.Int64
		chunksDone atomic.Int32
		activeIdx  atomic.Int32
		resumed    atomic.Int64
	)
```

（`lastTickAt` / `lastTickVal` 两个变量随之删除。）

新增方法（放在 `Run` 之后）：

```go
// reportProgress 采样一次进度并上报：速度取滑动窗口平均，
// 字节数为本次会话写入量加上会话开始前磁盘上已有的量。
func (j *Job) reportProgress(now time.Time, bytesDone *atomic.Int64, chunksDone *atomic.Int32,
	activeIdx *atomic.Int32, meter *speedMeter, resumed *atomic.Int64) {
	if j.opts.Progress == nil {
		return
	}
	cur := bytesDone.Load()
	j.opts.Progress(Progress{
		TaskID:           j.opts.TaskID,
		TotalSize:        j.total,
		DownloadedBytes:  cur + resumed.Load(),
		SpeedBPS:         meter.sample(now, cur),
		CompletedChunks:  int(chunksDone.Load()),
		ActiveChunkIndex: int(activeIdx.Load()),
	})
}
```

`runStreaming` 内部把 `resumedBytes = 0` 改为 `resumed.Store(0)`，并在其重置计数的位置加上 `meter.reset()`。

- [ ] **Step 6: 去掉 `emit` 参数**

`internal/engine/chunk.go`：
- `downloadChunk(ctx, idx, bytesDone, chunksDone, emit)` → `downloadChunk(ctx, idx, bytesDone, chunksDone)`；函数体内的 `emit(idx)` 调用删除。
- `downloadFallbackWithRetry(ctx, j, c, bytesDone, emit, chunkIdx)` → `downloadFallbackWithRetry(ctx, j, c, bytesDone)`；函数体内的 `emit(chunkIdx)` 调用删除。

`internal/engine/engine.go` 中对应的调用点同步更新：
- `results <- j.downloadChunk(roundCtx, idx, &bytesDone, &chunksDone, emit)` → 去掉 `emit`。
- `downloadFallbackWithRetry(ctx, j, j.streamingChunk(), &bytesDone, emit, 0)` → 去掉 `emit, 0`。

- [ ] **Step 7: UI 采用上报的速度（含 0）**

`internal/ui/task_row.go:165-171` 改为：

```go
func (r *taskRow) onProgress(ev api.Event) {
	r.task = ev.Task
	// 进度事件带的就是当前速度，可能为 0（此刻没有数据到达）。
	// 旧实现用 `if ev.SpeedBPS > 0` 过滤，导致下载停摆时界面仍显示旧速度。
	r.curSpeed = ev.SpeedBPS
	r.refresh()
}
```

- [ ] **Step 8: 写 UI 侧的失败测试**

在 `internal/ui/task_row_test.go` 追加：

```go
// TestTaskRowOnProgressAcceptsZeroSpeed 验证进度事件上报 0 速度时，
// 界面不再保留上一次的旧速度读数。
func TestTaskRowOnProgressAcceptsZeroSpeed(t *testing.T) {
	row := &taskRow{}
	row.task = &api.Task{ID: "t1", Status: api.StatusDownloading}
	row.curSpeed = 12345
	row.onProgress(api.Event{
		Why:      "progress",
		Task:     &api.Task{ID: "t1", Status: api.StatusDownloading},
		SpeedBPS: 0,
	})
	if row.curSpeed != 0 {
		t.Fatalf("curSpeed=%v, want 0", row.curSpeed)
	}
}
```

（若 `taskRow` 的零值不能安全调用 `refresh()`，改用仓库里已有的构造方式；先运行 `go test ./internal/ui/ -run TestTaskRowOnProgressAcceptsZeroSpeed -v` 观察编译错误再调整。）

- [ ] **Step 9: 运行测试确认通过**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/engine/ -run 'TestSpeedMeter' -v && go test ./internal/ui/ -run 'TestTaskRow' -v
```
Expected: PASS。

- [ ] **Step 10: 全量回归并提交**

```bash
cd /home/lbty/project/github/lgo_download_manager
go build ./... && go test ./internal/engine/... ./internal/ui/... ./internal/scheduler/...
git add internal/engine/progress.go internal/engine/progress_test.go internal/engine/engine.go internal/engine/chunk.go internal/ui/task_row.go internal/ui/task_row_test.go
git commit -m "perf(engine): 进度改为 ticker 驱动并用滑动窗口测速

进度上报不再依赖数据到达，空窗期如实上报 0 速度；速度取 1 秒滑动
窗口平均，消除界面上的锯齿读数。UI 不再丢弃 0 速度。

Co-Authored-By: MiniMax-M3.1-Flash <noreply@minimax.io>"
```

---

### Task 3: `protocol.ChunkStreamer` 与 `httpBase.OpenChunk`

**Files:**
- Modify: `internal/protocol/protocol.go`（接口定义）
- Modify: `internal/protocol/http.go`（`newRangeRequest` / `chunkResponse` / `OpenChunk` / 导出 `CopyRangeBody`）
- Test: `internal/protocol/protocol_test.go`

**Interfaces:**
- Consumes: 无。
- Produces:
  - `type ChunkStreamer interface { OpenChunk(ctx context.Context, start, end int64) (io.ReadCloser, error) }`（`internal/protocol/protocol.go`，导出）
  - `func (d *httpBase) OpenChunk(ctx context.Context, start, end int64) (io.ReadCloser, error)`（满足 `ChunkStreamer`；`httpDriver` 与 `webdavDriver` 通过内嵌 `httpBase` 获得该能力）
  - `func CopyRangeBody(r io.Reader, file *os.File, off, limit int64, onData func(int)) (int64, error)`（由 `copyResponseBody` 导出而来）

- [ ] **Step 1: 写失败测试**

在 `internal/protocol/protocol_test.go` 追加：

```go
// ---------------------------------------------------------------------------
// ChunkStreamer：引擎预取分片时打开但不读取的区间流
// ---------------------------------------------------------------------------

// TestHTTPOpenChunkReturnsRangeBytes 验证 OpenChunk 返回的流只含
// 请求区间内的字节，且不会把整个文件读进来。
func TestHTTPOpenChunkReturnsRangeBytes(t *testing.T) {
	const size = 1024
	payload := make([]byte, size)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end := parseTestRange(t, r.Header.Get("Range"), size)
		w.Header().Set("Content-Range", "bytes "+itoa(start)+"-"+itoa(end)+"/"+itoa(size))
		w.Header().Set("Content-Length", itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer srv.Close()

	drv, err := New(srv.URL, ProtoHTTP, Auth{})
	if err != nil {
		t.Fatalf("driver: %v", err)
	}
	defer drv.Close()

	streamer, ok := drv.(ChunkStreamer)
	if !ok {
		t.Fatal("http 驱动必须实现 ChunkStreamer")
	}
	body, err := streamer.OpenChunk(context.Background(), 100, 199)
	if err != nil {
		t.Fatalf("OpenChunk: %v", err)
	}
	defer body.Close()
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	want := payload[100:200]
	if !bytes.Equal(got, want) {
		t.Fatalf("区间字节不匹配: got %d bytes, want %d", len(got), len(want))
	}
}

// TestHTTPOpenChunkRejectsFullResponse 验证服务端忽略 Range 返回 200 时，
// OpenChunk 报 ErrRangeUnavailable（引擎据此退回流式下载）。
func TestHTTPOpenChunkRejectsFullResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "16")
		_, _ = w.Write(make([]byte, 16))
	}))
	defer srv.Close()

	drv, err := New(srv.URL, ProtoHTTP, Auth{})
	if err != nil {
		t.Fatalf("driver: %v", err)
	}
	defer drv.Close()

	streamer := drv.(ChunkStreamer)
	body, err := streamer.OpenChunk(context.Background(), 0, 15)
	if err == nil {
		body.Close()
		t.Fatal("期望 ErrRangeUnavailable，实际没有报错")
	}
	if !errors.Is(err, ErrRangeUnavailable) {
		t.Fatalf("err=%v, want ErrRangeUnavailable", err)
	}
}
```

辅助函数（放在同一个测试文件里）：

```go
// parseTestRange 解析 "bytes=start-end"，返回闭区间。
func parseTestRange(t *testing.T, header string, size int64) (int64, int64) {
	t.Helper()
	body := strings.TrimPrefix(header, "bytes=")
	dash := strings.IndexByte(body, '-')
	if dash < 0 {
		t.Fatalf("非法 Range 头 %q", header)
	}
	start, err := strconv.ParseInt(body[:dash], 10, 64)
	if err != nil {
		t.Fatalf("Range 起点: %v", err)
	}
	end, err := strconv.ParseInt(body[dash+1:], 10, 64)
	if err != nil {
		t.Fatalf("Range 终点: %v", err)
	}
	if end >= size {
		end = size - 1
	}
	return start, end
}
```

（`itoa` 若测试文件中不存在，用 `strconv.FormatInt(v, 10)` 代替。）

- [ ] **Step 2: 运行测试确认失败**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/protocol/ -run 'TestHTTPOpenChunk' -v
```
Expected: 编译失败，`undefined: ChunkStreamer`。

- [ ] **Step 3: 定义接口**

在 `internal/protocol/protocol.go` 末尾（`ProtocolDriver` 接口之后）追加：

```go
// ChunkStreamer 是 ProtocolDriver 的可选能力：打开一个字节区间的响应流
// 但暂不读取。引擎用它实现"预取"——在读取当前分片的同时把下一个分片的
// 请求发出去，等当前分片读完时下一个分片的响应头早已到达，从而消除
// 分片交接时的速度空档。
//
// 未实现该接口的驱动（例如 FTP）自动退回同步下载路径，行为不变。
type ChunkStreamer interface {
	// OpenChunk 打开 [start, end] 区间的响应流。返回的 ReadCloser
	// 由调用方负责关闭；关闭会同时中止底层请求。
	OpenChunk(ctx context.Context, start, end int64) (io.ReadCloser, error)
}
```

- [ ] **Step 4: 抽出公共的请求构造与响应校验**

在 `internal/protocol/http.go` 中，把 `DownloadChunk` 里的请求构造与校验拆成两个方法：

```go
// newRangeRequest 构造一个带 Range 头的 GET 请求。
func (d *httpBase) newRangeRequest(ctx context.Context, start, end int64) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url, nil)
	if err != nil {
		return nil, fmt.Errorf("%s chunk build: %w", d.kind, err)
	}
	d.decorate(req)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	d.applyIfRange(req)
	return req, nil
}

// chunkResponse 发起请求并校验它确实是对应区间的 206 响应。
// 校验失败时响应体已被关闭，调用方拿到的只有错误。
func (d *httpBase) chunkResponse(req *http.Request, start, end int64) (*http.Response, error) {
	resp, err := d.cli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s chunk do: %w", d.kind, err)
	}
	if resp.StatusCode == http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s chunk: %w", d.kind, ErrRangeUnavailable)
	}
	if resp.StatusCode != http.StatusPartialContent {
		resp.Body.Close()
		return nil, newHTTPStatusError(d.kind+" chunk", resp)
	}
	if !d.responseValidatorsMatch(resp) {
		resp.Body.Close()
		return nil, fmt.Errorf("%s chunk: resource validator changed: %w", d.kind, ErrRangeUnavailable)
	}
	rangeStart, rangeEnd, _, ok := parseContentRange(resp.Header.Get("Content-Range"))
	if !ok || rangeStart != start || rangeEnd != end {
		resp.Body.Close()
		return nil, fmt.Errorf("%s chunk: invalid Content-Range %q for requested [%d,%d]",
			d.kind, resp.Header.Get("Content-Range"), start, end)
	}
	expected := end - start + 1
	if resp.ContentLength >= 0 && resp.ContentLength != expected {
		resp.Body.Close()
		return nil, fmt.Errorf("%s chunk: Content-Length %d, want %d", d.kind, resp.ContentLength, expected)
	}
	return resp, nil
}
```

- [ ] **Step 5: 改写 `DownloadChunk` 并新增 `OpenChunk`**

把 `DownloadChunk` 改为：

```go
func (d *httpBase) DownloadChunk(ctx context.Context, start, end int64, file *os.File, onData func(n int)) error {
	if start < 0 || end < start {
		return fmt.Errorf("%s chunk: invalid range [%d,%d]", d.kind, start, end)
	}
	req, err := d.newRangeRequest(ctx, start, end)
	if err != nil {
		return err
	}
	resp, err := d.chunkResponse(req, start, end)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	expected := end - start + 1
	body := newBodyStallGuard(ctx, resp.Body, bodyStallTimeout)
	defer body.Close()
	n, err := CopyRangeBody(body, file, start, expected, onData)
	if err != nil {
		return fmt.Errorf("%s chunk read: %w", d.kind, err)
	}
	if n != expected {
		return fmt.Errorf("%s chunk: wrote %d bytes, want %d: %w", d.kind, n, expected, ErrUnexpectedEOF)
	}
	return nil
}

// OpenChunk 打开区间响应流但不读取，供引擎预取下一个分片使用。
// 校验规则与 DownloadChunk 完全一致。
func (d *httpBase) OpenChunk(ctx context.Context, start, end int64) (io.ReadCloser, error) {
	if start < 0 || end < start {
		return nil, fmt.Errorf("%s chunk: invalid range [%d,%d]", d.kind, start, end)
	}
	req, err := d.newRangeRequest(ctx, start, end)
	if err != nil {
		return nil, err
	}
	resp, err := d.chunkResponse(req, start, end)
	if err != nil {
		return nil, err
	}
	return newBodyStallGuard(ctx, resp.Body, bodyStallTimeout), nil
}
```

- [ ] **Step 6: 导出 `CopyRangeBody`**

把 `copyResponseBody` 改名为 `CopyRangeBody` 并补上导出注释：

```go
// CopyRangeBody 从 off 开始把 r 的内容写入 file；limit < 0 表示不限长度。
// 对分片路径，必须只读取本分片剩余字节，绝不能越过 end 写入相邻分片。
// 引擎在预取路径上用它把已打开的分片流落到目标文件。
func CopyRangeBody(r io.Reader, file *os.File, off, limit int64, onData func(int)) (int64, error) {
```

把 `internal/protocol/http.go` 内所有 `copyResponseBody(` 调用改为 `CopyRangeBody(`（共 2 处：`DownloadChunk` 与 `DownloadFallback`）。

- [ ] **Step 7: 运行测试确认通过**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/protocol/ -run 'TestHTTPOpenChunk|TestHTTPDownloadChunk' -v
```
Expected: PASS。

- [ ] **Step 8: 全量回归并提交**

```bash
cd /home/lbty/project/github/lgo_download_manager
go build ./... && go test ./internal/protocol/...
git add internal/protocol/protocol.go internal/protocol/http.go internal/protocol/protocol_test.go
git commit -m "feat(protocol): 新增 ChunkStreamer 可选接口与 OpenChunk

驱动可以打开区间响应流而不读取，引擎据此在下载当前分片时并行发起
下一个分片的请求。区间校验逻辑与 DownloadChunk 共用同一份实现。

Co-Authored-By: MiniMax-M3.1-Flash <noreply@minimax.io>"
```

---

### Task 4: `bodyStallGuard` 惰性武装

**Files:**
- Modify: `internal/protocol/http.go:470-521`
- Test: `internal/protocol/protocol_test.go`

**Interfaces:**
- Consumes: Task 3 的 `OpenChunk`（预取的流在首次 Read 之前不计时）。
- Produces: 无新导出符号；`bodyStallGuard` 增加 `armed atomic.Bool` 字段。

- [ ] **Step 1: 写失败测试**

在 `internal/protocol/protocol_test.go` 追加：

```go
// TestBodyStallGuardArmsOnFirstRead 验证守卫在首次 Read 之前不计时：
// 预取的响应体可能等待很久才被读取，等待期不应被判为 stalled。
func TestBodyStallGuardArmsOnFirstRead(t *testing.T) {
	old := bodyStallTimeout
	bodyStallTimeout = 50 * time.Millisecond
	defer func() { bodyStallTimeout = old }()

	pr, pw := io.Pipe()
	defer pw.Close()

	g := newBodyStallGuard(context.Background(), pr, bodyStallTimeout)
	defer g.Close()

	// 等待远超超时时间，期间一次 Read 都没有发生。
	time.Sleep(200 * time.Millisecond)

	// 首次 Read 必须成功，而不是 ErrBodyStalled。
	go func() {
		_, _ = pw.Write([]byte("hello"))
	}()
	buf := make([]byte, 5)
	n, err := g.Read(buf)
	if err != nil {
		t.Fatalf("首次 Read 报错: %v", err)
	}
	if n != 5 {
		t.Fatalf("读到 %d 字节, want 5", n)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/protocol/ -run 'TestBodyStallGuardArmsOnFirstRead' -v
```
Expected: FAIL，`首次 Read 报错: protocol: response body stalled`。

- [ ] **Step 3: 实现惰性武装**

`internal/protocol/http.go` 的 `bodyStallGuard` 结构体增加字段：

```go
type bodyStallGuard struct {
	body    io.ReadCloser
	cancel  context.CancelFunc
	timer   *time.Timer
	timeout time.Duration
	stalled atomic.Bool
	reading atomic.Bool
	// armed 表示已经发生过第一次 Read。预取的响应体在真正被读取
	// 之前不应被计入停滞判定，否则等待期会被误杀。
	armed atomic.Bool
}
```

`newBodyStallGuard` 中的定时器回调改为：

```go
	if timeout > 0 {
		g.timer = time.AfterFunc(timeout, func() {
			// 尚未开始读取（预取等待期）：这次触发不算停滞。
			if !g.armed.Load() {
				return
			}
			// 数据处理、磁盘写入和限速等待不属于"网络响应停滞"。
			// 定时器在调用方处理上一块数据时到期，只放弃这一轮计时；
			// 下一次 Read 会重新启动。
			if !g.reading.CompareAndSwap(true, false) {
				return
			}
			g.stalled.Store(true)
			cancel()
			_ = body.Close()
		})
	}
```

`Read` 改为：

```go
func (g *bodyStallGuard) Read(p []byte) (int, error) {
	if g.timer != nil {
		g.armed.Store(true)
		g.timer.Reset(g.timeout)
	}
	g.reading.Store(true)
	n, err := g.body.Read(p)
	g.reading.Store(false)
	if g.stalled.Load() {
		return n, ErrBodyStalled
	}
	return n, err
}
```

- [ ] **Step 4: 运行测试确认通过**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/protocol/ -run 'TestBodyStallGuard|TestHTTPDownloadChunkStopsStalledResponseBody' -v
```
Expected: 全部 PASS（原有的 stalled 检测测试必须仍然通过）。

- [ ] **Step 5: 提交**

```bash
cd /home/lbty/project/github/lgo_download_manager
git add internal/protocol/http.go internal/protocol/protocol_test.go
git commit -m "fix(protocol): 停滞守卫改为首次读取后才武装

预取的分片响应体在真正被读取前可能等待较久，旧实现会把它误判为
响应体停滞。停滞计时改为首次 Read 之后才开始。

Co-Authored-By: MiniMax-M3.1-Flash <noreply@minimax.io>"
```

---

### Task 5: 引擎预取流水线与 worker 池

**Files:**
- Create: `internal/engine/worker.go`
- Create: `internal/engine/worker_test.go`
- Modify: `internal/engine/engine.go`（`Run` 的分片路径、`Options`）
- Modify: `internal/engine/chunk.go`（`downloadChunk` 改为流式读取路径）
- Test: `internal/engine/worker_test.go`

**Interfaces:**
- Consumes:
  - Task 3 的 `protocol.ChunkStreamer` 与 `protocol.CopyRangeBody`
  - Task 4 的惰性停滞守卫
- Produces:
  - `type segmentQueue struct` + `take() (int, bool)` / `put(idx int)` / `stop()`
  - `func (j *Job) segmentWorker(ctx context.Context, q *segmentQueue, bytesDone *atomic.Int64, chunksDone *atomic.Int32, active *atomic.Int32) error`
  - `func (j *Job) retrySegment(ctx context.Context, attempt func() error) error`
  - `Options.Prefetch *bool`——是否启用预取；nil 表示启用（默认），false 表示关闭。

- [ ] **Step 1: 写失败测试**

新建 `internal/engine/worker_test.go`：

```go
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package engine

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lgo_download_manager/internal/protocol"
)

// prefetchEnabled / prefetchDisabled 用于在测试里显式开关预取。
var (
	prefetchEnabled  = true
	prefetchDisabled = false
)

// prefetchDriver 是一个实现了 ChunkStreamer 的假驱动：它记录每次打开
// 分片的时刻，用来验证"下一片的请求在当前片读完之前已经发出"。
type prefetchDriver struct {
	mu       sync.Mutex
	opened   []int64 // 每次 OpenChunk 的时刻（纳秒）
	readEnd  []int64 // 每次分片被读完的时刻
	openHook func(idx int)
}

func (d *prefetchDriver) Probe(ctx context.Context) (*protocol.DriverCapabilities, error) {
	return &protocol.DriverCapabilities{TotalSize: -1}, nil
}

func (d *prefetchDriver) DownloadChunk(ctx context.Context, start, end int64, file *os.File, onData func(n int)) error {
	body, err := d.OpenChunk(ctx, start, end)
	if err != nil {
		return err
	}
	defer body.Close()
	buf := make([]byte, 4096)
	off := start
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			if _, werr := file.WriteAt(buf[:n], off); werr != nil {
				return werr
			}
			off += int64(n)
			if onData != nil {
				onData(n)
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

func (d *prefetchDriver) DownloadFallback(ctx context.Context, offset int64, file *os.File, onData func(n int)) error {
	return fmt.Errorf("不支持流式")
}

func (d *prefetchDriver) Close() error { return nil }

func (d *prefetchDriver) OpenChunk(ctx context.Context, start, end int64) (io.ReadCloser, error) {
	d.mu.Lock()
	d.opened = append(d.opened, time.Now().UnixNano())
	hook := d.openHook
	d.mu.Unlock()
	if hook != nil {
		hook(int(start))
	}
	return &fakeSegmentBody{start: start, end: end, drv: d}, nil
}

// fakeSegmentBody 是一个按块吐数据的假响应体。
type fakeSegmentBody struct {
	start, end int64
	drv        *prefetchDriver
	closed     bool
}

func (b *fakeSegmentBody) Read(p []byte) (int, error) {
	if b.closed || b.start > b.end {
		return 0, io.EOF
	}
	// 每次只吐 4 KiB，并稍作等待，模拟网络传输。
	n := len(p)
	if n > 4096 {
		n = 4096
	}
	remaining := b.end - b.start + 1
	if int64(n) > remaining {
		n = int(remaining)
	}
	time.Sleep(2 * time.Millisecond)
	b.start += int64(n)
	if b.start > b.end {
		// 本片的最后一个字节已经交出去：记录"读完时刻"。
		b.drv.mu.Lock()
		b.drv.readEnd = append(b.drv.readEnd, time.Now().UnixNano())
		b.drv.mu.Unlock()
	}
	return n, nil
}

func (b *fakeSegmentBody) Close() error {
	b.closed = true
	return nil
}

// TestSegmentWorkerPrefetchesNextSegment 验证预取：第 2 片在第 1 片被读完
// 之前就已经打开。断言依据是"第 2 次 OpenChunk 的时刻早于第 1 片读完"。
func TestSegmentWorkerPrefetchesNextSegment(t *testing.T) {
	const size = 64 * 1024
	drv := &prefetchDriver{}

	dest, err := os.CreateTemp(t.TempDir(), "prefetch_*.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	if err := dest.Truncate(size); err != nil {
		t.Fatal(err)
	}

	j := NewJob(drv, size, dest, Options{
		ChunkCount:   2,
		MinChunkSize: 8 * 1024,
		Prefetch:     &prefetchEnabled,
	})
	q := &segmentQueue{items: j.unfinishedIndexes()}
	var bytesDone atomic.Int64
	var chunksDone atomic.Int32
	var active atomic.Int32

	if err := j.segmentWorker(context.Background(), q, &bytesDone, &chunksDone, &active); err != nil {
		t.Fatalf("segmentWorker: %v", err)
	}

	drv.mu.Lock()
	opened := append([]int64(nil), drv.opened...)
	readEnd := append([]int64(nil), drv.readEnd...)
	drv.mu.Unlock()

	if len(opened) < 2 {
		t.Fatalf("OpenChunk 调用次数=%d, want ≥2", len(opened))
	}
	if len(readEnd) == 0 {
		t.Fatal("没有记录到读完时刻")
	}
	// 第 2 次打开必须早于第 1 次读完，否则说明没有预取。
	if opened[1] > readEnd[0] {
		t.Fatalf("第 2 片在第 1 片读完之后才打开：没有预取")
	}
}

// TestSegmentWorkerWithoutPrefetchOpensSerially 验证显式关闭预取时
// 不做预取：每次打开都在上一片读完之后。
func TestSegmentWorkerWithoutPrefetchOpensSerially(t *testing.T) {
	const size = 64 * 1024
	drv := &prefetchDriver{}

	dest, err := os.CreateTemp(t.TempDir(), "noprefetch_*.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	if err := dest.Truncate(size); err != nil {
		t.Fatal(err)
	}

	j := NewJob(drv, size, dest, Options{
		ChunkCount:   2,
		MinChunkSize: 8 * 1024,
		Prefetch:     &prefetchDisabled,
	})
	q := &segmentQueue{items: j.unfinishedIndexes()}
	var bytesDone atomic.Int64
	var chunksDone atomic.Int32
	var active atomic.Int32

	if err := j.segmentWorker(context.Background(), q, &bytesDone, &chunksDone, &active); err != nil {
		t.Fatalf("segmentWorker: %v", err)
	}

	drv.mu.Lock()
	opened := append([]int64(nil), drv.opened...)
	readEnd := append([]int64(nil), drv.readEnd...)
	drv.mu.Unlock()

	if len(opened) < 2 || len(readEnd) < 1 {
		t.Fatalf("数据不足: opened=%d readEnd=%d", len(opened), len(readEnd))
	}
	if opened[1] < readEnd[0] {
		t.Fatalf("关闭预取时第 2 片却提前打开了")
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/engine/ -run 'TestSegmentWorker' -v
```
Expected: 编译失败，`undefined: segmentQueue`。

- [ ] **Step 3: 创建 `internal/engine/worker.go`**

文件内容（完整）：

```go
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件负责分片下载的 worker 池：一个由所有 worker 共享的分片队列，
// 外加 N 个不断领取分片的 worker。
//
// 关键点：支持预取的驱动（protocol.ChunkStreamer）下，worker 在下载
// 当前分片的同时就把下一片请求发出去。等当前分片读完时，下一片的
// 响应头早已到达，字节直接开流——分片交接不再有空档，总速不会忽快忽慢。
package engine

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"

	"lgo_download_manager/internal/protocol"
)

// segmentQueue 是 worker 之间共享的分片队列。
// 领取即预留：同一个分片不会被两个 worker 同时拿到。
type segmentQueue struct {
	mu      sync.Mutex
	items   []int
	stopped bool
}

// take 领取下一个分片下标；队列为空或已停止派发时返回 false。
func (q *segmentQueue) take() (int, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped || len(q.items) == 0 {
		return 0, false
	}
	idx := q.items[0]
	q.items = q.items[1:]
	return idx, true
}

// put 把需要重试的分片放回队列尾部。
func (q *segmentQueue) put(idx int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped {
		return
	}
	q.items = append(q.items, idx)
}

// stop 停止派发新分片：在途的分片仍可跑完并保留其进度。
func (q *segmentQueue) stop() {
	q.mu.Lock()
	q.stopped = true
	q.mu.Unlock()
}

// prefetchedSegment 是预取的结果：一个已经打开、尚未被读取的分片流。
type prefetchedSegment struct {
	body io.ReadCloser
	err  error
}

// segmentWorker 不断从队列领取分片并下载，直到队列空或遇到错误。
//
// 驱动实现了 protocol.ChunkStreamer 且没有显式关闭预取时启用预取：
// 领取下一片后立刻在后台发起它的请求，使响应首字节延迟与连接握手
// 被当前分片的传输时间完全掩盖。
func (j *Job) segmentWorker(ctx context.Context, q *segmentQueue,
	bytesDone *atomic.Int64, chunksDone *atomic.Int32, active *atomic.Int32) error {
	// workerCtx 专用于预取请求：worker 退出时用它立刻取消预取，
	// 避免连接泄漏或等待超时。
	workerCtx, workerCancel := context.WithCancel(ctx)
	defer workerCancel()

	streamer, canPrefetch := j.driver.(protocol.ChunkStreamer)
	usePrefetch := canPrefetch && j.opts.Prefetch != nil && *j.opts.Prefetch

	var (
		localIdx = -1               // 已预取、等待下载的分片下标
		localCh  chan prefetchedSegment // 预取结果
	)
	defer func() {
		// 退出前收掉预取中的请求，否则会泄漏连接。
		if localCh != nil {
			workerCancel()
			p := <-localCh
			if p.body != nil {
				_ = p.body.Close()
			}
		}
	}()

	for {
		// 取下一个要下载的分片：优先用已经预取好的。
		idx := localIdx
		if idx < 0 {
			var ok bool
			idx, ok = q.take()
			if !ok {
				break
			}
		}
		localIdx = -1

		// 拿到这一片的流：预取好的直接用，否则同步打开。
		var body io.ReadCloser
		var openErr error
		if localCh != nil {
			p := <-localCh
			localCh = nil
			body, openErr = p.body, p.err
		} else if usePrefetch {
			body, openErr = j.openSegment(ctx, streamer, idx)
		}

		// 立刻为下一片发起预取，让交接空窗被当前片的传输时间掩盖。
		if usePrefetch {
			if nextIdx, ok := q.take(); ok {
				ch := make(chan prefetchedSegment, 1)
				localIdx = nextIdx
				localCh = ch
				go func(idx int, ch chan prefetchedSegment) {
					b, err := j.openSegment(workerCtx, streamer, idx)
					ch <- prefetchedSegment{body: b, err: err}
				}(nextIdx, ch)
			}
		}

		var err error
		if usePrefetch {
			err = j.downloadSegmentStreamed(ctx, streamer, idx, body, openErr, bytesDone, chunksDone, active)
		} else {
			err = j.downloadSegmentLegacy(ctx, idx, bytesDone, chunksDone, active)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// openSegment 打开分片的响应流。起点取该分片当前进度，因此重试时
// 自动从断点继续。返回 (nil, nil) 表示该分片已经完成。
func (j *Job) openSegment(ctx context.Context, streamer protocol.ChunkStreamer, idx int) (io.ReadCloser, error) {
	j.mu.Lock()
	c := &j.chunks[idx]
	start := atomic.LoadInt64(&c.progress)
	end := c.end
	j.mu.Unlock()
	if start > end {
		return nil, nil
	}
	body, err := streamer.OpenChunk(ctx, start, end)
	if err != nil {
		return nil, err
	}
	return body, nil
}

// downloadSegmentLegacy 是不支持预取的驱动走的同步路径：驱动直接把
// 分片写进目标文件。
func (j *Job) downloadSegmentLegacy(ctx context.Context, idx int,
	bytesDone *atomic.Int64, chunksDone *atomic.Int32, active *atomic.Int32) error {
	return j.retrySegment(ctx, func() error {
		j.mu.Lock()
		c := &j.chunks[idx]
		start := atomic.LoadInt64(&c.progress)
		end := c.end
		j.mu.Unlock()
		if start > end {
			chunksDone.Add(1)
			return nil
		}
		active.Store(int32(idx))
		err := j.driver.DownloadChunk(ctx, start, end, j.dest, func(n int) {
			bytesDone.Add(int64(n))
			atomic.AddInt64(&c.progress, int64(n))
		})
		if err == nil && atomic.LoadInt64(&c.progress) <= end {
			err = fmt.Errorf("chunk stopped at %d, want through %d: %w",
				atomic.LoadInt64(&c.progress)-1, end, protocol.ErrUnexpectedEOF)
		}
		if err == nil {
			chunksDone.Add(1)
		}
		return err
	})
}

// downloadSegmentStreamed 是预取路径：把已经打开的分片流写到目标文件。
// preopened/preopenErr 是预取得到的流（可能带错误）；用掉之后重试会
// 重新打开。
func (j *Job) downloadSegmentStreamed(ctx context.Context, streamer protocol.ChunkStreamer, idx int,
	preopened io.ReadCloser, preopenErr error,
	bytesDone *atomic.Int64, chunksDone *atomic.Int32, active *atomic.Int32) error {
	return j.retrySegment(ctx, func() error {
		j.mu.Lock()
		c := &j.chunks[idx]
		start := atomic.LoadInt64(&c.progress)
		end := c.end
		j.mu.Unlock()
		if start > end {
			chunksDone.Add(1)
			return nil
		}

		body := preopened
		openErr := preopenErr
		preopened, preopenErr = nil, nil
		if body == nil && openErr == nil {
			var err error
			body, err = streamer.OpenChunk(ctx, start, end)
			if err != nil {
				return err
			}
		}
		if openErr != nil {
			return openErr
		}
		defer body.Close()

		active.Store(int32(idx))
		want := end - start + 1
		n, err := protocol.CopyRangeBody(body, j.dest, start, want, func(n int) {
			bytesDone.Add(int64(n))
			atomic.AddInt64(&c.progress, int64(n))
		})
		if err != nil {
			return err
		}
		if n != want {
			return fmt.Errorf("segment %d stopped at %d, want through %d: %w",
				idx, start+n-1, end, protocol.ErrUnexpectedEOF)
		}
		chunksDone.Add(1)
		return nil
	})
}

// retrySegment 按指数退避重试一个分片的下载。
// attempt 返回 nil 表示该分片已经完成。
func (j *Job) retrySegment(ctx context.Context, attempt func() error) error {
	backoff := 500 * time.Millisecond
	consecutiveFails := 0
	for {
		if j.stopped.Load() || ctx.Err() != nil {
			return ctx.Err()
		}
		err := attempt()
		if err == nil {
			return nil
		}
		if j.stopped.Load() || ctx.Err() != nil {
			return ctx.Err()
		}
		if protocol.IsTerminal(err) {
			j.log.Warn("segment terminal error", "idx", -1, "err", err)
			return err
		}
		consecutiveFails++
		if consecutiveFails >= j.opts.MaxRetries {
			return err
		}
		wait := backoff + jitter(backoff)
		if backoff < 30*time.Second {
			backoff *= 2
		}
		if waitErr := waitRetry(ctx, wait); waitErr != nil {
			return waitErr
		}
	}
}
```

（`jitter` 与 `waitRetry` 已在 `internal/engine/retry.go` 中存在，直接使用。）

- [ ] **Step 4: 在 `Run` 中改用 worker 池**

`internal/engine/engine.go` 的分片路径替换为：

```go
	// ---- 分片路径：worker 池 ----
	//
	// 以满并发起步（maxConc），避免前几秒只有 4 路在跑；出现非终态
	// 失败时立即减半，成功后不再增长（满并发即上限）。
	//
	// 关键：重新规划必须在所有在跑的分片退出之后进行。此前实现收到第一个
	// 错误就立刻重规划并重启分片，旧 goroutine 仍在写同一区间，导致重复
	// 下载与 bytesDone 重复计数。
	maxConc := j.chunkConcurrencyLimit()
	target := maxConc
	backoff := time.Second
	rounds := 0

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if j.stopped.Load() {
			return errJobStopped
		}

		q := &segmentQueue{items: j.unfinishedIndexes()}
		if len(q.items) == 0 {
			// 全部完成：补一次速度归零的终态进度。
			if j.opts.Progress != nil {
				j.opts.Progress(Progress{
					TaskID:          j.opts.TaskID,
					TotalSize:       j.total,
					DownloadedBytes: bytesDone.Load() + resumed.Load(),
					SpeedBPS:        0,
					CompletedChunks: int(chunksDone.Load()),
				})
			}
			return nil
		}

		roundCtx, roundCancel := context.WithCancel(ctx)
		results := make(chan error, target)
		var wg sync.WaitGroup
		for i := 0; i < target; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// results 容量足够，worker 永不阻塞。
				results <- j.segmentWorker(roundCtx, q, &bytesDone, &chunksDone, &activeIdx)
			}()
		}

		var lastErr error
		for i := 0; i < target; i++ {
			err := <-results
			if err == nil {
				continue
			}
			if lastErr == nil {
				lastErr = err
			}
			if protocol.IsTerminal(err) {
				roundCancel()
				continue
			}
			// 非终态错误不应打断其它健康分片。停止派发新分片，
			// 让已在途的分片完成并保留其进度，随后再统一重规划。
			q.stop()
		}
		roundCancel()
		// 等本轮所有 worker 真正退出，之后才能安全地重新规划。
		wg.Wait()

		if err := ctx.Err(); err != nil {
			return err
		}
		if j.stopped.Load() {
			return errJobStopped
		}
		if lastErr == nil {
			// 本轮队列已空且无错误：回到外层判断是否全部完成。
			continue
		}
		if errors.Is(lastErr, protocol.ErrRangeUnavailable) {
			// 探测阶段可能被代理或短暂的服务端行为误导。已经退出的分片
			// 可能留下零散字节，但全量流从 0 开始并覆盖到 EOF 后仍是
			// 完整文件；此时绝不能把后续 200 响应当作 206 续写。
			j.log.Warn("server stopped honoring byte ranges; restarting as a stream", "err", lastErr)
			return runStreaming(0)
		}
		if protocol.IsTerminal(lastErr) {
			return lastErr
		}
		rounds++
		if rounds > maxReplanRounds {
			j.log.Warn("giving up after replan rounds", "rounds", rounds-1, "err", lastErr)
			return lastErr
		}
		old := target
		target /= 2
		if target < 1 {
			target = 1
		}
		if old != target {
			j.log.Warn("reducing chunk concurrency", "old", old, "new", target, "err", lastErr)
			if j.opts.OnChunkCountDecreased != nil {
				j.opts.OnChunkCountDecreased(target)
			}
		} else {
			j.log.Warn("chunk error", "err", lastErr)
		}
		// 回调不持锁调用：调度器会在回调里访问引擎与数据库。
		ranges := j.replan()
		if j.opts.OnPlanChanged != nil {
			j.opts.OnPlanChanged(ranges)
		}
		wait := retryDelay(lastErr, backoff)
		if backoff < 30*time.Second {
			backoff *= 2
		}
		if waitErr := waitRetry(ctx, wait); waitErr != nil {
			return waitErr
		}
	}
```

同时删除 `internal/engine/engine.go` 中旧的 `emit` 闭包与 `lastTickAt`/`lastTickVal` 变量（Task 2 已删除 emit，此处只需确认没有残留引用）。

- [ ] **Step 5: 新增 `Options.Prefetch`**

`Options` 中加入：

```go
	// Prefetch 决定是否启用分片预取。nil 表示启用（默认）；显式设为
	// false 可关闭预取，退回"每片一个请求、串行交接"的旧行为。
	//
	// 预取会在下载当前分片时并行发起下一分片的请求，代价是服务器侧
	// 同时可见的连接数约为线程数的两倍；限制单客户端并发连接数的
	// 服务器上可以关掉它。
	Prefetch *bool
```

`defaults()` 中加入：

```go
	if o.Prefetch == nil {
		enabled := true
		o.Prefetch = &enabled
	}
```

worker.go 中的预取开关（Step 3 已经写好）保持为：

```go
	usePrefetch := canPrefetch && j.opts.Prefetch != nil && *j.opts.Prefetch
```

（规格 §9 写的是 `PrefetchDepth`（数值深度）。改用 `*bool` 的原因：数值 0 既表示
"未设置"又表示"显式关闭"，无法区分；`*bool` 中 nil=默认启用、false=显式关闭没有
歧义。深度 > 1 暂不实现。）

- [ ] **Step 6: 运行测试确认通过**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/engine/ -run 'TestSegmentWorker' -v
```
Expected: PASS。

- [ ] **Step 7: 全量回归**

```bash
cd /home/lbty/project/github/lgo_download_manager
go build ./... && go test ./internal/engine/... ./internal/scheduler/... ./internal/protocol/...
```
Expected: PASS。特别关注 `TestChunkedDownload`、`TestNonTerminalChunkFailureKeepsHealthyChunksRunning`、`TestRangeIgnoredFallsBackFromZero`、`TestFallback`。

- [ ] **Step 8: 提交**

```bash
cd /home/lbty/project/github/lgo_download_manager
git add internal/engine/worker.go internal/engine/worker_test.go internal/engine/engine.go internal/engine/chunk.go
git commit -m "perf(engine): 分片下载改为 worker 池并加入预取流水线

worker 在下载当前分片时并行发起下一片的请求，分片交接不再有空档；
并发从第一秒起跑满（不再从 4 路慢慢爬升）。驱动不支持预取时
自动退回原来的同步下载路径。

Co-Authored-By: MiniMax-M3.1-Flash <noreply@minimax.io>"
```

---

### Task 6: HTTP/1.1 优先，h2-only 自动回退

**Files:**
- Modify: `internal/protocol/http.go`（传输池、传输构造、`httpBase`、探测重试）
- Test: `internal/protocol/protocol_test.go`

**Interfaces:**
- Consumes: 无。
- Produces:
  - `func newHTTPTransport(auth AuthOptions, allowHTTP2 bool) *http.Transport`
  - `func acquireHTTPTransport(rawAuth AuthOptions, allowHTTP2 bool) (*http.Transport, *transportLease)`
  - `func isHTTP2OnlyError(err error) bool`
  - `func (d *httpBase) enableHTTP2Fallback()` — 切换到 HTTP/2 传输（惰性创建）。
  - 包级变量 `tlsClientConfig *tls.Config` — 仅供测试注入受信 CA。

- [ ] **Step 1: 写失败测试**

在 `internal/protocol/protocol_test.go` 追加：

```go
// ---------------------------------------------------------------------------
// HTTP/1.1 优先与 h2-only 回退
// ---------------------------------------------------------------------------

// TestNewHTTPTransportHTTP2Flag 验证传输的 HTTP/2 开关受参数控制。
func TestNewHTTPTransportHTTP2Flag(t *testing.T) {
	if tr := newHTTPTransport(Auth{}, false); tr.ForceAttemptHTTP2 {
		t.Fatal("allowHTTP2=false 时不应尝试 HTTP/2")
	}
	if tr := newHTTPTransport(Auth{}, true); !tr.ForceAttemptHTTP2 {
		t.Fatal("allowHTTP2=true 时应尝试 HTTP/2")
	}
}

// TestIsHTTP2OnlyError 验证协议不兼容错误的分类。
func TestIsHTTP2OnlyError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"普通网络错误", errors.New("connection refused"), false},
		{"h2 preface", errors.New(`http probe do: net/http: HTTP/1.x transport connection broken: malformed HTTP response "PRI * HTTP/2.0"`), true},
		{"ALPN 不匹配", errors.New("http probe do: tls: no application protocol"), true},
		{"505", NewStatusErrorWithRetryAfter(505, errors.New("version not supported"), 0), true},
		{"404", NewStatusError(404, errors.New("not found")), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isHTTP2OnlyError(tc.err); got != tc.want {
				t.Fatalf("isHTTP2OnlyError(%v)=%v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestTransportPoolSeparatesHTTP1AndHTTP2 验证 h1 与 h2 使用不同的连接池。
func TestTransportPoolSeparatesHTTP1AndHTTP2(t *testing.T) {
	tr1, lease1 := acquireHTTPTransport(Auth{}, false)
	defer releaseHTTPTransport(lease1)
	tr2, lease2 := acquireHTTPTransport(Auth{}, true)
	defer releaseHTTPTransport(lease2)
	if tr1 == tr2 {
		t.Fatal("h1 与 h2 不应共用同一个 Transport")
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/protocol/ -run 'TestNewHTTPTransportHTTP2Flag|TestIsHTTP2OnlyError|TestTransportPoolSeparates' -v
```
Expected: 编译失败（`newHTTPTransport` 参数不匹配、`isHTTP2OnlyError` 未定义）。

- [ ] **Step 3: 让传输支持 h1/h2 两种模式**

`internal/protocol/http.go`：

把 `transportKey` 改为：

```go
type transportKey struct {
	proxyMode   ProxyMode
	proxyURL    string
	proxyBypass string
	proxyPACURL string
	// http2 区分"允许 HTTP/2"与"只走 HTTP/1.1"两种传输。
	// 二者的连接池必须分开，否则 h1 请求可能复用 h2 连接，
	// 多路复用会让所有分片共享同一个 TCP 拥塞窗口。
	http2 bool
}
```

把 `newHTTPTransport` 改为：

```go
func newHTTPTransport(auth AuthOptions, allowHTTP2 bool) *http.Transport {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy:                 proxyFunc(auth),
		DialContext:           dialer.DialContext,
		MaxIdleConns:          maxHTTPConnections,
		MaxIdleConnsPerHost:   maxHTTPConnections,
		MaxConnsPerHost:       maxHTTPConnections,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		// 自定义 DialContext 会让 Transport 保守地关闭 HTTP/2 自动协商；
		// allowHTTP2 为真时显式开启（此时可能复用同一 HTTPS 连接承载
		// 多个分片请求），为假时每个分片使用独立的 HTTP/1.1 连接。
		ForceAttemptHTTP2: allowHTTP2,
		// 下载必须保存服务器提供的原始字节，不能让 Transport 自动解压
		// gzip/br 响应，否则 Range 偏移和 Content-Length 都会失真。
		DisableCompression: true,
		TLSClientConfig:     tlsClientConfig,
	}
}
```

把 `acquireHTTPTransport` 的签名与 key 构造改为：

```go
func acquireHTTPTransport(rawAuth AuthOptions, allowHTTP2 bool) (*http.Transport, *transportLease) {
	auth := effectiveAuth(rawAuth)
	key := transportKey{
		proxyMode:   auth.ProxyMode,
		proxyURL:    strings.TrimSpace(auth.ProxyURL),
		proxyBypass: strings.TrimSpace(auth.ProxyBypass),
		proxyPACURL: strings.TrimSpace(auth.ProxyAutoConfigURL),
		http2:       allowHTTP2,
	}
	now := time.Now()

	transportPoolMu.Lock()
	defer transportPoolMu.Unlock()
	entry := transportPool[key]
	if entry == nil {
		entry = &pooledTransport{tr: newHTTPTransport(auth, allowHTTP2)}
		transportPool[key] = entry
	}
	entry.refs++
	entry.lastUsed = now
	evictIdleTransportsLocked()
	return entry.tr, &transportLease{key: key}
}
```

`newHTTPBase` 中改为：

```go
	tr, lease := acquireHTTPTransport(auth, false)
```

- [ ] **Step 4: 给 `httpBase` 增加 h2 回退能力**

`internal/protocol/http.go` 的 `httpBase` 结构体改为：

```go
type httpBase struct {
	kind         string // 错误信息前缀："http" 或 "webdav"
	url          string
	auth         AuthOptions
	cli          *http.Client
	transport    *transportLease
	etag         string
	lastModified string
	probeTimeout time.Duration

	// h2Client/h2Transport 是 HTTP/2 回退：只有探测发现服务器只接受
	// h2 时才会被创建并切换。
	h2Client    *http.Client
	h2Transport *transportLease
	h2Once      sync.Once
}
```

新增方法：

```go
// enableHTTP2Fallback 切换到 HTTP/2 传输。只有探测阶段确认服务器只
// 接受 HTTP/2 时才调用；调用之后所有请求（包括下载）都走 h2。
func (d *httpBase) enableHTTP2Fallback() {
	d.h2Once.Do(func() {
		tr, lease := acquireHTTPTransport(d.auth, true)
		d.h2Transport = lease
		d.h2Client = &http.Client{Transport: tr, Timeout: 0}
	})
	d.cli = d.h2Client
}
```

`Close` 改为同时归还两个租约：

```go
func (d *httpBase) Close() error {
	releaseHTTPTransport(d.transport)
	releaseHTTPTransport(d.h2Transport)
	return nil
}
```

（`releaseHTTPTransport` 已经是 `once` 保护的，`h2Transport` 为 nil 时它会直接返回。）

- [ ] **Step 5: 探测阶段识别 h2-only 并重试**

新增分类函数：

```go
// isHTTP2OnlyError 判断错误是否表示服务器只接受 HTTP/2。
func isHTTP2OnlyError(err error) bool {
	if err == nil {
		return false
	}
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusHTTPVersionNotSupported {
		return true
	}
	msg := err.Error()
	if strings.Contains(msg, "no application protocol") {
		return true
	}
	if strings.Contains(msg, "malformed HTTP response") && strings.Contains(msg, "HTTP/2") {
		return true
	}
	return false
}
```

把 `httpDriver.Probe` 拆成"探测一次"和"带回退的探测"两层：把现有 `Probe` 的函数体改名为 `probeOnce`，并新增：

```go
// Probe 探测资源能力。默认使用 HTTP/1.1（每个分片独立 TCP 连接）；
// 若服务器只接受 HTTP/2，则切换到 h2 传输后重试一次。
func (d *httpDriver) Probe(ctx context.Context) (*DriverCapabilities, error) {
	caps, err := d.probeOnce(ctx)
	if err != nil && isHTTP2OnlyError(err) {
		d.enableHTTP2Fallback()
		caps, err = d.probeOnce(ctx)
	}
	return caps, err
}
```

（原来的 `func (d *httpDriver) Probe(...)` 改名为 `probeOnce`。）

`webdavDriver.Probe` 同样处理：把原函数体改名为 `probeOnce`，新增：

```go
// Probe 探测 WebDAV 资源。默认使用 HTTP/1.1；服务器只接受 HTTP/2 时
// 切换到 h2 传输后重试一次。
func (d *webdavDriver) Probe(ctx context.Context) (*DriverCapabilities, error) {
	caps, err := d.probeOnce(ctx)
	if err != nil && isHTTP2OnlyError(err) {
		d.enableHTTP2Fallback()
		caps, err = d.probeOnce(ctx)
	}
	return caps, err
}
```

- [ ] **Step 6: 增加测试用的 TLS 注入点**

在 `internal/protocol/http.go` 顶部加入：

```go
// tlsClientConfig 允许测试注入受信 CA。生产环境为 nil，使用系统根证书。
var tlsClientConfig *tls.Config
```

并在 `internal/protocol/http.go` 的 import 中加入 `"crypto/tls"`。

- [ ] **Step 7: 写 h2-only 回退的集成测试**

在 `internal/protocol/protocol_test.go` 追加：

```go
// TestHTTPFallsBackToHTTP2WhenServerRequiresIt 验证服务器只接受 HTTP/2 时，
// 驱动自动切换到 h2 传输并成功完成请求。
func TestHTTPFallsBackToHTTP2WhenServerRequiresIt(t *testing.T) {
	var gotProto atomic.Value
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotProto.Store(r.Proto)
		w.Header().Set("Content-Length", "4")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data"))
	}))
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{NextProtos: []string{"h2"}}
	srv.StartTLS()
	defer srv.Close()

	// 信任测试服务器的自签证书。
	oldTLS := tlsClientConfig
	tlsClientConfig = &tls.Config{InsecureSkipVerify: true}
	defer func() { tlsClientConfig = oldTLS }()

	drv, err := New(srv.URL, ProtoHTTP, Auth{})
	if err != nil {
		t.Fatalf("driver: %v", err)
	}
	defer drv.Close()

	caps, err := drv.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if caps.TotalSize != 4 {
		t.Fatalf("TotalSize=%d, want 4", caps.TotalSize)
	}
	if got, _ := gotProto.Load().(string); got != "HTTP/2.0" {
		t.Fatalf("协议版本=%q, want HTTP/2.0（应已回退到 h2）", got)
	}
}
```

（若该 Go 版本的 httptest 不接受显式 `srv.TLS.NextProtos`，改用 `srv.StartTLS()` 后再设置 `srv.TLS.NextProtos = []string{"h2"}`；具体以编译与运行结果为准。）

- [ ] **Step 8: 运行测试确认通过**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/protocol/ -run 'TestNewHTTPTransportHTTP2Flag|TestIsHTTP2OnlyError|TestTransportPoolSeparates|TestHTTPFallsBackToHTTP2' -v
```
Expected: PASS。

- [ ] **Step 9: 全量回归并提交**

```bash
cd /home/lbty/project/github/lgo_download_manager
go build ./... && go test ./internal/protocol/... ./internal/engine/...
git add internal/protocol/http.go internal/protocol/protocol_test.go
git commit -m "perf(protocol): 下载默认走 HTTP/1.1，h2-only 站点自动回退

h2 会把全部分片多路复用到同一条 TCP 连接，共享一个拥塞窗口并叠加
队头阻塞，聚合速率因此受限且抖动明显。下载路径默认只协商 HTTP/1.1，
每个分片获得独立连接与拥塞窗口；服务器只接受 h2 时自动切换回退。

Co-Authored-By: MiniMax-M3.1-Flash <noreply@minimax.io>"
```

---

### Task 7: 端到端回归与文档

**Files:**
- Modify: `docs/architecture.md`（下载引擎一节）
- Test: `internal/engine/engine_test.go`（端到端用例）

**Interfaces:**
- Consumes: Task 1-6 的全部产出。
- Produces: 无新符号。

- [ ] **Step 1: 写端到端测试**

在 `internal/engine/engine_test.go` 追加：

```go
// TestChunkedDownloadKeepsConcurrencyBusy 验证下载过程中并发度不会因为
// 分片交接而掉到 0：服务器记录同时在处理中的请求数，全程应保持 >= 2。
func TestChunkedDownloadKeepsConcurrencyBusy(t *testing.T) {
	const size = 2 * 1024 * 1024
	payload := make([]byte, size)

	var (
		mu       sync.Mutex
		inFlight int
		maxSeen  int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inFlight++
		if inFlight > maxSeen {
			maxSeen = inFlight
		}
		mu.Unlock()
		defer func() {
			mu.Lock()
			inFlight--
			mu.Unlock()
		}()

		start, end := parseRange(r.Header.Get("Range"), size)
		if err != nil {
			w.Header().Set("Content-Length", itoa(size))
			_, _ = w.Write(payload)
			return
		}
		w.Header().Set("Content-Range", "bytes "+itoa(start)+"-"+itoa(end)+"/"+itoa(size))
		w.Header().Set("Content-Length", itoa(end-start+1))
		w.Header().Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusPartialContent)
		// 分成小块慢慢吐，模拟真实网络。
		for off := start; off <= end; off += 16 * 1024 {
			last := off + 16*1024 - 1
			if last > end {
				last = end
			}
			_, _ = w.Write(payload[off : last+1])
			time.Sleep(time.Millisecond)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "out.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatalf("prealloc: %v", err)
	}
	defer dest.Close()

	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatalf("driver: %v", err)
	}
	defer driver.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	job := NewJob(driver, int64(size), dest, Options{
		ChunkCount:    4,
		MinChunkSize:  64 * 1024,
		ProgressEvery: 100 * time.Millisecond,
	})
	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatalf("read dest: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("下载内容不匹配")
	}

	mu.Lock()
	seen := maxSeen
	mu.Unlock()
	if seen < 2 {
		t.Fatalf("观察到的最大并发=%d, want ≥2（分片交接不应让并发塌到 1）", seen)
	}
}
```

- [ ] **Step 2: 运行测试**

```bash
cd /home/lbty/project/github/lgo_download_manager
go test ./internal/engine/ -run 'TestChunkedDownloadKeepsConcurrencyBusy' -v
```
Expected: PASS。

- [ ] **Step 3: 跑全量测试**

```bash
cd /home/lbty/project/github/lgo_download_manager
go build ./... && go vet ./... && go test ./...
```
Expected: 全部 PASS（BT 相关测试若需要网络会自动跳过）。

- [ ] **Step 4: 更新架构文档**

在 `docs/architecture.md` 的下载引擎一节补充（或新增小节）：

```markdown
### 下载引擎的分片与预取

下载引擎把文件切成**细粒度分片**（每片不小于用户设置的最小分片大小，默认
10 MiB），片数向下取整到并发线程数的倍数——这样每个 worker 拿到相同数量的
片，下载尾部仍然保持满并发，不需要动态拆段。

分片之间由 **worker 池**衔接：worker 从共享队列领取分片，驱动实现了
`protocol.ChunkStreamer` 时，它会在下载当前分片的同时把下一片的请求发出去。
等当前分片读完，下一片的响应头早已到达，字节直接开流——分片交接不再有
空档，总速因此不会忽快忽慢。预取使服务器侧同时可见的连接数约为线程数的
两倍。

下载默认只协商 HTTP/1.1：HTTP/2 会把全部分片多路复用到同一条 TCP 连接，
共享一个拥塞窗口并叠加队头阻塞，聚合速率因此受限且抖动明显。服务器只
接受 HTTP/2 时，探测阶段会自动切换到 h2 传输。

速度由固定节拍采样、用 1 秒滑动窗口平均后上报；即使某一拍没有字节到达，
也会照常上报（速度为 0），界面不会保留陈旧读数。
```

- [ ] **Step 5: 提交**

```bash
cd /home/lbty/project/github/lgo_download_manager
git add internal/engine/engine_test.go docs/architecture.md
git commit -m "test(engine): 覆盖分片交接期间的并发度并补充架构文档

Co-Authored-By: MiniMax-M3.1-Flash <noreply@minimax.io>"
```

---

## Self-Review

**规格覆盖核对**

| 规格条目 | 覆盖任务 |
|---|---|
| D1 细粒度分片规划 | Task 1 |
| D2 预取流水线（`ChunkStreamer` / `OpenChunk`） | Task 3（接口与驱动）、Task 5（引擎流水线） |
| D2 stall guard 惰性化 | Task 4 |
| D3 满并发起步 | Task 5（`target := maxConc`，去掉成功后增长的逻辑） |
| D4 HTTP/1.1 优先 + h2 回退 | Task 6 |
| D5 速度平滑与心跳上报 | Task 2 |
| 兼容性（旧任务 / 持久化 / UI 马赛克） | Task 1（legacy 分支保持）、Task 7（端到端回归） |
| 测试方案（规格 §8 的 8 项） | Task 1（规划）、Task 2（测速）、Task 3（`OpenChunk` 校验）、Task 4（惰性守卫）、Task 5（预取）、Task 6（h1/h2）、Task 7（集成并发度） |
| 开关（`PrefetchDepth` / `SegmentLimit`） | Task 1（`SegmentLimit`）、Task 5（`Prefetch`） |

**已知取舍**：规格 §9 提到 `Options.PrefetchDepth`（数值深度），本计划改为布尔
`Options.Prefetch *bool`——因为"深度 0 / 非 0"两种取值无法区分"未设置"与
"显式关闭"，用 `*bool` 表达"未设置=启用"没有歧义。深度超过 1 暂不实现（YAGNI）。

**遗留风险**：Task 5 的预取会让服务器侧同时可见的连接数翻倍；若目标服务器限制
单客户端并发连接数，预取请求会在服务端排队。此时预取不产生收益但不造成
下载失败（预取失败只影响该分片本身），可通过 `Options.Prefetch = &false` 关闭。
