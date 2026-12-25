# 持续集成

四个工作流分别负责代码检查、桌面端和浏览器扩展产物：

| 工作流 | job | runner | 脚本 / 命令 | 产物 |
| --- | --- | --- | --- | --- |
| `ci.yml` | `portability` | `ubuntu-24.04` | `CGO_ENABLED=0 go build` | 纯 Go 跨平台编译检查 |
| `ci.yml` | `test` | `ubuntu-24.04` | `go test ./...`、`go test -race` | 单元、契约与竞态测试 |
| `ci.yml` | `proto-sync` | `ubuntu-24.04` | `scripts/gen_proto.sh` + `git diff` | protobuf 生成物同步检查 |
| `windows.yml` | `windows-x64` | `windows-latest` | `scripts/package_native.ps1 -Arch x64` | x64 MSI/EXE |
| `windows.yml` | `windows-arm64` | `windows-11-arm` | `scripts/package_native.ps1 -Arch arm64` | arm64 MSI/EXE |
| `linux.yml` | `flatpak-x86_64` | `ubuntu-24.04` | `scripts/build_flatpak_native.sh --arch=x86_64` | x86_64 Flatpak |
| `linux.yml` | `flatpak-aarch64` | `ubuntu-24.04-arm` | `scripts/build_flatpak_native.sh --arch=aarch64` | aarch64 Flatpak |
| `linux.yml` | `linux-packages` | `ubuntu-24.04` | `scripts/package_linux.sh --arch x86_64\|aarch64\|armv7` | x86_64 / aarch64 / armv7 `.deb` / `.rpm` / Arch 包 |
| `linux.yml` | `loong64-packages` | `ubuntu-24.04` | `scripts/package_loong64.sh --world old\|new` | LoongArch `.deb` / `.rpm`（旧世界 ABI 1.0、新世界 ABI 2.0），新世界额外提供 Arch 包 |
| `extension.yml` | `extension-chrome` | `ubuntu-latest` | `npm run package:chrome` | Chrome zip/crx |
| `extension.yml` | `extension-firefox` | `ubuntu-latest` | `npm run package:firefox` | Firefox zip/xpi |

Windows 与 x86_64/aarch64 Flatpak 在原生架构 runner 上构建，不做交叉编译；
Linux 安装包（`.deb` / `.rpm` / Arch）与龙芯 LoongArch 包在 x86_64 runner 上
以纯 Go 交叉编译（支持 x86_64、aarch64、armv7）。打包产物作为 artifact 上传
并保留 30 天；只有 `v*` tag 会运行 release job，把全部 artifact 汇总发布到
GitHub Release。`ci.yml` 与 `linux.yml` 的触发条件相同：push 到 `master`、
`v*` tag、PR 和手动 `workflow_dispatch`。

## 代码检查（ci.yml）

`ci.yml` 只跑不产出安装包的检查，与 `linux.yml` 的打包/发布任务分开：

- `portability`：确认整棵树在 `CGO_ENABLED=0` 下可交叉编译到
  linux / darwin / windows × amd64 / arm64。
- `test`：全量 `go test ./...`，以及契约、边界、RPC、UI 等包的 `go test -race`。
- `proto-sync`：固定版本的 buf / protoc 插件重新生成 protobuf，确认
  `internal/rpc/grpcx/pb` 与 `proto/lgdm/v1/lgdm.proto` 同步。

## 原生脚本与交叉脚本

| | `package.ps1` / `build_flatpak.sh` | `package_native.ps1` / `build_flatpak_native.sh` |
| --- | --- | --- |
| 目标架构 | 可一次生成多个，允许交叉 | 只生成宿主架构 |
| Linux 额外依赖 | 跨架构时需要 qemu | 无 |
| 架构校验 | 有 | 有，预检即拒绝不匹配 |

桌面端三个二进制均为纯 Go（`CGO_ENABLED=0`）。Flatpak 构建需要目标架构的 SDK
作为 `flatpak-builder` 构建环境，但不再用它生成 sysroot，也不需要 C/C++ 编译器。
Linux 的 `.deb` / `.rpm` / Arch 包由 `scripts/package_linux.sh` 按 `--arch`
交叉编译并封装，不依赖目标架构的构建环境。

## Windows 构建

桌面端是纯 Go（`CGO_ENABLED=0`），Windows job 不需要任何 C/C++ 工具链，直接运行
`scripts/package_native.ps1` 编译并出包。`windows-11-arm` 不带 winget，所以 WiX
使用 RID 无关的 .NET 工具包；Inno Setup 已预装。

## Linux SDK 安装

CI 用 `sudo flatpak remote-add` / `sudo flatpak install` 把 runtime 和 SDK 装进
系统安装 `/var/lib/flatpak`：

- 普通用户没有 `ConfigureRemote` 权限，不加 sudo 会报
  `Flatpak system operation ConfigureRemote not allowed for user`。
- 脚本中的 `flatpak info` 和 `flatpak-builder` 默认按系统安装解析，用户安装中的
  SDK 找不到。

