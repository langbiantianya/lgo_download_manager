# 规划 TODO：远程 HTTP 服务

> 状态：**实施中**。本文档是远程 HTTP 服务的实施规划与任务清单，  
> 完成一项勾一项；需求口径变更时先改本文档再动代码。  
> 相关背景见「架构」与项目记忆中的「远程 HTTP 服务」条目。  
> 已执行并通过的验证集中记录在文末「验收清单（已执行验证）」。

## 需求口径（定稿）

1. 设置中提供远程 HTTP 服务：可选**只开启 API**，或 **API + 前端静态资源**；可配置监听地址（host/IP）与端口。
2. 前端静态资源在 `RemoteMode=api_static` 时托管 `RemoteStaticDir` 目录：仅 GET/HEAD、不列目录、  
   未命中且无扩展名的路径回退 `index.html`（支持 SPA 路由）；目录不存在/不是目录时启动监听报错并保留旧监听。
3. 设置中**只有一个内置用户**（不提供多用户管理），由设置页配置用户名与密码；该内置用户  
   代表普通使用者，**拥有程序的全部功能，不做角色或方法级限制**。OAuth 只绑定到已有账号，  
   **不自动创建任何账号**。
4. 系统用户认证只保留 **`/etc/shadow` crypt 纯 Go 校验**（`$y$` yescrypt / `$6$` / `$5$` / `$1$`），  
   仅 CLI 参数 `--remote-system-auth` 开启；不进设置页、无 PAM、无 Windows LogonUser。
5. `--remote-system-auth` 开启后 OAuth 可**关联系统用户**（只绑不建）：claim 匹配已存在系统账号则绑定，  
   否则拒绝；**绝不自动创建系统账号**，也不自动创建内置用户。系统用户绑定记录可有多条。
6. **数据架构**：单内置用户模式下**没有主从**——监督者与本地桌面用户共用主引擎 appservice  
   与主 `lgdm.sqlite`，**数据互通**；内置用户请求在进程内直连 appservice，无 worker、无反向代理。  
   **只有开启系统用户**（`--remote-system-auth`）时，每个系统用户才对应独立 setuid worker +  
   独立任务库/下载目录，系统用户之间互相隔离。
7. **进程模型**：监督者常驻主引擎进程。内置用户走进程内 appservice（复用 httpx 的  
   `NewInProcessHandler`，业务方法零重写）；系统用户才 fork worker 子进程，worker 以  
   `rpc.TransportHTTP` 启动暴露 `/lgdm.v1.DownloadService/*`，监督者做认证网关 + 反向代理。  
   系统用户 worker 的 socket 为**文件型且严格隔离**：私有目录 `u-<用户哈希>/r-<nonce>.sock`，不绑  
   TCP 端口，握手后校验权限与属主。
8. 「可访问路径」= 每用户下载目录 ACL（`user_paths` 表），OAuth 可经 claim 下发路径。

## 一、架构落点

- 新包 `internal/remotehttp`，跑在引擎进程 `lgdm-engine` 内，两层结构：

| 层                              | 职责                                                        | 权限                         |
| ------------------------------ | --------------------------------------------------------- | -------------------------- |
| **监督者**（常驻主引擎进程）               | HTTP 对外监听、认证（内置/shadow/OAuth）、会话管理、系统用户 worker 生命周期、按会话路由 | 仅认证时读 `/etc/shadow`，其余不持特权 |
| **worker 子进程**（仅系统用户，一个系统用户一个） | 完整 appservice + scheduler + store，执行实际下载                  | setuid 降权到该系统用户            |

- **内置用户（唯一）**：监督者拿到主引擎的 appservice，用 `httpx.NewInProcessHandler` 在进程内  
  直接处理业务请求——与本地桌面用户共用 appservice 与主 `lgdm.sqlite`，**数据互通**；没有  
  worker、没有反向代理、没有独立数据目录。
- **系统用户**：worker 以 `rpc.TransportHTTP` 启动，暴露与 UI 通道相同的 `/lgdm.v1.DownloadService/*`  
  接口；监督者把业务请求**原样反向代理**到 worker，只把 Authorization 换成 worker 的 Bearer  
  token。业务方法零重写、api 新增方法自动透传（worker 本质是「以该系统用户身份运行的精简  
  lgdm-engine」）。
- socket 隔离：不绑 TCP 端口，socket 放每用户私有目录 `u-<用户哈希>/r-<nonce>.sock`（目录 0700、  
  socket 0600、运行根 0711 可穿过不可列举）；文件名带实例 nonce，避免两个实例的清理互相删通道。  
  系统用户 worker 把 socket 目录与任务数据叶子目录 chown 到目标 uid/gid、数据根到 kind 层设 0711  
  后 setuid，并注入目标用户的 `HOME`/`USER`/`XDG_*`；握手后 `verifySocketPrivate` 校验权限与属主。
- worker 池并发：同用户首请求由 `starting` 表串行化（并发只拉一个进程）；每次 Acquire 借出独立  
  句柄并维护 active refcount，`active==0` 且空闲超时才回收——长事件流不会被误杀。
- 系统用户 worker 懒启动、空闲释放（活跃任务保活）、崩溃由监督者重拉；  
  经 `SysProcAttr.Credential` 以目标用户 uid/gid 启动。内置用户无 worker，无需这些机制。
- 启用期间 `enginemgr.WatchIdle` 不释放主引擎；引擎崩溃时托盘自动重启（否则远程口闪断）。
- 监听独立于内部 RPC 通道；默认 `127.0.0.1`，非回环绑定保存前弹安全警告。
- `--remote-trust-proxy`（CLI，与 `--remote-system-auth` 同机制，托盘 → 引擎透传）：仅在可信
  反代之后开启。开启后采信 `X-Forwarded-For`（登录限速的客户端 IP）与 `X-Forwarded-Proto`
  （OAuth 回调协议）；未开启时忽略这两个头，防止客户端伪造。
