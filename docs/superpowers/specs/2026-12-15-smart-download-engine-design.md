# 智能下载引擎设计

日期：2026-12-15
范围：`internal/engine` + `internal/protocol` + `internal/scheduler`（连带 `internal/store` / `internal/api` / `internal/ui` 的配置面）
状态：已实现（P0–P5 已提交；本文为历史设计记录）

## 1. 问题

引擎目前是**开环执行器**：分片计划在任务创建时一次算定，之后按固定并发把字节搬完，
只有遇到错误时才被动收缩。它不知道「这个源有多快」「并发加上去还有没有收益」
「这台服务器已经开始限流」，也没有任何跨任务、跨会话的记忆。

把现状摊开看（全部为已核实的代码位置）：

| 维度 | 现状 | 位置 | 后果 |
|---|---|---|---|
| 并发 | 任务创建时定死 `ChunkCount`，**只会因错减半，永不上调** | `internal/engine/engine.go:289-290`、`378-390` | 源变快时不会加线程；用户配 4 线程就永远 4 线程 |
| 失败响应 | 任何非终态错误 → 停止派发 + 并发减半 + 全量重规划 + 指数退避 | `internal/engine/engine.go:341-402` | 单个分片抖动会拖累整轮；429 与「连接被重置」被同等对待 |
| 重试预算 | 固定 `maxChunkRetries=8`、`maxReplanRounds=3` | `internal/engine/retry.go:19-24` | 与文件大小、链路质量无关；大文件 + 移动网络容易耗尽预算直接 Failed |
| 源认知 | `DriverCapabilities` 只有大小/Range/ETag/Last-Modified/摘要/建议文件名 | `internal/protocol/protocol.go:158-167` | 没有任何吞吐、TTFB、失败率、限流、并发上限的记录；探测结果不跨任务复用 |
| 源数量 | 一个任务一个 URL，`protocol.New(tk.URL, …)` | `internal/scheduler/scheduler.go:530` | 源挂了就是 Failed；没有镜像，BT 与 HTTP 任务完全隔离 |
| 探测 | 一次性：HEAD + 1 字节 Range GET，30s 超时、最多 3 次 | `internal/protocol/http.go:685-794`、`internal/scheduler/scheduler.go:537`、`936-977` | 不支持 Range 就永久退化为单流；服务器中途恢复 Range 支持也不会重新探测 |
| 重定向 | 未设置 `CheckRedirect`，最终 URL **不回写**：`httpBase.url` 构造后不再变 | `internal/protocol/http.go:74`、`223-237`（全仓无 `resp.Request.URL` 读取） | **每个分片请求都从原始 URL 重走一遍重定向链**，每次多花若干 RTT；跨域时凭据由标准库默认剥离，项目无感知 |
| 带宽 | 任务级槽位配额 `maxConcurrent` + **一个**全局非 BT 限速桶；BT 自带独立限速 | `internal/scheduler/scheduler.go:53-56`、`227-246`；`internal/scheduler/bittorrent.go:45-66` | 「同时跑几个任务」与「带宽怎么分」是两套互不相干的机制；3 个任务各 4 线程会互相抢，引擎不知情 |
| 调度顺序 | Pending 按 `CreatedAt` FIFO 提升 | `internal/scheduler/scheduler.go:293-352`（排序在 `321-327`） | 小文件不会插队；没有优先级、没有「谁先能完成」 |
| 速度/ETA | 滑动窗口测速**只用于展示**；全仓库无 ETA 计算 | `internal/engine/progress.go:48-82`（grep `ETA` 无结果） | 用户看不到剩余时间，调度也没有任何预测能力 |
| 完整性 | 仅在服务器给了 `Content-Digest`/`Digest`/`Content-MD5` 时做**整文件**校验 | `internal/protocol/protocol.go:231-262`、`internal/scheduler/scheduler.go:798-813` | 无法局部重下；源在下载途中换内容（ETag 变）时，`If-Range` 触发 200 → **整文件重下**（`engine.go:363-369`） |
| 磁盘 | 启动前查一次剩余空间 + 预分配 | `internal/scheduler/scheduler.go:640-672`、`internal/diskstat` | 运行期没有写速/IO 反馈，慢盘只表现为「速度低」，无法与慢源区分 |
| BT | 只有生命周期与进度采样；未暴露文件选择、顺序下载、piece 优先级 | `internal/bittorrent/bittorrent.go`、`internal/scheduler/bittorrent.go:427-663` | 不能边下边播、不能只下部分文件；BT 与 HTTP 任务不共享任何带宽预算 |
| BT 细节 | 代理只作用于元数据抓取，**peer 连接不经过任何代理**；无磁盘空间预检；无 LSD（上游 v1.65 本身不提供）；UPnP 关闭 | `internal/bittorrent/bittorrent.go:320-383`、`524-570`、`internal/scheduler/bittorrent.go:427-663` | 需要代理才能连上的 BT 任务在元数据阶段成功、peer 阶段全失败；大种子可能在下载中途才撞上磁盘满 |
| FTP | 每片单独 dial+login（控制连接非并发安全），不实现 `ChunkStreamer` | `internal/protocol/ftp.go:227-234`、`internal/engine/worker.go:71` | 永远走同步路径，交接空窗无法消除 |
| FTP 错误 | FTP 错误不含 HTTP 状态码，`HTTPStatus()` 返回 -1 → `IsTerminal()` 恒为 false；`ClassifyError` 对 FTP 只落到 `unknown`（非可重试）或字符串兜底的 `network` | `internal/protocol/errors_classify.go:83-94`、`internal/protocol/protocol.go:124-151` | **FTP 任务无论什么错都会重试到耗尽 8 次预算**（550 文件不存在也一样），既慢又无法触发熔断；续传也不校验 MDTM（`ftp.go:309-361`） |
| 并发与连接硬编码 | 默认同时 3 个任务（BT 2 个）、每任务 4 线程、每线程最多 16 片；`MaxConnsPerHost=64` 恰好等于 4×16 的最坏情况 | `internal/store/store.go`（`DefaultMaxConcurrent` / `DefaultBTMaxConcurrent`）、`internal/scheduler/scheduler.go:373-385`、`internal/protocol/http.go:31`、`internal/engine/engine.go:94-96` | 配大线程数时连接池不再有约束力；配小则白白留了连接余量。两者没有任何联动 |
| 能力信息闲置 | `DriverCapabilities.ServerInfo` 被赋值但**全仓无任何读取** | `internal/protocol/protocol.go:161` | 唯一能用来区分「nginx / S3 / GitHub CDN」的服务端指纹被丢弃，画像因此连最粗的分类都做不了 |

