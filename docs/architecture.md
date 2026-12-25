# 架构

## 整体架构

```mermaid
flowchart TB
    subgraph Clients["客户端与入口"]
        User["用户"]
        Browser["Chrome / Firefox 扩展"]
        URL["lgom:// 外部协议"]
    end

    subgraph UIProcess["独立 UI 进程 (lgdm-ui)"]
        MygoUI["mygo UI<br/>窗口 / 设置 / 任务详情"]
        RPCClient["rpc.Client"]
        MygoUI <--> RPCClient
    end

    subgraph TrayProcess["托盘主进程 (lgdm，常驻)"]
        Handoff["handoff<br/>127.0.0.1:17821+"]
        Launcher["urllauncher<br/>单实例锁 / URL 转发"]
        RequestEntry["请求落地<br/>URL / 扩展请求"]
        UIMgr["uimgr<br/>UI 会话与 UI 通道"]
        EngineMgr["enginemgr<br/>引擎生命周期与转发"]
        Tray["tray<br/>托盘常驻"]
        UIRPC["internal/rpc<br/>UI 通道：gRPC / HTTP + token"]

        Handoff --> RequestEntry
        Launcher --> RequestEntry
        RequestEntry --> UIMgr
        RequestEntry -.->|"no-gui 经 enginemgr 直接入队"| EngineMgr
        UIMgr --> UIRPC
        UIMgr -->|"转发调用 / 事件 / 设置"| EngineMgr
        UIMgr -.->|"拉起 / 复用"| MygoUI
        Tray -.->|"显示窗口"| UIMgr
    end

    subgraph EngineProcess["下载引擎进程 (lgdm-engine，按需)"]
        EngineRPC["internal/rpc 服务端<br/>HTTP JSON（内部通道）"]
        Service["appservice<br/>契约 Handler"]
        Scheduler["scheduler<br/>生命周期 / 并发 / FIFO"]
        Engine["engine<br/>分片 / Range / 重试"]
        Protocol["protocol<br/>协议驱动 / 代理 / PAC"]
        BT["bittorrent<br/>客户端 / DHT / 做种"]
        Store["store<br/>任务 / 设置 / 分片 / BT 元数据"]
        Settings["settings<br/>默认值与设置同步"]
        Remote["remotehttp<br/>对外监听 / 认证 / 静态托管"]
        RemoteAuth["remoteauth<br/>内置用户 / 会话 / OAuth 绑定"]
        SecretBox["secretbox<br/>client_secret 静态加密"]

        EngineRPC <--> Service
        Service <--> Scheduler
        Scheduler --> Engine
        Scheduler --> BT
        Engine --> Protocol
        BT --> Protocol
        Scheduler --> Store
        Settings --> Store
        Remote -->|"进程内直连 appservice"| Service
        Remote --> RemoteAuth
        Remote --> SecretBox
    end

    subgraph LocalResources["本地资源"]
        DB[("lgdm.sqlite")]
        AuthDB[("auth.sqlite")]
        Files["下载文件 / .part"]
        Runtime["config / logs / handoff.json"]
    end

    subgraph RemoteSources["外部下载来源"]
        Web["HTTP / HTTPS / WebDAV"]
        FTP["FTP"]
        Swarm["BitTorrent Swarm<br/>DHT / PEX / Tracker"]
    end

    subgraph RemoteClients["远程客户端"]
        WebUI["Web 前端 / 浏览器"]
        IdP["OIDC 身份提供方"]
    end

    User --> MygoUI
    Browser --> Handoff
    Browser -.->|"客户端未运行时的回退"| URL
    URL --> Launcher
    RPCClient <-->|"Unix socket / TCP"| UIRPC
    EngineMgr <-->|"拉起 / 监督 / 空闲释放"| EngineProcess
    EngineMgr <-->|"rpc.Client（HTTP JSON）"| EngineRPC
    WebUI -->|"HTTP + 会话 token"| Remote
    Remote -.->|"OIDC 授权码 + PKCE"| IdP
    Protocol --> Web
    Protocol --> FTP
    BT --> Swarm
    Store --> DB
    RemoteAuth --> AuthDB
    Engine --> Files
    BT --> Files
    Handoff --> Runtime
    Settings --> Runtime

    classDef clients fill:#e8f3ff,stroke:#2563eb,color:#111;
    classDef ui fill:#fff4d6,stroke:#d97706,color:#111;
    classDef tray fill:#e9f8ee,stroke:#15803d,color:#111;
    classDef engine fill:#fde8f3,stroke:#be185d,color:#111;
    classDef local fill:#f3e8ff,stroke:#7e22ce,color:#111;
    classDef remote fill:#feecec,stroke:#dc2626,color:#111;
    class User,Browser,URL clients;
    class MygoUI,RPCClient ui;
    class Handoff,Launcher,RequestEntry,UIMgr,EngineMgr,Tray,UIRPC tray;
    class EngineRPC,Service,Scheduler,Engine,Protocol,BT,Store,Settings,Remote,RemoteAuth,SecretBox engine;
    class DB,AuthDB,Files,Runtime local;
    class Web,FTP,Swarm,WebUI,IdP remote;
```

