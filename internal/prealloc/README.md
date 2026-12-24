# 磁盘预分配（prealloc）

`internal/prealloc` 提供跨平台的下载文件磁盘预分配。

## 目的

在任何下载工作开始之前，在目标文件系统上预留**连续的物理空间**：

- 避免在下载中途才发现磁盘空间不足；
- 生成的文件是连续的（在 HDD 上减少碎片）。

## 平台实现

| 平台 | 实现 |
| --- | --- |
| Linux | `unix.Fallocate(mode=0)` 高效预留空间 |
| Windows | `syscall.SetEndOfFile` 扩展 sparse file |
| Darwin | `fcntl(F_PREALLOCATE)` + `fstore`，使用 `F_ALLOCATECONTIG` |

如果平台特定的调用失败（某些文件系统不支持），回退到 `f.Truncate(size)` 加上在
文件末尾写入 1 字节——否则在 sparse 文件系统上 `truncate` 会是一个 no-op，根本没有
真正预留空间。

## 接口

```go
func Preallocate(path string, size int64) (*os.File, error)
```

- 目标目录不存在时自动创建（0755）；
- 文件以 `O_RDWR|O_CREATE`、权限 0644 打开；
- 返回的文件句柄保持打开供调用者写入，**调用者负责 `Close`**；
- `size` 为 0 时只创建文件，不做预分配；
- 负数尺寸直接报错。

原生调用与回退都失败时返回错误，并同时报告两次失败的原因。

## 配置

设置项「下载前预分配 `.part`」控制是否启用；关闭后文件按实际写入增长。

## 测试

```sh
go test -v ./internal/prealloc/
```
