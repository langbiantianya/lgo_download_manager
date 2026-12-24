# 调度器

`internal/scheduler` 管理普通 HTTP/FTP/WebDAV 与 BitTorrent 任务的生命周期、状态
事件、并发槽位、优先级/ETA 排序、多源选源与全局带宽预算，以及进度落盘。BT 的协议
细节见 [BitTorrent](../bittorrent/README.md)。

## 异步启动

`scheduler.Start(id)` 立即返回，不会因目标主机不可达而阻塞 UI。HTTP HEAD、FTP
SIZE 等探测在 `startAsync()` 的后台 goroutine 中执行。失败时任务进入 `Failed`，
错误信息持久化并通过事件总线发送给 UI；事件经托盘转发到 UI 子进程，由 UI 侧的
事件泵合并后投递到 UI 主线程应用。

## HTTP 响应自动转为 BT 任务

未以 `.torrent` 结尾的 HTTP/HTTPS/WebDAV URL 如果实际返回种子文件，调度器会在两个
阶段识别并原地把任务转换为 BT 任务：

- 探测阶段：响应体或重定向终点带有 torrent 提示（`Content-Type` 为
  `application/x-bittorrent` 等、文件名或终点 URL 以 `.torrent` 结尾）时，通过
  `FullBodyStreamer.OpenFull` 有界读取响应并严格解析；成功后在单个 SQLite 事务中
  重置 HTTP 字段、切换保存目录并缓存完整 metainfo，任务转为 `Pending` 后按 BT
  并发限制调度。
- 下载完成兜底：普通下载落盘后，对不超过 `bittorrent.MaxTorrentFileSize` 且扩展名
  为 `.torrent` 或首字节为 `d` 的文件尝试解析；成功后在同一互斥保护下原子转换并删除
  刚下载的种子文件。

提示误报或内容无效时只记录日志，任务继续按普通 HTTP 下载，不会丢失已下载内容。

## 并发上限与排序

`MaxConcurrent` 默认 3，限制同时占用 engine slot 的任务数；BT 还受
`BTMaxConcurrent` 默认 2 的限制。超过上限时 `Start` 静默返回 nil，任务保持
`Pending` 并显示为「等待中」，不占 slot、不增加 WaitGroup。`Add` 会在 `Protocol`
为空时按 URL 形态自动推断（本地 `.torrent` 路径、`file://` 种子、磁力与 `.torrent`
HTTP 链接都会标记为 `BT`）；BT 配额与目录语义用 `IsBittorrentTask` 判定，兼容历史
空协议行与自动推断出的任务。

`releaseSlot` 和 `startAsync` 的清理 defer 会触发 `promotePending`，按 SQL `LIMIT`
读取足够填满空闲槽位的候选。被 BT 专用上限跳过的任务不会阻塞后面的 HTTP/FTP
任务。

待启动任务的排序：

- 自适应带宽预算关闭时按 `created_at ASC` 的 FIFO；
- 开启时按优先级降序（0 普通 / 1 高 / 2 紧急）、预计完成时间升序（依据源画像的
  吞吐 EWMA）、再按 `created_at ASC`。没有可用画像的任务排在同优先级末尾。

调大设置中的上限会立即触发 promote；调小只影响后续新增任务，不强制暂停运行中的
任务。`abortPrepare` 必须先持久化 `Paused` 再释放 slot，否则 promote 可能再次启动
刚被取消的任务。

## 定时计划、分组与单任务限速

- 任务可持久化一次性的 `scheduled_start_at` / `scheduled_stop_at`：调度器每个刷盘
  节拍检查到期计划，到点自动开始 `Pending` / `Paused` 任务，或暂停下载中任务、
  停止做种、将等待中任务置为 `Paused`。未到期的定时任务不会被 `promotePending`
  提前启动，启动自动恢复也会跳过未来计划任务。
- 任务可选分组字段 `group` 只做归一化与持久化，供 UI 分组筛选、搜索与导入导出使用，
  不影响调度顺序。
