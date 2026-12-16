# 智能下载引擎 P0–P5 改动复核报告

> 复核对象：提交 `7467bf7`（P0–P5），复核后修复的改动留在工作区。
> 复核方式：分四路只读审查（自适应/持久化、引擎/协议、调度器/BT、契约/UI）+ 逐项人工核实 + 修复与回归测试。
> 结果：确认并修复 22 项缺陷；`go build ./...`、`go vet ./...`、`go test ./...`、关键包 `-race`、`mygo i18n check` 全部通过。

## 一、已修复问题

### 高：会导致挂死、错文件或数据回归

| # | 位置 | 问题 | 修复 |
|---|---|---|---|
| 1 | `internal/adaptive/retry.go`、`internal/engine/retry.go`、`chunk.go` | 半开探测名额 `halfOpenInFlight` 在取消/终态错误/回退/预算耗尽时未归还，host 永久停在 HalfOpen，所有 worker 每 50ms 空转 | 新增 `RetryPolicy.Release()` 与引擎释放调用；`acquireRetry` 增加 30s 探测租约兜底 |
| 2 | `internal/adaptive/retry.go` | 熔断 Open 期间才返回的旧成功会提前关闭熔断并清空退避档位 | `recordRetrySuccess` 仅接受 Closed 或持有半开探测名额的 HalfOpen |
| 3 | `internal/protocol/errors_classify.go`、`internal/ui/task_row.go` | `ErrChunkDigestMismatch` 被归为 `unknown/不可重试`，自适应重试路径直接 Abort 导致任务失败 | 新增 Kind `chunk_checksum_mismatch`（`Retryable=true`），UI 复用校验失败文案；整文件摘要仍为终态 |
| 4 | `internal/adaptive/bandwidth.go` | BT 显式上限压低份额后，余量按份额顺序逐字节补齐，可能存在数百万/数十亿次空转且破坏权重公平；leftover 分支为死代码 | 改为迭代式 water-filling：触顶份额固定后剩余预算按权重重分配，整数余数按份额补齐 |
| 5 | `internal/scheduler/bandwidth.go`、`scheduler.go` | 预算器关闭时每个非 BT 任务各自拿全局限速，N 个任务总限速放大 N 倍；新任务/释放槽位后配额最多延迟 2 秒 | 关闭预算器时新任务共享 `downloadLimiter`，历史独立 limiter 按组均分总额；启动、释放槽位、BT 结束后立即重算；BT 限速始终应用（停止后恢复显式限速，未做种时上传按显式限速兜底） |
| 6 | `internal/scheduler/bandwidth.go` | 重算分配时在 `dirtyMu` 外读 `rj.task`，与启动准备并发存在数据竞争；`rj.task` 指针改为在 `s.mu` 内快照 |
| 7 | `internal/engine/sources.go` | `ErrSourceChanged` 换源时若两端初始标记 SpliceSafe 仍保留半片旧字节，可能混入旧版本内容 | 源变化强制整片回退 |
| 8 | `internal/engine/prefix.go` | 保留前缀后未重置分片源状态，可能继续使用源变化前绑定的旧镜像/失效源 | 所有分片源复位主源并清空 `deadSrcs/srcFails` |
| 9 | `internal/engine/sources.go`、`worker.go` | 分片摘要校验失败会整片回退到 chunk 起点，连已验证前缀/续传字节一起重下并扣减计数 | 新增 `resetChunkAttemptProgress`，只回退本次尝试写入的区间 |
| 10 | `internal/scheduler/scheduler.go`、`internal/engine/engine.go`、`controlled.go` | 暂停/取消恰好发生在前缀校验时，`VerifyReusablePrefix` 返回 0 被当作不一致，随后清空进度并截断旧文件 | 校验后检查 `prepareCancelled`/`ctx.Err()`，取消则中止准备或返回，不进入全量重下；前缀保留分支补 `caps.SupportRange` 条件 |
| 11 | `internal/protocol/http.go` | `adoptFinalURL` 只比 Hostname/Scheme，忽略端口，可把 Authorization/Cookie 直接发往同主机不同端口服务 | 改为严格的同源比较（scheme + host + 有效端口） |
| 12 | `internal/bittorrent/dialer.go` | HTTP CONNECT 在 ctx 无 deadline 时无默认超时，且取消不能中断握手，可能永久阻塞 | 始终设置 min(ctx deadline, 15s)，用 `context.AfterFunc` 在取消时关闭连接，成功后清理 |
| 13 | `internal/bittorrent/options.go` | 选择性/顺序下载用 `PieceBytesMissing==0` 判断完成，字节写满但未校验/校验失败也会被当成完成 | 改为 `PieceState` 的 `Ok && Complete`，零分片选区视为完成 |
| 14 | `internal/ui/add_task_dialog.go` | `priority` 在后台 submit 协程里直接读 `ui.Signal`，违反主线程约束，可能与重绘竞争 | 在主线程提前快照 `priority` 后传入后台协程 |
| 15 | `internal/settings/settings.go`、`internal/appservice/service.go` | `settings.Save` 按值归一，归一结果不回传，Service 权威快照与数据库不一致 | 导出 `settings.Normalize`，appservice 先用归一结果再保存/更新快照 |
| 16 | `internal/adaptive/selector.go` | 选源未排除惩罚冷却/熔断 Open 的源，冷却期源仍会被分到新分片 | 选源跳过 `Penalized` 或 `BreakerOpen` 的源，全部冷却返回 -1 |
| 17 | `internal/scheduler/adaptive.go`、`scheduler.go` | 画像批量落盘与「重置源画像」无互斥，旧快照可能在清库后写回复活 | 调度器新增 `profilesMu` 串行化 `flushProfiles` 与 `ResetSourceProfiles` |

