# UI 会话管理（uimgr）

`internal/uimgr` 管理 UI 子进程的生命周期，并在托盘主进程里对 UI 提供业务接口服务。

它运行在托盘主进程中：负责生成监听地址与 token、spawn 同目录的独立 `lgdm-ui`、
用 `rpc.Serve` 起传输层服务（gRPC 或 net/http），并把控制消息（显示窗口 / 弹对话框
/ 语言变更 / 退出）推进后端的控制通道。

业务调用本身由后端（生产中为 `internal/enginemgr` 转发到下载引擎进程）承担——本包
**不再自己实现线协议**，只做「进程与通道」的装配。

## 依赖边界

| 方向 | 说明 |
| --- | --- |
| 依赖 | `internal/api`、`internal/rpc`、`internal/logging` |
| 被依赖 | `main.go`（托盘主进程） |

本包**不**依赖 store、scheduler、协议或 BitTorrent。

## 通道参数

监听地址与 token 通过环境变量传给 UI 子进程：

| 环境变量 | 含义 |
| --- | --- |
| `LDM_UI_CHILD` | `1` 表示当前进程是 UI 子进程 |
| `LDM_UI_LISTEN` | 托盘监听地址，`unix:<path>` 或 `tcp:<host:port>` |
| `LDM_UI_TOKEN` | 握手 token |
| `LDM_UI_TRANSPORT` | 本会话唯一使用的协议：`grpc` 或 `http` |

`LDM_RPC_LISTEN`（或命令行 `--rpc-listen`）可以指定监听地址，命令行优先。留空时
自动生成 unix socket 路径，权限 0600，位于 `$XDG_CACHE_HOME` 一带。

socket 文件名带 16 个 hex 字符的随机后缀：macOS 的 `sockaddr_un` 只有 104 字节，
放不下完整的长随机串；16 个 hex 字符（8 字节随机数）足够区分同机上的多个实例。

## 单协议服务

每次 UI 会话只启动**一种**协议服务（gRPC 或 net/http，由持久化设置 `rpc_transport`
决定），不同时运行两套服务端——两套协议栈同时常驻会明显抬高内存占用。

修改连接协议后只落盘设置，下次打开 UI（新的 UI 会话）时按新协议启动，正在跑的
下载不受影响。

## 关键超时

| 常量 | 值 | 说明 |
| --- | --- | --- |
| `listenTimeout` | 3 秒 | 等待传输层监听就绪的上限 |
| `spawnGrace` | 500 毫秒 | 拉起 UI 后观察它「有没有立刻死掉」的窗口 |
| `closeGrace` | 2 秒 | 收到退出指令后等待子进程自行退出 |
| `validateEvery` | 10 秒 | 文件存在性轮询间隔 |

`spawnGrace` 取代了旧实现「等握手（上限 30 秒）」的做法：新架构里没有「会话就绪」
信号，但**启动即崩**是最常见的失败形态；用一个小窗口覆盖它，别在这类失败上骗
调用方「消息已送达」。

## 测试

```sh
go test -v ./internal/uimgr/
```

覆盖子进程的拉起与回收、通道参数透传、事件与控制消息转发、文件存在性校验。
