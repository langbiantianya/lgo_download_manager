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

主流 Linux 发行版提供 `.deb` / `.rpm` / Arch `.pkg.tar.zst` 安装包：

```sh
sudo apt install ./lgdm-<版本>-amd64.deb           # Debian/Ubuntu x86_64
sudo apt install ./lgdm-<版本>-arm64.deb           # Debian/Ubuntu arm64
sudo apt install ./lgdm-<版本>-armhf.deb           # Debian/Ubuntu 32 位 ARM
sudo dnf install ./lgdm-<版本>-x86_64.rpm          # Fedora/RHEL x86_64
sudo dnf install ./lgdm-<版本>-aarch64.rpm         # Fedora/RHEL arm64
sudo dnf install ./lgdm-<版本>-armv7hl.rpm         # Fedora/RHEL 32 位 ARM
sudo pacman -U lgdm-<版本>-1-x86_64.pkg.tar.zst    # Arch Linux x86_64
sudo pacman -U lgdm-<版本>-1-aarch64.pkg.tar.zst   # Arch Linux ARM 64 位
sudo pacman -U lgdm-<版本>-1-armv7h.pkg.tar.zst    # Arch Linux ARM 32 位
```

龙芯 LoongArch 系统需按系统 ABI 选择对应包：旧世界用 `abi1.0`，新世界用
`abi2.0`。旧世界只提供 `.deb` / `.rpm`；新世界还提供 Arch Linux 安装包。

```sh
sudo apt install ./lgdm-<版本>-loong64-abi2.0.deb              # Debian/Ubuntu 新世界
sudo rpm -Uvh lgdm-<版本>-loongarch64-abi2.0.rpm               # RPM 系发行版新世界
sudo pacman -U lgdm-<版本>-1-loong64.pkg.tar.zst               # Arch Linux LoongArch
```

## 命令行参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-config` | 见下文 | 运行时目录，SQLite 数据库与日志都保存到这里 |
| `-no-gui` | `false` | 不启动 UI 窗口；URL/扩展请求经托盘直接转给引擎 Add+Start |
| `-open-url` | `""` | 将一条 `lgom://...` URL、本地 `.torrent` 路径或 `file://` 种子地址加入队列 |
| `-light` | `false` | 强制开启轻量模式，关闭主窗口时退出 UI 子进程 |
| `-debug` | `false` | 输出 Debug 日志并开启 `127.0.0.1:6060` 的 pprof 端点；Windows 下优先写回父终端，无法挂接时写文件 |
| `-remote-trust-proxy` | `false` | 远程 HTTP 服务采信 `X-Forwarded-For` / `X-Forwarded-Proto`；只在可信反向代理之后开启 |
| `-autostart` | `false` | 兼容旧登录自启项的标记；初始可见性由「启动时最小化到托盘」设置控制 |
| `-rpc-listen` | `""` | 托盘对 UI 暴露的通道监听地址，格式为 `unix:<path>` 或 `tcp:<host:port>` |
| `-ensure-engine` | `false` | 向已在运行的主实例请求按需启动下载引擎后退出；供 TUI 自动拉起使用 |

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
手动启动。`lgdm-tui` 是独立终端界面程序，通常通过 `lgdm tui` 启动，也可直接运行
`lgdm-tui --config DIR`。

## 命令行配置（无 GUI）

没有图形界面时，可用 `lgdm config` 子命令查看和修改设置页里的全部配置项。CLI 会
读取 `<config>/engine.json` 发现文件：

- `lgdm` / `lgdm-engine` 正在运行时，CLI 通过本地 RPC 读取并保存设置，修改直接
  发送到运行中的引擎并立即生效（各配置项自身的生效时机见 `lgdm config keys`，
  例如 `rpc_transport` 仍在下次打开 UI 时生效）。
- 引擎未运行、发现文件过期或连接失败时，回退为离线模式，直接读写
  `<config>/lgdm.sqlite` 的 `settings` 表（以及远程内置用户所在的
  `auth.sqlite`），此时会在输出提示，修改在下次启动 `lgdm` 时生效。

