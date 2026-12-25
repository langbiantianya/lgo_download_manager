# lgom:// URL 协议

URL 格式：

```text
lgom://download?url=<encoded>
  [&name=<encoded>[&ua=<encoded>[&headers=<encoded>[&cookies=<encoded>]]]]
```

只有 `url` 必填。Windows 安装包注册：

```text
"<install>\lgdm.exe" "%1"
```

Linux 通过 `.desktop` 的
`MimeType=x-scheme-handler/lgom;application/x-bittorrent;` 注册协议与种子文件类型；
Flatpak 会把同一份桌面文件导出给宿主，并在导出的 `Exec` 中使用
`flatpak run … @@u %u @@`，让 `%u` 作为位置参数传给主进程。

## 冷启动与单实例转发

没有实例运行时，系统启动的新进程就是主实例，自己处理 URL。已有实例运行时，
新进程通过 Windows 命名管道或其它平台的 Unix socket 把 URL 转交给主实例，然后
退出。主实例刚退出导致转发失败时，新进程以非零状态结束并打印原因。

`--open-url` 和位置参数都支持 `lgom://` URL、本地 `.torrent` 路径、`file://` 种子
地址、磁力链接与 HTTP `.torrent` 链接。多个 URL 会逐个转发，首个失败不会丢弃后续
URL；本地路径在转发前会规范化为绝对路径。

单实例转发通道也承载 TUI 的 `--ensure-engine` 请求：请求已运行的主实例按需拉起
下载引擎（帧字段 `ensure_engine`），命令本身随后退出。

## 支持的下载来源

`url` 不限下载协议。支持 HTTPS、FTP、WebDAV，也接受 URL 编码后的磁力链接：

```text
lgom://download?url=magnet%3A%3Fxt%3Durn%3Abtih%3A…
```

以及 HTTP `.torrent` 链接和本地种子路径。BT URL 会进入「新建任务」对话框并切换
为保存目录语义。

默认通过 UI 确认后加入下载；`--no-gui` 下直接 Add + Start。登录自启标记只标记
本次启动，初始窗口显隐由「启动时最小化到托盘」设置控制。