- 本地桌面用户与远程内置用户共用主引擎 appservice 与主 `lgdm.sqlite`，**数据互通**；  
  只有系统用户走独立 worker，与桌面/内置用户数据互不可见。

## 二、数据隔离

- **认证库与任务库分离**：监督者持有独立 `auth.sqlite`（users / sessions / oauth_identities / user_paths）。
- **内置用户无隔离**：进程内直连主 appservice，任务落在主 `lgdm.sqlite`，与本地桌面用户互通；  
  远程会话仅做认证，不改数据路径。
- **仅系统用户独立任务库**：每个系统用户 worker 自己的 `tasks.sqlite` + 独立下载根  
  （默认 XDG 数据目录下 `remote/<user>/`），任务/分片/BT 元数据/设置快照全隔离，无需行级过滤。
- 系统用户隔离兜底靠 OS 文件权限（setuid）；内置用户不设隔离（拥有全部功能、数据互通）。
- 注意：认证成功后监督者不应长期持有 root——「读 shadow + fork/setuid worker」收敛到极小特权  
  helper 或启动时一次性 capability（**待定，P2 实现期决策**）。

## 三、配置模型

`store.Settings` / `api.Settings` 新增（`settings.Normalize` 统一夹取）：

| 字段                               | 说明                                                                                                                                      | 默认                  |
| -------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------- | ------------------- |
| `RemoteEnabled`                  | 服务开关                                                                                                                                    | false               |
| `RemoteMode`                     | `api`（仅业务 API）/ `api_static`（另托管前端静态资源）                                                                                                 | `api`               |
| `RemoteHost` / `RemotePort`      | 绑定地址与端口（端口复用 `portcheck` 探测）                                                                                                            | `127.0.0.1` / 18710 |
| `RemoteStaticDir`                | 静态资源目录覆盖：默认托管内嵌前端资源（`internal/webassets`，构建期打进二进制，运行期不读文件系统）；填写后改用该目录，须为绝对路径、存在且为目录、不在系统敏感目录（`/etc`、`/usr`、`/var/lib` 等）之下，目录模式不托管 `.` 开头的隐藏文件、用 `os.Root` 防软链接逃逸 | 空（用内嵌资源） |
| `RemoteTLSCert` / `RemoteTLSKey` | TLS 终止的 PEM 证书/私钥文件路径；两者都空 = 明文 HTTP，只填其一报错                                                                                             | 空                   |
| `RemoteOAuthConfig`              | JSON（同 `BandwidthSchedule` 模式）：issuer/client_id/client_secret/端点/scopes/用户名 claim/路径 claim（无自动创建开关）；`client_secret` 落库前加密为 `enc:v1:...` | 空                   |
| 远程数据根目录 | 仅系统用户 worker 的数据根（内置用户不隔离）；root + 系统认证且配置目录不可穿越时落到 `/var/lib/lgo-download-manager-<hash>/system/<user>` | `<config>/remote/<user>` |

新增数据表（`store` 层幂等迁移；用户表在监督者 auth.sqlite）：

|   |   |
| - | - |

- `users(id, username, kind[builtin|system], password_hash[argon2id，仅 builtin], disabled, created_at)`；  
  部分唯一索引保证 builtin 行全库唯一，system 绑定可多条
- `user_paths(user_id, root_path)`
- `oauth_identities(provider, subject, user_id)`
- `sessions(token_hash, user_id, expires_at)`

## 四、API 表面

- **业务 API**：复用 `api.CallMethods` 全部方法（REST 路径 + NDJSON 事件流，风格对齐 `rpc/httpx`）。
- **认证端点**（新 REST）：`/auth/login`、`/auth/logout`、`/auth/oauth/{provider}/start`、  
  `/auth/oauth/{provider}/callback`、`/auth/me`。
- **契约新增管理方法**（同步 `api/methods.go` + `openapi.yaml` + proto 重生成 + 契约测试）：  
  `remote_builtin_get/configure`（单用户配置：用户名/密码/可访问路径，无增删改列表）、  
  `oauth_binding_list/delete`（绑定列表含系统用户绑定记录，只读用户名）。
- **事件流**：内置用户走进程内 appservice 的事件订阅；系统用户按会话转发对应 worker  
  （事件天然只属于该系统用户，无需 ACL 过滤）。

## 五、认证设计

1. **唯一内置用户**：设置页配置用户名 + argon2id 密码（覆盖式 upsert，全库唯一，空密码拒绝，  
   改密/禁用撤销旧会话）；拥有程序全部功能、无角色分级；会话 token 随机 32B、库存哈希，  
   滑动窗口（剩余不足 30min 续到 12h，持续活跃可一直续期）；登录失败按 IP+用户名与 IP  
   双维度限速（防轮换用户名绕过），反代后可开启 `TrustProxy` 信任 XFF。  
   未知用户名也做一次假 argon2 校验，避免计时枚举；auth.sqlite 目录 0700 / 文件 0600。  
   密码校验有并发上限（同时最多 4 个 argon2/shadow 校验，等待超时返回 429），避免未认证的  
   登录端点被打成内存/CPU 放大器；禁用判定放在口令校验之后（不拿 403 泄露账号存在）；  
   登录成功响应带 `Cache-Control: no-store`（响应体里有会话 token）。
2. **系统用户**（仅 `--remote-system-auth`，Linux 含 Alpine/musl，免 cgo）：  
   进程需 root/shadow 组读 `/etc/shadow`；权限不足明确报错，不静默放行；  
   常数时间比较；校验支持 `$y$`/`$6$`/`$5$`/`$1$`。未开启时系统账号登录一律拒绝（按认证  
   失败 401 处理，不用 403 泄露「该用户名是系统用户」）。  
   密码登录校验成功后幂等落地 system 绑定行（只绑不建 OS 账号）；锁定（`passwd -l`/无密码）  
   与过期（shadow 过期日期）的账号一律拒绝，密码登录与 OAuth 绑定走同一套可用性判断。  
   非回环绑定必须有认证来源（内置用户已配置或系统认证已启用），否则拒绝启动。
