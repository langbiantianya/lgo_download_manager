# Fyne → mygo 原生 UI 迁移

日期：2026-12-10
目标：删掉唯一剩余 cgo 依赖（Fyne 的 `go-gl`/`glfw`），使
`CGO_ENABLED=0` 成立，从而根除 flatpak 构建里 SDK sysroot / gcc wrapper /
`libatomic_asneeded` 垫片这一整套机制。

## 已核实的事实（不是推断）

1. **cgo 的唯一来源是 Fyne。** 用 `CGO_ENABLED=0 go build` 跑
   `internal/` 下 25 个非 UI 包（含 `internal/bittorrent`）全部通过。
2. **BT 不需要额外 build tag。** `github.com/anacrolix/torrent v1.65.0` 的
   `utp.go` 走 `github.com/anacrolix/go-utp`，后者在
   `libutp.go` 上带 `//go:build cgo && !purego && !purego_utp`，
   cgo 关闭时自动退到纯 Go 实现。`internal/bittorrent/bittorrent.go` 里
   "保留 C++ 那套"的注释已过时，`disable_libutp` 这个 tag 在当前依赖版本里
   根本不存在。
3. **mygo 构建期零 C 依赖。** `mygo v1.0.0-beta.10` 在
   `CGO_ENABLED=0` 下 amd64 / arm64 都编得过（实测，`go list -deps` 零 cgo 包）。
   模块要求 `go 1.27.3`，本仓库是 `go 1.27.4`，匹配。
4. **mygo 的 Linux 原生 UI 运行时需要 GTK4。** 通过 purego dlopen：
   `libgtk-4.so.1`、`libglib-2.0.so.0`、`libgio-2.0.so.0`、
   `libcairo.so.2`、`libgdk_pixbuf-2.0.so.0`、`libpango-1.0.so.0`
   （`internal/linux/ffi.go`）。
5. **mygo 托盘在 Linux 上不经过 GTK 控件**：图标是
   `org.kde.StatusNotifierItem`，菜单是 `com.canonical.dbusmenu`，直接挂在
   会话总线上（`internal/linux/tray.go`）。但 `NewTray` 要求
   `App.IsReady()`，而 `App.Run` 里会先 `gtk_init_check()`。
6. **真实迁移面比原估小得多。** 真正 import `fyne.io/fyne/v2*` 的只有
   `internal/ui` 下 11 个生产文件（约 4,400 行）+ 13 个测试文件（约 2,940 行）。
   `internal/tray` 原本只依赖 `fyne.io/systray`，已单独迁移完。

## 已定决策

- **flatpak 基础运行时改为 `org.gnome.Platform`**（对应分支与
  `org.gnome.Sdk`）。理由：GNOME 运行时自带 GTK4 / pango / cairo /
  pixbuf，manifest 只改 `runtime` 与 `sdk` 两行。
- **托盘留在业务主进程**（保持"UI 子进程崩溃不影响托盘"）。代价：业务进程
  从此需要显示会话与 GTK4；无显示时降级为无托盘运行（见下）。

## 已完成

- `internal/tray`：`fyne.io/systray` → `mygo.NewTray` / `mygo.Menu`。
  菜单文案走 mygo i18n 生成的 `locales.*`（原先走 `ilocale`，现已整体替换，
  见文末「多语言」一节），`Reload()` 改为"用新语言重建菜单再 `SetMenu`"
  （`MenuItem` 只有 `SetLabel`，没有 `SetToolTip`，就地改刷不了 tooltip）。
  Windows 不再需要把 `.ico` 落到临时文件：`TrayOptions.Icon` 统一收 PNG。
- `main.go`：主 goroutine 交给 `mygo.App.Run()`，托盘在
  `mygo.App.WhenReady` 里创建；退出通道从"发送 `os.Signal`"改为"一次性
  `close`"，因为主 goroutine 与收尾 goroutine 要同时被唤醒；收尾抽成
  `shutdown()` + `sync.Once`，落盘完成后再 `mygo.App.Quit()`。
  `App.Run` 返回错误（无显示 / 缺 GTK4）时退回"只有信号能退出"的无托盘模式。
- `go.mod` 引入 `github.com/egoist/mygo v1.0.0-beta.10`
  （`purego` 随之升到 v0.11.1）。
- 验证：`go build ./...`、`go vet ./...`、`go test ./...` 全通过；
  真实会话里 `--no-gui` 启动打出 `tray: ready`，SIGTERM 走优雅收尾。

## 当前进度（2026-12-10 第三批：生产代码全部迁完）