- 单任务下载/上传限速保存在任务 row 中（KiB/s，0 表示不限速）。HTTP/FTP/WebDAV
  任务在预算分配结果上再叠加 `min(全局分配, 单任务限速)`；BT 改为每个句柄独立
  限速器，`rebalanceBandwidth` 先把 BT 整体预算按活跃任务均分，再按各自单任务上限
  截断并迭代回收余量，最后通过 `Handle.SetLimits` 原地写入。BT 下载中的上传与活动
  做种都参与上行预算分摊；做种集合或任务启停变化会立即触发重算。

## 冷启动回收与优雅退出

引擎进程启动后、`scheduler.Run` 前调用 `ReclaimDownloadingTasks()`，把所有
`Downloading` 任务改为 `Paused`，保留已下载字节和分片进度，并发送 `paused` 事件。
这覆盖进程被 SIGKILL、断电或 OOM kill 后留下「下载中但没有 engine」的情况。

随后在配置就绪后调用 `ResumeCompletedSeeds()`：扫描 `Seeding` 的 BT 任务以及旧版本
遗留为 `Completed` 的 BT 任务，按完成时间恢复做种上传；遗留任务成功恢复后改写为
`Seeding`。持久化的 `bt_uploaded` 作为分享率基数。下载完成时分享率未达标的任务保持
`Seeding` 状态，只有分享率达到设置值、关闭做种或做种失败/数据缺失时才由
`CompleteSeeding` 转为 `Completed`；引擎退出关闭 BT 客户端不会改写状态，下次启动
继续恢复。自动恢复的做种受 `BTSeedRatio` 与 `BTMaxSeeding` 约束，超出自动做种名额
的进入等待队列。

已完成的 BT 任务支持手动「恢复做种」（`ResumeSeeding`）与「停止做种」
（`StopSeeding`）。手动恢复会把 `bt_force_seeding` 置为 true，忽略分享率是否达标、
是否已关闭做种以及之后的设置变化，持续上传直到用户手动停止；重启后仍按强制做种
恢复，force 种子不占 `BTMaxSeeding` 的自动做种名额，但仍受 `BTMaxUploading` 的
同时上传名额约束。手动停止会停止上传、清除强制标记并把任务
转为 `Completed`，同时写入 `bt_seed_stopped`，避免下次启动被遗留任务扫描自动拉起。
重新开始下载或重置任务会清空这两个标记。

托盘退出或空闲回收会关闭引擎子进程的 stdin 管道；引擎检测到 EOF 后按以下顺序退出：

1. 停止周期文件存在性校验；
2. `PauseAll(5s ctx)`：取消所有带 cancel 的 job，等待各 job 将 `Paused` 落盘，
   5 秒超时后以 `os.Exit(1)` 兜底；
3. `CloseBittorrent()` 关闭共享 BT 客户端，停止 peer 与做种并保留磁盘数据；
4. 取消根 context，使 `scheduler.Run` 与 RPC 服务退出。

`PauseAll` 必须在取消根 context 前执行：`Run` 在 ctx.Done 上会做最后一次
`flushAll`，若先取消可能把 job 重新写回 `Downloading`。仍在预分配阶段、尚未拥有
cancel 的任务由下次冷启动回收兜底。

UI 子进程关闭不影响调度器。托盘只在没有 UI 会话、没有在途引擎调用，且引擎中没有
`Pending` / `Downloading` / `Seeding` 任务并持续超过空闲宽限期后，才会释放引擎。

## 做种上传名额轮换（设计）

> 状态：**已实现**（见本节末「实现位置」）。

### 背景

`BTMaxSeeding`（同时做种任务数，默认 2）已经实现了「限制同时上传的做种任务数」：
登记做种句柄时若活动集合 `btSeedOrder` 已满，就 `DisallowUpload()` 并进
`btSeedQueue`（种子与连接都保留，只是不传数据）；`promoteSeedQueue` 在有名额时按
**FIFO** 接替。10 个任务同时做种时，任意时刻只有 `BTMaxSeeding` 个在上传。

现存三个问题：

1. **无轮换**：一个种子拿到名额后一直上传到分享率或时长达标才让出。
2. **排队种子会饿死**：队列里的种子 `DisallowUpload` 后不再累积上传量，永远达不到
   分享率；只要活动集合里有 `force` 种子或不达标的种子，冷门种子可能永久排队。
3. **排队种子没有监控**：`startSeedMonitor` 只对活动种子启动，排队种子的上传量不
   落库、做种时长上限也不检查（只在晋升时补判一次）。

