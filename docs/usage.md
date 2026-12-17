# 使用指南

本文汇总 lgdm 的启动方式、命令行参数、运行时目录和常见使用入口。下载协议、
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
| `-autostart` | `false` | 由系统登录启动项触发；初始不显示 UI 窗口，以托盘常驻并按需拉起 UI |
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
本地路径会规范化为绝对路径后填入输入框，沿用 BT 目录推导、文件预览与批量添加。
Linux 桌面与 Flatpak 安装包声明 `application/x-bittorrent`，Windows MSI/EXE 安装包
注册 `.torrent` 文件关联；双击种子文件时由系统启动 `lgdm` 并按上面的外部参数流程
打开或转发。

`lgdm` 是托盘主进程；`lgdm-ui` 与 `lgdm-engine` 是它按需拉起的子进程，通常不需要
手动启动。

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
