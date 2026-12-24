# 进程间 RPC

托盘主进程与 UI 子进程、托盘主进程与下载引擎子进程之间的跨进程通信统一走
`internal/rpc`，不再维护自定义帧协议。整体进程模型见
[架构说明](../../docs/architecture.md)。

## 分层与传输

| 层 | 位置 | 职责 |
| --- | --- | --- |
| 契约层 | `internal/api` | DTO 与词汇表，定义每个方法的请求/响应类型 |
| 接口层 | `internal/rpc` | `Transport` / `Handler` / `Client` 与注册表 |
| 传输实现 | `internal/rpc/httpx`、`internal/rpc/grpcx` | net/http REST + JSON，或 gRPC server-streaming |
| 业务实现 | `internal/appservice` | 契约 Handler，把调用转给 scheduler/store（位于引擎进程） |

`internal/ui` 只依赖契约层和接口层，不认识 `store`、`scheduler`、`protocol` 的
具体类型。`internal/uimgr` 负责 UI 通道装配，`internal/enginemgr` 负责托盘到下载
引擎的通道装配与生命周期管理。边界测试位于 `internal/ui/boundary_test.go`、
`internal/rpc/boundary_test.go` 与各 `cmd/lgdm-*` 入口。

托盘主进程为每个 UI 会话只启动**一种**协议服务（gRPC 或 net/http），不再在
同一地址同时启动两套服务端，避免两套协议栈同时常驻占用内存。协议取自持久化
设置的 `rpc_transport`（缺省 gRPC），也可用 `LDM_UI_TRANSPORT=grpc|http` 强制：

- 在「设置 → 连接协议」里修改后只落盘设置，状态行提示需要重新打开界面；
  下次打开界面（新的 UI 会话）时托盘按新协议启动服务、子进程按新协议
  建连，正在跑的下载不受影响；
- 事件流断开后自动用**同一协议**重连（退避 150ms 起、最多 5 次），重连成功
  会通知界面重新拉取状态（`rpc.Resyncer`），不再需要重启 UI 子进程。

HTTP 传输适合 curl、Swagger UI 和协议调试。gRPC 契约权威源是
`proto/lgdm/v1/lgdm.proto`，生成物位于 `internal/rpc/grpcx/pb`，使用
`scripts/gen_proto.sh` 更新。

## 三方消息

同一通道承载三类内容：

- **调用**：UI → 托盘（经 `enginemgr` 转发到引擎）。共有 23 个普通调用方法：
  `list`、`add`、`start`、`pause`、`reset_task`、`delete`、`set_priority`、
  `edit_task`、`set_bt_files`、`export_torrent`、`resume_seeding`、
  `stop_seeding`、`is_preparing`、`probe`、`get_settings`、`save_settings`、
  `reset_settings`、`bt_info`、`reset_source_profiles`、`remote_builtin_get`、
  `remote_builtin_configure`、`oauth_binding_list`、`oauth_binding_delete`；
  另有 1 个流式方法 `stream_messages`。请求/响应由 `api.Spec(method)` 固定，
  两种传输调用前都做类型校验；完整清单以 `internal/api/methods.go` 和
  `internal/rpc/httpx/openapi.yaml` 为准。
- **事件流**：引擎 → 托盘 → UI。scheduler 事件（added、started、progress、paused、
  completed、failed、updated、deleted、seeding、speed）在 HTTP 下是 NDJSON 长连接，
  在 gRPC 下是 server-streaming。`speed` 是每秒一次的全局上下行速度事件，`task`
  为空，`speed_bps` 是全局下载速度、`upload_bps` 是全局上传速度，并携带所有任务的
  累计 `total_downloaded` / `total_uploaded`。
- **控制消息**：托盘 → UI。包括「显示窗口」、语言变更、打开设置和退出。

握手使用 token，HTTP 为 `Authorization: Bearer <token>`，gRPC 放在 metadata 中。
每次调用都校验 token。

## 子进程参数

托盘主进程拉起 UI 子进程时通过环境变量传入通道参数：

| 环境变量 | 含义 |
| --- | --- |
| `LDM_UI_CHILD` | `1` 表示当前进程是 UI 子进程 |
| `LDM_UI_LISTEN` | 托盘监听地址，`unix:<path>` 或 `tcp:<host:port>` |
| `LDM_UI_TOKEN` | 握手 token |
| `LDM_UI_TRANSPORT` | 本会话唯一使用的协议：`grpc` 或 `http`。由持久化设置 `rpc_transport` 决定；托盘侧也可用同名环境变量强制覆盖（旧值 `auto` 按跟随设置处理） |