3. **OAuth（OIDC 授权码 + PKCE）**：
   - 回调解 `(provider, subject)`：命中 → 签发会话（路由到对应用户 worker）；
   - 未命中 → **一律不自动创建账号**：claim 用户名匹配已配置的内置用户（或 CLI 开启时匹配已存在  
     系统账号，且该账号未被锁定/过期）则绑定 identity、签发会话；都不匹配则拒绝并提示先在设置页绑定；
   - 同一 provider 下一个账号只允许绑定一个 subject：已绑定后再遇到另一个 subject 用同名 claim  
     登录一律 403（防止 IdP 上能自选用户名的账号抢绑），换身份必须先在设置页解绑；
   - 路径 claim 写已绑定用户的 `user_paths`（`paths_claim_mode` 覆盖/追加）；
   - `/start` 未认证且会外呼 IdP：按 IP 限流（每分钟 20 次）、discovery 端点缓存 10 分钟、  
     state 表上限 256 条（超限淘汰最旧），防放大与内存撑爆；
   - 设置页支持手动绑定/解绑；`client_secret` **静态加密**：AES-256-GCM（`internal/secretbox`），  
     主密钥随机 32B 存配置目录 `remote-secret.key`（0600，不依赖系统密钥环/DBus 会话，  
     无桌面服务器/容器同样可用）；库内只存 `enc:v1:...` 密文、不落日志；读取时透明解密，  
     旧库明文在加载时自动加密回写；密钥丢失/损坏只清空 secret 并记日志，不阻断引擎启动；  
     备份/迁移配置目录需连同 `remote-secret.key` 一起带走。

## 六、权限边界

- **唯一内置用户拥有程序全部功能**：不做角色分级，不限制任何 api 方法（含 `save_settings` /  
  `reset_settings` 等）；它进程内直连主 appservice，设置改动落在主 `lgdm.sqlite`，与本地桌面  
  用户完全互通。
- **隔离只发生在系统用户之间**：只有开启系统认证时，每个系统用户独立 worker + 独立任务库 +  
  setuid OS 权限；内置用户与本地桌面用户之间不设隔离。
- 路径 ACL（`user_paths`）仅作为 OAuth claim 下发的可访问目录记录，供后续按目录约束下载路径，  
  当前不用于裁剪 api 方法。

## 七、设置 UI（新页签「远程服务」）

`settings_dialog.go` 在「自适应」与「关于」之间插一页；locales 六语言 + `mygo generate` 重生成。

1. 服务开关；模式单选（API / API + 静态资源）；选 `api_static` 时显示静态资源目录输入框（留空 = 用内嵌资源）；
2. 监听地址 + 端口（`portcheck` 实时探测）；非回环绑定保存弹警告；
3. 认证面板（**只有一个内置用户，普通权限/全部功能**）：
   - 单用户配置面板：用户名 + 密码（覆盖式配置）+ 可访问目录编辑，无列表/增删改/角色项；
   - OAuth：provider 配置表单、claim 映射、绑定列表（含系统用户绑定，只读用户名）；无自动创建开关；
   - CLI 开启系统认证时显示「系统认证已启用」只读状态行；开启反代信任时显示「反代信任已启用」；
4. 服务状态行（已启用（地址）/已停止），保存后热重启提示；监听启动失败（端口占用等）在保存时弹错；
5. 设置保存副作用热重启监听（仿 `ApplyProxy`）；端口占用保留旧监听并报错到 UI。

## 八、分期与验收

### P1 — 骨架 + 唯一内置用户（单进程数据互通）

- [x] 设置字段 / `Normalize` / store 迁移（远程字段迁移已完成；用户表在独立 auth.sqlite）
- [x] 设置页「远程服务」页签（开关/模式/地址端口/单用户配置/状态行，六语言）
- [x] `internal/remotehttp` 监督者骨架 + 鉴权中间件 + 静态资源开关（托管在 P4 落地）
- [x] 内置用户**进程内直连 appservice**（`httpx.NewInProcessHandler`，与主 `lgdm.sqlite` 数据互通）
- [x] 唯一内置用户配置 / 会话 / 登录限速（含 argon2id、会话续期、OAuth 绑定表、路径 ACL 表）
- [x] 系统用户 worker 子进程拉起/空闲释放/崩溃重拉 + **HTTP 反向代理**（复用 api 契约）
- [x] 系统用户 worker socket 文件型隔离（私有目录 0700 / socket 0600 / 属主校验），不绑 TCP 端口
- [x] `enginemgr.WatchIdle` 联动（远程启用不释放引擎）+ 引擎意外退出时托盘自动重拉
- [x] 引擎接线：`lgdm-engine` 启动监督者（`remotehttp.Manager`）+ 设置保存热重启；  
  认证库 `auth.sqlite`；worker 子进程通过 `LDM_REMOTE_WORKER` 标记避免抢监听
- [x] 契约新增管理方法：`remote_builtin_get/configure`、`oauth_binding_list/delete`  
  （api/proto/两种传输/openapi 同步）；托盘侧（`enginemgr`）同样要转发这四个方法——  
  引擎跑在子进程模式时设置页保存内置用户配置走的是托盘这层，漏转发只会报  
  一句「未知方法 remote_builtin_configure」；`internal/enginemgr` 有覆盖测试逐个  
  调契约方法，缺哪个当场暴露
- [x] 验收：内置用户拥有全部 api 功能且与桌面数据互通；设置保存后监听热重启；端口占用报错不中断旧监听。  
  （worker 池并发/串行启动与真实子进程已有测试；跨 uid setuid 降权已在 Alpine 真实 root/shadow 环境实测，
  见「Alpine 真实环境验证」与「验收清单（已执行验证）」。）

### P2 — 系统用户认证（shadow crypt）+ 降权 worker

