# 系统托盘（tray）

`internal/tray` 提供系统托盘（mygo 的 StatusNotifierItem / Win32 托盘）。

托盘运行在托盘主进程中：UI 子进程关闭或崩溃不影响托盘，菜单可随时重新拉起 UI。

## Linux 上的实现

Linux 上 mygo 把图标当作 `org.kde.StatusNotifierItem` 直接挂在会话总线上，菜单是
`com.canonical.dbusmenu`，全程不经过 GTK 控件。但 mygo 的 `App` 仍要
`gtk_init_check` 才能「就绪」，而 `NewTray` 只能在就绪后创建。

因此**托盘主进程的主 goroutine 必须交给 mygo 的事件循环**（见 `main.go`）——这是
托盘能在 Linux 桌面上正常出现的前提，不是风格问题。

## 图标

三档尺寸的 PNG 通过 `go:embed` 内嵌：

```go
//go:embed assets/tray-22.png
//go:embed assets/tray-32.png
//go:embed assets/tray-64.png
```

mygo 的 `TrayOptions.Icon` 统一收 PNG 字节，Windows 不再需要 `.ico` 的临时文件
（旧实现用 `LoadImageW` 落盘 `.ico`）。

图标按状态切换（空闲 / 下载中 / 失败），ToolTip 展示下载数量与实时速度或失败数量。

## `Callbacks`

mygo 在主线程上派发菜单点击，**回调里不要做阻塞操作**：

| 回调 | 触发时机 |
| --- | --- |
| `Open` | 点击「显示窗口」——只负责拉起/显示 UI 子进程 |
| `NewTask` | 点击「新建任务」 |
| `PauseAll` / `ResumeAll` | 暂停 / 恢复全部任务 |
| `LimitEnabled` / `ToggleLimit` | 全局限速开关的状态查询与切换 |
| `Settings` | 点击「设置」 |
| `Quit` | 点击「退出」——调用方负责结束托盘进程并回收子进程 |

限速开关只切换全局限速的**启用状态**，限速数值持久化保留；与设置页「启用限速」
共用同一套语义（见 `internal/limitswitch`）。

## 通知

托盘主进程订阅引擎事件流，任务完成/失败时发送系统桌面通知（可由设置关闭）。
