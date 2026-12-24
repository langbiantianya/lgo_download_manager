# 版本信息（version）

`internal/version` 暴露构建期元数据。

## 变量

```go
var (
    Version = "0.0.0-dev"
    Commit  = "unknown"
    Date    = "unknown"
)
```

默认值是**人类可读的开发期占位符**：未剥离符号的二进制仍然能一眼看出它是开发构建
而不是正式发布。

## 注入

打包脚本通过链接参数写入真实值：

```sh
go build -ldflags "-X lgo_download_manager/internal/version.Version=$(git describe --tags --always --dirty) \
  -X lgo_download_manager/internal/version.Commit=$(git rev-parse --short HEAD) \
  -X lgo_download_manager/internal/version.Date=$(date -u +%Y-%m-%dT%H:%M:%SZ)" .
```

Windows 用 `scripts/package_native.ps1`，Linux 用 `scripts/build_flatpak_native.sh`。

## 输出

```go
func String() string
```

渲染格式为 `<version> (commit <commit>, built <date>)`。托盘与引擎启动时都会打印
版本信息：

```text
lgdm-engine 0.0.0-dev (commit unknown, built unknown)
```

设置页的「关于」页签展示同一份信息，并提供复制按钮与检查更新入口。

手工构建也可以传入同样的链接参数，详见
[开发与构建](../../docs/development.md#版本元数据)。