一句话概括：**引擎能正确地把字节搬完，但不会根据观测调整自己。**

## 2. 目标与非目标

目标：

- G1 **闭环控制**：引擎根据实测吞吐、失败率、限流信号实时调整并发与重试策略，而不是只在出错时减半。
- G2 **源画像**：对每个 host 记住能力与性能，并在新任务/新会话中复用；画像可过期、可被探测复核。
- G3 **故障隔离**：区分「这一片坏了」「这个源在限流」「这个源挂了」，动作分别是重试该片 / 源级冷却 / 换源或失败。
- G4 **多源**：任务支持用户手动填写的镜像列表；分片可在源之间迁移。BT 任务不参与多源，始终单一种子独立下载。
- G5 **带宽是全局资源**：任务数配额与限速统一到一套带宽预算里，按优先级与剩余量分配，支持时段策略。
- G6 **可预测**：给出带区间的 ETA，调度按「谁先能完成」而非「谁先创建」。
- G7 **每一步都可回滚**：每个自适应行为都有独立开关，关闭即完全退回当前行为。

非目标：

- 不重写 engine 的分片/预取/写入语义（`plan.go`、`worker.go`、`CopyRangeBody` 的既有契约保持不变）。
- 不改变断点续传与 `.part` 发布语义（`scheduler.go:553-617`、`835-845`）。
- 不引入新的第三方依赖。
- 不做云端/跨设备画像同步；画像只在本机 SQLite。

## 3. 核心思想：观测 → 画像 → 决策 → 执行

引擎缺的不是执行能力，而是**反馈回路**。设计原则是把决策逻辑放到 engine 之外，
engine 只暴露「读状态 / 改并发 / 换源 / 冷却」这几个执行钩子——这样既不破坏
`engine.mu` 与 `runningJob.dirtyMu` 的既有锁序（`scheduler.go:139-141`），
也能让策略可以被单测、被替换、被关闭。

```
                ┌──────────────────────────────────────────┐
   观测         │  Telemetry（无锁原子量，engine 内埋点）    │
  ─────────►    │  每片：字节数、TTFB、读写耗时、错误 Kind    │
                └───────────────┬──────────────────────────┘
                                │ 每 250ms 汇总（复用现有节拍）
                                ▼
                ┌──────────────────────────────────────────┐
   画像         │  internal/adaptive: SourceProfile          │
  ─────────►    │  per-host：吞吐 EWMA、失败率、429 频次、   │
                │  并发上限估计、Range/h2、最后验证时间        │
                │  内存热表 + SQLite 持久化（带 TTL）         │
                └───────────────┬──────────────────────────┘
                                │ 只读快照
                                ▼
                ┌──────────────────────────────────────────┐
   决策         │  Policy（纯函数，无锁，可单测）              │
                │  · ConcurrencyPolicy（AIMD）              │
                │  · RetryPolicy（预算 + 熔断）              │
                │  · SourceSelector（选源/换源）              │
                │  · BandwidthBroker（全局带宽分配）          │
                └───────────────┬──────────────────────────┘
                                │ 指令（改并发 / 冷却 / 换源）
                                ▼
                ┌──────────────────────────────────────────┐
   执行         │  engine / protocol / scheduler            │
                │  现有 worker 池、预取、限速、落盘全部保留    │
                └───────────────┬──────────────────────────┘
                                │ 实际结果回灌（下一拍）
                                └────────────► 回到「观测」
```