```sh
lgdm config --help                         # 查看全部命令
lgdm config keys                           # 列出全部配置项、类型与说明
lgdm config list                           # 查看全部当前配置
lgdm config get default_save_dir max_concurrent bt_port
lgdm config set default_save_dir=/data/downloads max_concurrent=6
lgdm config set download_limit_kib 1024 limit_enabled true
lgdm config set min_chunk_size=8MiB        # 支持 KiB / MiB / GiB 后缀
lgdm config set proxy_mode=manual proxy_url=http://127.0.0.1:7890
lgdm config set bt_upnp=false bt_ipv6_mode=ipv4
lgdm config --json get bt_port             # JSON 输出，便于脚本处理
lgdm config --config /srv/lgdm list        # 指定运行时目录
```

常用命令：

| 命令 | 说明 |
| --- | --- |
| `list` | 查看全部配置项当前值（`--json` 输出对象） |
| `get <key>...` | 查看指定配置项；key 支持 snake_case 与 kebab-case |
| `set <key>=<value>...` | 修改配置项，可一次修改多个；也支持 `set <key> <value>` |
| `keys` | 列出所有可用配置项、类型、分类与说明 |
| `reset -y` | 恢复默认设置（内置用户与日志等不受影响） |
| `export [file]` | 导出配置备份 JSON（与设置页「导出配置」同格式，缺省输出到 stdout） |
| `import <file>` | 从配置备份 JSON 导入（`-` 表示从 stdin 读取） |
| `reset-source-profiles` | 清空自适应学习到的源画像 |
| `oauth-bindings` | 查看远程服务的 OAuth 身份绑定 |
| `unbind-oauth <provider> <subject>` | 解绑一条 OAuth 身份 |

配置项覆盖设置页的通用、下载、限速、网络、BitTorrent、自适应、远程服务各页签，
以及远程服务的内置用户（`remote_username` / `remote_password` /
`remote_user_disabled`，保存在 `auth.sqlite`）。布尔值接受
`true/false`、`yes/no`、`on/off`、`1/0`；枚举项（代理模式、排序、加密策略等）的
可选值见 `lgdm config keys`。

`remote_oauth_config` 的 `client_secret` 在查看时默认打码为 `***`，需要查看明文时
加 `--show-secrets`；`remote_password` 为只写项，读取只显示 `***` 或空串。导出文件
可能包含敏感凭据，写入时权限固定为 `0600`。

## TUI 终端界面（无 GUI）

除逐条命令外，还可用 `lgdm tui`（等价于 `lgdm config tui`）启动同目录的独立
`lgdm-tui` 可执行文件打开全屏终端界面，也可以直接运行 `lgdm-tui --config DIR`。
连接方式与 CLI 相同：引擎运行时通过发现文件 + 本地 RPC 实时订阅任务事件。引擎未
运行时会自动拉起同目录完整的 `lgdm` 主程序（独立会话启动；已有主实例时通过单实例
请求其按需启动引擎），等待发现文件就绪后连接。完整程序不随 TUI 退出而停止，退出
TUI 后下载任务与后台服务继续运行。若同目录找不到完整程序或启动失败，则回退离线
SQLite（仅可编辑设置，任务功能不可用）。顶部栏显示当前页签、连接状态（`● 实时 RPC` /
`× 连接中断` / `○ 离线 SQLite`）、实时上下行速度与运行时目录。界面文案复用 mygo UI 的 `locales` 目录，支持简体中文、繁體中文、English、
日本語、Deutsch、Русский；优先使用设置中的 `language`，留空时按系统环境
（`MYGO_LOCALE`、`LANGUAGE`、`LC_ALL`、`LC_MESSAGES`、`LANG`）选择，设置页切换
语言后会立即刷新两个界面的表头、筛选、快捷键提示与字段说明。

```sh
lgdm tui
lgdm tui --config /srv/lgdm
lgdm config tui --config /srv/lgdm
lgdm-tui --config /srv/lgdm
```

全局按键（弹窗未打开时）：`1` 任务、`2` 设置、`r` 刷新/重连、`q` 退出；`Ctrl+C`
始终退出。任务与设置界面底部会显示当前可用快捷键，`?` 可展开完整帮助。

### 任务页

任务列表支持状态筛选（`f`）、排序切换（`o`）、搜索（`/`，匹配名称/URL/分组）、
实时进度与速度事件合并，以及每 3 秒兜底刷新。常用操作：

