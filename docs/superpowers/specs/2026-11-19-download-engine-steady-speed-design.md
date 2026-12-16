# 下载引擎速度平稳化设计

日期：2026-11-19
范围：HTTP/HTTPS 直链下载（`internal/engine` + `internal/protocol`）
状态：已实现（历史设计记录）

## 1. 问题

多线程分片下载时，界面上的速度呈周期性忽快忽慢：一个分片跑完、新分片刚接上时总速明显掉下去，
过一会儿又慢慢爬回来。目标是**先让速度曲线平稳，再在此基础上把总吞吐拉高**。

## 2. 根因

| # | 根因 | 位置 | 说明 |
|---|------|------|------|
| R1 | 分片交接空窗 | `internal/engine/chunk.go:47` | 每个分片都新建一次 HTTP 请求。响应首字节到达前（TTFB）、以及首次使用时还要叠加 TCP 握手 + TLS 握手 + TCP 慢启动。这段时间该 worker 无数据可写，并发少一路，总速直接下台阶。 |
| R2 | 分片粒度过粗 | `internal/engine/plan.go:102` | 逻辑分片数 = `线程数 × 4`，1 GiB / 4 线程 = 16 片 × 64 MiB。慢片会长期占住 1/16 的份额；交接次数虽少，但每次交接的代价被大块放大，且尾部只剩 1~2 片时并发骤降。 |
| R3 | 并发爬升过慢 | `internal/engine/engine.go:287` | `target := min(4, maxConc)`，且仅在**成功**后才 `target++`。线程数配到 16 时，要等 12 个分片跑完才达到满并发。 |
| R4 | HTTPS 下共享单连接 | `internal/protocol/http.go:122` | `ForceAttemptHTTP2: true` → 所有分片多路复用到同一条 TCP 连接，共享一个拥塞窗口，并叠加 TCP 层队头阻塞。聚合速率被单连接上限卡住，且抖动明显。 |
| R5 | 速度读数本身是锯齿 | `internal/engine/engine.go:177-207` | 速度取 250 ms 窗口的瞬时差分；且**只在有数据到达时**才回调，空窗期间 UI 保留的是上一次的陈旧值。 |
| R6 | UI 丢弃 0 速度 | `internal/ui/task_row.go:167` | `if ev.SpeedBPS > 0` 才更新，下载实际停摆时界面仍显示旧速度。 |

R1 是"新增分片慢"的直接原因；R4 使它在 HTTPS 场景下更严重；R5/R6 让问题在界面上被放大成"忽快忽慢"。

## 3. 目标与非目标

目标：

- G1 消除分片交接空窗：分片切换时并发数不掉，总速无台阶。
- G2 分片粒度变细（≥ 用户设置的最小分片大小），慢片不再拖累整条进度。
- G3 从第一秒起就跑满并发，不做慢爬升。
- G4 分片之间使用互相独立的 TCP 连接与拥塞窗口。
- G5 速度读数平滑，空窗期如实上报 0 而不是陈旧值。

非目标：

- BT 引擎（`internal/bittorrent` 是独立实现，本次不动）。
- FTP 驱动（每片新建 FTP 数据连接，预取收益与风险不同，本次不做；引擎自动退回旧路径）。
- 断点续传语义变更、旧任务切分变更（保持兼容，见 §7）。

## 4. 方案

### D1 细粒度分片规划（`internal/engine/plan.go`）

新任务（无 `ResumeFrom`）的大文件分支改用：

```
n0 = total / MinChunkSize            // 向下取整，最小 1
if n0 < maxConc:  n = n0             // 文件太小，分片数不足以铺满并发
else:             n = (n0 / maxConc) * maxConc   // 向下取到并发数的倍数
n = min(n, maxConc * 16)             // 上限：请求数不超过每线程 16 片
```

要点：

- **每片大小 ≥ MinChunkSize**（因为 `n ≤ n0`）。默认 10 MiB。
- **分片数是并发数的倍数** → 每个 worker 拿到相同数量的片 → 尾部仍然满并发，不需要动态拆段。
- 1 GiB / 4 线程：`floor(1024/10)=102` → 向下取到 4 的倍数得 100 → 再受
  `并发数 × 16 = 64` 上限约束得 **64 片 × 16 MiB**（今天：16 片 × 64 MiB）。
  上限的作用是限制向服务器发起的请求总数，示例值必须连上限一起算。
