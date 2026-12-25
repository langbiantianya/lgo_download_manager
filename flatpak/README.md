# Flatpak 安装包

一条命令完成「按架构编译二进制 + 生成 Flatpak」，默认生成 x86_64 和 aarch64：

```sh
./scripts/build_flatpak.sh
./scripts/build_flatpak.sh --arch=x86_64
./scripts/build_flatpak.sh --install
```

只生成宿主架构（CI 用法）：

```sh
./scripts/build_flatpak_native.sh --arch=x86_64
./scripts/build_flatpak_native.sh --arch=aarch64
```

原生脚本不交叉编译；`--arch` 与宿主架构不符时会在预检阶段报错。

## 环境要求

| 依赖 | 说明 |
| --- | --- |
| `flatpak` / `flatpak-builder` | 构建与安装 |
| Go | 在宿主机上按目标架构以 `CGO_ENABLED=0` 构建四个二进制；`--skip-build` 可省略 |
| 目标架构 runtime 与 SDK | `flatpak install --user --arch=<架构> flathub org.gnome.Sdk//51 org.gnome.Platform//51` |
| 跨架构：`qemu-user-static` | 仅 `build_flatpak.sh` 跨架构时用于执行目标架构沙箱里的构建步骤；以 binfmt 注册为生效判据 |

二进制是纯 Go（`CGO_ENABLED=0`），不需要 C/C++ 编译器或 SDK sysroot。安装 SDK 是因为
`flatpak-builder` 与脚本的构建依赖检查需要它；只安装 Platform 无法出包。首次下载
约 1 GB。Fedora 等发行版自带的 flathub 可能过滤非本机架构 ref，需要添加未过滤
远端。

## 命令与参数

| 参数 | 默认 | 说明 |
| --- | --- | --- |
| `--arch` | `x86_64,aarch64` | 逗号分隔，接受 `amd64`/`x64`、`arm64`/`aarch64`；原生脚本只接受宿主架构 |
| `--version` | `git describe --tags --always --dirty` | 写入二进制与安装包文件名 |
| `--skip-build` | 关 | 复用已有的托盘、UI、引擎与 TUI 二进制，校验 ELF 架构 |
| `--install` | 关 | 出包后安装本机架构那份 |

## 产物

```text
dist/lgdm-<版本>-x86_64.flatpak
dist/lgdm-<版本>-aarch64.flatpak
bin/lgo_download_manager-<架构>
bin/lgdm-ui-<架构>
bin/lgdm-engine-<架构>
bin/lgdm-tui-<架构>
dist/flatpak/<架构>/build-dir/
dist/flatpak/<架构>/repo/
dist/flatpak/<架构>/state/
```

Flatpak bundle 与架构绑定，不能合并。manifest 用 `only-arches` module 把托盘
`lgo_download_manager`、独立 UI `lgdm-ui`、下载引擎 `lgdm-engine` 与终端界面 `lgdm-tui` 安装到同一个
`/app/bin`；`flatpak-builder --arch=X` 缺任一文件都会直接报错，避免串架构。

```sh
flatpak install --user dist/lgdm-<版本>-<架构>.flatpak
flatpak uninstall --user org.langbiantianya.LGDM
```

## 沙箱行为

- **开机自启**：宿主 `~/.config/autostart/lgo_download_manager.desktop` 使用
  `flatpak run org.langbiantianya.LGDM --mygo-opened-at-login`，并带
  `Icon` 与 `X-Flatpak=org.langbiantianya.LGDM`。托盘进程通过 mygo
  `App.SetOpenAtLogin` 生成条目后把沙箱内可执行路径改写为宿主可执行的 `flatpak run`。
- **配置与数据库**：`--filesystem=home` 使沙箱访问宿主家目录，
  `~/.config/lgo_download_manager` 与 `~/.local/share/lgo_download_manager` 和原生版
  共用；单实例锁保证只运行一个实例。
- **三个进程 + TUI**：托盘、`lgdm-ui` 与 `lgdm-engine` 都在同一 Flatpak 沙箱内运行，
  托盘按需拉起 UI 与引擎并支持空闲释放；`lgdm-tui` 可按需由 `lgdm tui` 启动。
- **`lgom://` 与 `.torrent`**：Flatpak 导出带
  `MimeType=x-scheme-handler/lgom;application/x-bittorrent;` 的桌面文件；宿主打开
  链接或双击 `.torrent` 时把 URL/本地路径作为参数传给主进程。
- **本地端口**：`--share=network` 让沙箱与宿主共用网络命名空间，扩展探测
  `127.0.0.1:17821` 即可发现实例。
- **托盘**：`--socket=session-bus`；GNOME 需要 AppIndicator 扩展才显示图标。
- **路径**：`--filesystem=home` 与 `host` 暴露宿主文件，但沙箱 `/tmp` 是私有
  tmpfs，因此 manifest 额外授权 `--filesystem=/tmp`，避免任务保存到 `/tmp` 后随
  沙箱退出丢失。

## 已知限制

- GNOME 托盘依赖 AppIndicator 扩展。
- 产物是未签名单文件 bundle，没有仓库签名或 OSTree remote 发布流程。
- x86_64 上构建 aarch64 需要 qemu；原生 aarch64 机器不需要 qemu。
- 两个架构可以并存于用户安装；`flatpak run` 默认本机架构，可用
  `flatpak run --arch=aarch64` 指定另一个。

## 排错

| 现象 | 原因 / 处理 |
| --- | --- |
| `本机无法执行 aarch64 的构建步骤` | 安装 `qemu-user-static`，确认 binfmt 为 enabled |
| `缺少 aarch64 的构建依赖 runtime/...Sdk...` | 按脚本提示安装目标架构 SDK 与 Platform；只装 Platform 不够 |
| `未发现用于 "flathub" 的远程引用` | 发行版 flathub 被过滤；添加 `https://dl.flathub.org/repo/flathub.flatpakrepo` 后用未过滤远端安装 |
| ELF 架构与目标不符 | 删除 `bin/` 下错误架构的旧文件，或去掉 `--skip-build` 重编 |
| `create: 'lgo_download_manager' not found` | 先不带 `--skip-build` 构建 |
| 缺少 `lgdm-engine`、`lgdm-ui` 或 `lgdm-tui` | 先不带 `--skip-build` 重新构建四个二进制 |
| AppStream 校验失败 | 检查 `flatpak/org.langbiantianya.LGDM.metainfo.xml` |