- [x] `internal/sysauth`：纯 Go `/etc/shadow` crypt（`$y$`/`$6$`/`$5$`/`$1$`，常数时间）  
  —— yescrypt 用 `openwall/yescrypt-go`，SHA/MD5 crypt 用 `unixcrypt`，无 cgo
- [x] CLI `-remote-system-auth` 门控（托盘 → 引擎）；未开启一律拒绝；shadow 不可读明确报错
- [x] setuid worker 启动链路接线（监督者按 CLI 构造 worker 池 + `SysProcAttr.Credential`）  
  —— 真实子进程拉起/代理/崩溃重拉端到端已覆盖（同 uid 单测 + Alpine 跨 uid root/shadow 实测）
- [x] 设置页「系统认证已启用」状态行（UI 子进程继承 `LDM_REMOTE_SYSTEM_AUTH`）
- [x] 特权最小化决策：不另起 helper；root 只用于「读 shadow + fork/setuid worker」，  
  两段代码分别收敛在 `sysauth` 与 `remotehttp.worker`，worker 内不再持特权/开监听
- [x] 验收：Alpine（musl）内 `$6$` 与 yescrypt `$y$` 真实 shadow 登录通过；CLI 未开启拒绝；
  setuid 后 OS 权限生效（跨系统用户 DB/socket 互不可访）；worker 崩溃自动重拉（真实子进程实测）。

### P3 — OAuth

- [x] OIDC 授权码 + PKCE 流程（start/callback/会话签发）；state 一次性、10 分钟有效
- [x] 绑定已有账号（内置用户 / CLI 开启时的系统用户），**不自动创建任何账号**
- [x] 路径 claim → `user_paths`（`paths_claim_mode` 覆盖/追加）
- [x] 系统用户关联（CLI 开启时只绑不建）→ 会话路由到 worker（代理链路已实现）
- [x] 设置页绑定列表 + 解绑入口；契约管理方法 + `openapi.yaml` 同步 + 契约测试
- [x] 验收：绑定登录成功；账号不存在一律拒绝且不创建；state 重放被拒；  
  端到端「OAuth 绑定系统用户 → 真实降权 worker」已在 Alpine root 环境实测（含未先密码登录的系统用户）。

### P4 — 兑现预留

- [x] 静态资源托管（兑现 `api_static` 开关）：GET/HEAD、防路径穿越、不列目录、SPA 回退 `index.html`；  
  静态资源免登录（登录页资源需可加载），业务/认证前缀仍由更具体路由优先处理；  
  默认托管**内嵌前端资源**（`internal/webassets` go:embed，运行期不读文件系统），  
  `RemoteStaticDir` 仅作显式覆盖（绝对路径 + 拒绝系统敏感目录 + 隐藏文件不托管 + `os.Root` 防软链接逃逸）
- [x] 内嵌 Web 前端（`internal/webassets/dist/`）：**纯手写** HTML + CSS + 原生 JS，
  无框架、无 CDN、无构建步骤，整目录可替换；登录页 + 任务列表（状态筛选/分组筛选/搜索/排序/批量操作）
  + 任务详情（含 BT 分片热力图、Tracker 状态、已连接节点、文件进度）+ 新建/编辑任务对话框
  （含探测体积与 BT 文件勾选）+ 设置页（通用/下载/限速/网络/BitTorrent/自适应/远程服务七个页签，
  内置用户与 OAuth 绑定单独走 `remote_builtin_*`/`oauth_binding_*` 契约）；
  六语言与桌面端共用同一套 key（Web 专属文案以 `web.` 前缀，`scripts/gen_web_locales.py` 生成，
  CI 校验同步性）；深浅色主题跟随系统并可在页头手动覆盖；
  静态资源统一 `Cache-Control: no-cache`，避免浏览器按启发式缓存继续用旧版界面；
  窄屏（<=900px）实测通过：顶栏折两行、任务表改卡片式行（手机上也要点得到操作按钮）、
  设置页页签改横向条、对话框贴合视口——**顶栏横向溢出会把移动端布局视口撑宽**，
  fixed 对话框随之跑到屏幕外，因此窄屏不允许任何横向溢出；
  新增公开只读端点 `GET /auth/methods`（只报 provider 名，不给 issuer/client_secret），
  登录页靠它发现自定义 provider 名的 OAuth，老服务端回 404 时前端退回探测
- [x] 新增只读端点 `GET /disk`（需会话）：报默认保存目录所在卷的可用/总容量，
  让 Web 前端的状态栏与桌面端一样有磁盘占用一格；只报容量不报路径，目录未设置时
  回 `{"unset":true}`，老服务端回 404 时前端按「不可用」显示
- [x] Web 前端样式与桌面端（mygo）对齐：配色/圆角/间距/字号直接取 mygo 的
  LightTheme/DarkTheme 实际取值；工具栏改图标按钮（清理带下拉菜单）、任务行操作
  改纯图标按钮（与桌面端同一套 Lucide 矢量）、状态栏补流量与磁盘占用；
  窄屏顶栏两行、下拉框定宽（不定宽会被最长的选项撑成四行并溢出到屏幕上方）
- [x] TLS 终止（`RemoteTLSCert`/`RemoteTLSKey`）：PEM 证书+私钥在构造期校验，  
  `http.Server.ServeTLS` 自动协商 HTTP/2，最低 TLS 1.2；只填其一/证书无效在绑端口前报错，  
  配置变更热重启且失败保留旧监听；同一路径上的证书文件更新（续期覆盖）通过文件  
  指纹感知并重载；设置页提供证书/私钥路径输入与六语言说明
- [x] `client_secret` 静态加密（AES-256-GCM + 配置目录 0600 `remote-secret.key`，  
  保存加密/加载解密/旧明文自动迁移/损坏清空不阻断启动；settings 测试见验收清单）

### P5 — Review 修复（审计发现项）

- [x] 反代支持（解待办项的前置实现）：`--remote-trust-proxy` CLI（托盘 → 引擎透传），  
  开启后登录限速采信 `X-Forwarded-For`、OAuth 回调地址采信 `X-Forwarded-Proto`；  
  设置页提供「反代信任已启用」只读状态行（`LDM_REMOTE_TRUST_PROXY`）