关键工程约束：

- **决策层不持引擎锁**：Policy 只接收值类型快照（`map[host]SourceProfile` + 当前任务指标），
  返回值类型指令，由 engine 在自己的 `Run` 循环里、在既有安全点（`wg.Wait()` 之后的重规划窗口）应用。
- **埋点复用现有节拍**：engine 已有 250ms 进度 ticker（`engine.go:191-209`），遥测汇总挂在同一拍上，不新增 goroutine。
- **零分配优先**：遥测用 `atomic` 计数与 `sync.Pool` 复用，沿用 `ChunkProgress(dst)` 的零分配思路（`plan.go:283-299`）。

## 4. 分项设计

### D1 源画像（SourceProfile）

新增 `internal/adaptive/profile.go`（纯逻辑）+ store 新表 `source_profiles`。

画像字段（每 host 一条）：

| 字段 | 含义 | 更新方式 |
|---|---|---|
| `throughput_ewma` | 有效吞吐（字节/秒），按分片样本 EWMA | 每片完成/失败时更新，α=0.3 |
| `ttfb_ms_ewma` | 响应首字节延迟 | 每次 `OpenChunk` 成功返回时 |
| `fail_rate` | 最近 N 次请求的失败比例 | 滑动计数（30 分钟窗口） |
| `rate_limited_at` / `rate_limit_count` | 最近一次 429/503 时间与次数 | 事件触发 |
| `max_concurrency_seen` | 观测到的「再加线程吞吐不再涨」的并发数 | 由 D2 收敛后回写 |
| `supports_range` / `h2_only` / `accepts_prefetch` | 能力位 | 探测写入，行为变化时复核 |
| `verified_at` | 画像最后被实测确认的时间 | 成功下载后 |
| `penalty_until` | 源级冷却截止时间 | D3 熔断写入 |

规则：

- 画像按 **host（去端口）** 聚合，不按 URL——同一 CDN 的不同文件共享性能特征，但**大小相关性**通过 `size_bucket` 粗分（<10 MiB / 10 MiB–1 GiB / >1 GiB）避免把「小文件很快」误当成「大文件也很快」。
- 读取时按 `verified_at` 衰减：超过 7 天的画像只作为「初始猜测」，并在首次实测后立刻覆盖。
- 画像只影响**初始参数**（初始并发、是否开预取、是否直接单流），不直接决定运行时行为——运行时一律以本任务实测为准。

### D2 自适应并发（AIMD，替换「只减不增」）

现状 `engine.Run` 的并发控制是 `target = maxConc` 起步、出错 `target /= 2`（`engine.go:289-290`、`378-390`）。
改为由 `ConcurrencyPolicy` 给出目标并发，engine 每轮（现有 `for` 循环的每一轮）向它要一次目标值：

```
每轮结束后：
  if 本轮无错误 且 吞吐(本轮) > 吞吐(上一轮) * (1 + ε):   // 加性增
      target = min(target + 1, ceiling)
  else if 吞吐增长停滞（连续 K 轮增幅 < ε）:              // 探到上界
      ceiling = target          // 记住这个上界
      target = max(target - 1, floor)   // 回落一格并进入观察
  else if 本轮出现可重试错误:                              // 乘性减
      target = max(target / 2, floor)
      ceiling = target          // 记住：这里出过问题
```

要点：

- **上界有记忆**（`ceiling`）：避免「加到 16 被打回 8，又自动加回 16」这种锯齿震荡；只有当连续多轮在 ceiling 下吞吐仍有余量（例如链路空闲、其它任务结束）才试探性 +1 并允许突破一次。
- **下限 `floor`**：默认 1，且不低于「当前剩余分片数 / 4」以免尾部塌成串行。
- **信号去噪**：吞吐用整轮聚合值而不是单片，避免单个慢片触发减半；`ε = 5%`，`K = 2` 轮。
- **429 特判**：出现 429/503 且带 `Retry-After` 时，不减并发到 1，而是直接进入源级冷却（D3），冷却结束后以**冷却前并发的一半**重启。
- 与现有回调的关系：`OnChunkCountDecreased`（`engine.go:385-387`）保留语义，新增 `OnConcurrencyChanged(old, new, reason)` 供 UI/日志观察；重规划（`replan`）仍在所有 worker 退出后进行，这条契约不动。
- 落点：`internal/adaptive/concurrency.go`（纯策略）+ `engine.Options.ConcurrencyController` 接口。**不实现该接口时，行为与今天完全一致**。

### D3 智能重试与源级熔断

