# BitTorrent

BT 任务与 HTTP 分片任务共用任务列表、状态机和排序，底层由
`internal/bittorrent` 封装 [anacrolix/torrent](https://github.com/anacrolix/torrent)。
引擎进程内共享一个 BT 客户端，包括监听端口、DHT 路由表和连接池；每个任务持有自己
的种子句柄和任务目录。客户端懒创建：没有 BT 任务时不监听端口，也不建立 DHT。

## 添加任务

把下列任意 URL 填入「新建任务」，也可用「选择本地种子...」、拖入 `.torrent` 文件、
命令行参数、系统文件关联，或经 `lgom://` / 浏览器扩展转发：

| URL 形态 | 处理方式 |
| --- | --- |
| `magnet:?xt=urn:btih:…&dn=…` | 从 DHT / tracker / peer 获取元数据 |
| `https://…/foo.torrent[?query]` | 通过 HTTP 代理设置获取种子 |
| `/path/to/foo.torrent`、`file:///path/foo.torrent` | 直接读取本地种子 |

本地种子读取前先 `Stat` 拒绝目录与超过 16 MiB 的文件，再按上限有界读取；`file://`
会解码百分号转义并处理 `localhost`、UNC 主机和 Windows 盘符路径。`.torrent` 可立即
显示精确总体积；磁力链接在获得元数据前显示「未知大小」，期间每 30 秒记录一次
`waiting for metadata` 日志，便于区分网络问题和等待状态。

## 保存路径

BT 保存路径是任务目录。默认目录名来自磁力链接 `dn` 参数（没有则用 infohash
前缀）或种子文件名。内容位于 `<任务目录>/<种子名>/…`，单文件种子为
`<任务目录>/<文件名>`。

- 未完成文件带 `.part` 后缀，完成后由客户端重命名。
- 「打开文件夹」打开任务目录；单文件种子可直接打开文件。
- 删除任务时可选择只移除任务记录或同时删除任务目录与未完成数据，删除前会确认。

## 断点续传与恢复

暂停会摘除种子并断开 peer。恢复时重新添加同一个种子，客户端识别已完成文件和
`.part`，只补缺失部分。首次取得磁力元数据后，info 字典缓存到
`lgdm.sqlite` 的 `bt_metainfo` 表，之后即使离线或 tracker 不可用也可继续。
引擎进程异常退出后的 `ReclaimDownloadingTasks` 对 BT 同样生效。

## 做种与连接

默认分享率为 2，同时最多做种 2 个任务，并可按设置「做种时间上限」自动结束做种
（0 表示不限制；手动恢复做种不受该上限约束）。完成任务不占下载并发槽位；下载完成时
分享率未达标的任务持久化为 `Seeding`（做种中），做种结束（分享率达标、关闭做种、
达到做种时长、数据缺失或不可继续）后才转为 `Completed`。超过做种上传名额的任务保留
种子但暂停上传（`DisallowUpload`）；轮换开启时名额由调度器按权重周期轮换，关闭时
按 FIFO 接替（见 [scheduler](../scheduler/README.md) 的「做种上传名额轮换」）。
分享率设为 0 表示不进行做种，下载完成直接为 `Completed`，已在做种的任务也会立即
收尾为 `Completed`；删除任务或退出程序会停止对应做种。

已完成的 BT 任务可以手动「恢复做种」。手动恢复后任务进入 `Seeding` 并持久化
`bt_force_seeding`，忽略分享率是否已达标与设置中的做种开关，一直上传到用户手动
「停止做种」为止；设置中的分享率或做种开关后续变化也不会中断它。force 种子不占
`BTMaxSeeding` 的自动做种名额，但仍占用 `BTMaxUploading` 的同时上传名额。
手动停止会停止上传、转为 `Completed` 并记录 `bt_seed_stopped`，
之后重启不会自动恢复该任务；重新开始下载或重置任务会同时清除这两个标记。

下载过程中也会向其他 peer 上传已经校验完成的分片，不要求先下载完成；这部分上传量
与完成后做种的上传量合并计入分享率与 `tasks.bt_uploaded`，暂停、失败、完成或退出
时都会落盘。

BT 任务的累计上传字节数持久化在 `tasks.bt_uploaded`。引擎重新启动时会扫描
`Seeding` 以及旧版本遗留为 `Completed` 的 BT 任务，校验选中文件仍完整后重新登记
做种并统一显示为 `Seeding`；已达标分享率、数据文件缺失或选择性下载文件不完整的
任务不会继续做种，其中 `Seeding` 任务会收尾为 `Completed`。手动恢复做种的任务
（`bt_force_seeding`）忽略分享率与做种开关，始终按强制做种恢复；手动停止过且未
重新恢复的任务（`bt_seed_stopped`）不会被自动恢复。重启后的做种从上次累计
上传量继续计算分享率；重新下载或重置任务会清零累计上传量并清除做种标记。引擎退出
关闭 BT 客户端时保留 `Seeding` 状态，供下次启动恢复。

- tracker 公告、webseed 和种子 HTTP 抓取使用公共代理设置；系统/环境 HTTP 代理
  不影响 BT peer 连接，仅在用户配置手动代理时 peer 拨号才走该代理（SOCKS5 或
  HTTP CONNECT），避免桌面 HTTP 代理阻断做种与下载连接。
- 种子 announce-list / 任务 tracker 中带尾随 `\r`、`\n` 等空白的地址会在进入
  客户端前清理，避免上游因 URL 含控制字符而丢弃 tracker。
- 首次启动探测可同时绑定 TCP/UDP 的端口并持久化；设 `0` 表示每次启动随机分配。
- 要提升入站连接速度，需要配置固定端口并在路由器映射；lgdm 不启用
  UPnP/NAT-PMP。
- DHT 和 PEX 默认开启，磁力链接没有 tracker 时主要依赖它们寻找 peer。
- 任务可持久化自己的 `bt_trackers`（编辑任务窗口配置），启动、恢复与做种时追加到
  活动句柄；全局 Extra trackers 仍会追加到每个 BT 任务。

## 任务详情

BT 的详情窗口不复用 HTTP 任务的字节区间视图，而是展示：

- infohash、种子名、来源 URL、保存目录、添加/完成时间；
- 下载/做种/完成状态（后端细化状态：metadata/searching/stalled/downloading/
  completed/seeding）、上下行速度；
- 总大小、已下载、已上传、分享率；
- 已连接 peer、DHT/tracker 节点数、做种者和下载者；
- 已连接节点逐条列表（地址、来源、网络、上下行速率、流量、分片数）；
- 分片大小/总数/完成数、tracker 列表及逐条 announce 状态/消息/成功失败计数、
  文件清单与进度，并支持下载中切换选择性文件与导出 `.torrent`。

分块热力图按 BT piece 聚合成最多 1024 个桶，另有「完整分片」热力图仅统计已通过
哈希校验的完整分片；两张图随 `bt_info` 快照每秒更新（UI 轮询间隔 2 秒）。
peer 数等易变数据不写入 `store.Task`；BT 句柄由 scheduler 单独管理，暂停且不做种
后句柄被摘除，详情显示「会话已结束」。

与普通任务共用进度、速度、ETA、筛选、排序、搜索、并发上限、优先级、任务分组、
定时开始/暂停与全局/单任务限速。同一个任务最多打开一个详情窗口。

## 设置生效

全局下行/上行限速修改立即生效，BT 下载与上传（含下载中上传）都受对应方向限速
约束。每个种子通过 `Handle.SetLimits` 持有独立的一对限速器，而不是多个种子共享
同一个限速器：调度器先把 BT 整体预算在活动下载/做种任务间按单任务上限分摊，再写入
对应句柄；客户端级下载限速器保持 `nil`，避免上游令牌耗尽时拒绝新连接。webseed 也
复用所属种子自己的下载限速器。监听端口、DHT、PEX、连接上限与内存参数等客户端构造
参数在无 BT 任务时立即重建客户端；否则延后到最后一个 BT 任务（包括做种中的任务）
结束。

## 依赖

项目整体按 `CGO_ENABLED=0` 纯 Go 构建。`anacrolix/torrent` 的 uTP 在 cgo 关闭时
自动使用纯 Go 实现；文件存储通过 `storage.NewFileOpts` 搭配内存 piece completion，
不引入 cgo 或额外 SQLite 依赖。

## 测试

```sh
go test -v ./internal/bittorrent/
go test -v ./internal/scheduler/ -run Bittorrent
```

`TestDownloadFromLoopbackPeer` 是端到端用例：启动本机做种端，用 lgdm Manager
下载并验证进度、文件列表、内容、`.part` 重命名和真实上传。`TestUploadWhileDownloadingWithDownloadLimit`
验证下载限速令牌耗尽时仍接受新 peer 连接，并在下载未完成时向 leecher 上传已有分片。
需要监听回环端口的用例在受限沙箱中会跳过。