- [x] 系统账号可用性：`sysauth.AccountUsable`（锁定/无密码/过期）同时约束 OAuth 绑定与密码登录；  
  `Authenticate` 增加 shadow 过期日期校验（`ErrExpired`）
- [x] OAuth 绑定加固：同一 provider 下一个账号只允许一个 subject（防抢绑），  
  换身份必须先在设置页解绑；`/start` 按 IP 限流（20/min）、discovery 缓存 10 分钟、state 上限 256
- [x] 登录入口加固：密码校验并发上限 4（超时 429）、禁用判定移到口令校验之后、  
  登录成功响应 `Cache-Control: no-store`、系统认证关闭时系统账号登录按 401 处理
- [x] 非回环绑定校验按文档口径收紧：只认内置用户或系统认证（OAuth 只绑不建，不算认证来源）
- [x] 静态托管改为内嵌资源优先；目录覆盖加安全校验（见 P4）
- [x] worker socket 校验前置：先 Lstat + 校验权限/属主（含目录属主）再握手发 token
- [x] 进程内业务通道只接受 POST（与 worker 通道 `newMux` 方法语义一致）
- [x] 设置页补齐文档要求的行为：非回环地址写入前弹确认框（取消回退原值、已确认地址不重复弹）、
  保存失败错误（端口占用/静态目录非法/TLS 无效等）弹给用户且同一错误只弹一次、
  静态目录提示改为「留空托管内嵌资源」；远程页配置项齐全性由 UI 测试锁定

## 测试基线（每期均需通过）

- `go build ./...`、`go vet ./...`、`go test -count=1 ./...`、`go test -race ./internal/ui/`
- 新增：认证/ACL/加密单测、契约方法与 `openapi.yaml` 一致性测试、  
  `boundary_test` 确认 `remotehttp` 只进引擎不进托盘/UI、worker 数据互访隔离测试。

## 验收清单（已执行验证）

> 下表记录截至当前实际跑过并**通过**的验证。命令均为 `go test -count=1 <包>`；  
> 全量 `go build ./...`、相关包 `go vet` 均通过。未勾的验收项属于尚未实现的分期，  
> 不在此表内（见「分期与验收」）。

### P1-1 设置字段与数据模型

- [x] `internal/store/settings_remote_test.go::TestSettingsRemoteRoundTrip` — 8 个远程字段  
  （`RemoteEnabled/Mode/Host/Port/StaticDir/TLSCert/TLSKey/OAuthConfig`）写入后读回一致；  
  SQL 列 / 占位符 / 参数 / ON CONFLICT 更新项对齐。
- [x] `internal/settings/settings_test.go::TestNormalizeRemoteSettings` — `Normalize` 对  
  非法 `RemoteMode` 回落 `api`、空 `RemoteHost` 回落回环、越界端口夹取、非法  
  `RemoteOAuthConfig` JSON 清空。
- [x] 涉及包测试：`go test ./internal/store/ ./internal/appservice/ ./internal/settings/` 通过。

### P1-2 内置用户与会话存储

- [x] `internal/remoteauth/remoteauth_test.go::TestHashPassword` — argon2id 哈希正确、错密码不通过。
- [x] `TestSingleBuiltinUser` — 内置用户全库唯一（重复配置复用同一 ID、覆盖用户名/密码）、  
  系统绑定可多条共存。
- [x] `TestSessionLifecycle` — 会话签发、解析、撤销。
- [x] `TestSessionExpiryAndSliding` — 固定过期与滑动续期。
- [x] `TestOAuthBindAndPaths` — identity 绑定与查找、路径 ACL 覆盖/追加/读取。
- [x] `TestLoginLimiter` — 失败计数、临时封禁与解除。
- [x] `go test ./internal/remoteauth/` 通过。


### P1-3/P1-4 监督者双路径（进程内 appservice / 系统用户反向代理）

- [x] `internal/remotehttp/server_test.go::TestBuiltinUsesInProcessAppservice` — 唯一内置用户的  
  请求在进程内直连 appservice：请求体按契约解码、响应回写，**不触达 worker 池**（数据互通）。
- [x] `TestSystemUserProxiesToWorker` — 系统用户请求反向代理到 worker：会话 token 被替换为  
  worker Bearer token、请求体透传、上游响应头与响应体回写；不落到本地 appservice。
- [x] `TestAuthRequired` — 业务端点无会话 token 返回 401。
- [x] `TestLoginBadPassword` — 错误密码返回 401 且不签发会话。

### P1-4 worker socket 文件隔离

- [x] `internal/remotehttp/socket_test.go::TestVerifySocketPrivateOK` — 0600 文件 + 0700 目录  
  合法 socket 通过校验。
- [x] `TestVerifySocketPrivateRejectsLooseFilePerm` — 文件权限过宽（0666）被拒并提示 0600。
- [x] `TestVerifySocketPrivateRejectsLooseDirPerm` — 目录权限过宽（0755）被拒并提示 0700。
- [x] `TestVerifySocketPrivateRejectsWrongOwner` — 属主 uid 不符被拒。
- [x] `TestVerifySocketPrivateRejectsNonSocket` — 普通文件冒充 socket 被拒。
- [x] 通道为 unix socket 文件（`u-<用户哈希>/r-<nonce>.sock`），不监听 TCP 端口。

### Review 修复回归（nil 判空 / 安全 / 并发）

