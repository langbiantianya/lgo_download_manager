# UI 与功能体检 TODO

> 审查日期：2026-12-18
> 范围：主窗口 / 任务列表 / 任务行 / 新建任务 / 设置 / 详情窗口 / 托盘 / 系统集成 / 调度与引擎能力
> 参照：IDM、qBittorrent、Motrix、Free Download Manager 的通行使用习惯
>
> 总体结论：下载内核能力扎实（多协议、分块并发、自适应并发/重试、带宽预算、BT 做种与
> 持久化、浏览器扩展接力），短板集中在**交互层**——缺右键菜单、快捷键、多选、通知、
> 可编辑性等高频能力，另有几处会误导用户或造成数据丢失的缺陷。下面按主题列出，
> 优先级：**P0** 优先修（正确性/数据安全），**P1** 高价值常用功能，**P2** 打磨/低频。

## 已具备、无需重复建设

- 协议：HTTP/HTTPS/FTP/WebDAV、磁力链接、`.torrent`；断点续传、完整性校验（服务器摘要）。
- 分块与网络：分块并发、自适应并发（AIMD）与按错误分派重试、手动镜像源、预分配磁盘。
- 限速：全局上下行限速、带宽预算与 BT 权重、时段限速（后端已支持，界面待改，见 F1）。
- BT：做种与分享率持久化、DHT/PEX、tracker 追加、选择性下载、顺序下载、分片热力图。
- 系统：托盘常驻、轻量模式（UI 子进程按需回收）、开机自启、单实例、浏览器扩展本地端口
  与 `lgom://` 双通道、`lgom://` / `.torrent` 文件关联。
- 界面：六语言、明暗主题、任务筛选/搜索/排序（基础）、分块与分片热力图、状态栏累计流量/
  上下行速度/磁盘占用。

---

## A. 正确性与数据安全（优先修）

- [x] **A1 [P0] 扩展与 URL 传来的自定义请求头被静默丢弃**
  `DownloadRequest.Headers`（`internal/urllauncher/urllauncher.go:36-42`）与
  `handoff.Request.Headers`（`internal/handoff/handoff.go:91`）都已收到，但
  `handleRequest`（`main.go:280-301`）只转发 URL/Name/UA/Cookies，
  `addAndStartFromURL`（`main.go:516-519`）也只组 `UserAgent/Cookies`；`AuthOptions`
  没有自定义 Header 字段。需要 Referer / 自定义头才能下载的站点，浏览器接管后会 403。
  期望：把 Headers 透传到协议驱动（契约 → 调度 → 驱动）。

- [x] **A2 [P0] 删除任务会无条件删掉磁盘文件，且没有「仅删任务」选项**
  `Scheduler.Delete`（`internal/scheduler/scheduler.go:1553-1576`）调 `removeTaskData`：
  BT 任务 `os.RemoveAll` 整个目录，HTTP 任务删文件与 `.part`
  （`internal/scheduler/bittorrent.go:1785-1795`）。UI 只有单一确认框
  （`internal/ui/task_row.go:505-520`），用户想「只删任务、保留已下载文件」做不到。
  期望：删除时三选一（仅删除任务 / 同时删除文件 / 取消），RPC `Delete` 加删除文件参数。

- [x] **A3 [P0] 列表取数失败被显示成「暂无任务」**
  `taskList.load` 出错直接 `return nil`（`internal/ui/task_list.go:260-267`），
  `fetchLoop` 把它当成功结果写缓存并置 `cacheValid=true`（`task_list.go:231-247`），
  `refreshEmptyState` 据此显示「暂无任务/没有匹配的任务」
  （`task_list.go:394-406`）。引擎未起或断连时，用户会以为任务全被清空。
  暂停全部/恢复全部的错误也被 `_ =` 丢弃（`internal/ui/main_window.go:471,487`）。
  期望：区分「空」与「取数失败」，显示错误条与重试入口。

- [x] **A4 [P0] 「恢复全部」会连带重试失败任务，且暂停/恢复全部忽略当前筛选与搜索**
  `pauseAllTasks`/`resumeAllTasks` 用 `m.svc.List("", sort)` 取全量
  （`internal/ui/main_window.go:460-489`），`resume` 条件含 `StatusFailed`。
  用户在「失败」筛选下点「恢复全部」，实际会全库恢复并重试所有失败任务。
  期望：遵循当前筛选/搜索；把「重试失败任务」拆成独立操作。