实线表示请求、调用和数据流，虚线表示进程生命周期或回退路径。浏览器扩展优先通过
本地回环端口提交 JSON；客户端未运行时才回退到 `lgom://`。任务确认后，UI 经托盘转发
到引擎进程，引擎中的 `scheduler` 将普通下载交给 `engine`、BT 下载交给 `bittorrent`，
并把状态持久化到 SQLite 和任务文件；进度与状态事件沿原路反向推回 UI。

远程 HTTP 服务跑在引擎进程内：鉴权通过的请求在**进程内**直连同一个 appservice，
与本地桌面用户共用 `lgdm.sqlite`，数据互通；认证信息单独放在 `auth.sqlite`。

## 进程模型

```text
              托盘主进程 lgdm（常驻）
   tray / urllauncher / handoff / uimgr / enginemgr
        │                                      │
        │ 拉起 / 复用 lgdm-ui                  │ 按需拉起 lgdm-engine
        │                                      │ 无 UI 且无活动任务时释放
        ▼                                      ▼
  独立 UI 进程 lgdm-ui               独立下载引擎进程 lgdm-engine
     mygo + rpc.Client             appservice / scheduler / engine
        │                         protocol / bittorrent / store / settings
        │                         remotehttp / remoteauth / secretbox
        │                                      ▲
        │  internal/rpc：gRPC 或 net/http      │ internal/rpc（内部默认 HTTP JSON）
        │  Unix socket 或 TCP + token          │ Unix socket 或 TCP + token
        └──────────── 经 uimgr → enginemgr ────┘
                                  │
                                  │ 远程服务启用时直接对外监听
                                  ▼
                     HTTP 客户端 / Web 前端 / OAuth 身份提供方
```

托盘主进程 `lgdm` 只持有托盘、单实例与 URL 转发、浏览器接力、UI 会话管理（`uimgr`）
和引擎生命周期管理（`enginemgr`），不链接 store、scheduler、协议或 BitTorrent。
`uimgr` 在托盘内启动 UI 通道（gRPC 或 net/http，由设置 `rpc_transport` 选择），并把
`enginemgr` 作为后端 `rpc.Handler`；UI 的所有调用和事件都经 `enginemgr` 转发到引擎。

下载引擎进程 `lgdm-engine` 承载 SQLite、调度器、下载引擎、协议、BitTorrent 和设置，
通过 `internal/rpc` 暴露完整的 `DownloadService` 契约。`enginemgr` 通过环境变量
`LDM_ENGINE_CHILD`、`LDM_ENGINE_LISTEN`、`LDM_ENGINE_TOKEN`、`LDM_ENGINE_TRANSPORT`
拉起同目录的 `lgdm-engine`，并使用 HTTP JSON 传输连接，以完整携带 `Settings` 中的
`rpc_transport` 等字段。