- `total < MinChunkSize` 的小文件分支、`ChunkSizes` 显式指定分支、legacy resume 分支**保持原样**。

### D2 预取流水线（`internal/protocol` + `internal/engine`）

新增可选能力接口，驱动实现了就享受预取，没实现就走旧路径：

```go
// ChunkStreamer 是 ProtocolDriver 的可选能力：打开一个区间响应流但不读取。
type ChunkStreamer interface {
    OpenChunk(ctx context.Context, start, end int64) (io.ReadCloser, error)
}
```

- `httpBase.OpenChunk`：构造 `Range: bytes=start-end` 请求 → 校验 206 / Content-Range / ETag / Content-Length → 返回响应体。与 `DownloadChunk` 共用同一套校验逻辑（抽出公共函数，避免两处漂移）。
- WebDAV 复用 `httpBase`，自动获得该能力；FTP 不实现。

引擎侧，worker 变成两级流水线：

```
预取下一片 ──┐
             ├─► 读当前片（当前片读完时，下一片的响应头早已到达）
读当前片  ──┘
```

- 每个 worker 最多持有 1 个预取中的请求 → 服务器侧同时可见的连接数约为 `2 × 线程数`（当前是 `线程数`）。
- 预取的分片在**预留**时就从队列中取出，独占，不会被别的 worker 抢走。
- 预取失败不致命：该片的错误在真正被读到时才处理，走与今天完全相同的重试/退避路径。
- 预取 goroutine 绑定 worker 的 context；worker 退出（暂停/取消/重规划）时请求立即取消。

**stall guard 惰性化**：`bodyStallGuard` 目前建好就起表。预取的响应体在等待期间没有任何 `Read`，
60 秒后会被误判为 stalled。因此计时器改为**首次 Read 才武装**（`armed` 标志），语义仍是
"距上次读完 60 秒没有新字节"。

### D3 满并发起步（`internal/engine/engine.go`）

`target` 初值从 `min(4, maxConc)` 改为 `maxConc`。失败降级逻辑（减半 + `OnChunkCountDecreased`）保持不变。

### D4 HTTP/1.1 优先，h2-only 自动回退（`internal/protocol/http.go`）

- `newHTTPTransport` 增加 `allowHTTP2` 参数；`ForceAttemptHTTP2` 只在为 true 时开启。
- 传输池的 key 增加 `http2` 维度，两种传输各自维护连接池。
- `httpBase` 持有 h1 传输（主）与 h2 传输（惰性创建的回退）。
- 探测阶段先用 h1；若失败且错误属于协议不兼容（h2 专服返回 505，或 h1 客户端收到 h2 preface
  报 `malformed HTTP response`），切换到 h2 传输重试一次，并记住该站点偏好 h2。
- 结果：普通 HTTPS 站点上，每个分片拿到**独立的 TCP 连接与拥塞窗口**；只支持 h2 的站点行为不变。

### D5 速度平滑与心跳（`internal/engine` + `internal/ui`）

- 进度上报从"有数据才回调"改为**独立 ticker 驱动**（`ProgressEvery`，默认 250 ms）。即使这一拍没有任何字节，也照常上报，速度如实为 0。
- 速度改为**滑动窗口平均**：保留最近 4 个采样点（默认 1 s）的 (时刻, 累计字节)，速度 = 窗口内字节增量 / 时间跨度。抖动被摊平。
- UI：`internal/ui/task_row.go` 改为直接采用进度事件里的速度（含 0），不再用 `if ev.SpeedBPS > 0` 过滤；进度事件只在 `Why == "progress"` 时派发，不会被其它事件误清零。

## 5. 数据流

