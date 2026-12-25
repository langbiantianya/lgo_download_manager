# 远程 Web 前端

`internal/webassets` 承载随二进制一起分发的远程 Web 界面。资源在**构建期**通过
`go:embed` 打进二进制，运行期不读文件系统——因此不存在「把静态目录指到系统目录」
就开出一个匿名读文件接口的路径。

远程 HTTP 服务在 `api_static` 模式下托管这里的资源（见
`internal/remotehttp/static.go`）：只接受 GET/HEAD，不列目录，隐藏文件（`.` 开头）
一律 404，未命中且**无扩展名**的路径回退 `index.html`（支持 SPA 路由），带扩展名
但未命中返回 404。`/locales/<lang>.json` 不在 `dist/` 里放副本，由服务端直接回退到
共享的内嵌语言包 `locales/`（静态目录里若有同名文件则以静态目录为准）。

## 目录结构

```text
internal/webassets/
├── webassets.go        go:embed 入口
├── tests/              前端浏览器测试（不进 dist/，不随二进制内嵌）
│   └── picker.browser.test.mjs
└── dist/               前端产物：构建期内嵌进二进制
    ├── index.html      单页外壳：登录页 + 主界面 + 设置页 + 对话框
    ├── app.css         全部样式（CSS 自定义属性做深浅色主题）
    ├── js/
    │   ├── i18n.js     语言包运行时
    │   ├── icons.js    Lucide 图标集（与桌面端同一套矢量）
    │   ├── api.js      远程服务 API 客户端（含 NDJSON 消息流）
    │   ├── ui.js       DOM 与格式化小工具
    │   ├── picker.js   纯手写日期时间选择器（日历弹窗、时间列表弹窗、整点选择）
    │   ├── dialogs.js  新建/编辑任务对话框、任务详情面板
    │   ├── settings.js 设置页（字段表驱动）
    │   └── app.js      主界面装配
```

前端是**纯手写**的 HTML + CSS + 原生 JS：不引框架、不引 CDN、不依赖构建工具。
换掉整个 `dist/` 目录就能换成另一个前端实现，后端零改动。

## 语言包

全应用只有**一份**手写语言文件：根目录 `locales/<lang>.json`。桌面端由 mygo
catalog 读取，Web 端由 `i18n.js` 向服务端请求 `/locales/<lang>.json`，服务端从
同一份内嵌的 `locales` 文件返回，不再另存 Web 专用语言文件或生成副本。

界面语言与桌面端共用同一套 key 命名空间，术语完全一致：凡桌面端已有的文案
（设置标签、placeholder、hint、下拉选项、通用按钮如刷新/保存/加载中）一律直接
复用现有 mygo key（如 `settingsLabel…`、`settingsProxyMode…`、`taskListLoading`），
不要另建同义的 `web*` 标签。只有桌面端没有对应物的 Web 专属文案（登录页、主题切换、
Web 独有的表单分区标题）才写进 `locales/<lang>.json` 并以 `web` 前缀命名
（如 `webLoginTitle`），不要使用带点号的 key（mygo 会把 key 转成 Go 访问器函数名）。
六种语言（`zh-Hans` / `zh-Hant` / `en` / `ja` / `de` / `ru`）的 key 集合必须保持一致
（`mygo generate && mygo i18n check .`），缺一种语言的界面会静默回落到源语言，
是很难在测试里发现的问题。

下拉选项与语言列表同样只维护一份，避免多处 labelKey 映射漂移：

| 配置 | 唯一来源 | 使用方 |
| --- | --- | --- |
| 语言代码 → 自译名 key（`langZhHans` 等） | `i18n.js` 的 `I18n.LANG_OPTIONS` | 登录页、顶栏语言下拉、设置页语言下拉 |
| 代理模式、完成后动作、日志级别、远程模式、RPC 协议、排序 | `ui.js` 的 `UI.OPTIONS` | 设置页字段、任务对话框、顶栏排序下拉 |

## 设置项与桌面端对齐

`settings.js` 的 `TABS` 与 `FIELDS` 对齐桌面端 `internal/ui/settings_dialog.go`
的 `generalPane` / `downloadPane` / `limitPane` / `networkPane` / `bittorrentPane` /
`adaptivePane` / `remotePane` / `aboutPane`：页签集合与顺序、字段归属、字段顺序、
`label`/`placeholder`/`hint`/`unit`、`min`/`max`/`step`、下拉取值都取自桌面同一套配置。
改动桌面设置项时同步这张表，不要复制出新的文案 key。