| 按键 | 操作 |
| --- | --- |
| `Enter` / `Space` | 按状态智能操作：下载中/等待中暂停，暂停/失败/文件丢失开始，做种中停止做种，已完成 BT 任务恢复做种 |
| `p` / `s` | 暂停 / 开始 |
| `u` | 恢复做种（BT 任务） |
| `P` | 循环切换优先级（普通 / 高 / 紧急） |
| `a` | 添加任务（批量 URL、保存路径、优先级、立即开始、分组、限速、镜像源、BT 顺序下载、认证与请求头） |
| `e` | 编辑选中任务（保存路径、并发数、优先级、分组、限速、镜像/Tracker、认证信息） |
| `d` | 删除任务；确认框内 `y` 仅移除记录并保留文件，`f` 同时删除已下载文件 |
| `R` | 重新下载（重置进度并开始） |
| `x` | 导出 BT 任务 `.torrent` 文件 |

任务详情面板显示名称、协议、优先级、分组、保存路径、URL、进度/速度/ETA 及错误、
BT 上传与分享率、限速与定时信息。文件选择器、BT 文件勾选、节点/分块明细等不适合
终端展示的功能未包含在 TUI 中。

### 设置页

设置页按分类（全部、通用、下载、限速、网络、BitTorrent、自适应、远程服务、内置
用户）展示全部配置项：`Tab` / `Shift+Tab` 切换分类，`/` 过滤，`Enter` 编辑或切换，
`Space` 切换布尔项，枚举项弹出选择器，`S` 切换敏感字段明文显示（`remote_oauth_config`
的 `client_secret` 保存时仍会保留原值），`R` 恢复默认设置，`P` 清空源画像，
`b` 查看/解绑 OAuth 绑定。实时模式下修改经 RPC 立即生效；仅当引擎无法拉起或连接
失败进入离线模式时，修改才写入 `<config>/lgdm.sqlite` 并提示下次启动生效。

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
  任务级 BT tracker 及认证信息；编辑项会按任务状态动态启用/禁用：运行中、做种中或
  已有下载进度时锁定路径与线程数，定时开始仅等待中/暂停任务可设，定时暂停仅等待中、
  下载中、暂停中或做种中任务可设。运行中/做种中的任务可直接保存其它修改，不会暂停
  或改变当前任务状态。

### 任务列表与操作

- 工具栏「暂停全部 / 恢复全部 / 重试失败 / 清除已完成 / 清除失败」作用于当前筛选与
  搜索命中的任务；单任务操作在行按钮或右键菜单完成。
- 任务行右键菜单提供复制链接/磁力链/infohash、打开文件夹/文件、开始/暂停、恢复或
  停止做种、导出 `.torrent`、编辑、设置优先级、查看详情与删除；删除时可选择仅删任务
  记录或同时删除已下载文件。
- 快捷键：`Ctrl+N` 新建、`Ctrl+V` 粘贴链接新建、`Ctrl+F` 聚焦搜索、`Enter`/双击
  打开详情、`Esc` 返回或清空搜索。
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

设置页分为通用、下载、限速、网络、BitTorrent、自适应、远程服务、关于页签：

- 通用：语言、连接协议、开机自启、启动最小化、轻量模式、启动自动恢复、退出前确认、
  桌面通知、剪贴板监视、下载完成后动作、默认排序、任务/配置导入导出与恢复默认设置。
- 下载：默认保存目录、线程/并发/分块、重试次数、停滞超时、FTP 被动模式、预分配、
  User-Agent、Cookie。
- 限速：启用限速开关（与托盘菜单同义，只决定是否应用已配置的全局限速，限速数值持久化保留）、
  全局下行/上行限速、带宽预算、BT 下载权重与可视化时段限速表。
- 网络：系统/禁用/手动代理、PAC/WPAD 地址与绕过列表。
- BitTorrent：监听端口、并发/做种/分享率/做种时长上限、DHT/PEX、额外 tracker 与
  内存/连接参数。
- 自适应：总开关、AIMD 并发边界、智能重试/熔断、多源与重置源画像。
- 远程服务：服务开关、模式（仅 API / API + 前端静态资源）、监听地址与端口、静态资源
  目录、TLS 证书与私钥、内置用户配置、OAuth 配置与绑定列表、服务状态行。