- [x] **A5 [P1] 重启后未完成任务被收成 Paused，不自动续传**
  引擎启动时 `ReclaimDownloadingTasks` 只把残留 Downloading 重置为 Paused
  （`internal/scheduler/scheduler.go:1402-1424`，`cmd/lgdm-engine/main.go:131-135`），
  没有自动 Start，也没有「启动时自动恢复未完成任务」开关。重启后下载静默停止，
  要手动点「恢复全部」。期望：提供开关（默认行为可讨论），至少给用户明确提示。
  - 已实现：新增持久化开关 `ResumeOnStartup`（默认开启），启动时回收残留 Downloading 并自动
    Start 残留 Downloading + Pending 任务；设置页「通用」可关闭。

- [x] **A6 [P1] 关闭主窗口 / 退出托盘没有「仍有 N 个任务在下载」确认**
  窗口关闭直接退出 UI 子进程或隐藏（`internal/ui/main_window.go:163-176`），
  托盘退出直接走优雅关闭（`main.go:403-424`）。进度不丢（引擎会落盘 Paused），
  但用户不知道下载被暂停了。对比：删除任务有确认框（`task_row.go:505-520`）。
  - 已实现：关闭窗口与托盘退出时若有 Downloading/Pending 任务，弹确认框显示数量并带
    「不再提示」复选框；新增持久化开关 `ConfirmBeforeExit`（默认开启）。

---

## B. 日常高频功能缺失

- [x] **B1 [P1]（部分完成：已支持多选与批量暂停/恢复/重试/删除/改优先级） 无多选与批量操作**
  列表未接 `ui.List` 的 `Select/SelectMany`（`internal/ui/task_list.go:114-116`），
  无 Ctrl+A、无勾选框、无选中高亮；无批量删除/暂停/恢复/重试/移动/改优先级。
  框架本身支持（mygo `ui/list.go:564/585/603`）。
  - 已实现：`SelectMany` 多选与选中高亮、批量操作条（暂停/恢复/重试/删除确认/取消选择）、
    Ctrl+A 全选、筛选/搜索变化自动清空选择；批量设置优先级（普通/高/紧急）已接入。

- [x] **B2 [P1] 无右键上下文菜单**
  `internal/ui` 全包无 `ContextMenu`；8 个操作按钮固定挤在行内第三行
  （`internal/ui/task_row.go:306-323`）。复制链接、打开文件夹、重新下载、移动到等
  常规入口本应放在右键菜单。
  > 已实现：行右键菜单含复制链接 / 复制 infohash、打开文件夹 / 文件、
  开始/暂停/停止做种、详情与删除。

- [x] **B3 [P1] 无任何键盘快捷键**
  全包无 `Shortcut/OnKey/KeyDown`；缺 Ctrl+N、Ctrl+V（粘贴链接）、Ctrl+C（复制链接）、
  Delete、Space（暂停/继续）、Ctrl+F（聚焦搜索）、Enter、Esc。框架支持 `ui.Shortcut`
  （mygo `ui/input.go:121`）。
  - 已实现：Ctrl+N 新建、Ctrl+V 粘贴链接新建、Ctrl+C 复制选中链接、Ctrl+F 聚焦搜索、
    Ctrl+A 全选、Delete 删除选中、Space 暂停/继续选中、Enter/双击打开详情、Esc 返回/清空选择/清空搜索。

- [x] **B4 [P1] 无「清除已完成 / 已失败」「重试全部失败」**
  工具栏只有新建/添加 Torrent/暂停全部/恢复全部/搜索/设置
  （`internal/ui/main_window.go:228-262`）。历史任务堆积后只能逐个点删除并逐个确认。

- [x] **B5 [P1] 无跨任务重复检测**
  仅在同一批输入内去重（`internal/ui/add_task_dialog.go:1018-1035` 的 `parseDownloadURLs`）；
  库里已有同 URL / 同 infohash 时仍可重复添加（`scheduler.Add` 无查重，
  `internal/scheduler/scheduler.go:523-582`）。期望：提示「任务已存在」并提供跳过/覆盖/续传。
  - 已实现：提交前按同 URL / 同 infohash 查找已有任务，弹框选择「续传已有 / 覆盖 / 跳过」。

