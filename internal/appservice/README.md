# 业务应用服务（appservice）

`internal/appservice` 把 `scheduler` / `store` / `bittorrent` 的能力包装成与传输无关
的契约实现（`internal/api`）。传输层（gRPC / net/http）只认契约层，不直接接触数据库
与调度器内部。

它运行在**下载引擎进程**内，是托盘 ↔ UI 与托盘 ↔ 引擎两条内部通道的共同后端；
远程 HTTP 服务也进程内直连同一个 `Service`。

## 依赖边界

| 方向 | 说明 |
| --- | --- |
| 依赖 | `internal/api`、`internal/store`、`internal/scheduler`、`internal/protocol`、`internal/settings`、`internal/remoteauth`、`internal/logging` |
| 被依赖 | `internal/rpc/httpx`（`NewInProcessHandler`）、`cmd/lgdm-engine` |

`internal/ui` **不**依赖本包——UI 只依赖契约层与接口层，不认识业务侧的具体类型。

## `Service`

```go
func New(st *store.Store, sc *scheduler.Scheduler) *Service
```

`Service` 实现契约层的 `Handler`。`settings` 由调用方通过 `SetSettings` 注入。

### 设置同步

`SetSettings` 做两件事：更新服务持有的权威设置快照，并调用 `applyToScheduler` 把
设置推给调度器：

- `SetMaxConcurrent` — 并发上限；改小后超限任务留在 `Pending`，改大后
  `promotePending` 会把排队的任务提上来；
- `SetPrealloc` / `SetDownloadTuning` — 预分配与重试/停滞超时；
- `SetDownloadLimitKiB` / `SetUploadLimitKiB` — 全局上下行限速；
- `SetAdaptiveConfig` — 自适应并发、重试与多源；
- `SetBittorrentConfig` — 限速立即生效，端口/DHT/PEX 等在客户端可安全重建时生效；
- `SetBandwidthConfig` — 带宽预算最后应用。

「应用到调度器」这一段原先在 `internal/uimgr.Manager.SetSettings`，搬到这里是因为
「保存设置」这条路径现在完全在 `appservice` 内部（`uimgr` 不再参与分派）。

### 回调

| 回调 | 时机 | 用途 |
| --- | --- | --- |
| `OnLanguageChanged` | 保存设置导致语言变化 | 由 `uimgr` 注册，把语言变更推给 UI |
| `OnSettingsChanged` | 设置保存成功 | 由 `uimgr` 注册，同步它持有的权威设置副本 |

`OnSettingsChanged` 很重要：下一次拉起 UI 子进程时，首选连接协议就是从这份副本
取的，不刷新的话「改了却没生效」会拖到应用重启。

### 控制通道

`controls` 是控制消息通道（显示窗口 / 弹对话框 / 语言变更 / 退出）。缓冲容量为
`ControlBuffer = 16`：它决定了「UI 子进程还没连上来」这段窗口里能攒下多少条控制
消息。缓冲为 0 的话 `show_add_task` 会当场被丢弃，而调用方仍收到「已送达」。

### 远程管理方法

`SetRemoteAuth` 注入远程服务的认证库。`nil` 时所有远程管理端点返回「未启用」，
不影响普通下载契约。

## 文件存在性校验

`ValidateFileExistence` 校验运行中任务的落地文件是否还在。业务进程在 UI 会话存活
期间按周期调用它（见 `internal/uimgr`）：下载中的任务对应的文件被用户删掉时，任务
要落到「文件缺失」状态而不是永远挂着。

## 测试

```sh
go test -v ./internal/appservice/
```

覆盖契约 Handler 的行为、设置归一与同步、BT 详情映射，以及远程内置用户与 OAuth
绑定的管理方法。
