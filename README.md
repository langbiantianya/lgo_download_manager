# lgdm

本地下载管理器，提供原生 mygo GUI、SQLite 状态持久化、并发分片下载、BitTorrent 和浏览器
接力。进程分为三部分：托盘主进程 `lgdm`、独立 UI 子进程 `lgdm-ui`、独立下载引擎子进程
`lgdm-engine`。UI 与引擎都通过 RPC 与托盘通信；没有 UI 且没有活动任务时，托盘会释放
引擎子进程以节省内存，有请求或打开界面时再按需拉起。

使用原生ui来实现尽可能低的内存占用，现在内存这么贵不如来试试看，linux上内存占用相更高一些。

![windwos 10 22h2 虚拟机](docs/截图/420a5609b4dc4a3fd695629986a62e7e.png)

## 主要能力

- HTTP、HTTPS、FTP、WebDAV 并发下载、断点续传与完整性校验。
- 磁力链接和 `.torrent` 文件下载、做种、DHT/PEX 与分享率控制；支持主工具栏按钮多选本地 `.torrent`、新建任务选择或拖入本地 `.torrent`、系统文件关联打开，普通 HTTP 响应实际为 `.torrent` 时自动转为 BT 任务。
- 系统、手动和 PAC/WPAD 代理。
- 浏览器扩展本地端口接力，以及 `lgom://` URL 协议。
- Windows MSI/EXE 与 Linux Flatpak 安装包。
- 中英文等多语言界面、托盘常驻与托盘快捷菜单、开机自启、全局/单任务限速、时段限速与并发任务调度。
- 多选批量操作、右键菜单与快捷键、任务分组/定时开始暂停、任务编辑、详情面板、导入导出备份、剪贴板监视与下载完成后动作。

## 快速开始

整个项目是纯 Go 代码（`CGO_ENABLED=0` 可直接构建），本地构建只需 Go 工具链，
版本与平台依赖见[开发与构建](docs/development.md)。

```sh
go build -o bin/lgdm .
go build -o bin/lgdm-ui ./cmd/lgdm-ui
go build -o bin/lgdm-engine ./cmd/lgdm-engine
./bin/lgdm
```

`lgdm` 是托盘主进程，会按需拉起同目录的 `lgdm-ui` 与 `lgdm-engine`；三个二进制
都需要构建，对应程序缺失时托盘会明确报错。

无界面运行：

```sh
./bin/lgdm -no-gui
```

## 文档目录

| 文档 | 内容 |
| --- | --- |
| [使用指南](docs/usage.md) | 启动方式、命令行参数、界面功能、运行时目录 |
| [整体架构](docs/architecture.md) | 系统架构图、进程模型、分层、模块职责与数据流 |
| [开发与构建](docs/development.md) | 本地构建、版本元数据、全量与分模块测试、FTP 测试服务器 |
| [Windows 安装包](installer/README.md) | MSI/EXE 构建、环境要求、安装与排错 |
| [Flatpak 安装包](flatpak/README.md) | 多架构打包、沙箱行为与排错 |
| [持续集成](.github/workflows/README.md) | Windows/Flatpak/扩展的 CI job 与发布流程 |

### 模块文档

| 模块 | 文档 |
| --- | --- |
| 下载引擎 | [internal/engine](internal/engine/README.md) |
| 下载协议与代理 | [internal/protocol](internal/protocol/README.md) |
| BitTorrent | [internal/bittorrent](internal/bittorrent/README.md) |
| 任务调度 | [internal/scheduler](internal/scheduler/README.md) |
| 任务存储与状态 | [internal/store](internal/store/README.md) |
| 进程间 RPC | [internal/rpc](internal/rpc/README.md) |
| UI 子进程 | [internal/ui](internal/ui/README.md) |
| 浏览器端口接力 | [internal/handoff](internal/handoff/README.md) |
| URL 协议 | [internal/urllauncher](internal/urllauncher/README.md) |
| 设置 | [internal/settings](internal/settings/README.md) |
| 开机自启 | [internal/autostart](internal/autostart/README.md) |
| 日志 | [internal/logging](internal/logging/README.md) |
| 浏览器扩展 | [lgom-extension](lgom-extension/README.md) |

## 许可证

本项目采用 [Mozilla Public License 2.0](LICENSE)（MPL 2.0）。