- [x] **B6 [P1] 不能复制链接 / 磁力链 / infohash，不能导出 `.torrent`**
  UI 无剪贴板调用（框架有 `mygo.Clipboard` 但未用）；infohash 只是文本
  （`internal/ui/bt_details.go:238-242`）；引擎有 `Handle.MetainfoBytes()`
  （`internal/bittorrent/bittorrent.go:876-880`）但未暴露 RPC。
  - 已实现：右键菜单复制链接/infohash；新增 `export_torrent` RPC
    （HTTP/gRPC/proto/openapi 全链路），任务行右键与 BT 详情面板可导出
    `.torrent`（优先活动句柄完整元数据，其次落库缓存/原种子文件，原生
    保存对话框，取消不写文件）。

- [x] **B7 [P1] 任务创建后不可编辑，也无法调整优先级/顺序**
  线程数、保存路径、优先级、镜像源、UA/Cookie 都只能新建时定；优先级仅新建时三选一
  （`add_task_dialog.go:357-363`），store 有 `UpdateTaskPriority`
  （`internal/store/store.go:1190-1192`）但无 RPC 暴露。
  - 已实现：`set_priority` RPC（HTTP/gRPC/proto/openapi 全链路），任务行右键
    「设置优先级」子菜单与多选操作条批量改优先级（乐观更新、失败回滚）；
    新增 `edit_task` RPC 与任务行右键「编辑任务」对话框，可修改保存路径/线程数/
    优先级/镜像源/UA/Cookies（已有进度时锁定路径与线程数，BT 保持线程数，运行中/
    做种中提示先暂停，保留原有其它认证字段）。排序不做拖拽，仅保留名称、添加时间、
    完成时间（各正倒序），设置页可选，名称表头可点击切换。

- [x] **B8 [P1] 文件已存在时静默改名，无覆盖/跳过/询问**
  `uniqueSavePath` 自动插 `(N)`（`internal/ui/add_task_dialog.go:74-98,1085-1107`），
  界面不提示；用户事后才发现文件叫 `xxx(1).zip`。
  - 已实现：自动推导路径不再静默加序号；提交时若目标已存在，弹框选择「自动改名 / 覆盖
    （普通文件时删除旧文件与 .part）/ 跳过」，批量任务逐条询问。

- [x] **B9 [P2] 不能「仅添加不开始」**
  新建任务总是 `AddTask` + `Start`（`internal/ui/add_task_dialog.go:935-943`），
  无法先把任务放进队列稍后开始。
  - 已实现：新建任务对话框新增「立即开始下载」复选框（默认开启）；关闭后只
    `AddTask` 不调用 `Start`，主按钮文案同步切换为「仅添加」。

- [x] **B10 [P2] 无任务分类 / 标签 / 分组**
  `api.Task` 无相关字段，侧边栏只有状态维度（`internal/ui/main_window.go:365`）。
  - 已实现：任务新增可选分组/分类字段（`group`），新建与编辑任务窗口可填写，任务行与
    搜索匹配展示分组；侧边栏新增「分组」分区，动态列出已有分组与「未分组」并显示实时数量，
    点击后列表、搜索与批量暂停/恢复/重试均按当前分组筛选；任务导入导出保留分组字段。
    契约/HTTP/gRPC/proto/OpenAPI 与六语言文案全链路同步。

- [x] **B11 [P2] 无「下载完成后」动作**
  无打开文件/文件夹、关机、退出、运行脚本、播放提示音等（全库无相关实现与设置项）。
  - 已实现：新增 `post_download_action` / `post_download_script` 设置，支持无动作、打开
    文件（BT 单文件自动定位、多文件回退目录）、打开文件夹、运行脚本（传入文件/目录/
    名称/URL 参数与 `LGDM_TASK_*` 环境变量）、播放提示音、退出程序、关机；托盘主进程在
    任务完成事件上执行并去重（BT 下载完成与做种结束不重复触发），退出/关机每个托盘会话
    只执行一次。契约/HTTP/gRPC/proto/OpenAPI 与六语言文案全链路同步。

- [x] **B12 [P2] 无任务列表导入/导出、无配置导入/导出**
  - 已实现：设置 → 通用页新增「任务列表导入/导出」「配置导入/导出」。任务列表导出为
    带版本号的 JSON（URL、保存路径、协议/分块/优先级、镜像源、BT 顺序与选择性文件、
    任务级 tracker 及认证信息），导入时按同 URL / 同 infohash 跳过重复、逐条统计成功/
    跳过/失败并通过 `EditTask` 补写 BT tracker；配置导出/导入覆盖全部设置并即时应用与
    重建设置页，导入均带确认提示。