### 两个限制的边界（force 种子）

手动恢复做种（`force`）的任务**不计入 `BTMaxSeeding`**，只受 `BTMaxUploading`
约束：

| 限制 | 统计对象 | 作用 |
| --- | --- | --- |
| `BTMaxSeeding` | **仅自动做种**（非 force） | 自动做种可占用的上传名额上限 |
| `BTMaxUploading` | **全部做种**（自动 + force） | 真正占用上传带宽的总名额，由加权轮换分配 |

理由：用户手动恢复做种是明确意图，不应被自动做种的配额挤掉；但它确实要占上传
带宽，所以仍参与 `BTMaxUploading` 的名额竞争（按 `forceBonus` 加权）。

实现上由 `seedCaps()` 给出两级上限，`countAutoSeedsLocked()` 只统计非 force 种子，
`canUploadLocked()` 在登记、晋升与轮换时统一判定：force 种子跳过自动做种名额检查，
但仍受总上传名额约束。`rebalanceSeeds()` 收紧上限时先按总名额从尾部降级，再按自动
名额降级超额的自动种子，不会把 force 种子换下。

### 新增设置

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `BTMaxUploading` | 2 | 同时**上传**的做种任务数上限，统计自动 + force |
| `BTSeedRotateMin` | 10 | 轮换间隔（分钟）；0 = 关闭轮换，退回现有 FIFO |
| `BTSeedMinDwellMin` | 3 | 最短驻留时间：刚被选中的种子在此时间内不会被换下 |

`BTMaxSeeding` 保留原语义但**只统计自动做种**，`BTMaxUploading` 是真正占上传带宽
的总名额数。三个新字段都在 `Normalize` 里夹取范围（`BTSeedRotateMin` /
`BTSeedMinDwellMin` 保留 0 的含义），UI 用 `bindIntSetting(sig, lo, hi, set, persist)`
接入，Web 端在 `internal/webassets/dist/js/settings.js` 的字段表里加行。

### 轮换节拍

在 `Scheduler.Run` 里新增一个独立 ticker（与现有 `flushAll` /
`ProcessScheduledTasks` / `publishTrafficSpeed` 并列，不要塞进 2s 的刷盘节拍）。
每拍：

1. 按 `BTMaxUploading` / `BTMaxSeeding` 两级名额筛选；没有竞争时抽样结果与当前
   集合一致，不会触发切换。
2. 对**全部**种子（活动 + 排队，自动 + force）计算权重，用**加权无放回抽样**重新
   选出上传名额。实际实现用 Efraimidis–Spirakis：对每个候选取 `key = u^(1/w)`
   （`u` 为 `(0,1]` 均匀随机数），按 key 从大到小取，直到名额用满（自动做种
   另受 `BTMaxSeeding` 约束）。
3. 最短驻留保护：本次仍在活动集合、且距上次入选不足 `BTSeedMinDwellMin` 的种子
   视为**锁定**，先从候选池剔除再抽样；锁定数已占满名额时本拍不轮换。
4. 对比新旧集合：新入选的 `AllowUpload()`，落选的 `DisallowUpload()`，重写
   `btSeedOrder`（入选）与 `btSeedQueue`（落选）。不改 `btSeeds`——句柄不动，
   只是上传许可变化。
5. 集合变化时调用 `notifySeedingChanged()` 触发上传预算重算（`rebalanceBandwidth`
   只把预算分给 `btSeedOrder` 里的任务）；顺序变化不触发通知。

首次检查只记录 `btSeedRotatedAt` 起点，满一个完整间隔后才真正轮换，避免启动后
立刻重排。已关闭的句柄不参与候选与锁定，晋升（`promoteSeedQueue`）时会从等待队列
摘除，不会被重新提升占名额。权重计算在锁外进行：持锁只做内存快照与集合变更，
`Torrent.Stats()` 的读取不放在 `seedsMu` 内。

force 种子在轮换中与自动种子平等竞争 `BTMaxUploading` 名额（靠 `forceBonus`
加权），但**不占** `BTMaxSeeding` 的自动做种名额。

### 权重公式

```text
w = coldFactor × ratioFactor × agingFactor × demandFactor × forceBonus
```