现状两处重试循环（`worker.go:257-287`、`chunk.go:24-83`）都是「固定预算 + 指数退避 + 抖动」，
且 `Retry-After` 只影响单个分片的等待（`retry.go:42-51`），其它 worker 仍在打同一个正在限流的源。

设计：

1. **动作按错误 Kind 分派**（复用 `protocol.ClassifyError`，`errors_classify.go:29-95`）：

   | Kind | 动作 |
   |---|---|
   | `timeout` / `network` / `connection_interrupted` / `source_stalled` | 分片级退避重试；连续 3 次同一片失败 → 该片换源（若有多源） |
   | `rate_limited` / `server_error` | **源级冷却**：所有 worker 暂停对该 host 的新请求，直到 `penalty_until`；恢复后半并发重启 |
   | `resume_unsupported` / `source_changed` | 该源标记 `supports_range=false`（或版本已变），按 D4 换源；无多源时保持今天的整文件重下语义 |
   | `disk_full` / `permission` / `authentication` / `not_found` / `forbidden` | 终态，立刻失败（与今天一致） |
   | `tls_certificate` / `dns`（非临时） | 终态；`dns`（临时）按可重试处理并触发源级冷却 |

2. **预算动态化**：`budget = clamp(base, min, max)`，其中 `base = 8`（今天），
   放大因子来自任务规模（`totalSize / 1 GiB`，上限 +4）与源历史失败率（失败率高则减少无效重试）。
   目的：大文件长任务不在第 9 次失败时被判死；劣质源不在 8 次重试上浪费 5 分钟。

3. **熔断器**：每个 host 一个三态熔断器（Closed / Open / HalfOpen）。连续 5 次可重试失败或 1 次 429 即 Open，
   冷却时长取 `max(Retry-After, 30s)`，指数增长到 10 分钟；HalfOpen 只放 1 个探测请求。
   熔断状态写回画像（`penalty_until`），新任务看到该 host 处于 Open 时**直接选其它源**或延迟启动。

4. **失败不牵连健康分片**：现状 `q.halt()` 会停止本轮派发（`engine.go:347`）。改为「只把出问题的分片重入队，
   其余分片继续跑」——把「整轮重规划」降级为「每 N 次失败或并发需要变化时才重规划」。

5. **补齐 FTP 的错误语义**（这是 P2 的前置）：给 FTP 驱动引入与 HTTP 对齐的错误分类——
   550/553（文件不存在/权限）归终态；421/425/450/451（服务不可用/临时文件不可用）归可重试并进入源级冷却；
   控制连接中断归网络可重试。没有这一步，D3 的熔断与预算对 FTP 任务完全无效（今天它们一律重试到耗尽预算）。
   同时给 FTP 续传补上 MDTM 一致性校验（`ftp.go:309-361` 目前只信 REST 偏移）。

### D4 多源与故障转移

数据模型：`AddTaskInput` 增加 `Mirrors []string`（**由用户手动填写**，不做自动发现，见 §9 决策 2）；
`store.Task` 增加 `mirrors`（JSON 数组）与 `source_bindings`（分片 → 源索引，运行时重建即可，不必落盘）。

执行模型（保持 engine 现有的「一片一请求」结构，只给分片加一个来源标签）：

```
chunk{idx, start, end, progress, src int}   // src 是 driver 池里的下标
```

- scheduler 为每个源创建一个 driver 实例（复用现有 `protocol.New`，`factory.go:51`），组成 driver 池。
- **选源**：首次分配按画像的 `throughput_ewma / (1 + fail_rate)` 加权随机（避免所有分片挤到同一源）；
  失败时按 D3 换源；同一分片的中途换源需要源之间字节等价——用 ETag/Last-Modified/Digest 一致性做前置校验，
  不一致则不允许拼接（与今天 `responseValidatorsMatch` 的保守取向一致，`http.go:286-298`）。
- **源间对齐**：`DriverCapabilities.TotalSize` 不一致的源直接剔除；`Digest` 不同则永久剔除并告警。
- **镜像输入约束**：镜像与主 URL 必须同协议类型（http/https/webdav/ftp 各自成组），格式与一致性校验前置到
  「添加任务」界面；`mirrors` 为空时整条链路退化为今天的单源行为。
- **不做镜像自动发现**：同 host 多 CDN、release 镜像探测一律不做——省掉一套启发式，也避免把不确定的 URL 塞进拼接路径。
- **不做 HTTP ↔ BT 互补**：BT 任务与 HTTP/FTP/WebDAV 任务始终各自独立，不存在「一个任务同时挂 HTTP 源与 BT 源」的形态。
  BT 源不参与多源拼接，也不进入 `mirrors`。

风险与护栏：多源最大的坑是「两个源内容不同却拼在一起」。护栏是**只用强校验器（强 ETag / Digest / 长度）
一致的源做拼接**，弱 ETag 或无校验器的源只允许作为「整片独占源」（一片之内不换源）。