字段表里的 `when(values)` 对应桌面端 `ui.Show(...)` 的条件显隐（例如代理地址只在
`proxy_mode === 'manual'` 时显示、脚本路径只在完成后动作为 `run_script` 时显示、
时段限速只在自适应与带宽预算同时开启时显示）。隐藏的控件只设 `row.hidden`，
不销毁也不移出 `inputs`，`save_settings` 整体提交时不会把未展示字段清零。
`ui.buildField` 对 checkbox 同样渲染 `hint` 说明，所以「启用限速」
`limit_enabled` 直接作为字段表一行，不需要单独手写构造。

设置项与桌面端一样**没有保存按钮**：任何字段 `change` 后立即把整份设置合并写回
`save_settings`（数字项越界/非法时不采纳、把控件弹回上一个有效值，与桌面端
`bindIntSetting` 一致；同一条保存错误只提示一次，不连续打断输入）。分块大小
（`min_chunk_size`）在界面以 MiB 显示、存库是字节（字段表 `scale: 1048576`）。
通用页提供与桌面端同格式的任务/配置备份导入导出与「恢复默认设置」（带确认），
限速页的时段限速是逐行编辑器（开始小时 / 结束小时 / 限速 KiB），关于页显示
版本信息与最近日志——版本与日志走服务端只读端点 `GET /version`、`GET /logs`。

`locales/*.json` 里 `@` 前缀的是 mygo 占位符元数据（对象值），Web 端只读取其中
字符串取值，不认识的键不会被引用。自建静态目录的前端仍可在自己的
`locales/<lang>.json` 提供替代文案（优先于内嵌共享语言包）。

## 时间/日期选择器

Web 端的时间/日期输入统一使用 `dist/js/picker.js`（自绘原生组件，无原生 `<input type="time">`
或 `datetime-local`，与桌面端 mygo 的 `DateInput` / `TimeInput` 对齐）：

- **任务的定时开始/暂停**：字段表用 `type: 'datetime'`（`UI.buildField` 已支持），渲染为
  「启用」勾选 + 日期按钮（月历弹窗）+ 时间按钮（时/分列表弹窗）。组件返回一个隐藏
  `<input type="hidden">` 作为字段 `input`：`value` 是 `"YYYY-MM-DD HH:MM"`（未启用为空串），
  每次变更派发 `input`/`change` 事件，因此 `readValues` 与主按钮文案联动无需特判。
  未启用提交时不带对应字段（后端 `time.Time` 零值表示清空定时，显式传 `""` 反而无法解析）。
  定时暂停字段可用 `defaultValue: fn` 指定勾选启用时的默认时间（默认开始后 1 小时）。
- **设置页时段限速**：起止小时用 `Picker.createHour({ value, label, onChange })`（整点列表
  `00:00`~`23:00`），选择即触发 `save_settings`；后端整点小时粒度不变，原 `end_hour: 24`
  归一显示为 `00:00`（与 `0` 在引擎匹配语义中等价）。限速 KiB/s 仍为数字输入。
- 弹层挂在最近的 `<dialog>` 内部（处于 top layer 不被遮罩盖住，`position: fixed` 不被
  `.dlg-body` 滚动裁剪）或 `document.body`；`Escape` 在捕获阶段拦截，只关弹层不误关对话框。
- 文案：「启用」复用 `addTaskScheduleEnable`，「确定」复用 `commonOk`；月历标题与星期名用
  `Intl.DateTimeFormat` 按当前语言生成；选择器专属键用 `web` 前缀（`webPickerToday`、
  `webPickerPrevMonth`、`webPickerNextMonth`、`webPickerHours`、`webPickerMinutes`）。

浏览器测试（需本机 `google-chrome` 与 Node 22+，无 npm 依赖）：

```sh
node --test internal/webassets/tests/picker.browser.test.mjs
```

## 主题

深浅色用一组 CSS 自定义属性切换。浅色值写在 `:root`，深色值声明在两处：
`:root[data-theme="dark"]`（手动指定）与 `@media (prefers-color-scheme: dark)`
下的 `:root:not([data-theme="light"])`（跟随系统）。**改了一处要改另一处。**

