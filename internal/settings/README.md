# 设置

设置保存在 `lgdm.sqlite` 的 `settings` 表中，修改后立即持久化。GUI 的「设置」
页面是主要编辑入口；保存时由引擎进程归一化并应用到 scheduler、协议层与 BT 客户端。
大多数字段立即生效；自适应策略只影响之后启动的任务，UI 连接协议在下次打开 UI
会话时生效。

## 常规与下载

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| Language | 跟随系统 | 界面语言；保存后同步托盘与 UI 进程 |
| RPC transport | `grpc` | 托盘 ↔ UI 会话协议（`grpc` / `http`），下次打开 UI 生效 |
| Auto start | `false` | 系统登录后自动启动托盘，详见 [autostart](../autostart/README.md) |
| Start minimized | `false` | 启动时只保留托盘与后台任务，不拉起主窗口 |
| Light mode | `true` | 关闭主窗口时退出 UI 子进程并释放内存；关闭后改为隐藏窗口到托盘 |
| Task sort | 创建时间降序 | 任务列表默认排序 |
| Default save dir | 系统默认下载目录 | Windows Known Folder / Linux XDG / macOS 下载目录 |
| Default threads | 4 | 单任务最大并发连接数，上限 64 |
| Min chunk size | 10 MiB | 分片尺寸下限，上限 1024 MiB |
| Max concurrent | 3 | 同时下载任务数上限，超额任务排队 |
| FTP passive mode | `true` | FTP 被动模式；关闭后使用主动模式 |
| Disk preallocation | `true` | 下载前预分配 `.part`；关闭后按实际写入增长 |
| User-Agent | `Wget/1.21.3` | 每次请求附带 |
| Cookies | `""` | Cookie 请求头 |

## 限速与带宽

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| Download limit | 0（不限） | 全局下行限速，KiB/s；HTTP/HTTPS/WebDAV/FTP 与 BT 下载共享 |
| Upload limit | 0（不限） | 全局上行限速，KiB/s；BT 上传/做种共享，与下行彼此独立 |
| Bandwidth broker | `true` | 启用自适应加权分配、优先级/SRTF 偏置与时段表 |
| BT download weight | 2 | BT 下载在全局下行预算中的权重（普通 HTTP 任务基准为 4） |
| Bandwidth schedule | `""` | 时段限速表 JSON，命中时覆盖全局下行限速，不影响上行 |

时段表格式为 `[{"start_hour":22,"end_hour":8,"limit_kib":512}]`：`start_hour >
end_hour` 表示跨午夜，`start_hour == end_hour` 表示全天，`limit_kib=0` 表示不限速。
非法 JSON 或越界值会被归一为空串并记录日志。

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
| BT max concurrent | 2 | BT 同时下载上限 |
| BT max seeding | 2 | 同时做种上限 |
| BT seeding ratio | 2 | 分享率上限；0 表示下载完成后不做种 |
| BT max peers | 50 | 单种子最大 peer 数 |
| Unverified data limit | 32 MiB | 跨所有种子共享的未校验数据上限（下限 16 MiB） |
| Peer request buffer | 256 KiB | 每连接请求缓冲上限（下限 256 KiB） |
| Candidate peer high water | 200 | 每种子候选 peer 地址上限（下限 100） |
| DHT | `true` | 启用 DHT |
| PEX | `true` | 启用节点交换 |
| Extra trackers | `""` | 每行一个 tracker，追加到每个 BT 任务 |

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

旧版本保存的 `bt_download_limit_kib` / `bt_upload_limit_kib` 仅在全局对应字段未
设置时作为迁移回退来源，不再作为独立限速生效。