### D5 全局带宽调度（BandwidthBroker）

现状：`maxConcurrent` 是任务数配额（`scheduler.go:53-56`），非 BT 任务共用一个 `rate.Limiter`（`scheduler.go:227-246`），
BT 有自己的上传/下载限速（`scheduler/bittorrent.go:45-66`）。三者互不知情。

设计：引入 `internal/adaptive/bandwidth.go`，把「谁该跑、跑多快」统一成一个预算器。
**BT 纳入统一预算**（§9 决策 4），**不计入系统其它进程的网络占用**（§9 决策 3）。

- 输入：全局目标带宽（**用户显式限速优先**；未设时用自身探测到的并发上界之和，不读任何系统级网络统计）、
  任务优先级、任务剩余字节、各源当前吞吐。
- 输出：每个 HTTP 任务的并发上限 + 令牌速率（替代今天所有任务共享一个桶），以及 BT 整体的下载/上传速率。
- 分配模型是**两级**的，因为 anacrolix 的限速器是客户端级、所有种子共享同一个 `rate.Limiter`
  （`bittorrent.go:369-372`）：

  ```
  全局预算
    ├─ HTTP/FTP/WebDAV：按任务逐个分配（加权公平 + SRTF 偏置）
    ├─ BT 下载：整体一块（权重低于下载中的 HTTP 任务）
    └─ BT 上传（做种）：整体一块，权重最低
  ```

- **已知限制**：BT 内部**不能按种子分配**——「让某个高优先级 BT 任务单独提速」首期做不到，
  多个 BT 任务平分 BT 那块预算。要按种子分，得给每个种子单独挂限速器，属于后续演进。
- **HTTP 侧分配细节**：默认加权公平（权重 = 优先级），并带 **SRTF 偏置**
  （剩余字节少、预计最快完成的任务多给 10–20%，尽快让用户看到「完成」）。
- **BT 侧落地方式**：`Manager` 新增 `SetLimits(dl, ul)`，内部走已有的 `applyLimitsLocked()`（`bittorrent.go:384-387`），
  原地改速率与突发量；`requiresRestart` 本来就不把限速算进去（`bittorrent.go:389-405`），
  **因此 broker 可以随时调整 BT 速率，不需要重建客户端**。更新节拍复用 `FlushInterval`（2 秒）。
- 同时运行任务数不再由固定 `maxConcurrent` 决定，而是由「带宽是否还有余量」决定——`maxConcurrent` 退化为安全上限。
- **时段策略**：允许配置「夜间不限速 / 白天限速 X」（按本地时间），直接改 broker 的目标带宽。
- 落点：scheduler 不再直接把 `s.downloadLimiter` 传给 engine，改为传 `broker.LimiterFor(taskID)`；
  engine 侧 `throttle`（`chunk.go:89-106`）无需改动。

### D6 优先级与 ETA

- `store.Task` 增加 `priority`（0=普通，1=高，2=紧急）与 `sched_policy`。
- `promotePending`（`scheduler.go:293-352`）的排序从 `CreatedAt` FIFO 改为：
  `priority DESC, estimated_finish ASC, created_at ASC`。`estimated_finish = now + remaining / max(throughput_ewma, ε)`。
- **ETA 模型**：不用瞬时速度（会把交接空窗和慢片算成跳变）。用三层：
  1. 最近 4 个 250ms 窗口的吞吐（现有 `speedMeter`，`progress.go:48-82`）；
  2. 任务级 EWMA（平滑交接空窗）；
  3. 尾部修正：剩余分片数 < 并发数时按 `ceil(remaining_chunks / concurrency)` 估算尾部耗时。
  输出 `ETA` 与置信区间（`[eta_low, eta_high]`，来自吞吐的最近窗口方差）。
- 落点：`engine.Progress` 增加 `ETASeconds` / `ETALow` / `ETAHigh`；`api.Task` / proto / openapi / UI 同步（UI 现在完全没有 ETA）。

### D7 内容感知与完整性

- **源变化时不再无脑整文件重下**：今天 `If-Range` 失败 → `ErrRangeUnavailable` → `runStreaming(0)` 全量重下
  （`engine.go:363-369`）。改进：若新资源的 `TotalSize` 与旧一致且旧文件存在，可做**前缀比对**
  （对已下载前缀重算摘要，与新源的 Range 摘要头比对；无摘要头时抽检若干 64 KiB 窗口），
  一致则保留前缀、只重下后缀；不一致则按今天语义全量重下。
- **分片级校验（可选）**：对声明了 `Content-Digest` 的源，可按固定块（如 8 MiB）对每个分片做摘要校验，
  不匹配只重下该分片而不是整文件。首期仅在「有整文件摘要头」时启用，成本是一次额外的顺序读。
