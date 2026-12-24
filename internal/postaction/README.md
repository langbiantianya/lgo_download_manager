# 下载完成后动作（postaction）

`internal/postaction` 在任务完成后执行用户配置的桌面动作。

## 支持的动作

| 动作 | 说明 |
| --- | --- |
| `open_file` | 打开下载完成的文件 |
| `open_folder` | 打开保存目录 |
| `run_script` | 运行用户指定的脚本 |
| `play_sound` | 播放提示音 |
| `exit_app` | 退出程序 |
| `shutdown` | 关机 |

取值定义在契约层 `api.AllPostDownloadActions()`，`ParseAction` 负责归一：未知值按
「无动作」处理。

## 接口

```go
type Config struct {
    Action string
    Script string
}
type Hooks struct {
    OnExit func()
}
```

`Hooks.OnExit` 是进程级动作，由托盘主进程注入（`exit_app` 与 `shutdown` 需要进程
级的处理能力）。

## 去重

`Tracker` 负责去重完成事件：同一个任务只触发一次后续动作。BT 任务在「下载完成」
和「做种结束」两个时刻都会到达完成态，没有去重就会重复执行动作——比如连续弹两次
提示音，或连续关机两次。

## 平台差异

| 动作 | Windows | 其它平台 |
| --- | --- | --- |
| 打开文件/文件夹 | Shell 关联 | `xdg-open` |
| 提示音 | 系统提示音 | 系统提示音 |
| 关机 | 系统命令 | 系统命令 |

平台实现拆在 `platform_windows.go` 与 `platform_unix.go`。

## 可测试性

打开文件、打开目录、播放提示音、关机这些动作都抽成**可替换的包级变量**
（`openFileFn`、`openDirFn`、`playSoundFn`、`shutdownFn`、`runCommand`），测试
可以替换它们而不真正启动外部程序。

## 测试

```sh
go test -v ./internal/postaction/
```

覆盖动作归一、完成事件去重与参数展开。
