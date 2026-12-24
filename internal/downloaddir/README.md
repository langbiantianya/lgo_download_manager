# 默认下载目录（downloaddir）

`internal/downloaddir` 解析当前用户的默认下载目录。

## 接口

```go
func Default() string
```

回退顺序：

1. 平台系统配置的下载目录（Windows Known Folder / Linux XDG / macOS 下载目录）；
2. `~/Downloads`；
3. `.`（当前目录）。

拿到目录后会 `filepath.Clean` 归一。

## 平台差异

| 平台 | 实现 |
| --- | --- |
| Windows | Known Folder API |
| Linux | XDG 用户目录配置 |
| 其它 | `~/Downloads` |

## 使用方

设置页「默认保存目录」的初值。设置项本身**不允许为空**——空目录会让下载直接失败，
不如给一个必然存在的路径。

## 测试

```sh
go test -v ./internal/downloaddir/
```