- [x] `TestInvalidSessionTokenReturns401` — 伪造 token 返回 401，不再因 `(nil,nil)` 解引用变 500。
- [x] `TestUnknownUsernameReturns401` — 不存在用户名返回 401（同时走假 argon2 防计时枚举）。
- [x] `TestDisabledUserForbidden` / `TestLogoutRevokesSession` — 禁用用户 403；登出后旧 token 失效。
- [x]（历史）`api_static` 曾明确返回 501 不静默托管；P4 已实现托管，对应测试见 P4 验收。
- [x] `TestNonLoopbackRequiresAuth` — 非回环绑定无认证来源时 `NewServer` 拒绝。
- [x] `TestSanitizeUserIDRejectsDotPaths` — `.`/`..` 不保留为目录片段。
- [x] `TestConfigureBuiltinUserRejectsEmptyPassword` / `TestPasswordChangeRevokesSessions` —  
  空密码拒绝；密码未变不踢会话、真改密撤销旧会话。
- [x] `TestCreateSystemUserIdempotent` — 重复登记同一系统账号复用绑定行。
- [x] `TestLoginLimiterIPDimension` — 轮换用户名仍被 IP 维度封禁；过期条目定期清理。
- [x] `TestPoolConcurrentBorrowRelease` — 8 路并发借还后 `active` 归零。
- [x] `TestPoolAcquireWaitsForInFlightStart` — 同用户并发首请求等待同一次启动，不抢 socket。

### P1-5 设置页 / 引擎接线 / 热重启

- [x] `internal/remotehttp/manager_test.go::TestManagerHotRestartAndBusyPortKeepsOld` —  
  首次 Apply 起监听；占用目标端口时 Apply 返回错误且**旧监听继续可达**；  
  关闭后地址清空。
- [x] `internal/appservice/remote_test.go::TestRemoteBuiltinManagement` — 首次配置必须有密码；  
  读取不回传密码；密码留空改名/改目录不丢原密码。
- [x] `TestOAuthBindingListAndDelete` — 绑定列表只读展示用户名与种类、解绑生效。
- [x] 契约一致性：`api.AllMethods` / `api.Spec` / proto / gRPC 客户端与服务端 /  
  `openapi.yaml` 四项管理方法同步，`go test ./internal/rpc/...` 通过。
- [x] 远程设置字段补齐 proto 与 grpcx 转换（`remote_tls_cert`/`remote_tls_key` 为 59/60 号字段）。
- [x] `enginemgr.WatchIdle` 在 `RemoteEnabled` 时不回收引擎；托盘在远程启用时对意外  
  退出做延迟重拉（主动退出不重拉）。

### P2 系统账号认证

- [x] `internal/sysauth/sysauth_test.go::TestVerifyHashVectors` — $6$/$5$/$1$/$y$ 向量正确、  
  错密码不通过；未知 crypt 格式明确拒绝。
- [x] `TestAuthenticateAndLockedAccounts` — 锁定账号（`!`）、未知用户、非法用户名拒绝；  
  成功时返回目标 uid/gid/home。
- [x] `TestValidUsername` — POSIX 账号名白名单挡住 `..`/`/`/`:`。
- [x] `internal/remotehttp/worker_env_test.go::TestWorkerEnvIsolated` — worker 带  
  `LDM_REMOTE_WORKER=1` 且 HOME/XDG\_* 指向目标用户；不继承监督者的 `LGDM_LOG_DIR`/`LGDM_DEBUG`
  （否则 root-only 日志目录会让降权 worker 启动即失败）。
- [x] `internal/remotehttp/systempaths_linux_test.go::TestWorkerStatePathsFallbackForPrivateConfig` /
  `TestWorkerStatePathsKeepsConfigDirWhenTraversable` / `TestWorkerStatePathsNonRootUnchanged` —
  root 系统认证下配置目录祖先不可穿越时回落到 `/var/lib/lgo-download-manager-<hash>`，可穿越/非 root 保持原布局。
- [x] 托盘 `-remote-system-auth` 透传到引擎并注入 UI 环境；引擎未开启时不读 shadow。

### P3 OAuth

- [x] `internal/remotehttp/oauth_test.go::TestOAuthFlowBindsExistingBuiltin` —  
  start 返回带 PKCE S256 的授权 URL；callback 换 token/claims、绑定 identity、  
  写路径 ACL、签发会话；state 重放返回 400。
- [x] `TestOAuthFlowRejectsUnknownUser` — claim 用户名不存在时 403 且不创建用户。
- [x] `TestOAuthFlowBindsSystemUser` — CLI 开启时绑定已有系统账号并签发会话。
- [x] `TestOAuthCallbackRejectsDisabledUser` — 已绑定 identity 的禁用用户不能借 OAuth 拿到会话。
- [x] `TestOAuthCallbackRejectsSystemUserWhenAuthDisabled` — 系统认证关闭后已绑定的系统用户 OAuth 也被拒。
- [x] `TestOAuthFlowDoesNotBindDisabledUser` — 首次 OAuth 绑定遇到禁用账号直接 403，不留下 identity 行。

### P2 worker 端到端 / socket 路径

- [x] `internal/remotehttp/worker_process_test.go::TestWorkerPoolRealProcessProxyAndRespawn` —  
  系统账号登录 → **真实子进程**拉起 → unix socket 0600/目录 0700/属主校验 →  
  反向代理透传请求体并替换 worker token → SIGKILL 后下一次请求自动重拉新 pid →  
  Close 清理 socket 并结束子进程。
- [x] `TestWorkerPoolFallsBackToShortRuntimeDir` — 运行时目录过长时退回短临时目录，  
  确保 socket 路径不超过 `sun_path` 上限，Close 时清理临时目录。
- [x] socket 路径缩短为 `u-<12位哈希>/r-<8位hex>.sock`（原 32 位 userID 拼路径在默认  
  `~/.config/.../remote-runtime` 下会超过 108 字节导致 worker 无法握手）。

### P4 静态资源托管

- [x] `internal/remotehttp/server_test.go::TestStaticModeServesFilesAndSPAFallback` —  
  根的 index.html、真实 JS 文件、SPA 无扩展名路由回退 index、缺失带扩展名资源 404、  
  POST 405；认证端点与业务前缀不被静态托管接管。