- [x] **B13 [P2] 无剪贴板监视 / 自动接管**
  新建任务必须先手动开窗口再粘贴（mygo 有 `clipboard_watch` 未用）。
  - 已实现：新增持久化开关 `ClipboardWatch`（设置 → 通用，默认关闭）；开启后 UI 进程经
    `mygo.Clipboard.OnChanged` 监听变化，从剪贴板文本中提取受支持的下载/磁力链接（去重、
    忽略本应用主动复制的内容），自动显示窗口并打开预填的新建任务对话框。契约/HTTP/gRPC/
    proto/OpenAPI 与六语言文案全链路同步。

- [x] **B14 [P2] 无定时/计划下载**
  - 已实现：任务新增一次性 `scheduled_start_at` / `scheduled_stop_at` 计划字段，新建与编辑
    任务窗口可按本地时间 `YYYY-MM-DD HH:MM` 设置定时开始/暂停（留空不启用）；引擎启动后每
    个刷盘节拍检查到期计划：到点自动开始 Pending/Paused 任务，到点暂停下载中任务、停止做种
    或将等待中任务置为暂停；未到期的等待任务不会被排队提升提前启动，启动时自动恢复也会
    跳过未来计划任务；任务行展示定时信息，任务导入导出保留计划字段。契约/HTTP/gRPC/
    proto/OpenAPI 与六语言文案全链路同步。

---

## C. 托盘与系统集成

- [x] **C1 [P1] 托盘菜单只有「显示窗口 / 退出」**
  `internal/tray/tray.go:97-121`，且被 `internal/tray/tray_test.go:19-34` 锁死为 3 项。
  缺暂停全部、恢复全部、新建任务、限速开关、设置。注意托盘进程刻意不链接 scheduler，
  要加这些必须经引擎 RPC。
  - 已实现：托盘菜单补齐显示窗口/新建任务/暂停全部/恢复全部/限速开关/设置/退出；
    新建任务与设置经 UI 控制消息拉起窗口（新增 `show_settings` 消息），暂停/恢复与
    限速切换经引擎 RPC（限速开关默认双向 1 MiB/s，关闭后可恢复同进程内原自定义值）。

- [x] **C2 [P1] 托盘图标静态、ToolTip 无状态/速度**
  图标只在创建时设一次（`tray.go:73-81`），全程无 `SetIcon`；ToolTip 固定为应用名
  （`tray.go:79,134`）；托盘不订阅事件流。空闲/下载中/有错误三态不可见。
  - 已实现：托盘主进程订阅引擎事件流并用 Tracker 汇总任务状态；ToolTip 展示下载中数量与
    实时速度或失败数量，图标按空闲/下载中/失败三态切换带状态圆点的徽标。

- [x] **C3 [P1] 无系统桌面通知与完成提示音**
  全仓库无 notification/toast/sound 实现。LightMode 下关窗后 UI 子进程退出，
  用户对任务完成/失败零感知。期望：完成/失败通知 + 可关闭。
  - 已实现：托盘主进程在任务完成/失败事件时发送系统桌面通知（失败带错误原因），
    新增持久化开关 `DesktopNotifications`（默认开启，设置页可关闭）。

- [x] **C4 [P2] 浏览器扩展接力在桌面端零 UI**
  设置 6 个页签与托盘菜单均无 handoff 项（`internal/ui/settings_dialog.go:756-763`）；
  站点接管规则只存在于扩展侧，桌面端看不到「扩展是否连上、监听哪个端口」。
  - 已实现：设置「关于」页展示浏览器扩展本地通道状态：读取 `handoff.json`
    并探测 `/ping`，区分监听中（含端口与 PID）、未运行、上次端口无响应，
    同时说明本地端口优先、失败回退 `lgom://` 的机制。

- [x] **C5 [P2] `lgom://` 无注册/注销 UI 与状态检测**
  注册只在安装期（desktop 文件 / 安装器），应用内无按钮、无检测；绿色版用户无法注册。
  - 已忽略：项目不面向绿色版/便携版用户，协议注册沿用安装期，不在应用内提供注册/注销 UI 与检测。