`internal/ui` 下**再无任何 fyne 导入**，`go build ./...` 与
`CGO_ENABLED=0 go build ./...` 都通过——最初的目标已经达成。

已完成的 11 个生产文件：

- `dialog.go`：`mygo.Dialog.Message`（会阻塞，包进 goroutine），确认框
  按钮改为 `[]string{confirmText, cancel}` + `CancelButton: 1`。
- `details_window.go`：`map[string]*mygo.Window`，`RequestFocus()` →
  `Show()` + `Focus()`，`SetOnClosed` → `OnClosed`。
- `icons.go` + `assets/icons/*.svg`：图标改用 Lucide v1.89.0（ISC）资产，
  不再手画；`ui.Icon` 负责按文字颜色着色。
- `task_row.go`：信号驱动的行；算值（`computeValues` → `rowValues`）与
  写信号（`apply`）分离，因为 mygo 不允许在视图体里写信号。
- `task_list.go`：`ui.List(items, keyFn, rowFn)`，条目是
  `*ui.Signal[[]*api.Task]`；进度事件只写该行信号、不动条目信号。
- `main_window.go`：`ui.Toolbar` + `ui.Sidebar`（条目 ID 即筛选值）
  + `ui.ProgressBar`（替换自绘 `diskBar`）；`ui.Show` 切换主视图/设置页；
  筛选联动改用 `ui.Watch`（apply 里才允许写信号）。
- `child.go`：`mygo.NewWindow` + `ui.View(m.view)`；控制回调里建窗口的地方
  用 `mygo.App.WhenReady` 代替代 Fyne 的 `fyne.Do`。
- `add_task_dialog.go` / `settings_dialog.go` / `bt_details.go` /
  `chunk_details.go` / `piece_mosaic.go`：分别改成 mygo 表单、页签、
  轮询写信号、`Element.Draw` 自绘。

关键踩坑（mygo 有运行时诊断，会直接打印到日志）：

- **不能在视图体 / 记忆值 / effect 里写信号**。`task_list.view()` 里原本调了
  `applyLanguage()` 与 `refresh()`，启动即被 mygo 报出；改为首屏数据在
  `NewMainWindow`（视图之外）算一次，视图只读。
- **`TextInput.OnChange` 是 `func()`**，没有参数；值从信号里 `Peek()`。
- **`CloseEvent` 的拦截方法是 `PreventDefault()`**，不是 `Prevent()`。
- **`style` 包与 `taskRowSignals` 的接收者 `s` 冲突**，该文件里把样式包
  别名改成 `st`。

验证：`go build ./...`、`CGO_ENABLED=0 go build ./...` 均 rc=0；
真实会话里守护进程 + mygo UI 子进程同时存活、`tray: ready`、SIGTERM 优雅退出、
mygo 信号诊断 0 条。遗留：GTK 自身偶发 `Gtk-CRITICAL: gtk_widget_get_parent`
断言（成对出现，不影响运行）。

## 剩余工作

### 批次 1：`internal/ui` 基础设施

| 文件 | 行数 | 迁移要点 |
| --- | --- | --- |
| `dialog.go` | 83 | Fyne `dialog.Show*Dialog` → `ui.Dialog` / `mygo.Dialog`；回调签名 `func(bool)` 要重新对齐成 mygo 的确认/取消回调 |
| `child.go` | 115 | UI 子进程入口与生命周期：`fyne.io/fyne/v2/app` → `mygo.App.Run` |
| `details_window.go` | 60 | 详情窗口骨架 → `mygo.NewWindow` + `ui.View` |

### 批次 2：主窗口与任务列表（最大一块）

| 文件 | 行数 | 迁移要点 |
| --- | --- | --- |
| `main_window.go` | 631 | `container.Split`/`Toolbar` → `ui.Split`/`ui.Row`；状态刷新从 Fyne binding 改成 `ui.NewSignal` |
| `task_list.go` | 540 | `widget.List` 虚拟列表 → mygo 的 list（`ui` 包有 1M 行级别的虚拟列表基准）；选中/刷新语义要逐条对齐 |
| `task_row.go` | 544 | `widget` 组合 → `ui.Row` + `s.Attr` 样式；进度条 → `ui.Scaling`/`ui.BorderGradient` |
| `piece_mosaic.go` | 229 | `canvas.Raster`/`image` 自绘 → `ui.NewCanvas` + 自定义 painter |

### 批次 3：对话框与详情

