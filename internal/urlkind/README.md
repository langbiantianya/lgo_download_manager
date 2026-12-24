# URL 分类工具（urlkind）

`internal/urlkind` 收纳与传输协议无关的纯 URL 助手：协议判定、BitTorrent 资源识别、
以及 BT 任务目录名推导。

这些函数过去散落在 `internal/protocol` 与 `internal/scheduler` 里，而 UI 也需要用到
它们。抽到这里之后 UI 与业务侧共享同一份实现，且本包**不依赖任何其它内部包**，
可以被任意层安全引用。

## 协议判定

```go
func DetectKind(raw string, hint ProtocolKind) (ProtocolKind, error)
```

| 输入 | 结果 |
| --- | --- |
| `http://` / `https://` | `HTTP` / `HTTPS` |
| `ftp://` | `FTP` |
| `webdav://` / `dav://` | `WEBDAV`（底层由 HTTP 实现） |
| `magnet:` | `BT`（磁力链接） |
| `.torrent` 路径或 URL | `BT` |
| 其它 | `HTTP`（按 HTTP 处理并交给探测环节判定） |

`webdav://` 会被改写为 `https://` 以兼容部分 NAS 固件，但仍保留独立的代码路径。
`hint` 用于调用方已经知道协议的场景（例如普通 HTTP 响应实际返回了 `.torrent` 内容
时，转成 BT 任务）。

## BitTorrent 识别

| 符号 | 作用 |
| --- | --- |
| `IsBitTorrent(raw)` | 是否是 BT 资源（磁力链接或种子文件） |
| `detectBitTorrent(raw)` | 内部判定，返回协议与是否为 BT |
| `IsTorrentContentType(contentType)` | 依据 Content-Type 判断是否为种子内容 |
| `LooksLikeTorrentName(name)` | 文件名是否像种子文件 |

`IsTorrentContentType` 用于「普通 HTTP 响应实际是 `.torrent`」的场景：此时任务自动
转为 BT。

## 路径与命名

| 符号 | 作用 |
| --- | --- |
| `LocalPath(raw)` | 从 URL 中提取本地路径 |
| `MagnetName(raw)` / `MagnetInfoHash(raw)` | 磁力链接的显示名与 infohash |
| `TorrentNameFromPath(raw)` | 本地种子文件名 |
| `SafeDirName(name, fallback)` | 清理出可用的目录名 |
| `BittorrentDefaultDir(rawURL)` | BT 任务的默认保存目录名推导 |
| `ResolveURL(raw, kind)` | 按协议修正 URL 形态 |

`BittorrentDefaultDir` 的推导顺序：`dn` 参数 → infohash 前缀 → 种子文件名。

`urlScheme` 区分 URL scheme 与 Windows 盘符路径（`C:\...`），避免把盘符当成 scheme
解析。

## 测试

```sh
go test -v ./internal/urlkind/
```

协议判定的各种输入形态、BT 识别、目录名推导与非法字符清理。