- [x] **C6 [P2] 「启动时最小化到托盘」与开机自启绑死**
  `--autostart` 语义即「不拉起 UI」（`main.go:88-104,118`），无法单独配置。
  - 已实现：新增持久化开关 `start_minimized`（设置 → 通用），初始窗口可见性只由该
    开关决定；`--autostart` 仅标记登录自启，二者独立，契约/HTTP/gRPC/proto 全链路
    与六语言文案同步。

- [x] **C7 [P2] 无「关于 / 版本 / 检查更新」**
  版本信息只在日志、`handoff.json`、`/ping` 里出现（`internal/version/version.go`）。
  - 已实现：设置新增「关于」页，展示版本/提交/构建时间，支持复制版本信息、
    「检查更新」打开发布页，并展示日志目录与打开日志目录/当前日志入口。

- [x] **C8 [P2] 无日志查看 / 打开日志目录 / 日志级别设置**
  日志只落文件（`internal/logging/logging.go`），设置页无入口。
  - 已实现：设置「关于」页展示日志目录并可打开日志目录/当前日志文件；
    新增应用内「最近日志」查看区（读取日志尾部最多 200 行，支持刷新）；
    `logging` 支持运行期切换级别，设置新增 `log_level`（debug/info/warn/error）
    并同步到引擎、托盘与 UI 子进程。

---

## D. 列表、搜索与导航

- [x] **D1 [P1] 排序能力弱且入口深**
  只有 4 种：创建时间/文件名 × 正倒序（`internal/api/vocab.go:58-71`），
  入口在「设置 → 通用」（`settings_dialog.go:453-468`），表头不可点击排序
  （`task_list.go:96-105`）。缺按大小/进度/速度/状态/优先级排序。
  - 已实现：排序按需求收敛为名称、添加时间、完成时间（各正倒序），设置页可选；
    点击名称表头切换正倒序并持久化，完成时间排序把未完成任务排在后面。

- [x] **D2 [P2] 搜索只匹配 URL 与保存路径**
  `task_list.go:314-317`；无清除按钮、无结果计数、无回车触发、无命中高亮。
  - 已实现：搜索覆盖 URL、保存路径、文件名、最终重定向地址、错误信息与校验摘要；
    工具栏新增结果计数与清除搜索按钮，回车立即应用，任务名中命中片段高亮。

- [x] **D3 [P2] 无加载态**
  切换筛选/搜索时列表整块空白（`task_list.go:180-182,394-406`），无 spinner/骨架。
  - 已实现：当前过滤条件尚未取回且无缓存快照时显示 spinner 与「加载中…」，
    结果返回或失败后切换回列表/空状态/错误条。

- [x] **D4 [P2] 侧边栏缺「等待中」筛选、无数量计数**
  `FilterPending` 存在（`vocab.go:50`）但未接入 `sidebarFilters`
  （`main_window.go:365`）；侧边栏条目无 badge。
  - 已实现：「等待中」筛选已接入侧边栏；各筛选条目显示实时数量徽标，
    随启动快照与事件流更新，数量为 0 时隐藏。

- [x] **D5 [P2] 无队列 / 并发可视化**
  主界面不显示「运行中 N / 排队中 M / 上限 K」，并发上限藏在设置页
  （`settings_dialog.go:605-607`）。
  - 已实现：工具栏显示「运行中 / 排队中 / 上限」，随事件流与设置并发上限实时更新。

- [x] **D6 [P2] 状态栏缺任务统计**
  只有累计流量/速度/磁盘（`main_window.go:207-222`），无「共 N / 下载中 N / 已完成 N」。
  - 已实现：状态栏显示「共 N · 下载中 N · 已完成 N」，启动/重连拉全量快照并由事件流增量更新。

- [x] **D7 [P2] 任务行只显示总大小，BT 行不显示分享率**
  `taskSizeText` 只传 `TotalSize`（`task_row.go:211`，`format.go:61-66`），
  不显示「已下载 / 总大小」；BT 行也没有分享率。
  - 已实现：有下载进度时任务行显示「已下载 / 总大小」，BT 行附带分享率。

- [x] **D8 [P2] 已完成任务没有「重新下载」入口**
  `startKind` 只覆盖 Paused/FileLost/Failed（`task_row.go:224-263`）。
  - 已实现：新增 `reset_task` RPC（HTTP/gRPC/proto/openapi 全链路）复用
    调度器进度重置；已完成任务行与右键菜单新增「重新下载」，重置进度后启动。