| 因子 | 依据 | 方向 |
| --- | --- | --- |
| `coldFactor` | swarm 中**其它**做种者数（`ConnectedSeeders`） | 越少越高——我们是稀缺源时优先上传 |
| `ratioFactor` | 累计上传 / `total`（用 `seedUploadedBytes`，含会话基数） | 越低越高——还没回本的优先 |
| `agingFactor` | 连续轮空次数（`seedEntry` 新增字段，带上限） | 越多越高——保证任何种子最终都能排到 |
| `demandFactor` | 已知/已连接下载者数 | 越少越低，但**设下限不到 0**——避免冷门种子被彻底饿死 |
| `forceBonus` | `seedEntry.force` | 手动恢复做种的种子权重额外加成 |

各项都要夹到 `[min, max]`，避免单一因子把权重压到 0 或拉到极端值。

### 监控 goroutine 的调整

`startSeedMonitor` 改为**每个句柄登记时启动一次**（含排队种子），随句柄 `Done()`
退出；`promoteSeedQueue` 不再重复启动，同一句柄重复登记时复用已有监控。`monitorSeedRatio` 内部对排队种子同样：读
配置、落库上传量、检查分享率与时长上限——排队种子不累积上传量，但仍按时长上限
收尾。`startSeedMonitor` 保持为可替换的包级变量，测试继续用它避免启动真实轮询。

### 指标采集

`Handle.SwarmStats()` 是轻量 accessor，只读 `h.t.Stats()` 的 `ActivePeers` /
`TotalPeers` / `ConnectedSeeders`，不遍历文件表、不生成分片桶与 peer 列表。
`Snapshot()` / `Detail()` 那类重采样不适合每拍对全部种子调用。

### 实现位置

| 层 | 文件 | 符号/改动 |
| --- | --- | --- |
| 持久化 | `internal/store/store.go` | `Settings` 加 3 个字段、`addColumnIfMissing` 迁移列、SELECT/INSERT、`DefaultBTMaxUploading` / `DefaultBTSeedRotateMin` / `DefaultBTSeedMinDwellMin`、`Effective*` |
| 契约 | `internal/api/types.go` | `api.Settings` 加 `bt_max_uploading` / `bt_seed_rotate_min` / `bt_seed_min_dwell_min` |
| 归一 | `internal/settings/settings.go` | 默认值 + `Normalize` 夹取 |
| gRPC | `proto/lgdm/v1/lgdm.proto` | 字段编号 62/63/64，`scripts/gen_proto.sh` 重生成 |
| 转换 | `internal/rpc/grpcx/convert.go` | 双向转换 |
| OpenAPI | `internal/rpc/httpx/openapi.yaml` | 加属性（一致性测试会校验） |
| 调度 | `internal/scheduler/bittorrent.go` | `seedCaps`、`countAutoSeedsLocked`、`canUploadLocked`、`seedRotationInterval`、`seedMinDwell`、`maybeRotateSeeds`、`rotateSeedsAt`、`lockSeedSlotsLocked`、`seedWeight` / `seedWeightFrom`、`buildSeedQueue`；`seedEntry` 加 `lastSelected` / `skips`；监控改为登记时启动 |
| 调度 | `internal/scheduler/scheduler.go` | `Run` 加 `seedRotateCheckEvery` 节拍；`Scheduler` 加 `btSeedRotatedAt`；`seedEntry` 加 `lastSelected` / `skips` |
| BT | `internal/bittorrent/bittorrent.go` | `SwarmStats` 类型与 `Handle.SwarmStats()`；`Config` 加 `MaxUploading` / `SeedRotateMin` / `SeedMinDwellMin` |
| 桌面 UI | `internal/ui/settings_dialog.go`、`settings_effective.go` | BitTorrent 页签加输入框与 `effectiveBT*` 有效值函数 |
| 语言包 | `locales/*.json` × 6 | `settingsLabelBtMaxUploading` / `settingsLabelBtSeedRotate` / `settingsLabelBtSeedMinDwell` 及 Placeholder，六语言 key 集合一致 |
| Web | `internal/webassets/dist/js/settings.js` | 字段表加 3 行（`tab: 'bittorrent', group: 'seed'`） |

### 测试

