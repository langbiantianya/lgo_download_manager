# 磁盘容量统计（diskstat）

`internal/diskstat` 读取某个路径所在文件系统的可用空间与总容量。

## 为什么单独成包

两个原因：

1. **平台实现只依赖 syscall，不碰 cgo**，因此可以被交叉编译检查
   （`GOOS=darwin/windows go build ./internal/diskstat/`）。UI 包因为依赖
   mygo 的图形绑定没法这样检查——而本包曾经在 macOS 上编译不过
   （`Statfs_t.Bsize` 在 darwin 是 `uint32`、在 linux 是 `int64`），正是缺这道
   交叉编译检查才漏到发布前的。
2. 平台差异（`Statfs` vs `GetDiskFreeSpaceExW`）与 UI 无关，放在 UI 包里只会让
   窗口代码掺进系统调用的细节。

## 接口

```go
func Usage(path string) (free, total int64, err error)
```

| 平台 | 实现 |
| --- | --- |
| Linux / POSIX | `syscall.Statfs(2)` → `Bavail` / `Blocks` × `Bsize` |
| Windows | `GetDiskFreeSpaceExW` → `FreeBytesAvailable` / `TotalNumberOfBytes` |

`path` 不存在时返回错误，调用方负责展示「不可用」。

## 使用方

- 桌面端状态栏显示磁盘占用（文案 + 200×4 的进度条）；
- 远程服务的 `GET /disk` 端点报默认保存目录所在卷的容量——**只报容量，不报路径**。

## 测试

```sh
go test -v ./internal/diskstat/
```
