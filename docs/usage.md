# 使用指南

本文汇总 lgdm 的启动方式、命令行参数、界面功能、运行时目录和常见使用入口。下载协议、
代理、BitTorrent 等功能的实现说明见各自的模块文档。

## 运行

带 GUI 运行：

```sh
./lgdm
```

无界面运行（托盘与下载引擎后台运行，不启动 UI 窗口）：

```sh
./lgdm -no-gui
```

强制开启轻量模式（关闭主窗口时释放 UI 进程；引擎仍按活动任务与空闲策略管理）：

```sh
./lgdm --light
```

已安装 Flatpak 包时：

```sh
flatpak run org.langbiantianya.LGDM                 # 默认运行本机架构
flatpak run --arch=aarch64 org.langbiantianya.LGDM  # 已安装 aarch64 版本时
```

## 命令行参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-config` | 见下文 | 运行时目录，SQLite 数据库与日志都保存到这里 |
| `-no-gui` | `false` | 不启动 UI 窗口；URL/扩展请求经托盘直接转给引擎 Add+Start |
| `-open-url` | `""` | 将一条 `lgom://...` URL、本地 `.torrent` 路径或 `file://` 种子地址加入队列 |
| `-light` | `false` | 强制开启轻量模式，关闭主窗口时退出 UI 子进程 |
| `-debug` | `false` | 输出 Debug 日志；Windows 下优先写回父终端，无法挂接时写文件 |
| `-autostart` | `false` | 由系统登录启动项触发；初始可见性由「启动时最小化到托盘」设置控制 |
| `-rpc-listen` | `""` | 托盘对 UI 暴露的通道监听地址，格式为 `unix:<path>` 或 `tcp:<host:port>` |

也支持通过位置参数传入 `lgom://` URL、磁力链接、HTTP `.torrent` 链接、本地
`.torrent` 路径或 `file://` 种子地址；部分桌面环境会以这种方式转交协议 URL 或
打开文件。相对路径会先按当前工作目录转成绝对路径，再转发给已在运行的实例。

```sh
./lgdm -open-url /path/to/Ubuntu.torrent
./lgdm /path/to/Ubuntu.torrent
./lgdm file:///path/to/Ubuntu.torrent
```

GUI 主工具栏的「添加 Torrent 任务」按钮可直接多选本地 `.torrent` 文件，按默认保存
目录创建并启动 BT 任务；也可在「新建下载任务」里点击「选择本地种子...」挑选一个或
多个 `.torrent` 文件后调整保存目录，或直接把 `.torrent` 拖入主窗口/新建任务窗口。
拖入非 `.torrent` 文件时会弹出明确提示。本地路径会规范化为绝对路径后填入输入框，
沿用 BT 目录推导、文件预览与批量添加。Linux 桌面与 Flatpak 安装包声明
`application/x-bittorrent`，Windows MSI/EXE 安装包注册 `.torrent` 文件关联；双击种子
文件时由系统启动 `lgdm` 并按上面的外部参数流程打开或转发。

`lgdm` 是托盘主进程；`lgdm-ui` 与 `lgdm-engine` 是它按需拉起的子进程，通常不需要
手动启动。

## 界面功能

### 新建与编辑任务

- 新建任务支持多行/批量 URL、`lgom://` 与本地 `.torrent`，可设置保存路径、优先级、
  「立即开始下载」（关闭后仅添加不启动）、单次定时开始/暂停时间、任务分组与单任务
  上下行限速（KiB/s，留空或 0 不限速；上传限速仅对 BitTorrent 生效）。
- 支持用户名/密码、Referer、自定义请求头、Cookie/User-Agent 与「忽略 HTTPS 证书错误」
  开关；URL 内嵌的 `user:pass@` 会自动提取到认证字段并从保存的 URL 中剥离。
- HTTP 任务可填写镜像源（多源故障转移）；BT 任务支持顺序下载与种子文件预览勾选。
- 提交前会按同 URL / 同 infohash 检测已有任务，可续传已有任务、覆盖或跳过；目标文件
  已存在时可选择自动改名、覆盖或跳过。
- 编辑任务可修改保存路径、线程数、优先级、分组、定时计划、单任务限速、镜像源、
  任务级 BT tracker 及认证信息；已有进度时锁定路径与线程数，运行中/做种中的任务需先
  暂停。

### 任务列表与操作

- 支持多选与批量暂停、恢复、重试、删除、设置优先级；筛选、搜索或分组变化会清空选择。
- 任务行右键菜单提供复制链接/磁力链/infohash、打开文件夹/文件、开始/暂停、恢复或
  停止做种、导出 `.torrent`、编辑、设置优先级、查看详情与删除；删除时可选择仅删任务
  记录或同时删除已下载文件。