- **BT 能力外露**：`internal/bittorrent` 已有 anacrolix 的文件选择/顺序下载能力但未暴露。
  增加任务级选项：`bt_sequential`（边下边播）与 `bt_files`（选择性下载），
  在 `Handle` 上加 `SetFilePriority` / `SetSequential` 的薄封装，`scheduler/bittorrent.go` 透传。
- **BT 代理与预检**：给 anacrolix 客户端加 `AddDialer` 包装，让 peer 连接与元数据抓取走同一套代理策略
  （`bittorrent.go:320-383`）；`startBittorrent` 补磁盘空间预检，与 HTTP 路径的 `checkAvailableDiskSpace` 对齐。
  注意：**LSD 不用做**——上游 v1.65 没有这个开关，DHT/PEX 已经是磁力链接的主要 peer 来源。

### D8 探测升级（为 D1/D2 提供初始值）

- 探测阶段除了 HEAD + 1 字节 Range，再并发发 2 个互不重叠的短 Range（如各 256 KiB）测一次**真实带宽上界**，
  写入画像的 `throughput_ewma` 与 `ttfb_ms_ewma`。代价约 0.5 MiB 流量与 1 个 RTT，换来一个可信的初始并发。
- **最终 URL 复用**：探测成功后把 `resp.Request.URL`（重定向链终点）记进 driver 与任务，
  后续分片直接请求终点，省掉每片一遍重定向链的 RTT。
  **安全护栏**：只有当终点与原始 URL **同 host**（或凭据本来就未被剥离）时才复用；
  跨 host 时标准库默认会剥离 `Authorization`，若我们改直连终点就等于把凭据发给了本不该收到的服务器——
  这种情况下必须保留原始 URL 让重定向照常发生，并把该源标记为「有跨域重定向」。
- **能力复核**：运行中若连续 N 次 Range 请求返回 200（或反之），重新探测并更新 `supports_range`，
  而不是永久停留在首次结论（今天 `isStreaming` 在 `Run` 开头一次判定，`engine.go:216`）。
- **服务端指纹入库**：把 `DriverCapabilities.ServerInfo`（今天被赋值却无人读取，`protocol.go:161`）
  写进画像，用于区分 nginx / 对象存储 / 代码托管 CDN，为「这类服务器常见的并发上限」提供先验。

## 5. 数据模型与配置变更汇总

**store（SQLite，幂等列迁移，沿用现有 `clampInt` 风格）**

- 新表 `source_profiles(host TEXT, size_bucket INT, …, verified_at, penalty_until, PRIMARY KEY(host,size_bucket))`
- `tasks` 新列：`mirrors TEXT(JSON)`、`priority INT DEFAULT 0`、`bt_sequential INT`、`bt_files TEXT(JSON)`、`final_url TEXT`
- 画像写入与任务进度刷盘一样走批量事务，避免每片一次写库（参考 `flushAll` 的合并提交，`scheduler.go:1727-1739`）。

**settings / api / proto / openapi / UI（沿用阶段 3 已打通的链路）**

- 自适应总开关 `adaptive_enabled`（**默认开启**，见 §9 决策 1）
- `adaptive_concurrency`、`adaptive_retry`、`multi_source`、`bandwidth_broker`（均默认开启；`multi_source` 在 `mirrors` 为空时无行为变化）
- 并发下限/上限（默认 1 / 32）、熔断阈值、时段限速表、BT 下载/上传在预算中的权重
- 任务级：`priority`、`mirrors`（用户手动填写，见 §9 决策 2）
- 设置页另需：「重置学习到的源画像」按钮（清空画像与熔断状态）

**engine / protocol**

- `engine.Options` 新增可选接口：`ConcurrencyController`、`SourceSelector`、`Telemetry`（均为 nil 时行为不变）
- `protocol.DriverCapabilities` 新增可选字段：`TTFB`、`ProbeThroughput`（仅探测阶段填充）

## 6. 分阶段路线（每阶段独立可交付、可回滚）

| 阶段 | 内容 | 收益 | 风险 | 回滚方式 |
|---|---|---|---|---|
| **P0 观测** | engine 埋点（TTFB/每片吞吐/错误 Kind 计数）+ pprof 面板 + 日志里的并发决策记录 | 无行为变化，但让后续每一步都能被验证 | 极低 | 删埋点 |
| **P1 源画像 + AIMD 并发** | D1 + D2 + D8（探测测速、最终 URL 复用、服务端指纹） | 直接改善吞吐与稳定性；解决「并发只减不增」与「每片重走重定向链」 | 中（震荡） | `adaptive_concurrency=false` |
| **P2 智能重试与熔断** | D3（含前置：补齐 FTP 错误分类） | 降低失败率、减少对限流源的无谓轰击；FTP 不再无脑重试 8 次 | 中 | `adaptive_retry=false` |
| **P3 带宽调度 + 优先级/ETA** | D5（BT 纳入、两级预算）+ D6 | 多任务场景下整体完成时间下降；用户可预期 | 中高（配额语义变化） | `bandwidth_broker=false` + 排序回退 FIFO |
| **P4 多源与故障转移** | D4（镜像由用户手动填写） | 显著提升「下载成功率」，弱网/单源场景收益最大 | 高（内容一致性） | `multi_source=false` |
| **P5 内容感知** | D7（BT 选择性/顺序、BT 代理与预检、分片级校验、前缀保留） | 源变化时不必整文件重下；支持边下边播 | 中高（摘要/比对逻辑正确性） | 保留今天的全量重下 |

