# 全局限速开关（limitswitch）

`internal/limitswitch` 提供全局限速开关（托盘菜单「启用限速」与设置页开关共用）
的语义。

## 关键语义

**限速配置与限速开关是两回事**：

- 限速数值（`DownloadLimitKiB` / `UploadLimitKiB`）是**持久化配置**；
- 开关（`LimitEnabled` / `limit_enabled`）只决定**是否应用**这些配置。

`Enabled` / `SetEnabled` / `Toggle` 只切换标志位，**不改动限速数值**。用户在托盘
菜单里临时关掉限速，之前设的 512 KiB/s 仍然留着；重新打开开关立刻恢复。

这不是实现上的偷懒，而是刻意的设计：限速开关常常是「临时不想被 BT 占满带宽」
的快捷操作，如果它顺手把数值清零，用户下次想开回来就得重新输一遍。

## 接口

```go
func Enabled(s api.Settings) bool
func SetEnabled(s api.Settings, on bool) api.Settings
func Toggle(s api.Settings) api.Settings
```

三个函数都只操作 `api.Settings` 快照，返回新的快照，不直接改全局状态——调用方
（托盘主进程、UI）负责把结果持久化。

## 运行期生效路径

设置保存后，`appservice.applyToScheduler` 调用
`scheduler.EffectiveGlobalDownload/UploadLimitKiB`：

- 开关关闭时返回 **0**，即该方向不限速；
- 关闭时限速数值不下发给调度器，**时段限速表也不下发**。

旧库补列时按已有的限速数值回填 `limit_enabled=1`，避免升级后限速突然失效。

## 测试

```sh
go test -v ./internal/limitswitch/
```

覆盖开关的三态切换与「切换后限速数值不变」这一不变量。