## 样式对齐桌面端（mygo）

Web 前端和桌面端（mygo 原生 UI）是同一个应用的两种皮肤，所以配色与尺寸**不另起
一套**，直接取桌面端的实际取值：

| 项目 | 取值 | 来源 |
| --- | --- | --- |
| 窗口底色 / 控件面 | `#ffffff` / `#f4f4f5` | mygo `LightTheme` 的 `Background` / `Surface` |
| 悬停 / 按下 | `#e9e9ec` / `#dddde1` | `SurfaceHover` / `SurfacePressed` |
| 描边 | `#d9d9de` | `Border`（更显眼的 `--border-strong` 是它到 `Text` 的四分之一处） |
| 正文 / 次要文字 | `#18181b` / `#71717a` | `Text` / `TextMuted` |
| 强调色 | `#2563eb`（深色 `#3b82f6`） | `Accent` |
| 圆角 | 6px（菜单 8px、对话框 12px） | mygo `Theme.Radius` |
| 间距 | 4px 基准 | mygo `Theme.Spacing` |
| 字号 | 正文 14px、状态栏 12px | mygo `Theme.FontSize` |

深色值取 mygo 的 `DarkTheme`（底 `#18181b`、面 `#27272a`、强调 `#3b82f6`）。
mygo 改了主题色，这里要跟着改，否则两端又不像了。

结构上也按桌面端排：

- **工具栏**是图标按钮（新建 / 添加种子 / 暂停全部 / 恢复全部 / 重试失败 / 清理），
  「清理」带下拉菜单（清除已完成 / 清除失败），与桌面端的 `ui.Toolbar` 一致；
  「添加种子」把浏览器里的 `.torrent` 上传到服务端（`POST /torrent`）再按本地路径建任务；
- **任务行**的操作是纯图标按钮（开始/暂停/停止做种/恢复做种/重新下载/详情/编辑/删除，
  状态映射与桌面端一致：已完成的 BT 任务同时提供「恢复做种」与「重新下载」，
  二者互不替代），图形与桌面端同一套 Lucide 矢量——`dist/js/icons.js` 就是从
  `lucide-static v1.89.0` 里取的那批文件（与 `internal/ui/assets/icons` 同版本、同许可）；
- **任务行右键菜单**与桌面端 `buildContextMenu` 对应：复制链接 / 复制 infohash /
  导出种子（浏览器下载）/ 状态操作 / 优先级（普通·高·紧急）/ 编辑 / 详情 / 删除。
  桌面端的「打开文件夹 / 打开文件」唤起的是服务器本机的文件管理器，浏览器无法代劳，不提供；
- **搜索、筛选、排序**与桌面端一致：搜索匹配 URL、保存路径、显示名、最终地址、
  错误信息、校验摘要与分组名（200ms 防抖、显示命中数）；状态筛选含等待中 / 做种中 /
  文件丢失，分组区固定列出「全部」「未分组」；状态筛选与分组筛选各自独立、可叠加
  组合（互不清除对方，各分区顶部「全部」只重置本分区维度），与搜索词一起生效于
  列表与批量操作；排序切换写回共享设置并重新取数；快捷键
  `Ctrl/Cmd+N` 新建、`Ctrl/Cmd+F` 聚焦搜索、`Esc` 清搜索或退出设置页、`Ctrl/Cmd+V` 粘贴新建；
- **详情面板**每 2 秒轮询 BT 详情，显示实际使用的 UA 与失败任务的具体原因；
- **状态栏**与桌面端同款：下载总量 / 上传总量 / 下行 / 上行 / 任务统计在左，
  磁盘占用（文案 + 200×4 的进度条）在右。

磁盘占用来自服务端新加的只读端点（契约里没有磁盘信息的方法，业务 API 也代理
不到）：

```text
GET /disk  ->  {"ok":true,"unset":false,"free":15686504448,"total":16656756736}
```

它只报容量，不报路径；默认保存目录没设置时回 `{"unset":true}`。老服务端没有这个
端点（回 404），前端按「不可用」显示，因此前端仍可单独替换。

## 窄屏（<=900px）

移动端视口下界面重排，规则写在 `app.css` 末尾的 `@media (max-width: 900px)` 块里。
改动这块之前先读下面这条根因，它是很多「莫名其妙跑偏」的来源：

