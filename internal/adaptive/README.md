# 自适应策略与带宽预算（adaptive）

`internal/adaptive` 实现下载引擎的三个自适应策略：**AIMD 并发**、**源画像与熔断**、
**全局带宽预算**。策略是纯内存结构，由 `scheduler` 按任务构造。

## 依赖边界

依赖 `internal/engine`（提供 `ConcurrencyController` 与 `RetryDirective` 接口）、
`internal/protocol`（驱动能力探测）和 `internal/store`（源画像持久化）。不依赖
契约层——它是业务侧内部的策略实现。

## AIMD 自适应并发（`concurrency.go`）

与旧引擎「出错才减半、永不上调」的区别：

- 吞吐持续增长时逐级 +1 试探；
- 连续 K 轮吞吐没有显著提升时回退一格并记住 ceiling，避免「加到 16 被打回 8 又
  自动加回 16」的锯齿震荡；
- 出错时减半并记住「这里出过问题」；
- 只有吞吐重新出现显著增长时才再次尝试突破 ceiling。

```go
type AIMDConfig struct {
    Min, Max, Initial, Ceiling int
    Epsilon                   float64
    K                         int
}
func NewAIMD(cfg AIMDConfig) *AIMD
```

`AIMD` 实现 `engine.ConcurrencyController`，`ObserveRound` 是决策核心：按错误回退、
吞吐增长、停滞回退三种情形分别决策。

## 源画像与熔断（`profile.go` / `retry.go`）

`Registry` 按 `(host, size bucket)` 学习每个源的画像：分片吞吐、首字节时延、错误
率与已学到的并发上界。画像持久化在 `store.SourceProfile` 里，重启后仍在。

| 符号 | 作用 |
| --- | --- |
| `KeyFor(rawURL, total)` / `SizeBucketOf(total)` | 画像键：同主机不同大小分档 |
| `Lookup` / `Snapshot` / `Reset` | 查询与重置 |
| `ObserveProbe` / `ObserveChunk` | 观测探测与分片结果，更新画像 |
| `RecordConcurrency` | 记录学到的并发上界（ceiling） |
| `SetPenalty` / `DrainDirty` / `Requeue` | 惩罚标记与脏数据回写 |

熔断按 host 进行：`RetryPolicy` 在出错时决定是否继续重试、重试预算还剩多少，
并通过 `RetryEvent` 回调把决策暴露给上层。

```go
func RetryBudget(totalSize int64, failRate float64) int
func RetryBudgetWithBase(totalSize int64, failRate float64, base int) int
```

重试预算与文件大小、失败率相关：文件越大越值得重试，失败率越高越应该早停。

`SourceSelector`（`selector.go`）在多镜像源之间选源，依据画像与惩罚状态。

## 全局带宽预算（`bandwidth.go`）

分配模型按「下行」「上行」两个**彼此独立**的方向分别预算：

```text
全局下行预算（DownloadLimitKiB）
  ├─ HTTP/FTP/WebDAV：按任务逐个分配（权重 = 优先级，带 SRTF 偏置）
  └─ BT 下载：整体一块（权重低于普通 HTTP 任务）

全局上行预算（UploadLimitKiB）
  └─ BT 上传（下载中上传已有分片 + 完成后做种）：整体一块
```

两个预算互不影响：下行限速只约束下行流量之和，上行限速只约束上行流量，各自为 0
表示该方向不限速。BT 不再有独立的下载/上传限速设置。

`BandwidthScheduleEntry` / `ParseBandwidthSchedule` 解析时段限速表；时段表命中时
覆盖的是**全局下行限速**，上行限速不受时段表影响。

`Enabled` 控制是否启用自适应加权分配（优先级、SRTF 偏置、自定义 BT 权重、时段表与
并发上限）；关闭后仍按默认权重分配下行预算，上行预算照常生效。

## 已知限制

BT 内部由调度器把 BT 下载/上传预算按活动句柄分摊后，通过每个种子独立的限速器
写入；本预算器只负责 BT 类别的整体额度。

预算只依据用户显式限速与时段策略，不读取任何系统级网络统计。

## 测试

```sh
go test -v ./internal/adaptive/
```

覆盖 AIMD 的三种决策路径、重试预算计算与熔断开合、画像更新与持久化、选源逻辑与
带宽分配。