### 中低：一致性、边界与防御

| # | 位置 | 问题 | 修复 |
|---|---|---|---|
| 18 | `internal/adaptive/concurrency.go` | 停滞回退把 `ceiling` 记为 `target-1`，与设计 D2「ceiling = target」不符 | 按设计记忆 ceiling，并同步更新用例 |
| 19 | `internal/scheduler/scheduler.go` | `final_url` 全链路有字段但从未写回任务 | 探测后对同源重定向终点持久化 `UpdateTaskFinalURL` 并更新内存任务 |
| 20 | `internal/scheduler/bittorrent.go` | 磁盘预检失败时先释放 slot 再关句柄，同 infohash 任务可能撞 `ErrAlreadyAdded` 或短暂超并发 | 两个预检失败分支先 `handle.Close()` 再释放槽位 |
| 21 | `internal/protocol/protocol.go` | 摘要解码不校验长度，截断/错误长度的摘要会被误报为内容不匹配 | 按算法校验解码长度，非法摘要按「未声明」跳过 |
| 22 | `internal/protocol/proxy.go`、`internal/store/source_profile.go` | 系统代理模式残留旧手动 `ProxyURL` 时会被误推断为 Manual；画像事务 commit 失败未 Rollback | System 模式清理未显式指定的旧 URL；commit 失败补 Rollback |

### 额外加固
- `internal/engine/retry.go`：同一轮多 worker 错误汇总改为终态 / RangeUnavailable / SourceChanged 优先，避免被先到的瞬态错误掩盖。

### 本轮新增/更新测试
- `internal/adaptive/retry_test.go`：半开探测归还与租约过期、Open 期间旧成功忽略、分片摘要不匹配重试。
- `internal/adaptive/selector_test.go`：冷却/熔断源排除。
- `internal/adaptive/bandwidth_test.go`：1 GiB 目标 + 极小 BT 上限的大余量分配守恒与权重公平。
- `internal/adaptive/concurrency_test.go`：停滞回退 ceiling 记忆修正。
- `internal/protocol/prefix_test.go`、`probe_adaptive_test.go`、`proxy_mode_test.go`：摘要分类与非法长度、同 host 不同端口不复用、默认端口同源、System 模式清理残留手动 URL。
- `internal/engine/prefix_test.go`、`sources_test.go`：保留前缀源状态复位、源变化强制回退、摘要失败只回退本次尝试。
- `internal/scheduler/bandwidth_test.go`：预算器关闭共享全局限速与独立 limiter 均分。
- `internal/bittorrent/dialer_test.go`：CONNECT 阻塞代理的上下文超时；SOCKS5 默认端口 1080。

## 二、未修改的已知风险（建议后续处理）

1. **无区间摘要头时前缀抽检为设计折中**：仅 5×64KiB 窗口，大前缀未采样区域变化可能漏检；若源未提供整文件摘要，最终仍可能接受坏文件。建议后续仅信任整文件摘要或缩小保留条件。
2. **预取请求绕过 RetryController 的 Acquire 门控**：熔断/冷却期间仍可能提前发出预取 HTTP 请求。
3. **BT 默认拨号损失 uTP 出站**：`PeerProxyFunc()` 恒非 nil，导致 `DialForPeerConns=false` 且只注册 TCP 代理拨号器；未配置代理的用户仍可 TCP 直连，但失去 uTP 出站能力。建议仅在确实解析到代理时替换默认拨号器。
4. **非 SpliceSafe 镜像作为整片独占源跨分片混用**：符合设计「弱校验源一片之内不换源」，但无整文件摘要时不同分片来自不同内容源仍有混拼风险。
5. **BT 详情统计不一致**：选择性下载时 `Detail` 的 `Pieces/PiecesDone/PieceBuckets` 仍按整个种子统计，而 `Total/Files/Complete` 按选中文件统计。
6. **小项**：半开探测租约 30s 期间若正常探测耗时超过 30s 会放行第二个探测；`store` 中 `mirrors`/`bt_files` 损坏 JSON 仍静默为空；FTP 452/552 分类与 `ClassifyError` 默认 4xx 语义不完全一致；设置页「重置源画像」确认回调仍在主线程同步调用 RPC；契约测试尚未覆盖 `bt_sequential`/`bt_files`/`final_url` 的 JSON/双协议往返。