- [x] `TestStaticModeRejectsTraversalOutsideRoot` — `..` 路径穿越不能读出静态根目录外的文件。
- [x] `TestStaticModeRejectsSymlinkOutsideRoot` — 目录里的软链接不能把读取带出根目录（`os.Root`）。
- [x] `TestStaticModeServesEmbeddedAssets` — 未配置目录时托管内嵌前端资源（不读文件系统）。
- [x] `TestStaticModeRejectsSensitiveDir` — `/etc`、`/etc/…`、`/`、`/proc` 作为静态目录被拒绝。
- [x] `TestStaticModeRequiresValidDir` — 不存在/非目录/相对路径时 `NewServer` 报错；合法目录通过。
- [x] `TestGuardWriterPreservesFlusher` — 包装层透传 `http.Flusher`，反代事件流可实时 flush。
- [x] 六语言设置页文案移除「即将支持/预留」，`mygo generate` 重生成。

### P5 Review 修复

- [x] `internal/sysauth/sysauth_test.go::TestAccountUsableRejectsLockedAndExpired` —  
  锁定（`!`/`*`）、过期账号 `AccountUsable=false`；过期账号密码正确也被 `Authenticate` 拒绝（`ErrExpired`）。
- [x] `internal/remotehttp/oauth_test.go::TestOAuthRejectsSecondSubjectForSameUser` —  
  已绑定 sub-legit 的账号遇到 sub-attacker 同名 claim 登录 403，不留绑定行。
- [x] `TestOAuthStartRateLimited` — 未认证 `/start` 超过每分钟 20 次返回 429。
- [x] `TestOAuthRedirectURIHonorsForwardedProto` — 信任反代时 `X-Forwarded-Proto: https` 让回调地址变 https。
- [x] `internal/remotehttp/server_test.go::TestSystemUserLoginRejectedWhenAuthDisabled` —  
  系统认证关闭时系统账号登录返回 401（不用 403 泄露账号类型）。
- [x] `TestBusinessEndpointRejectsGET` — 进程内业务通道 GET 返回 405（方法语义与 worker 通道一致）。
- [x] `TestLoginRejectsWhenVerifiesSaturated` — 密码校验并发闸门占满时登录返回 429。
- [x] `internal/ui/settings_dialog_test.go::TestBuildSettingsContent_RemotePaneFields` —  
  远程页签包含开关/模式/地址端口/TLS/状态行/内置用户/OAuth 配置与绑定/解绑；`api` 模式隐藏静态目录；未启用显示「已停止」。
- [x] `TestIsLoopbackHostUI` — 回环判定与引擎侧一致（空/localhost/回环 IP 为回环，其余含域名为非回环）。
- [x] `TestSettingsPersist_SurfacesSaveErrorOnce` — 保存失败弹错且同一错误只弹一次，错误变化后重新弹。

### P4 TLS 终止

- [x] `internal/remotehttp/tls_test.go::TestNewServerTLSValidation` — 空配置保持明文；  
  只给证书/只给私钥/文件缺失/证书与私钥不匹配/内容损坏均在构造期报错。
- [x] `TestServerServesHTTPS` — 自签证书起 HTTPS 监听，登录成功并返回 token，  
  同端口明文 HTTP 请求被拒。
- [x] `TestManagerAppliesTLSAndKeepsOldOnBadCert` — 设置 TLS 后可经 HTTPS 探测；  
  证书路径错误/半套配置 Apply 报错且旧 HTTPS 监听保持在线；同路径换新证书后旧证书池  
  不再通过、新证书池通过；清空 TLS 字段热重启回明文。
- [x] 设置页新增 TLS 证书/私钥输入与说明，六语言文案生成。

### P4 client_secret 静态加密

- [x] `internal/secretbox/secretbox_test.go::TestEncryptDecryptRoundTrip` —  
  AES-256-GCM 往返、密文随机化且不含明文。
- [x] `TestKeyFilePermissionsAndReuse` — 密钥文件 0600、重开复用同一密钥、权限放宽后自动收紧。
- [x] `TestDecryptRejectsTamperingAndWrongKey` — 篡改密文/换密钥报错，历史明文透传。
- [x] `TestInvalidKeyFileRejected` — 损坏密钥文件明确报错。
- [x] `internal/settings/remote_secret_test.go::TestOAuthClientSecretEncryptedAtRest` —  
  库内 `client_secret` 为 `enc:v1:` 密文且不含明文、其他字段保持、密钥文件 0600、  
  `Load` 读回明文、二次保存可继续解密。
- [x] `TestOAuthLegacyPlaintextAutoMigrates` — 旧库明文在 `Load` 时自动加密回写且仍可解密。
- [x] `TestOAuthTamperedSecretClearedButConfigKept` — 坏密文清空 secret 但保留其余配置，引擎启动不失败。
- [x] `TestNormalizeRemoteTLS` — TLS 路径首尾空白归一。

### 构建与静态检查

- [x] `go build ./...` 通过。
- [x] `go vet ./internal/remotehttp/ ./internal/remoteauth/ ./internal/rpc/httpx/` 通过。
- [x] `go test -count=1 ./...` 全量通过（含 `boundary_test`、`openapi.yaml` 与 DTO 一致性）。
- [x] `go test -race -count=1 ./internal/ui/ ./internal/remotehttp/ ./internal/remoteauth/ ./internal/appservice/ ./internal/sysauth/`  
  通过（UI 远程面板的数据刷新改为同步调用，避免 mygo 响应式信号跨线程写）。
- [x] `GOOS=windows GOARCH=amd64 go build ./internal/remotehttp/ ./internal/remoteauth/ ./internal/sysauth/`  
  通过（`syscall.Stat_t` / `SysProcAttr.Credential` 已按 build tag 拆分到平台文件）。
- [x] `openapi.yaml` Settings schema 已补齐 8 个远程字段，与 DTO 一致。

### Alpine 真实环境验证（root + /etc/shadow + setuid worker）