> **顶栏一旦横向溢出，Chrome 会把移动端的布局视口撑到内容宽度。**
> 实测 390px 视口下顶栏溢出 154px，布局视口被撑成 544×1178；`position: fixed`
> 的对话框于是按撑大的视口居中，整窗落到屏幕外，量出来的
> `getBoundingClientRect()` 看着像「对话框自己算错了位置」。

因此窄屏的第一条硬要求是**任何元素都不得让文档横向溢出**
（`document.documentElement.scrollWidth` 必须等于视口宽）。块内用
`body { overflow-x: clip; }` 兜底：clip 不产生滚动容器，也不影响 sticky。

具体重排：

| 区域 | 窄屏做法 |
| --- | --- |
| 顶栏 | 折成两行：上行是抽屉按钮、图标按钮组与搜索框，下行是语言/排序下拉与主题/设置/用户。`--topbar-h` 随之改成 92px——抽屉侧边栏与遮罩都靠它定位，必须一起改。窄屏下的下拉框必须定宽（`width` + `min-width: 0`）：它们的自然宽度由最长的选项决定（「Сначала новые」这类文案能撑到 280px），不定宽就会把顶栏挤成四行、整条溢出到屏幕上方 |
| 侧边栏 | 固定定位的抽屉，`transform: translateX(-100%)` 收起，打开时 `.open` 归零 |
| 任务表 | 改成卡片式行：表格列宽合计远超屏宽，操作列会被推到屏幕外点不到。窄屏下 `thead` 隐藏、`tbody` 变网格、`tr` 变可换行的 flex 盒子 |
| 设置页页签 | 竖排页签在手机上吃掉四成屏宽，改成横向可滚动的页签条 |
| 对话框 | 宽度贴着视口（`100vw - 20px`），高度用 `calc(100dvh - 20px)`；页脚按钮允许换行，任务级操作单独占一行 |

窄屏任务卡片的行内顺序由 `order` 决定（勾选框 → 名称 → 进度条 → 状态 → 大小 →
速度 → 操作按钮），与 DOM 顺序不一致是刻意的：卡片里先看名字和状态，
最后才是操作。

## 换语言

界面语言是**服务端共享设置**，任何一端改了，其他端跟着变。切换时 `I18n.setLang`
只做两件事：刷新带 `data-i18n` 的静态文案、通知订阅者。订阅者（`app.js` 的
`I18n.onChange`）负责把其余部分重画一遍。规矩有两条：

- **JS 渲染出来的文案要跟着重画。** 设置页的页签标题、分组标题、字段标签是
  `renderTabs()` / `renderPanes()` 画出来的，`I18n.apply()` 碰不到它们——不重画
  的话设置页会一半新语言一半旧语言。设置页因此导出 `relocalize()`：重画前先用
  `collect()` 存下表单当前值，画完再写回去（用户多半是在设置页里顺手改语言，
  别的字段还没保存，不能给冲掉）。
- **只写一次的文案要补一次。** 状态栏的连接状态（只在断流/重连时写）与用户菜单
  里的用户名（只在登录时写）不重画就永远是旧语言的词，`setConn()` 与
  `updateUserMenuName()` 因此被语言变化回调显式调用。

加新文案时记住这条：凡是往界面上写字的地方，都要能在语言变化后被重新写一遍。
## 登录方式发现

登录页要知道「有没有 OAuth、provider 叫什么」，否则自定义 provider 名的
OIDC 在新浏览器上根本找不到入口。首选服务端的新端点：

```text
GET /auth/methods  ->  {"password":true,"oauth":true,"oauth_provider":"myidp"}
```

它只暴露 provider 名，不给 issuer / client_id / client_secret。老服务端没有
这个端点（回 404），前端退回「本地缓存 → 探测默认的 `oidc`」，因此前端可以
单独替换而不必同步升级后端。

服务端明确回报 `oauth: false` 时前端不再探测——探测会留下一条 404 错误日志。
## 缓存

静态资源一律带 `Cache-Control: no-cache`：前端随二进制分发，浏览器按启发式缓存
直接用旧副本会让升级后的界面停留在上一版。`no-cache` 不是「不缓存」而是「可以
缓存，但每次回源校验」——内容没变就回 304。
