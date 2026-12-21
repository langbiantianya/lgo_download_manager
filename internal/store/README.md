# 任务存储

`internal/store` 使用 SQLite 保存任务、设置、分片状态和 BT 元数据。数据库固定为
`<config>/lgdm.sqlite`，与日志位于同一运行时目录。任务状态字段如下：

| 字段 | 持久化 | 说明 |
| --- | --- | --- |
| Chunk ranges | 是 | 引擎实际下发的分片布局 |
| Chunk progress | 是 | 每个分片自起始的字节偏移 |
| Total / downloaded | 是 | 累计字节计数 |
| Status | 是 | `Pending` / `Downloading` / `Seeding` / `Paused` / `Completed` / `Failed` / `FileLost` |
| Error message | 是 | 失败原因 |
| Priority / sched_policy | 是 | 调度优先级（0 普通 / 1 高 / 2 紧急）与排序策略 |
| `group` | 是 | 可选任务分组/分类名，供侧边栏分组筛选与导入导出使用 |
| `scheduled_start_at` / `scheduled_stop_at` | 是 | 单次定时开始/暂停时间；触发后清空 |
| `download_limit_kib` / `upload_limit_kib` | 是 | 单任务限速（KiB/s，0 表示不限速） |
| `mirrors` | 是 | 用户手填的镜像源列表（JSON） |
| `bt_sequential` / `bt_files` / `bt_trackers` | 是 | BT 顺序下载、选择性文件列表与任务级 tracker |
| `final_url` | 是 | HTTP 重定向后的最终 URL，用于断点续传与展示 |
| `bt_file` | 是 | BT 单文件任务的相对路径，用于「打开文件」 |

删除任务时会按请求中的 `delete_files` 决定是否清理磁盘数据；只删任务记录时保留
下载文件，并清理该任务缓存的元数据。元数据表 `bt_metainfo` 支持完整 `.torrent`
缓存并兼容旧版 info 字典，删除任务时在同一把锁内级联清理。

`FileLost` 由周期性文件存在检查和重连检查维护。目标文件被删除后任务标记为
`FileLost`，UI 提供「重置 + 重启」。BT 的 `SavePath` 是任务目录，检查目录是否存在。

`Seeding` 表示 BT 下载已完成但仍在做种上传，只有做种结束（分享率达到设置值或关闭
做种）才转为 `Completed`。下载完成的同一时刻写入 `completed_at`，后续从 `Seeding`
转为 `Completed` 时保留原始完成时间；`CompleteSeeding` 只匹配当前为 `Seeding` 的行，
并同时清除 `bt_force_seeding`、置位 `bt_seed_stopped`。

| 字段 | 持久化 | 说明 |
| --- | --- | --- |
| `bt_uploaded` | 是 | BT 累计上传字节数，作为分享率基数，退出/暂停/完成时落盘 |
| `bt_force_seeding` | 是 | 用户手动恢复做种：忽略分享率与做种开关，重启后继续强制做种 |
| `bt_seed_stopped` | 是 | 任务已明确停止/结束过做种，重启时不再作为遗留任务自动恢复 |

磁力链接的 info 字典与完整 `.torrent` 元数据保存在 `bt_metainfo` 表（`task_id` →
`info` / `metainfo` BLOB），与 `tasks` 分表。元数据可能很大且会变化，而 `tasks`
行会在每次进度事件中序列化推给 UI，不适合把元数据塞进任务结构体。删除任务时在同一
把锁内级联清理。

```sh
go test -v ./internal/store/
```