```
scheduler
  └─ engine.NewJob(driver, total, dest, Options{ChunkCount, MinChunkSize, ...})
       └─ plan()            → 细粒度分片列表（片数 = 并发数倍数）
       └─ Run()
            ├─ 起 N 个 worker（target = maxConc）
            │    └─ worker: 预留片 → 后台 OpenChunk → 读当前片 → 下一片已在路上
            │         └─ 驱动: httpBase.OpenChunk → 独立 TCP 连接 → 206 校验
            ├─ ticker 250ms → 滑动窗口速度 → Progress 回调 → scheduler → UI
            └─ 失败 → 取消整轮 → 等所有 writer 退出 → replan → 退避重试
```

## 6. 错误与取消语义

- 预取请求的失败**不会**立即中止任务；它在对应分片被消费时才按既有规则重试。
- 预取中的连接在 worker 退出时必须关闭（`body.Close()`），否则会泄漏连接。
- 预取分片的 `Range` 不可用（服务端返回 200）→ 沿用今天的 `ErrRangeUnavailable` → 整任务退回流式单流。
- 暂停/取消：round context 取消 → 所有预取请求取消 → 正在写的分片保留进度。
- 重规划仍然只在所有 writer 退出后进行（现有约束不变）。

## 7. 兼容性

- **旧任务续传**：有持久化 `ChunkRanges` → 直接沿用这些区间（分片数不变），D2/D3/D5 照常生效。
- **legacy 任务**（只有 `ChunkProgress`、无 `ChunkRanges`）：保持旧的等分切分，避免把旧偏移套到新边界上。
- **持久化**：`chunk_progress` / `chunk_ranges` 是 JSON 数组，片数变多只是数组变长（1 GiB 文件约 100 项），刷盘开销可忽略。
- **UI 马赛克**：按 1 MiB 块渲染（上限 1024 块），与分片数无关，不受影响。
- `Progress.CompletedChunks` 现在统计的是"已完成的分片数"，随片数变多而变多；该字段目前没有消费方，不影响界面。

## 8. 测试

engine：

1. `plan` 新算法：片数 = 并发数倍数、每片 ≥ MinChunkSize、片数 ≤ 并发数×16；小文件分支与 legacy resume 切分不变。
2. 预取：假驱动实现 `ChunkStreamer` → 断言"下一片的请求在当前片读完之前已经发出"；断言预取失败只影响该片。
3. stall guard 惰性：预取的响应体长时间不读不应被判 stalled（用缩短的 timeout 验证）。
4. 满并发起步：任务一开始就有 `maxConc` 个并发请求，而不是 4。
5. 速度平滑：模拟分段写入 → 速度非负、单调变化合理；空窗期上报 0。

protocol：

6. `OpenChunk` 的 206 / Content-Range / ETag / Content-Length 校验与 `DownloadChunk` 一致。
7. h1 优先：TLS 测试服务器上客户端协商到 HTTP/1.1；模拟 h2-only 站点触发回退。

集成：

8. `httptest` 服务器 + 限速 handler：跑完整任务，断言总字节正确、并发数全程不低于目标值（允许 1 个在途预取的瞬时抖动）。

## 9. 风险与回退

| 风险 | 缓解 |
|------|------|
| 服务器限制单客户端并发连接数，`2 × 线程数` 触发排队 | 预取失败不影响下载；可把预取深度做成选项，关闭后退回今天的连接数 |
| 某些站点 h2-only | D4 的自动回退 |
| 片数变多 → 服务器请求数上升 | 上限 `并发数 × 16` |
| 分片更细 → 每片 TTFB 占比更高 | 预取把 TTFB 藏进上一片的传输时间里 |

新增开关：`Options.PrefetchDepth`（默认 1；0 = 关闭预取，退回今天的连接模型）、
`Options.SegmentLimit`（默认 16，每线程的分片数上限）。

## 10. 与既有决策的取舍记录

用户先选了"方案 C：保留 HTTP/2"，随后在 HTTP/2 策略问题上选了"默认走 HTTP/1.1，h2-only 自动回退"。
两条相互矛盾，本设计按**更具体的后一条**执行：完整实施 D1/D2/D3/D5，并让 D4 采用
"默认 HTTP/1.1 + h2-only 自动回退"。若评审时希望保留 h2 多路复用，只需把 D4 的默认传输改回 h2，
其余设计不受影响。
