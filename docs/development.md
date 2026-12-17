# 开发与构建

## 环境

- Go 版本以根目录 `go.mod` 为准。
- UI 使用纯 Go 的 [mygo](https://github.com/egoist/mygo) 框架，整个项目
  `CGO_ENABLED=0` 即可构建，不需要 C/C++ 工具链。
- BitTorrent 使用纯 Go 的 `github.com/anacrolix/torrent`，同样无 C 依赖。

Flatpak 与 Windows 打包均以 `CGO_ENABLED=0` 按目标架构构建；打包说明见
[Flatpak 安装包](../flatpak/README.md) 与 [Windows 安装包](../installer/README.md)。

## 本机构建

```sh
go build -o bin/lgdm.exe .                         # Windows 托盘主进程
go build -o bin/lgdm-ui.exe ./cmd/lgdm-ui          # Windows 独立 UI
go build -o bin/lgdm-engine.exe ./cmd/lgdm-engine  # Windows 下载引擎
go build -o bin/lgdm .                             # Linux / macOS 托盘主进程
go build -o bin/lgdm-ui ./cmd/lgdm-ui              # Linux / macOS 独立 UI
go build -o bin/lgdm-engine ./cmd/lgdm-engine      # Linux / macOS 下载引擎
```

托盘主进程按需拉起同目录的 `lgdm-ui` 与 `lgdm-engine`；缺少任一程序时会明确报错，所以三个二进制都要构建。正式打包始终同时发布这三个程序。

正式安装包由各平台脚本生成，统一写入版本信息并校验目标架构：

```powershell
pwsh -File scripts\package.ps1
```

```sh
./scripts/build_flatpak.sh
```

## 版本元数据

`internal/version` 提供 `Version`、`Commit`、`Date` 三个变量，默认是开发期占位符。
Windows 与 Linux 打包脚本会通过 `go build -ldflags -X` 注入 `git describe`、
短提交号和 UTC 构建时间。手工构建也可以传入同样的链接参数。

启动时日志会打印版本信息（托盘与引擎都会输出，格式如下）：

```text
lgdm-engine <version> (commit <commit>, built <date>)
```

## 测试

```sh
go test ./...
```

分模块测试、端到端测试和 FTP 测试服务器说明见
[scripts/TESTING.md](../scripts/TESTING.md)。

浏览器扩展使用独立的 npm 工具链，构建与测试见
[lgom-extension/README.md](../lgom-extension/README.md)。

## 代码入口

托盘主进程、UI 子进程、下载引擎子进程和浏览器接力的整体关系见
[架构说明](architecture.md)。各模块职责见根 README 的文档索引。
