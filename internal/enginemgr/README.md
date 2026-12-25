# 引擎生命周期管理（enginemgr）

`internal/enginemgr` 管理独立下载引擎子进程（`lgdm-engine`）的生命周期与连接。

托盘主进程持有本管理器：它负责按需拉起同目录的 `lgdm-engine`、用 `internal/rpc` 的
客户端契约连上引擎、转发 UI 的调用与事件流，并在没有 UI 会话且没有活动任务
（Pending/Downloading/Seeding）时释放引擎进程。

引擎进程只通过本包暴露的 `rpc.Handler`（`Call` / `Events` / `Controls`）与托盘
交互；托盘侧**不链接** store / scheduler / engine / protocol / bittorrent /
appservice，因此空闲释放引擎后托盘常驻内存只有 UI 通道与托盘运行时。

## 依赖边界

| 方向 | 说明 |
| --- | --- |
| 依赖 | `internal/api`、`internal/rpc`、`internal/logging` |
| 被依赖 | `main.go`（托盘主进程）、`internal/uimgr`（作为后端 Handler） |

`internal/configcli` 不会链接本包（`cmd/lgdm-engine` 依赖它，链接会破坏引擎进程依赖边界）；TUI 缺少引擎时会拉起同目录完整 `lgdm` 主程序（已有主实例时经单实例通道请求 `ensure-engine`），由主进程通过本包管理引擎。

## `Config`

| 字段 | 说明 |
| --- | --- |
| `ConfigDir` | `--config` 指定的运行目录（SQLite 与日志所在） |
| `Light` | 对应 `--light`：强制引擎使用轻量模式 |
| `RemoteTrustProxy` | 对应 `--remote-trust-proxy`，透传给引擎的远程服务 |
| `Executable` | 覆盖同目录 `lgdm-engine` 的默认查找；主要供测试使用 |
| `Transport` | 托盘与引擎之间的传输协议；缺省 `http` |
| `IdleTimeout` / `IdleInterval` | 空闲释放的宽限期与巡检周期 |

内部通道默认用 HTTP JSON：JSON 契约能完整携带 `Settings.RpcTransport` 这类字段。

## 通道参数

引擎子进程通过环境变量接收通道参数：

| 环境变量 | 含义 |
| --- | --- |
| `LDM_ENGINE_CHILD` | `1` 表示当前进程是下载引擎子进程 |
| `LDM_ENGINE_LISTEN` | 引擎监听地址，`unix:<path>` 或 `tcp:<host:port>` |
| `LDM_ENGINE_TOKEN` | 握手 token |
| `LDM_ENGINE_TRANSPORT` | 内部通道协议，默认 `http` |

## 空闲释放

`WatchIdle` 周期巡检（默认每 5 秒），只有**同时**满足以下条件并持续达到空闲宽限期
（默认 30 秒）时才释放引擎：

- 没有 UI 会话；
- 没有进行中的引擎调用（`inFlight` 计数为 0）；
- 引擎中没有 Pending / Downloading / Seeding 任务。

释放方式是关闭引擎子进程的 **stdin 管道**，触发引擎完成 `PauseAll` 与
`CloseBittorrent` 后优雅退出。之后打开 UI、接收 `lgom://` 或浏览器接力请求时会
重新拉起引擎。

托盘崩溃时操作系统自动关闭管道，引擎检测到 stdin EOF 后同样会优雅退出，不会留下
孤儿进程。

**例外**：远程 HTTP 服务启用期间不释放引擎——远程服务跑在引擎进程内，释放它等于
让远程服务失联。

## 意外退出与重拉

引擎意外退出时托盘会做**延迟重拉**；主动退出（用户关闭程序）不重拉。远程服务启用
时这条路径更重要：引擎是远程服务的宿主，掉了服务就断了。

## 事件与控制消息

- `Events()` 返回引擎事件流与取消订阅函数，UI 侧订阅的事件在这里扇出；
- `Controls()` 是托盘推给 UI 的控制消息通道（`show` / `show_add_task` /
  `language` / `close`），由 `uimgr.Manager` 经 `PushControl` 写入；
- `SetOnSettings` 注册「权威设置快照更新」回调，在引擎首次握手、重启握手与 UI 保存
  设置后触发，供托盘同步 `uimgr` 的连接协议与语言。

## 测试

```sh
go test -v ./internal/enginemgr/
```

测试用测试二进制自身充当 fake engine，覆盖 `Ensure` 的调用/事件/设置转发、无 UI
且无活动任务时的空闲释放、异常退出后重启、EOF 优雅退出。