监听地址也可通过 `--rpc-listen` 或 `LDM_RPC_LISTEN` 配置，命令行优先。留空时使用
默认 Unix socket，权限 `0600`，路径位于
`$XDG_CACHE_HOME/lgo_download_manager/ui-<随机后缀>.sock` 一带。

TCP 默认只绑回环地址。绑定到非回环地址时程序会告警，因为此时 token 是唯一防线。

## 下载引擎通道

托盘主进程通过 `internal/enginemgr` 拉起并连接同目录的 `lgdm-engine`，同样复用
`internal/rpc` 的契约与传输实现，内部默认使用 HTTP JSON，以完整携带
`api.Settings` 中的 `rpc_transport` 字段。引擎子进程由以下环境变量接收通道参数：

| 环境变量 | 含义 |
| --- | --- |
| `LDM_ENGINE_CHILD` | `1` 表示当前进程是下载引擎子进程；直接运行 `lgdm-engine` 会立即退出 |
| `LDM_ENGINE_LISTEN` | 引擎监听地址，`unix:<path>` 或 `tcp:<host:port>` |
| `LDM_ENGINE_TOKEN` | 握手 token |
| `LDM_ENGINE_TRANSPORT` | 内部通道协议，默认 `http` |

托盘侧的 `enginemgr` 实现 `rpc.Handler`，把 UI 的调用与事件转发给引擎；没有 UI、
没有进行中的调用且没有 Pending/Downloading/Seeding 任务时，托盘会在空闲宽限期后
关闭引擎 stdin 管道，让引擎完成 `PauseAll` 与 `CloseBittorrent` 后优雅退出。

```sh
# TCP，仅本机
lgdm --rpc-listen tcp:127.0.0.1:17830

# 用 HTTP 传输启动（强制覆盖设置里的连接协议）
LDM_UI_TRANSPORT=http lgdm
```

## HTTP 文档端点

HTTP 传输会同时提供离线内嵌的 OpenAPI 文档：

```sh
LDM_UI_TRANSPORT=http lgdm --rpc-listen tcp:127.0.0.1:17830
# 浏览器打开 http://127.0.0.1:17830/docs/
```

Swagger UI 的静态资源已打进二进制，不引用外链。规范文件是
`internal/rpc/httpx/openapi.yaml`，与 `internal/api` DTO 的一致性由测试保障。
文档端点不需要 token；业务端点仍需要。

```sh
curl -i -X POST http://127.0.0.1:17830/lgdm.v1.DownloadService/list \
  -H 'Authorization: Bearer <token>' \
  -H 'Content-Type: application/json' \
  -d '{"filter":"all"}'
```

缺少正确 token 时返回 401 是预期行为。

## 故障处理

服务端 handler 的 panic 由传输层捕获，避免连带结束仍在执行下载的引擎进程。
gRPC 侧将 panic 转为 `Internal` 错误，HTTP 侧转为 500 和
`{"ok":false,"error":…}`。UI 回调中的 panic 也会捕获并标记会话断开。

托盘主进程每个时刻只对应一个 UI 会话。UI 断开时 `cmd.Wait()` 触发会话清理，
托盘可再次拉起 UI。

## 已知限制

- 事件流重连有上限（5 次、约 4.6 秒）：托盘进程真的退出时，界面会按「会话结束」
  退出，而不是无限重试。
- 重连期间到达的事件会丢失——重连成功后界面重新拉一次状态来补齐，不重放事件。
- HTTP 绑定到非回环地址时，token 是唯一防线。
- 调用错误统一映射为 500，不细分业务错误码。
- proto3 枚举无法表达未知值，gRPC 侧可能降级为 `UNSPECIFIED`；空切片和未设置
  也无法区分。差异表位于 `contract_test.go`。
- 两种传输的响应外壳不同：gRPC 的 `add`、`get_settings`、`bt_info` 会使用具名
  外层 message，HTTP 返回裸 DTO。跨传输客户端不能假设响应结构相同。

## 测试

```sh
go test -v ./internal/rpc/...
```

边界、契约、恢复、gRPC/HTTP 一致性以及 OpenAPI 同步都有独立测试。单协议
服务与断线重连另有 `internal/rpc/resilient_test.go`（真连接上跑：只服务选定
协议、另一协议建连失败、事件流断开后自动重连）。