flathub 使用 `https://dl.flathub.org/repo/flathub.flatpakrepo` 的未过滤 URL，
因为 Fedora 等发行版自带 flathub 可能拿不到 arm64 ref。

## Linux 安装包（x86_64 / aarch64 / armv7：deb / rpm / Arch）

`linux.yml` 的 `linux-packages` 矩阵在 `ubuntu-24.04` 上运行
`scripts/package_linux.sh`，以 `CGO_ENABLED=0` 交叉编译三个二进制并一次生成
三种安装包：

| arch | Go | deb 架构 | rpm 架构 | Arch 架构 | 产物 |
| --- | --- | --- | --- | --- | --- |
| x86_64 | amd64 | amd64 | x86_64 | x86_64 | `lgdm-<版本>-amd64.deb`、`lgdm-<版本>-x86_64.rpm`、`lgdm-<版本>-1-x86_64.pkg.tar.zst` |
| aarch64 | arm64 | arm64 | aarch64 | aarch64 | `lgdm-<版本>-arm64.deb`、`lgdm-<版本>-aarch64.rpm`、`lgdm-<版本>-1-aarch64.pkg.tar.zst` |
| armv7 | arm（`GOARM=7`） | armhf | armv7hl | armv7h | `lgdm-<版本>-armhf.deb`、`lgdm-<版本>-armv7hl.rpm`、`lgdm-<版本>-1-armv7h.pkg.tar.zst` |

deb 缺失 `dpkg-deb` 时脚本回退到 `ar` + `tar` + `xz`；rpm 使用 `rpmbuild
--target`；Arch 包使用 `tar --zstd` 手工封装，内部生成标准 `.PKGINFO`、
`.MTREE` 与 `.INSTALL`。产物上传为 `lgdm-linux-x86_64` /
`lgdm-linux-aarch64` / `lgdm-linux-armv7`。

## 龙芯 LoongArch（deb / rpm / Arch）

`linux.yml` 的 `loong64-packages` 矩阵在 `ubuntu-24.04` 上运行
`scripts/package_loong64.sh`（转发到 `scripts/package_linux.sh --arch loong64`），
分别用龙芯官方 Go 工具链以 `GOOS=linux GOARCH=loong64 CGO_ENABLED=0` 交叉编译
三个二进制：

| world | ABI | Go 工具链 | deb 架构 | rpm 架构 | Arch 架构 | 产物后缀 |
| --- | --- | --- | --- | --- | --- | --- |
| old | 1.0 | go1.27.5-abi1.0 | loongarch64 | loongarch64 | 不提供 | abi1.0（仅 deb/rpm） |
| new | 2.0 | go1.27.1-abi2.0 | loong64 | loongarch64 | loong64 | abi2.0（deb/rpm）+ Arch 包 |

工具链压缩包下载后缓存在 `.tools/loong64-go/<world>/`（CI 用 `actions/cache`）。
工具链本身是 linux-amd64 构建，所以 job 固定使用 x86_64 runner。脚本用
`readelf` 校验三个二进制均为 LoongArch，且 ELF Flags 分别为旧世界的 `OBJ-v0`
或新世界的 `OBJ-v1`。

新世界工具链是 Go 1.27.1，低于 `go.mod` 与 `mygo` 的版本下限。脚本会先用宿主机
Go 在临时副本中执行 `go mod vendor`，再把 `go.mod` 与 `vendor/modules.txt` 中的
语言版本标注下调到 1.27.1，然后用龙芯工具链以 `-mod=vendor` 编译；工作区的
`go.mod` 不会被修改。

产物上传为 `lgdm-loong64-old` / `lgdm-loong64-new`。deb/rpm 文件名形如
`lgdm-<版本>-<架构>-abi<ABI>.{deb,rpm}`；新世界 Arch 包为
`lgdm-<版本>-1-loong64.pkg.tar.zst`（Arch Linux LoongArch 是新世界 ABI 2.0，
旧世界不提供 Arch 包）。`v*` tag 时全部包与其他平台产物一起发布到 Release。

## 已知限制

- `ubuntu-24.04-arm` 和 `windows-11-arm` 这两个 arm64 runner 只在公开仓库可用。
  仓库转私有后需要改回 x64 runner,Windows 侧用 `scripts/package.ps1` 交叉出包。
- Windows arm64 job 尚未在 CI 真实运行；首次运行就是验证。
- Linux x86_64 Flatpak job 与本地原生脚本路径一致，已实测。
- Linux `.deb` / `.rpm` / Arch 包与龙芯包已在 x86_64 本地验证包结构、元数据和
  ELF 架构/ABI，但尚未在对应目标架构的发行版或龙芯系统上实际安装运行。
- 扩展包版本号取 tag 去掉 `v`。`CHROME_EXTENSION_KEY`、`AMO_API_KEY`、
  `AMO_API_SECRET` 的语义见 [扩展 README](../../lgom-extension/README.md)。