依赖关系：P0 是所有阶段的前置（没有观测就无法验收）；P1 依赖 P0；P2 可与 P1 并行；
P3 依赖 P1 的画像与 P2 的熔断信号；P4 依赖 P2 的熔断与 P3 的预算；P5 独立，可随时插入。

## 7. 风险与护栏

| 风险 | 护栏 |
|---|---|
| 自适应并发震荡（加减来回跳） | 上界记忆 `ceiling` + 最小观测窗口 + 滞回阈值（ε=5%、K=2 轮） |
| 决策层与 engine 锁纠缠导致死锁 | Policy 只收值类型快照、只返回值类型指令；应用点固定在「所有 worker 退出后」的既有安全窗口 |
| 画像误导（新任务沿用过时结论） | TTL（7 天）+ 首次实测即覆盖 + 画像只定初始值不定运行时行为 |
| 多源拼出错误文件 | 只允许强校验器（强 ETag / Digest / 长度）一致的源拼接；弱校验源一片之内不换源 |
| 复用最终 URL 导致凭据外泄 | 仅在同 host（或凭据本就未被剥离）时复用终点；跨 host 保留原始 URL 走标准重定向 |
| 带宽调度改变了「同时跑几个任务」的用户预期 | `maxConcurrent` 保留为安全上限；broker 只在其内部调整速率与并发 |
| 重试预算放大导致「假死」任务 | 预算上限封顶（base+4），且熔断器会把持续失败的源直接 Open |
| 每片埋点带来内存/GC 压力 | 全部用原子计数与池化缓冲；遥测汇总挂在现有 250ms ticker 上，不新增 goroutine |
| **默认开启后影响所有用户**（决策 1） | 设置页保留总开关 + 各阶段开关；每阶段必须先跑过 §8 门槛才允许改默认值；决策日志结构化可查；提供「重置源画像」按钮 |
| **系统其它进程占满带宽时被误判为链路到顶**（决策 3） | AIMD 只在吞吐上涨时 +1 且 `ceiling` 有记忆，不会无限加线程；其它进程释放带宽后 K 轮观察会试探性突破一次 `ceiling` |
| **BT 预算无法按种子分配**（决策 4） | 明确写入已知限制：BT 整体一块预算，多个 BT 任务平分；需要按种子提速时走后续演进的 per-torrent 限速器 |
| **用户手填镜像填错**（决策 2） | 校验前置到添加界面（格式、协议类型、大小/摘要一致性）；不一致的镜像在添加时提示，而不是下载中途剔除 |

## 8. 验收指标

用 P0 的埋点与 pprof 在真实下载上对比（同一批 URL、同一网络）：

- **吞吐**：中位完成时间下降 ≥ 15%（P1 后）；多任务场景整体完成时间下降（P3 后）。
- **稳定性**：任务失败率下降；429/超时后的无效重试次数下降 ≥ 50%（P2 后）。
- **并发利用率**：`实际活跃并发 / 目标并发` 的时间加权均值 ≥ 0.9（今天尾部塌陷明显）。
- **速度曲线**：250ms 采样的速度变异系数（CV）下降。
- **成功率**：多源开启后，因单源故障导致的 Failed 下降（P4 后）。
- **全局带宽守恒**：HTTP 任务 + BT 下载 + BT 上传的总速率不超过用户限速（P3 后，决策 4 的核心验收点）。
- **内存**：新增埋点与画像不应让常驻堆上升超过 2%（当前已有 `SetMemoryLimit(256MiB)` + `GOGC=50` 作为硬背景）。

**默认开启的门槛**（决策 1）：任一阶段在 §8 指标上未达标，就只合入代码、保持默认关闭，
达标后再改默认值。回退路径在每个阶段都必须实测可用（设置页一键关掉后，行为与今天逐字节一致）。

## 9. 已确认的决策（2026-12-15）

