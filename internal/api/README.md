# 契约层（api）

`internal/api` 定义托盘、下载引擎与 UI 之间的**跨进程契约**：方法名、请求/响应 DTO
与词汇表（枚举取值）。

## 依赖边界

本包是叶子包，只依赖 `internal/urlkind` 与标准库。因此传输层
（`internal/rpc` 及其 `httpx` / `grpcx` 实现）与业务侧（`internal/appservice`）
可以同时引用它，而不会形成依赖环。

契约的**序列化形态**（JSON / protobuf）由各传输实现自行决定：契约层只描述「方法
叫什么、收什么、返回什么」，不关心怎么编码。

## 方法表

`methods.go` 是方法名的唯一权威来源：

- `AllMethods` — 契约的**完整清单**，包含流式方法。OpenAPI 与契约测试都遍历它。
- `CallMethods` — 可以走 `Transport.Call` 的方法（`AllMethods` 去掉流式的）。
  「按契约表通用驱动」的场景应遍历这个列表。
- `StreamMethods` — 只能走 `Transport.Stream` 的流式方法。

| 分组 | 方法 |
| --- | --- |
| 任务控制 | `list`、`add`、`start`、`pause`、`reset_task`、`delete` |
| 任务编辑 | `set_priority`、`edit_task`、`set_bt_files`、`export_torrent` |
| BT 控制 | `resume_seeding`、`stop_seeding`、`bt_info`、`is_preparing` |
| 探测 | `probe` |
| 设置 | `get_settings`、`save_settings`、`reset_settings`、`reset_source_profiles` |
| 远程管理 | `remote_builtin_get`、`remote_builtin_configure`、`oauth_binding_list`、`oauth_binding_delete` |
| 流式 | `stream_messages` |

## `Spec` 与请求/响应类型

`Spec(method)` 返回该方法的 `NewIn` / `NewOut` 构造器，未知方法返回 `nil`。两种
传输在调用前都用它做类型校验。

`Spec` 返回的是**副本**：`specs` 是包级共享状态，直接返回 map 里的指针等于把全局
可变对象交到调用方手里——谁改一下 `NewIn`，全进程的类型校验就都变了，而且这种改动
极难排查。副本里装的是构造函数（本身不可变），拷贝成本可以忽略。

## 流式方法不进 `specs`

流式方法**不登记在 `specs` 里**。给它们一个假的 `NewOut`（比如 `&Empty{}`）等于
让契约层撒谎：按 `api.Spec` 通用驱动 `Transport.Call` 的调用方会以为「请求空对象、
拿回一个空对象」，而实际上：

- gRPC 传输会立刻回「未知方法」；
- http 传输会把请求发出去，然后卡在解码 NDJSON 上直到调用方超时。

两种传输的形态完全不同、时间特征也不同（秒失败 vs 挂满超时）。正确用法是走
`Transport.Stream`（`rpc.Client.Stream`）。

## 词汇表

`vocab.go` 定义跨层共用的枚举取值：

| 词汇 | 取值 |
| --- | --- |
| `Status` | `Pending` / `Downloading` / `Paused` / `Seeding` / `Completed` / `Failed` / `FileLost` |
| `StatusFilter` | `all` / `pending` / `downloading` / `seeding` / `paused` / `completed` / `failed` / `filelost` |
| `TaskSort` | 名称 / 添加时间 / 完成时间，各正倒序 |
| `ProxyMode` | `system` / `disabled` / `manual` |
| 下载完成后动作 | `open_file` / `open_folder` / `run_script` / `play_sound` / `exit_app` / `shutdown` |
| 远程服务模式 | `api` / `api_static` |
| BT 详情状态 | `metadata` / `searching` / `stalled` / `downloading` / `completed` / `seeding` |

`Status` 的取值与 `internal/store` 完全一致（首字母大写），`appservice` 的转换测试
锁定两侧取值集合相同。

`ProtocolKind` 是 `internal/urlkind.ProtocolKind` 的**类型别名**，让 api 与
`internal/protocol` 共用同一个类型，跨层转换不需要映射。

## 改动契约时

新增或修改方法需要同步四处，缺一处就有测试会失败：

1. `internal/api/methods.go` — 方法表与 `Spec`；
2. `proto/lgdm/v1/lgdm.proto` — gRPC 权威源，用 `scripts/gen_proto.sh` 重新生成；
3. `internal/rpc/grpcx` — 字段转换；
4. `internal/rpc/httpx/openapi.yaml` — HTTP 传输的规范文件。

一致性由 `internal/rpc` 的契约测试保障。远程 HTTP 服务复用同一张表，新增方法在
远程服务里零改动自动透传。

## 测试

```sh
go test -v ./internal/api/
```

`api_test.go` 遍历 `AllMethods`，确认每个非流式方法都有完整的 `Spec`，且未知方法
返回 `nil`。
