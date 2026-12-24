# 远程 Web 前端

`internal/webassets` 承载随二进制一起分发的远程 Web 界面。资源在**构建期**通过
`go:embed` 打进二进制，运行期不读文件系统——因此不存在「把静态目录指到系统目录」
就开出一个匿名读文件接口的路径。

远程 HTTP 服务在 `api_static` 模式下托管这里的资源（见
`internal/remotehttp/static.go`）：只接受 GET/HEAD，不列目录，隐藏文件（`.` 开头）
一律 404，未命中且**无扩展名**的路径回退 `index.html`（支持 SPA 路由），带扩展名
但未命中返回 404。

## 目录结构

```text
internal/webassets/
├── webassets.go        go:embed 入口
├── webi18n/            仅 Web 端独有的文案（手写源文件，六语言）
│   └── <lang>.json
└── dist/               前端产物：构建期内嵌进二进制
    ├── index.html      单页外壳：登录页 + 主界面 + 设置页 + 对话框
    ├── app.css         全部样式（CSS 自定义属性做深浅色主题）
    ├── js/
    │   ├── i18n.js     语言包运行时
    │   ├── icons.js    Lucide 图标集（与桌面端同一套矢量）
    │   ├── api.js      远程服务 API 客户端（含 NDJSON 消息流）
    │   ├── ui.js       DOM 与格式化小工具
    │   ├── dialogs.js  新建/编辑任务对话框、任务详情面板
    │   ├── settings.js 设置页（字段表驱动）
    │   └── app.js      主界面装配
    └── locales/        生成的完整语言包（六语言）
        └── <lang>.json
```

前端是**纯手写**的 HTML + CSS + 原生 JS：不引框架、不引 CDN、不依赖构建工具。
换掉整个 `dist/` 目录就能换成另一个前端实现，后端零改动。

## 语言包

界面语言与桌面端共用同一套 key 命名空间，术语完全一致；只有 Web 端独有的文案以
`web.` 前缀开头。`dist/locales/<lang>.json` 由下面的脚本**生成**，不要手改：

```bash
python3 scripts/gen_web_locales.py          # 生成
python3 scripts/gen_web_locales.py --check  # 只校验是否与输入同步（CI 用）
```

输入是两处：

- `locales/<lang>.json` —— 桌面端的 mygo 语言包，只取字符串取值（`@` 前缀的
  是占位符元数据，不带过去）；
- `internal/webassets/webi18n/<lang>.json` —— Web 端独有文案，手写。

六种语言（`zh-Hans` / `zh-Hant` / `en` / `ja` / `de` / `ru`）的 key 集合
必须完全相同，脚本会在生成时校验并直接报错——少一种语言的界面会静默回落到源
语言，是很难在测试里发现的问题。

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

- **工具栏**是图标按钮（新建 / 暂停全部 / 恢复全部 / 重试失败 / 清理），
  「清理」带下拉菜单（清除已完成 / 清除失败），与桌面端的 `ui.Toolbar` 一致；
- **任务行**的操作是纯图标按钮（开始/暂停/停止做种/恢复做种/重新下载/详情/编辑/删除，
  状态映射与桌面端一致：已完成的 BT 任务同时提供「恢复做种」与需确认的「重新下载」，
  二者互不替代），图形与桌面端同一套 Lucide 矢量——`dist/js/icons.js` 就是从
  `lucide-static v1.89.0` 里取的那批文件（与 `internal/ui/assets/icons` 同版本、同许可）；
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