- 快捷键：`Ctrl+N` 新建、`Ctrl+V` 粘贴链接新建、`Ctrl+C` 复制选中链接、`Ctrl+F`
  聚焦搜索、`Ctrl+A` 全选、`Delete` 删除、`Space` 暂停/继续、`Enter`/双击打开详情、
  `Esc` 返回/清空选择或搜索。
- 侧边栏支持状态筛选（含等待中、做种中）与自定义分组筛选，并显示实时数量；工具栏
  显示搜索结果计数、清除按钮与「运行中 / 排队中 / 上限」队列信息。
- 搜索匹配 URL、保存路径、文件名、最终重定向地址、错误信息、校验摘要与分组，命中
  任务名片段会高亮。排序支持名称、添加时间、完成时间（各正倒序），可在设置页选择或
  点击名称表头切换。
- 任务行显示已下载/总大小、BT 分享率、分组、定时、限速与优先级；操作按钮在悬停或
  键盘聚焦时显示。下载中/暂停/等待任务也可打开文件夹或 `.part` 半成品文件；已完成
  任务可「重新下载」。
- 列表取数期间显示加载态，取数失败显示错误条与重试入口；状态栏显示累计下载/上传量、
  全局上下行速度、磁盘占用与任务统计。

### 详情窗口

- HTTP/FTP/WebDAV 详情展示状态、进度、速度、ETA、线程/分块、校验与版本信息等完整
  字段，并提供暂停/继续/删除等操作和「文件分块详情」热力图（一格对应引擎实际分块）。
- BT 详情展示上下行、分享率、节点/tracker 状态、逐条已连接节点列表、文件清单以及
  分块/完整分片两张热力图；可在下载中调整选择性下载文件，也可导出 `.torrent`。

### 设置与系统集成

设置页分为通用、下载、限速、网络、BitTorrent、自适应、关于页签：

- 通用：语言、连接协议、开机自启、启动最小化、轻量模式、启动自动恢复、退出前确认、
  桌面通知、剪贴板监视、下载完成后动作、默认排序、任务/配置导入导出与恢复默认设置。
- 下载：默认保存目录、线程/并发/分块、重试次数、停滞超时、FTP 被动模式、预分配、
  User-Agent、Cookie。
- 限速：全局下行/上行限速、带宽预算、BT 下载权重与可视化时段限速表。
- 网络：系统/禁用/手动代理、PAC/WPAD 地址与绕过列表。
- BitTorrent：监听端口、并发/做种/分享率/做种时长上限、DHT/PEX、额外 tracker 与
  内存/连接参数。
- 自适应：总开关、AIMD 并发边界、智能重试/熔断、多源与重置源画像。
- 关于：版本信息与复制、检查更新、日志级别、日志目录/文件入口、最近日志查看、以及
  浏览器扩展本地通道状态。

下载完成后可执行打开文件/文件夹、运行脚本、播放提示音、退出程序或关机等动作；开启
「剪贴板监视」后，复制到剪贴板的受支持链接会自动打开新建任务窗口。托盘菜单提供
显示窗口、新建任务、暂停/恢复全部、限速开关、设置与退出，并显示任务状态图标、
ToolTip 与完成/失败桌面通知。关闭窗口或退出时若仍有活动任务，默认弹出确认框。

## 运行时目录

`-config` 的默认值：

- Windows：`%LOCALAPPDATA%\lgo_download_manager`
- 其它平台：`~/.config/lgo_download_manager`；`$HOME` 不可用时回退到当前目录

Windows 使用绝对路径，确保从任意工作目录启动的托盘实例和协议实例使用同一个
数据库。SQLite 数据库固定为 `<config>/lgdm.sqlite`，日志与 `handoff.json` 也位于
该目录。

环境变量 `LDM_RPC_LISTEN` 可提供与 `-rpc-listen` 相同的 UI 通道设置，命令行参数
优先。详细协议与调试方式见 [进程间 RPC](../internal/rpc/README.md)。

托盘主进程在没有 UI 会话、没有进行中的 RPC 调用且没有 Pending/Downloading/Seeding
任务时，会在一段空闲宽限期（默认 30 秒）后优雅关闭 `lgdm-engine` 子进程，仅保留托盘；
之后打开 UI、接收 `lgom://` 或浏览器接力请求时会重新拉起引擎。

## 相关文档

- [URL 协议处理](../internal/urllauncher/README.md)
- [浏览器扩展接力](../internal/handoff/README.md)
- [HTTP/FTP/代理与设置](../internal/protocol/README.md)
- [BitTorrent 下载](../internal/bittorrent/README.md)
- [日志](../internal/logging/README.md)
- [开机自启](../internal/autostart/README.md)
- [设置项](../internal/settings/README.md)
- [Flatpak 安装](../flatpak/README.md)
