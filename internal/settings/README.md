# 设置

设置保存在 `lgdm.sqlite` 的 `settings` 表中，修改后立即持久化。GUI 的「设置」
页面是主要编辑入口；无 GUI 环境可通过 `lgdm config` 子命令查看与修改全部配置项，
或用 `lgdm tui`（等价 `lgdm config tui`）在终端界面中编辑任务与设置
（见 [使用指南](../../docs/usage.md#命令行配置无-gui)）。引擎运行时，两者都会通过
`engine.json` 发现文件连接引擎的本地 RPC，与 GUI 保存走同一条应用路径并
实时生效；引擎未运行时才回退为离线写库。保存时由引擎进程归一化并应用到
scheduler、协议层与 BT 客户端。大多数字段立即生效；自适应策略只影响之后启动的
任务，UI 连接协议在下次打开 UI 会话时生效。

设置页按页签组织：通用、下载、限速、网络、BitTorrent、自适应、远程服务、关于。

## 通用与界面

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| Language | 跟随系统 | 界面语言，支持 zh-Hans / zh-Hant / en / ja / de / ru |
| RPC transport | `grpc` | 托盘 ↔ UI 会话协议（`grpc` / `http`），下次打开 UI 生效 |
| Auto start | `false` | 系统登录后自动启动托盘；由托盘主进程通过 mygo `App.SetOpenAtLogin` 同步系统自启项 |
| Start minimized | `false` | 启动时只保留托盘与后台任务，不拉起主窗口；与开机自启独立 |
| Light mode | `true` | 关闭主窗口时退出 UI 子进程并释放内存；关闭后改为隐藏窗口到托盘 |
| Resume on startup | `true` | 引擎启动时自动恢复残留下载中与等待中的未完成下载 |
| Confirm before exit | `true` | 仍有活动任务时关闭窗口或退出托盘前弹出确认 |
| Desktop notifications | `true` | 任务完成/失败时发送系统桌面通知 |
| Clipboard watch | `false` | 监视剪贴板中的受支持链接并自动打开新建任务窗口 |
| Post-download action | 无动作 | `open_file` / `open_folder` / `run_script` / `play_sound` / `exit_app` / `shutdown` |
| Post-download script | `""` | `run_script` 动作使用的脚本路径 |
| Log level | `info` | 运行期日志级别：`debug` / `info` / `warn` / `error` |
| Task sort | 添加时间倒序 | 任务列表默认排序：名称/添加时间/完成时间各正倒序 |

## 下载

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| Default save dir | 系统默认下载目录 | Windows Known Folder / Linux XDG / macOS 下载目录，不允许为空 |
| Default threads | 4 | 单任务最大并发连接数，上限 64 |
| Min chunk size | 10 MiB | 分片尺寸下限，上限 1024 MiB |
| Max concurrent | 3 | 同时下载任务数上限，超额任务排队 |
| Max retries | 8 | 单分片/单流连续失败重试预算，范围 1–32 |
| Stall timeout | 60 秒 | 连接连续无新数据的停滞超时，范围 5–3600 秒 |
| FTP passive mode | `true` | FTP 被动模式；关闭后使用主动模式 |
| Disk preallocation | `true` | 下载前预分配 `.part`；关闭后按实际写入增长 |
| User-Agent | `Wget/1.21.3` | 默认请求 UA；单个任务可在新建/编辑窗口覆盖 |
| Cookies | `""` | 默认 Cookie 请求头 |

## 限速与带宽

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| Enable speed limit | `false` | 与托盘菜单「启用限速」同义的开关：只决定是否应用已配置的全局上下行限速（关闭时配置数值仍持久化保留，运行期按不限速处理） |
| Download limit | 0（不限） | 全局下行限速，KiB/s；HTTP/HTTPS/WebDAV/FTP 与 BT 下载共享 |
| Upload limit | 0（不限） | 全局上行限速，KiB/s；BT 上传/做种共享，与下行彼此独立 |
| Bandwidth broker | `true` | 启用自适应加权分配、优先级/SRTF 偏置与时段表 |
| BT download weight | 2 | BT 下载在全局下行预算中的权重（普通 HTTP 任务基准为 1，范围 1–16） |
| Bandwidth schedule | `""` | 时段限速表 JSON，命中时覆盖全局下行限速，不影响上行 |

时段表也可在设置页用可视化行编辑，格式为
`[{"start_hour":22,"end_hour":8,"limit_kib":512}]`：`start_hour > end_hour`
表示跨午夜，`start_hour == end_hour` 表示全天，`limit_kib=0` 表示不限速。
非法 JSON 或越界值会被归一为空串并记录日志。

全局限速与单任务限速同时存在时取更严格值。单任务上下行限速保存在任务字段
`download_limit_kib` / `upload_limit_kib`（KiB/s，0=不限速，上限 1 GiB/s），在
新建/编辑任务窗口配置；上传限速仅对 BT 生效。

## 网络代理

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| Proxy mode | `system` | 系统 / 禁用 / 手动 |
| Proxy URL | `""` | 手动模式代理 URL |
| Proxy bypass | `""` | 手动模式绕过列表 |
| PAC/WPAD script URL | `""` | 系统模式 PAC URL；留空用系统配置，`wpad` 自动发现 |

代理实现见 [protocol](../protocol/README.md)。

## BitTorrent

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| BT listen port | 首次启动自动选择 | BT 监听端口；0 表示每次随机分配 |
| BT max concurrent | 2 | BT 同时下载上限，与全局并发上限独立 |
| BT max seeding | 2 | 自动做种可占用的上传名额上限（不含手动恢复做种） |
| BT max uploading | 2 | 同时上传的做种任务数上限（含手动恢复做种） |
| BT seed rotate interval | 10 | 做种上传名额轮换间隔（分钟）；0 表示关闭轮换、退回 FIFO |
| BT seed min dwell | 3 | 最短驻留时间（分钟）：刚入选的种子在该时间内不被换下；0 不保护 |
| BT seeding ratio | 2 | 分享率上限；0 表示下载完成后不做种 |
| BT seeding time limit | 0 | 单个任务自下载完成起最长做种分钟数；0 不限制，手动恢复做种不受限 |
| BT max peers | 50 | 单种子最大已连接 peer 数，上限 1000 |
| Unverified data limit | 32 MiB | 跨所有种子共享的未校验数据上限（范围 16–4096 MiB） |
| Peer request buffer | 256 KiB | 每连接请求缓冲上限（范围 256 KiB–64 MiB） |
| Candidate peer high water | 200 | 每种子候选 peer 地址上限（范围 100–10000） |
| DHT | `true` | 启用 DHT |
| PEX | `true` | 启用节点交换 |
| Extra trackers | `""` | 每行一个 tracker，追加到每个 BT 任务；任务级 tracker 可在编辑窗口覆盖/追加 |

旧版本保存的 `bt_download_limit_kib` / `bt_upload_limit_kib` 仅在全局对应字段未
设置时作为迁移回退来源，不再作为独立限速生效。

## 自适应下载策略

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| Adaptive enabled | `true` | 总开关；关闭后并发、重试与预算退回固定策略 |
| Adaptive concurrency | `true` | 启用 AIMD 自适应并发 |
| Adaptive min/max concurrency | 1 / 32 | AIMD 并发边界，上限 64 |
| Adaptive retry | `true` | 按错误类型重试与按 host 熔断 |
| Multi-source | `true` | 允许添加任务时手填的镜像参与下载 |
| Reset source profiles | — | 清空已学习的源画像与熔断冷却状态 |

数值上限：线程数 ≤ 64、分块大小 ≤ 1024 MiB、并发任务数 ≤ 64、BT 并发/做种数
≤ 64、BT peer 数 ≤ 1000；超限或越界的输入会被夹到合法范围。BT 监听端口会在后台
同时探测 TCP 与 UDP 占用；默认保存目录不允许为空。

`bandwidth_bt_upload_weight` 仅作为契约兼容保留：全局上行预算独立后只有 BT 上传
一类上行流量，不再参与权重分配。

## 远程服务

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| Remote enabled | `false` | 远程 HTTP 服务开关 |
| Remote mode | `api` | `api`（仅业务 API）/ `api_static`（另托管前端静态资源） |
| Remote host | `127.0.0.1` | 监听地址；非回环绑定必须已配置内置用户 |
| Remote port | `18710` | 监听端口；越界值被夹取 |
| Remote static dir | `""` | 静态资源目录覆盖；留空托管内嵌资源；须为绝对路径且不在系统敏感目录下 |
| Remote TLS cert / key | `""` | TLS 终止的 PEM 证书/私钥路径；两者都空 = 明文，只填其一报错 |
| Remote OAuth config | `""` | OAuth 配置 JSON；非法 JSON 会被清空 |

`Normalize` 统一做归一：非法 `RemoteMode` 回落 `api`、空 `RemoteHost` 回落回环、
端口越界（≤0 或 >65535）回落默认端口、非法 `RemoteOAuthConfig` JSON 清空、
静态目录与 TLS 路径首尾空白归一。

OAuth 的 `client_secret` 落库前用 `internal/secretbox` 加密为 `enc:v1:...`；加载时
透明解密，旧库明文自动加密回写，坏密文清空但不阻断启动。

配置远程服务后保存会触发监听热重启：先绑新端口，成功后才停旧监听；失败保留旧
监听并把错误返回到 UI。

配置的完整说明见 [internal/remotehttp](../remotehttp/README.md)。