空闲释放策略：`enginemgr.WatchIdle` 周期巡检，只有同时满足「没有 UI 会话」「没有
进行中的引擎调用」「引擎中没有 Pending / Downloading / Seeding 任务」并持续达到
空闲宽限期（默认 30 秒）时，才关闭引擎子进程的 stdin 管道触发优雅退出；引擎完成
`PauseAll` 与 `CloseBittorrent` 后退出，托盘常驻内存只保留 UI 通道与托盘运行时。
之后打开 UI、接收 `lgom://` 或浏览器接力请求时会重新拉起引擎。托盘崩溃时操作系统
自动关闭管道，引擎检测到 stdin EOF 后同样会优雅退出，不会留下孤儿进程。

独立 UI 进程 `lgdm-ui` 不链接 store、scheduler、协议或 BitTorrent；UI 退出不影响
下载任务，托盘可再次拉起 UI。`lgdm-ui` 或 `lgdm-engine` 缺失时托盘会明确报错
（没有自我复刻回退）。

另有独立编译的 `lgdm-tui`（`cmd/lgdm-tui`）：用户执行 `lgdm tui` / `lgdm config tui`
时托盘转发启动同目录的 `lgdm-tui`，也可直接运行。TUI 不经过托盘 UI 通道，而是与
CLI 共用发现文件（`engine.json`）直连引擎本地 RPC，并通过事件流实时刷新任务。引擎
未运行时，TUI 会以独立会话启动同目录完整的 `lgdm` 主程序（带 `--ensure-engine`），
等待其拉起引擎并写入发现文件；已有主实例运行时，`--ensure-engine` 经单实例转发
通道让主实例按需启动引擎。完整程序不归 TUI 所有，退出 TUI 后继续监督引擎与后台
服务。只有找不到完整程序或启动失败时才回退离线 SQLite（仅允许编辑设置）。

远程 HTTP 服务跑在引擎进程内（`internal/remotehttp`），监听独立于内部 RPC 通道，
默认绑 `127.0.0.1:18710`。它只有一个内置用户，鉴权通过后业务请求在**进程内**直连
主引擎 appservice，因此远程用户与本地桌面用户看到同一份任务数据。启用远程服务
期间 `enginemgr.WatchIdle` 不释放引擎；引擎意外退出时托盘会自动重拉。详见
[internal/remotehttp](../internal/remotehttp/README.md)。

## 分层

| 层 | 位置 | 职责 |
| --- | --- | --- |
| 契约层 | `internal/api` | DTO 与词汇表，定义每个方法的请求和响应 |
| 接口层 | `internal/rpc` | `Transport` / `Handler` / `Client` 与注册表 |
| 传输层 | `internal/rpc/httpx`、`internal/rpc/grpcx` | net/http JSON 与 gRPC server-streaming |
| 业务实现 | `internal/appservice` | 实现契约并把调用转给 scheduler/store（位于引擎进程） |
| 进程监督 | `internal/uimgr`、`internal/enginemgr` | 分别管理 UI 与下载引擎子进程的生命周期和通道 |
| 对外服务 | `internal/remotehttp`、`internal/remoteauth`、`internal/secretbox` | 远程 HTTP 监听、认证与会话、静态资源托管、TLS 终止 |

托盘与 UI 之间每次 UI 会话只启动**一种**协议服务（gRPC 或 net/http，按设置里的
连接协议选择），不同时运行两套服务端；修改连接协议后下次打开界面生效。托盘与引擎
之间的内部通道同样复用 `internal/rpc`。gRPC 契约权威源为
`proto/lgdm/v1/lgdm.proto`，通过 `scripts/gen_proto.sh` 重新生成。HTTP 传输提供
REST 风格路径、NDJSON 事件流和内置 OpenAPI/Swagger UI。详细说明见
[进程间 RPC](../internal/rpc/README.md)。

## 模块目录