- 关于：版本信息与复制、检查更新、日志级别、日志目录/文件入口、最近日志查看、以及
  浏览器扩展本地通道状态。

下载完成后可执行打开文件/文件夹、运行脚本、播放提示音、退出程序或关机等动作；开启
「剪贴板监视」后，复制到剪贴板的受支持链接会自动打开新建任务窗口。托盘菜单提供
显示窗口、新建任务、暂停/恢复全部、限速开关、设置与退出；限速开关与设置页「启用限速」同步，
托盘图标按状态切换、ToolTip 展示状态信息，并在完成/失败时发送桌面通知。关闭窗口或退出时若仍有活动任务，默认弹出确认框。

## 远程 HTTP 服务

设置页「远程服务」页签可以开启一个对外的 HTTP 服务，用浏览器或其它设备管理任务。
服务跑在下载引擎进程内，与桌面端共用同一份任务数据。

| 配置 | 默认值 | 说明 |
| --- | --- | --- |
| 服务开关 | `false` | 关闭时不监听任何端口 |
| 模式 | `api` | `api` 只暴露业务 API；`api_static` 额外托管前端静态资源 |
| 监听地址 | `127.0.0.1` | 非回环绑定必须已配置内置用户，保存前会弹安全警告 |
| 端口 | `18710` | 保存前用端口探测校验占用情况 |
| 静态资源目录 | 空 | 留空托管内嵌前端；填写后须为绝对路径且不在系统敏感目录下 |
| TLS 证书 / 私钥 | 空 | 两者都空 = 明文 HTTP；只填其一会在保存时报错 |

服务只有一个内置用户，在设置页配置用户名与密码；鉴权通过后请求在引擎进程内直连
业务接口，与本地桌面用户数据互通。可额外配置 OIDC OAuth（授权码 + PKCE）作为登录
方式——OAuth **只绑定到已存在的内置用户，不会自动创建任何账号**。

启用远程服务期间，引擎不会因为空闲而被托盘释放；引擎意外退出时托盘会自动重拉。

完整说明见 [internal/remotehttp](../internal/remotehttp/README.md)。

## 运行时目录

`-config` 的默认值：

- Windows：`%LOCALAPPDATA%\lgo_download_manager`
- 其它平台：`~/.config/lgo_download_manager`；`$HOME` 不可用时回退到当前目录

Windows 使用绝对路径，确保从任意工作目录启动的托盘实例和协议实例使用同一个
数据库。SQLite 数据库固定为 `<config>/lgdm.sqlite`，日志与 `handoff.json` 也位于
该目录。启用远程服务后，该目录还会有：

| 文件 | 说明 |
| --- | --- |
| `auth.sqlite` | 远程认证库（内置用户、会话、OAuth 绑定），与任务库分离 |
| `remote-secret.key` | OAuth `client_secret` 的主密钥（0600）；备份配置目录时需一并带走 |
| `engine.json` | 运行中引擎的本地 RPC 发现文件（地址、传输协议与本次会话 token，权限 0600）；引擎退出时删除，供 `lgdm config` 实时修改配置 |

环境变量 `LDM_RPC_LISTEN` 可提供与 `-rpc-listen` 相同的 UI 通道设置，命令行参数
优先。详细协议与调试方式见 [进程间 RPC](../internal/rpc/README.md)。

托盘主进程在没有 UI 会话、没有进行中的 RPC 调用且没有 Pending/Downloading/Seeding
任务时，会在一段空闲宽限期（默认 30 秒）后优雅关闭 `lgdm-engine` 子进程，仅保留托盘；
之后打开 UI、接收 `lgom://` 或浏览器接力请求时会重新拉起引擎。远程服务启用期间
引擎始终保持运行。

## 相关文档

- [URL 协议处理](../internal/urllauncher/README.md)
- [浏览器扩展接力](../internal/handoff/README.md)
- [HTTP/FTP/代理与设置](../internal/protocol/README.md)
- [BitTorrent 下载](../internal/bittorrent/README.md)
- [远程 HTTP 服务](../internal/remotehttp/README.md)
- [日志](../internal/logging/README.md)
- [设置项](../internal/settings/README.md)
- [Flatpak 安装](../flatpak/README.md)