| 文件 | 行数 | 迁移要点 |
| --- | --- | --- |
| `add_task_dialog.go` | 600 | `widget.Entry`/`Select`/`Check` → mygo 表单控件；BT 变体走同一套 |
| `settings_dialog.go` | 732 | `widget.Form` → `ui.Form`；六语言下拉、`rpc_transport` 单选要保留现有取值 |
| `chunk_details.go` | 503 | 分片表 + 进度 → mygo table / 虚拟列表 |
| `bt_details.go` | 403 | peer/tracker 列表 → 同上 |

### 批次 4：测试与清理

- 13 个测试文件（约 2,940 行）从 `fyne.io/fyne/v2/test` 迁到
  `ui.NewTester` / `ui.NewTesterWith`（mygo 自带无头 UI 测试器）。
- 删 `fyne.io/fyne/v2`、`fyne.io/systray`、`go-gl/gl`、`go-gl/glfw`
  及其间接依赖；`go mod tidy` 后确认 `go list -deps` 里没有 cgo 包。
- `CGO_ENABLED=0 go build ./...` 必须整体通过。

### 批次 5：打包侧收尾

已完成：

- `org.langbiantianya.LGDM.yml` 的 `runtime`/`runtime-version`/`sdk` 已改成
  `org.gnome.Platform` / `51` / `org.gnome.Sdk`。
- CI 的两个 flatpak job 改成装 `org.gnome.Sdk//51 org.gnome.Platform//51`。
- 两条脚本注释里的手工安装命令同步改掉。

剩余（必须等 cgo 真正关掉再做）：

- `scripts/build_flatpak_native.sh` / `scripts/build_flatpak.sh`：
  `prepare_toolchain` 的 sysroot、`cc-<arch>.sh` 包装脚本、
  `libatomic_asneeded` 垫片全部不再需要，整段删除；构建退化成
  `CGO_ENABLED=0 GOARCH=<arch> go build`。
- CI 里的 SDK 安装步骤随之删掉（连 `build-essential` / `pkg-config` 一起）。

## 风险

- **无显示会话的降级路径**：业务进程现在要 `gtk_init_check` 成功才有托盘。
  systemd / ssh 下启动会走"无托盘"分支，日志有
  `tray: mygo app unavailable`。这是选定"托盘留在守护进程"的已知代价。
- **mygo 是 beta**：`v1.0.0-beta.10`，API 仍可能变；`uimigrate` 工具是给
  mygo 自己 0.x→1.0 用的，帮不上 Fyne 迁移。
- **托盘图标外观**无法用自动化验证，需要在真实桌面上人工看一眼
  （Linux 走 SNI，GNOME 需要 AppIndicator 扩展才显示）。

## 多语言：改用 mygo 官方 i18n

`internal/ilocale`（go-i18n v2 + 6 份 YAML）已整体删除，改用
`github.com/egoist/mygo/i18n`：

- 目录：`locales/<lang>.json`（ARB，源语言 `zh-Hans`，共 6 种语言），
  由 `mygo.json` 的 `{"i18n":{"dir":"locales","source":"zh-Hans"}}` 声明。
- 生成：`go run github.com/egoist/mygo/cmd/mygo generate .` 产出
  `locales/catalog_gen.go`，每条文案对应一个导出函数
  （`locales.MainToolbarNew()`、`locales.TaskRowDeleteConfirm(name string)`）。
  该生成器要从一个带完整依赖的临时模块里跑，直接在本仓库 `go run` 会缺
  `go.digitalxero.dev/rpm` 的 go.sum。
- 生成函数走 `i18n.Say`，在视图体里调用会随语言变化自动重排，不需要
  「切语言 → 重建界面」。
- 语言切换统一走 `mygo.App.SetLocale(tag)`，空字符串表示「跟随系统语言」。
  `store.Settings.Language` 只存用户显式选择，不再自己探测 OS 语言——
  原来 `jeandeaual/go-locale` 的职责由 mygo 接管，该依赖已从 go.mod 移除。
- 托盘在 `mygo.App.OnLocaleChanged` 里重建菜单（`SetLocale` 是投递到主线程
  的，紧接着调 `tray.Reload()` 可能还读到旧语言）。
- 测试里没有 mygo App，用官方的 `i18n.SetLocaleFunc` 注入当前语言
  （见 `internal/ui/locale_test.go` 的 `setTestLocale`）。

验证：`go build ./...`、`go vet ./...`、`go test -count=1 ./...`（32 包全 ok）、
`CGO_ENABLED=0 go build ./...` 均通过；真实会话起 UI 子进程无 i18n 相关报错。