- [x] **D9 [P2] 下载中/暂停/等待任务没有「打开文件夹/打开文件」**
  仅 Seeding/Completed 显示（`task_row.go:241-249`），想看半成品文件无处可点。
  - 已实现：待下载/下载中/暂停任务也显示打开文件夹与打开文件按钮，普通任务
    存在 `.part` 时优先打开半成品文件。

- [x] **D10 [P2] 表头与行内列不对应**
  表头固定 3 列（名称/大小/状态），实际行还有优先级、进度条、速度、ETA、时间、按钮
  （`task_list.go:96-105` vs `task_row.go:290-325`）。
  - 已实现：表头补齐「优先级」列并与任务行第一行共用固定列宽、间距与内边距，
    列顺序对齐为名称 / 优先级 / 大小 / 状态；六语言文案同步。

- [x] **D11 [P2] 拖入只认 `.torrent`，其它静默忽略**
  `main_window.go:150-162`；拖入普通文件或链接没有任何反馈。
  - 已实现：主窗口与新建任务对话框拖入非 `.torrent` 文件时弹出明确提示；
    混入种子时仍处理其中的种子文件。

---

## E. 详情窗口

- [x] **E1 [P1] 详情窗口是纯只读，零个操作按钮**
  `internal/ui/chunk_details.go:147-166` 与 `internal/ui/bt_details.go:206-298` 无任何
  Button/OnClick；暂停/继续/删除必须关掉窗口回列表。

- [x] **E2 [P1] HTTP 详情信息量比任务行还少**
  只有 8 个静态字段 + 分块马赛克（`chunk_details.go:151-162`），缺状态、进度、速度、
  ETA、错误信息、线程数、校验值、续传支持、ETag/Last-Modified。数据都在 `api.Task` 里
  （`internal/api/types.go:18-48`）。

- [x] **E3 [P2] BT 无 peer 列表**
  只有 4 个聚合计数（`bt_details.go:259-264`）；引擎 `Detail` 结构本身无逐 peer 字段
  （`internal/bittorrent/bittorrent.go:229-234`），需要先在采样层补齐。
  - 已实现：引擎 `Detail` 新增 `PeerList`（地址/来源/网络/上下行速率/流量/分片数），
    契约/HTTP/gRPC/proto 全链路透传，BT 详情页新增「已连接节点」列表。

- [x] **E4 [P2] BT tracker 只是纯文本，无每条状态**
  `bt_details.go:390-394` 用 `strings.Join`；无状态/消息/下次 announce/成功失败计数。
  - 已实现：客户端状态回调记录每个 tracker 的连接/announce 状态、错误消息与成功/失败
    计数；`Detail` 新增 `TrackerStatuses`，BT 详情页改为逐条展示 tracker 状态列表。

- [x] **E5 [P2] BT 文件列表下载中不可切换选择性下载**
  只有新建时可勾选（`add_task_dialog.go:597-603`），详情里的文件清单是纯展示。
  - 已实现：BT 详情返回完整文件列表及选中标记，新增 `set_bt_files` RPC 全链路；
    调度器校验状态与路径后持久化并即时应用，详情页文件行提供运行时复选框。

- [x] **E6 [P2] BT 状态文案只有 4 种**
  `btStateText`（`bt_details.go:542-551`）；缺校验中、分配磁盘、寻找节点、停滞等。
  - 已实现：后端按元数据/节点/进度停滞情况输出细化状态（metadata/searching/stalled/
    downloading/completed/seeding），UI 优先展示该状态并保留旧字段回退。

---

## F. 设置与限速

- [x] **F1 [P1] 时段限速要求用户手写 JSON**
  `TextInput` 直接填 `start_hour/end_hour/limit_kib` 的 JSON
  （`settings_dialog.go:638-640`；`adaptive.ParseBandwidthSchedule`）。普通用户不可能手写，
  期望改成表格/逐条表单。

- [x] **F2 [P2] 无「恢复默认设置」**
  只有「重置源画像」（`settings_dialog.go:738-745`）。
  - 已实现：设置「通用」页新增「恢复默认设置」，确认后调用新增的
    `reset_settings` RPC（HTTP/gRPC/proto/openapi 全链路）恢复默认值并
    同步落盘、调度器与界面。