| # | 问题 | 决策 | 对设计的影响 |
|---|---|---|---|
| 1 | 默认是否开启自适应 | **默认开启** | 各阶段开关默认值改为「开」；必须同时提供设置页总开关与一键回退（见 §7 新增护栏），且每阶段上线前先在真实下载上跑过 §8 的验收门槛 |
| 2 | 多源如何指定 | **允许用户手动指定镜像**，不做自动发现 | D4 简化为「镜像列表来自用户输入」；不做同 host/CDN 探测、不做镜像自动发现；`mirrors` 为空时行为与今天完全一致 |
| 3 | 带宽预算是否计入系统其它进程 | **不计入** | broker 只管 lgdm 自身流量，不读 `/proc/net/dev` 或任何平台网络统计；「链路容量」只能来自自身探测与用户限速 |
| 4 | BT 是否纳入统一带宽预算 | **纳入** | D5 扩展为两级分配：全局预算 → HTTP 任务逐个分配 + BT 整体一块；受 anacrolix 客户端级限速器约束，BT 内部**不能按种子分配**（见 D5 的已知限制） |
| 5 | 画像是否跨用户隔离 | 不涉及（单用户单库） | 无需处理 |
| 6 | 是否做 HTTP ↔ BT 互补（同一任务同时挂 HTTP 源与 BT 源） | **不做** | D4 删去该设想：BT 任务始终单一种子独立下载，不参与多源拼接、不进入 `mirrors`；多源只覆盖 http/https/webdav/ftp 镜像 |

### 决策 1 带来的额外要求（默认开启）

默认开启意味着自适应逻辑会作用于**所有用户的所有任务**，因此：

- 必须保留设置页的**总开关** `adaptive_enabled` 与各阶段独立开关，用户可以一键回到「固定并发 + 固定预算」的旧行为。
- 每个阶段合入前必须先在真实下载上跑过 §8 的验收指标；未达标的阶段**不允许**默认开启（先合入代码但默认关闭，达标后再改默认值）。
- 决策日志必须可查：每次并发调整、熔断、换源都要落一行结构化日志（含前后值与原因），否则用户遇到「速度变慢」时无法归因。
- 画像与熔断状态必须能被一键清空（设置页提供「重置学习到的源画像」）。

### 决策 2 带来的额外要求（手动镜像）

- 镜像由用户在「添加任务」时填写（多行或逗号分隔），落 `tasks.mirrors`（JSON 数组），经 `appservice` / proto / openapi / UI 全链路透传，与阶段 3 已打通的设置链路同构。
- **不做**镜像自动发现：同 host 多 CDN、GitHub release 镜像这类探测一律不做（既省掉一套启发式，也避免把不确定的 URL 塞进拼接路径）。
- 镜像必须与主 URL **同协议类型**（http/https/webdav/ftp 各自成组）；BT 源不支持与 HTTP 镜像混用，也不进入 `mirrors`。
- 校验前置到 UI 层：镜像格式非法、与主 URL 大小/摘要不一致的，直接在添加时给出提示，而不是等到下载中途才剔除。

### 决策 3 带来的额外要求（不计入系统占用）

- broker 的「可用带宽」只由两部分构成：**用户显式限速**（有则为准）与**自身探测到的并发上界**（无用户限速时）。
- 已知副作用：若系统其它进程占满带宽，broker 观察到的吞吐停滞会被误判为「链路到顶」，于是停止加并发——**不会**无限加线程（因为 AIMD 只在吞吐上涨时 +1，且 `ceiling` 有记忆），代价只是无法利用被释放的带宽。
- 兜底：一旦其它进程释放带宽，AIMD 会在连续 K 轮观察后试探性 +1 并允许突破一次 `ceiling`，所以不会永久锁死。
- 不引入任何系统级网络采样接口，因此**跨平台零成本**（Linux 的 `/proc/net/dev`、Windows 无原生接口这类差异全部绕开）。

### 决策 4 带来的额外要求（BT 纳入）

- anacrolix 的限速器是**客户端级**的（`tc.DownloadRateLimiter` / `tc.UploadRateLimiter`，`bittorrent.go:369-372`），
  所有种子共享同一个 `rate.Limiter`；`Manager.applyLimitsLocked()`（`bittorrent.go:384-387`）可原地改速率，
  且 `requiresRestart` 明确不把限速算进去（`bittorrent.go:389-405`）——**所以 broker 可以随时调整 BT 整体速率，不需要重建客户端**。
- 由此产生一条**已知限制**：broker 只能给 BT **整体**一块预算，不能按种子/按任务分配。
  多个 BT 任务会平分这块；「高优先级 BT 任务单独提速」在首期做不到。
  若将来需要，得给每个种子单独挂限速器（anacrolix 支持 per-torrent 的速率控制封装），属于后续演进。
- 分配模型（两级）：

  ```
  全局预算（用户限速，或自身探测容量）
    ├─ HTTP/FTP/WebDAV：按任务逐个分配（权重 = 优先级，SRTF 偏置）
    ├─ BT 下载：整体一块（权重低于下载中的 HTTP 任务）
    └─ BT 上传（做种）：整体一块，权重最低
  ```

- BT 的两块预算通过 `Manager` 新增的 `SetLimits(dl, ul)` 原地生效，broker 每拍（2 秒，复用 `FlushInterval`）更新一次。
- 做种任务已完成的 BT 上传仍占预算，因此「做种权重」需要单独配置项（默认低于下载）。