```text
main.go                        托盘主进程入口
  ├── internal/tray              常驻托盘与任务完成/失败通知
  ├── internal/postaction        下载完成后动作（打开、脚本、提示音、退出/关机）
  ├── internal/urllauncher       lgom:// 解析、单实例锁与 URL 转发
  ├── internal/handoff           浏览器扩展本地端口接力
  ├── internal/uimgr             UI 子进程与会话管理
  ├── internal/enginemgr         下载引擎子进程生命周期、调用与事件转发
  ├── internal/limitswitch       全局限速开关语义（托盘菜单 ↔ 设置页共用）
  ├── internal/urlkind           协议判定与 BT 资源识别（UI 与业务侧共享）
  ├── internal/version           版本 / 提交 / 构建时间
  └── internal/rpc               托盘 ↔ UI / 托盘 ↔ 引擎通信

cmd/lgdm-engine                独立下载引擎进程入口
  ├── internal/appservice        契约层 Handler 实现
  ├── internal/scheduler         任务生命周期、状态、并发与 BT 编排
  ├── internal/engine            HTTP 分片规划、Range 下载、重试与自适应接口
  ├── internal/adaptive          源画像、AIMD、熔断、选源与带宽预算
  ├── internal/protocol          HTTP/HTTPS/FTP/WebDAV、代理与系统代理探测
  ├── internal/bittorrent        anacrolix/torrent 封装与种子元数据
  ├── internal/store             SQLite 持久化
  ├── internal/settings          设置默认值、持久化与跨模块同步
  ├── internal/remotehttp        远程 HTTP 服务（监听 / 认证 / 静态托管 / TLS）
  ├── internal/remoteauth        远程认证库（内置用户 / 会话 / OAuth 绑定）
  ├── internal/secretbox         OAuth client_secret 的 AES-256-GCM 静态加密
  ├── internal/webassets         内嵌远程 Web 前端资源
  ├── internal/logging           slog 门面、轮转文件和 Windows 控制台挂接
  ├── internal/diskstat          磁盘容量统计（跨平台）
  ├── internal/downloaddir       默认下载目录解析（跨平台）
  ├── internal/prealloc          下载文件磁盘预分配（跨平台）
  └── internal/api               进程间契约 DTO 与词汇表

cmd/lgdm-ui                    独立 mygo UI 进程入口
internal/ui                    mygo 原生窗口与交互
cmd/lgdm-tui                   独立终端界面（TUI）入口
internal/configcli             CLI/TUI 配置、发现文件连接与任务管理

installer/                      Windows MSI / EXE
flatpak/                        AppStream 元数据
locales/                        六语言共享语言包（桌面端与 Web 前端同一份源）
scripts/                        构建、打包、测试与协议生成
.github/workflows/              桌面端与扩展 CI
lgom-extension/                 Chrome / Firefox MV3 扩展
```

## 关键数据流

1. 用户从 UI、`lgom://`、浏览器扩展或远程 Web 前端提交下载请求。
2. 托盘主进程完成入口接入；必要时先确保 `lgdm-engine` 已拉起，再转发给引擎。
3. 引擎进程完成 URL 识别、探测、分片规划和任务持久化。
4. HTTP/FTP/WebDAV 任务进入 `internal/engine`；BitTorrent 任务进入
   `internal/bittorrent`。
5. `internal/scheduler` 管理等待、运行、暂停、失败、完成和做种状态。
6. 进度与状态经 `enginemgr` 与 UI RPC 事件流推送给 UI，静态状态持久化到 SQLite。
7. 远程客户端的请求走同一条链路：`remotehttp` 鉴权后进程内直连 appservice，
   事件流与桌面端一致。

模块级设计见：

- [契约层](../internal/api/README.md)
- [业务应用服务](../internal/appservice/README.md)
- [下载引擎](../internal/engine/README.md)
- [协议与代理](../internal/protocol/README.md)
- [BitTorrent](../internal/bittorrent/README.md)
- [自适应策略与带宽预算](../internal/adaptive/README.md)
- [调度器](../internal/scheduler/README.md)
- [任务存储与状态](../internal/store/README.md)
- [UI 进程](../internal/ui/README.md)
- [浏览器接力](../internal/handoff/README.md)
- [URL 协议](../internal/urllauncher/README.md)
- [远程 HTTP 服务](../internal/remotehttp/README.md)