`internal/scheduler/bt_seed_rotation_test.go` 覆盖：force 不占 `BTMaxSeeding`、
收紧上限时的降级、低分享率/轮空/force 的权重方向、最短驻留保护、轮换关闭、
首次轮换要等满间隔、排队种子的监控启动、同一句柄重复登记不重复启动监控、
`seedWeightFrom` 各因子方向。测试通过包级变量
`seedRandFloat` / `seedClock` 注入随机源与时钟，不依赖真实时间与随机数。

## 自适应与预算

- 自适应配置只作用于之后启动的任务；带宽限速变化会立即重算并应用到运行中任务限速器
  与各 BT 句柄。
- 源画像按 host 与文件大小档位持久化到 SQLite，调度器周期批量刷盘；设置页的
  「重置源画像」同时清空内存与库中的画像/熔断冷却。
- 多源任务在启动时并发探测用户手填的镜像，剔除失败、不支持 Range、总大小不一致
  或摘要冲突的源；BT 任务不支持镜像。
- 全局下行限速由所有下行流量（HTTP/FTP/WebDAV + BT 下载）共享；全局上行限速由
  BT 上传（下载中上传已有分片 + 完成后做种）共享，两者彼此独立。
- BT 下载期间的上传量与做种上传量累计持久化到 `bt_uploaded`，任务完成时不会重置，
  并作为做种初始分享率与重启后继续做种的基数。
- 累计上传量跨会话延续：调度器为每个 BT 任务记一份「会话基数」（本次客户端会话开始
  前已持久化的 `bt_uploaded`），累计上传量 = 基数 + 本次会话的上传量。客户端统计只
  算本次会话，直接用它会让恢复做种/重启后的分享率从零重新计算。详情面板的「已上传 /
  分享率」用的就是这个累计口径：没有活动句柄时（分享率达标、停止做种、进程重启）
  从 `bt_uploaded` 重建。落库只增不减，避免读到过期任务快照时把计数写低；`ResetTask`
  清零上传量时会一并清掉记账状态。

## 全局流量读数

`why="speed"` 事件每秒发一次，除了全局上下行速度，还带上**累计流量**：
`TotalDownloaded`（所有任务已下载字节数之和）与 `TotalUploaded`（所有 BT 任务
累计上传字节数之和）。UI 状态栏最左侧的「下载总量 / 上传总量」用的就是这两个值。

累计量来自一次数据库聚合查询（`SELECT SUM(downloaded), SUM(bt_uploaded) FROM
tasks`），比速度慢得多，因此按 3s 的节拍重算并缓存，中间复用上次结果；没有
订阅者时整段都不采样。

## 测试

```sh
go test -v ./internal/scheduler/
```

重点用例包括：

- `TestStartIsAsync`：不可达端口下 `Start` 在 500ms 内返回，任务最终失败；
- `TestMaxConcurrent_*`：静默排队、槽位释放后 FIFO 拉起、调大上限立即 promote；
- `adaptive_test.go` / `multisource_test.go` / `bandwidth_test.go`：AIMD、源画像、
  多源筛选、优先级/ETA 排序与带宽守恒；
- `bittorrent_test.go`：设置映射、tracker 拆分、任务目录推导、BT 分片进度持久化；
- `torrent_http_test.go`：HTTP 响应在探测期与下载完成后转换为 BT 任务、无效种子回退；
- `bt_resume_seed_test.go`：下载完成未达标进入 `Seeding` 并在关闭做种后转为
  `Completed`、引擎重启后恢复做种、上传给 leecher、累计上传量落盘、跳过分享率
  达标/数据缺失与选择性文件校验，以及手动恢复做种忽略分享率与做种开关、重启后
  保持强制做种、手动停止后不再被重启自动拉起。
- `bt_upload_persist_test.go`：累计上传量只增不减、会话基数记账、已完成任务的详情
  暴露持久化的已上传量、恢复做种后继续在原基数上统计（端到端含真实上传与再次恢复）。
- `schedule_test.go` / `group_test.go` / `task_limit_test.go`：定时开始与暂停、
  分组持久化，以及全局限速叠加单任务限速与 BT 预算分摊。

测试使用 `blockingServer` 稳定停留在 prepare 阶段，以精确验证上限和 promote 时机。