> 环境：Alpine Linux 3.25 x86_64（musl），`CGO_ENABLED=0` 静态编译的真实 `lgdm-engine`；
> 配置目录 `/root/.config/lgo_download_manager`（`/root` 0700，模拟托盘默认路径），
> 环境含 `LGDM_LOG_DIR=<root-only 配置目录>`，启动参数 `--remote-system-auth`；
> 真实系统用户 `lgdmtest1/2/3`（uid 1002/1003/1004，shadow `$6$`；另将 lgdmtest2 哈希临时替换为
> yescrypt `$y$j9T$...` 验证 `$y$` 登录）；OAuth 使用本机 mock OIDC 端点。

- [x] 真实 shadow 登录：`$6$` 系统用户登录 200、错误密码/不存在用户 401；yescrypt `$y$` 哈希登录 200、
  错误密码 401；去除 `--remote-system-auth` 的引擎对真实系统账号密码返回 401，内置用户登录仍 200。
- [x] 降权进程与通道隔离：真实 worker 子进程 uid/gid 依次为 1002/1003/1004（real/effective/saved/fs 全一致）；
  HOME/USER/XDG 指向目标用户且不带 `LGDM_LOG_DIR`/`LGDM_DEBUG`；数据目录 0700 属主目标用户；
  unix socket 为文件型 0600、所在目录 0700 且属主目标用户；对外 TCP 18710 仅监督者监听，worker 无 TCP 端口。
- [x] 真实下载与数据隔离：经远程 API 为 lgdmtest1/2 各添加并完成 HTTP 下载（内容 sha256 一致、文件属主分别为
  1002/1003）；两人任务列表互不可见（各自仅见自己的 1 条任务）；su 到 lgdmtest1 读取 lgdmtest2 的
  `lgdm.sqlite`/列 socket 目录/连接其 unix socket 均被 OS 权限拒绝；系统用户无法读取 root 的 `auth.sqlite`。
- [x] worker 崩溃自愈与持久化：SIGKILL lgdmtest1 worker 后下一次远程请求 200 并拉起新 pid（仍 uid 1002），
  原任务数据保留；引擎优雅退出后全部 worker 结束；重启引擎后按持久化设置自动拉起远程监听，
  shadow 登录与任务数据、OAuth（密文解密）均正常。
- [x] 内置用户全功能与数据互通：远程 HTTP 登录后调用 `get_settings`/`remote_builtin_get` 等全部方法正常；
  远程内置用户 `add` 的任务本地内部 RPC `list` 可见，本地内部 RPC `add` 的任务远程内置用户 `list` 可见；
  内置用户请求不创建 worker 进程或数据目录（进程内直连主 appservice）。
- [x] 静态托管（`api_static`）：`/`、`/app.js` 免登录 200，SPA 无扩展名路由回退 index，缺失 `.js` 404，
  `..` 穿越不泄露静态根外文件；无会话访问业务端点 401。
- [x] OAuth（OIDC 授权码 + PKCE S256）：start 返回 S256 challenge；mock token 端点校验 `code_verifier`
  哈希一致后才发 token；绑定已有系统用户并路由到同一 worker 数据；state 重放 400；未知用户名 403 且
  auth.sqlite 不产生 user/identity 行；路径 claim 覆盖写入 `user_paths`；未先密码登录过的系统账号
  `lgdmtest3` 可由 OAuth 只绑不建并拉起 uid 1004 的真实 worker；重启后 OAuth 仍可用。
- [x] `client_secret` 静态加密：`lgdm.sqlite` 的 `remote_oauth_config` 中仅 `client_secret` 为 `enc:v1:` 密文，
  其他字段明文保留；`remote-secret.key` 0600 且内容为 32B 密钥的 base64；明文 secret 不出现在库/日志；
  重启后内部 RPC 取到解密明文、库中仍为密文。
- [x] 真实 CA 证书 TLS：OpenSSL 生成 CA 证书 + 含 SAN（IP:127.0.0.1/DNS:localhost）的服务器证书；
  Python 以 CA 校验 HTTPS 登录 200、不信任 CA 被拒、同端口明文 HTTP 被拒；`openssl s_client` 校验链
  `Verify return code: 0` 且协商 ALPN `h2`；同路径续期证书后保存设置热重载呈现新 serial；
  清空 TLS 字段热重载回明文 HTTP。
- [x] 实测发现并修复两个真实部署问题：
  1) 托盘设置了 root-only `LGDM_LOG_DIR`，降权 worker 继承后 `logging init: permission denied` 启动即退出
     → `workerEnv` 剔除将被覆盖的父进程键（日志/调试/HOME/XDG 等）后追加；
  2) root 默认配置目录在 `/root`（0700）下，即使数据叶子目录 chown 给系统用户也无法穿越
     → `DefaultWorkerStatePaths` 在 root 系统认证且配置祖先不可穿越时改用
     `/var/lib/lgo-download-manager-<hash>/{system,runtime}`（base 0711，叶子仍 0700 隔离）。

### 尚未执行（受环境或定位限制，随后续补齐）

- [x] 反代链路实现：`--remote-trust-proxy`（托盘 → 引擎透传）+ 登录限速采信 `X-Forwarded-For` +
  OAuth 回调采信 `X-Forwarded-Proto` + 设置页只读状态行（单元测试见 P5）。
- [ ] 真实 Nginx 反代链路部署级验证（TLS 终止本身已用真实 CA 证书验证；反代场景的
  `--remote-trust-proxy`、`X-Forwarded-For`/`Proto` 透传与限速维度尚未在本机部署验证）。

## 待定项

1. 特权最小化已定：不另起 helper；root 只用于「读 shadow + fork/setuid worker」，  
   两段代码分别收敛在 `sysauth` 与 `remotehttp.worker`，worker 内不再持特权/开监听。
2. 远程 API 暴露完整 DownloadService 还是精简子集（当前按「完整、唯一内置用户拥有全部功能、  
   不做方法限制」设计）。
3. OAuth 用通用 OIDC 还是指定 provider 预设（当前按通用 OIDC + 可选预设）。