- [x] **F3 [P2] 缺 SSL 证书校验开关、自定义 Header、URL 内嵌凭据解析**
  新建任务只传 UA + Cookies（`add_task_dialog.go:872`），后端 `AuthOptions` 已有
  `Username/Password/Referer/代理覆盖`（`internal/api/types.go:111-122`）却无 UI 入口。
  - 已实现：新建与编辑任务窗口新增用户名/密码/Referer/自定义请求头与
    「忽略 HTTPS 证书错误」开关（契约/HTTP/gRPC/proto/传输池全链路）；
    提交时自动提取 URL 内嵌 `user:pass@` 到认证字段并从保存的 URL 剥离凭据，
    显式填写优先。

- [x] **F4 [P2] 无单任务限速**（只有全局上下行限速）
  - 已实现：任务新增持久化 `download_limit_kib` / `upload_limit_kib`（KiB/s，0=不限速，
    上限 1 GiB/s），新建与编辑任务窗口可配置、任务行展示限速、备份导入导出保留；
    契约/HTTP/gRPC/proto/OpenAPI 与六语言文案全链路同步。HTTP/FTP/WebDAV 任务限速
    与全局分配取更严格值；BT 改为每个句柄独立限速器，调度器将全局 BT 预算在活动
    下载/做种任务间按单任务上限分配，做种集合变化时即时重算。

- [x] **F5 [P2] 重试次数/超时等策略不可调**（大多硬编码在引擎）
  - 已实现：新增持久化设置 `MaxRetries`（单分片连续失败尝试预算，默认 8，范围 1-32）与
    `StallTimeoutSec`（连接连续无新数据停滞超时，默认 60 秒，范围 5-3600），设置 → 下载页
    可调；调度器将其下发给引擎 `Options.MaxRetries`、自适应重试策略基准预算，并把停滞超时
    经原子变量写入协议层（可运行期更新）。契约/HTTP/gRPC/proto/OpenAPI 与六语言文案全链路同步。

- [x] **F6 [P2] 设置把 `MaxConcurrent` 与 `BTMaxConcurrent` 强制同步**
  `settings_dialog.go:112-113`。
  - 已实现：全局并发上限在「下载」页、BT 并发上限在「BitTorrent」页分别
    配置，互不覆盖；不再在打开设置页时强行对齐两个字段。

---

## G. BT 专项

- [x] **G1 [P2] 无做种时间上限**（只有分享率目标与同时做种数）
  - 已实现：新增持久化设置 `bt_seed_time_limit_min`（分钟，0 = 不限制），按下载完成
    时间跨重启计时；达到上限自动结束做种并转为已完成，手动恢复做种不受该上限约束；
    设置页 BitTorrent 页可配置，契约/HTTP/gRPC/proto 全链路同步。

- [x] **G2 [P2] tracker 只能全局追加，无法在任务里编辑**
  单个任务的 tracker 添加/编辑无入口；`BTTrackers` 是全局设置
  （`internal/store/store.go:1349-1352`）。
  - 已实现：任务新增任务级 `bt_trackers` 持久化字段与编辑任务窗口入口（BT 任务
    显示），调度器校验 URL 并落库，启动/恢复/做种时追加到活动句柄；契约/HTTP/
    gRPC/proto 全链路与六语言文案同步。

---

## H. 其他打磨

- [x] **H1 [P2] 行内 8 个常驻按钮无悬停显隐**（`task_row.go:306-323`），视觉拥挤。
  - 已实现：任务行操作按钮组默认透明，悬停行或键盘焦点位于行内时显示，
    速度/剩余时间/添加时间保持常驻。

- [x] **H2 [P2] 注释残留 Fyne 描述**
  `internal/ui/event_pump.go:15-18,66` 仍写 "Fyne event loop"，易误导维护者。

---

## 建议的推进顺序

1. **先修 P0 缺陷**：A1（Headers）、A2（删除可保留文件）、A3（错误态）、A4（恢复全部语义）。
2. **再补最高收益的交互能力**：B1（多选/批量）、B2（右键菜单）、B3（快捷键）、B6（复制/导出）、
   C1/C2（托盘操作与状态）、C3（完成通知）、E1/E2（详情窗口可用化）。
3. **然后补通用能力**：A5（自动续传开关）、B4（清理已完成）、B5（重复检测）、B7（任务可编辑）、
   D1（排序）、F1（时段限速可视化）。
4. 其余 P2 按使用反馈排期。
