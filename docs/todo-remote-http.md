# 规划 TODO：远程 HTTP 服务

> 状态：**已完成**。本文档记录远程 HTTP 服务的当前设计与验收清单，  
> 需求口径变更时先改本文档再动代码。

## 需求口径

1. 设置中提供远程 HTTP 服务：可选**只开启 API**，或 **API + 前端静态资源**；可配置监听地址（host/IP）与端口。
2. 前端静态资源在 `RemoteMode=api_static` 时托管 `RemoteStaticDir` 目录：仅 GET/HEAD、不列目录、  
   未命中且无扩展名的路径回退 `index.html`（支持 SPA 路由）；默认托管内嵌前端资源，目录为显式覆盖。
3. 设置中**只有一个内置用户**（不提供多用户管理），由设置页配置用户名与密码；该内置用户  
   代表普通使用者，**拥有程序的全部功能，不做角色或方法级限制**。OAuth 只绑定该内置用户，  
   **不自动创建任何账号**。
4. **单进程数据架构**：远程服务监督者跑在主引擎进程内；内置用户鉴权后请求在进程内直连主引擎  
   appservice，与本地桌面用户共用主 `lgdm.sqlite`，**数据互通**。没有多用户、没有 worker 子进程、  
   没有 setuid 降权或按用户数据隔离。
5. **进程模型**：远程服务与本地桌面用户共享主引擎进程；业务请求复用 `internal/rpc/httpx` 的  
   `NewInProcessHandler`，api 契约新增方法零改动自动生效。
6. **不配置可访问目录**：唯一内置用户拥有全部功能，无目录 ACL 概念；设置页不提供可访问目录配置，
   OAuth 也不再做路径 claim 下发（旧库 `user_paths` 表在打开认证库时删除）。

## 一、架构落点

- `internal/remotehttp` 跑在引擎进程 `lgdm-engine` 内：
  - `Manager`：持有对外监听生命周期，设置保存后热重启（先绑新端口成功再停旧监听；失败保留旧监听）；  
    配置指纹含 TLS 证书/私钥文件状态，支持同路径续期热重载。
  - `Server`：对外 HTTP 监听、路由、认证端点、静态资源托管、TLS 终止、登录限速、并发闸门。
  - 业务请求模型：`/lgdm.v1.DownloadService/*` 鉴权后直接交给主引擎 appservice  
    （`httpx.NewInProcessHandler`），没有反向代理与独立数据目录。
- `internal/remoteauth`：独立认证库 `auth.sqlite`（与任务库分离），保存唯一内置用户、会话、
  OAuth 身份绑定。打开旧库时清理历史遗留的 `kind='system'` 用户及其会话/绑定，并 DROP 废弃的 `user_paths` 表。
- `internal/secretbox`：OAuth `client_secret` 静态加密（AES-256-GCM）。
- 监听独立于内部 RPC 通道；默认 `127.0.0.1`，非回环绑定必须已配置内置用户，保存前弹安全警告。
- `--remote-trust-proxy`（CLI，托盘 → 引擎透传）：仅在可信反代之后开启。开启后采信
  `X-Forwarded-For`（登录限速客户端 IP）与 `X-Forwarded-Proto`（OAuth 回调协议）；未开启时忽略，防伪造。
- 启用远程服务期间 `enginemgr.WatchIdle` 不释放主引擎；引擎崩溃时托盘自动重拉（主动退出不重拉）。

## 二、数据与权限边界

- **认证库与任务库分离**：监督者持有独立 `auth.sqlite`（users / sessions / oauth_identities）；
  任务数据仍在主 `lgdm.sqlite`。
- **内置用户无隔离**：进程内直连主 appservice，任务落在主 `lgdm.sqlite`，与本地桌面用户互通；
  远程会话仅做认证，不改数据路径。
- **唯一内置用户拥有程序全部功能**：不做角色分级、不做目录 ACL，不限制任何 api 方法（含 `save_settings` /
  `reset_settings` 等）。

## 三、配置模型

`store.Settings` / `api.Settings` 远程字段（`settings.Normalize` 统一夹取）：

| 字段 | 说明 | 默认 |
| --- | --- | --- |
| `RemoteEnabled` | 服务开关 | false |
| `RemoteMode` | `api`（仅业务 API）/ `api_static`（另托管前端静态资源） | `api` |
| `RemoteHost` / `RemotePort` | 绑定地址与端口（端口复用 `portcheck` 探测） | `127.0.0.1` / 18710 |
| `RemoteStaticDir` | 静态资源目录覆盖：留空托管内嵌资源（`internal/webassets`）；填写后须为绝对路径、存在且为目录、不在系统敏感目录；目录模式不托管隐藏文件、`os.Root` 防软链接逃逸 | 空（内嵌资源） |
| `RemoteTLSCert` / `RemoteTLSKey` | TLS 终止的 PEM 证书/私钥路径；两者都空 = 明文 HTTP，只填其一报错 | 空 |
| `RemoteOAuthConfig` | OAuth JSON（provider/issuer/client_id/client_secret/端点/scopes/用户名 claim）；由设置页表单序列化，用户无需手填 JSON；`client_secret` 落库前加密为 `enc:v1:...` | 空 |

认证库表（`internal/remoteauth`，`auth.sqlite` 目录 0700 / 文件 0600）：

- `users(id, username UNIQUE, kind, password_hash, disabled, created_at)`：单内置用户，部分唯一索引保证
  `kind='builtin'` 行全库唯一；`kind` 列保留用于兼容旧库。
- `sessions(token_hash, user_id, expires_at)`
- `oauth_identities(provider, subject, user_id)`

## 四、API 表面

- **业务 API**：复用 `api.CallMethods` 全部方法（REST 路径 + NDJSON 事件流，风格对齐 `rpc/httpx`）。
- **认证端点**（新 REST）：`/auth/login`、`/auth/logout`、`/auth/me`、`/auth/methods`、
  `/auth/oauth/{provider}/start`、`/auth/oauth/{provider}/callback`。
- **只读辅助**：`GET /disk`（需会话）报默认保存目录所在卷容量，不报路径。
- **契约新增管理方法**（同步 `api/methods.go` + `openapi.yaml` + proto 重生成 + 契约测试）：
  `remote_builtin_get/configure`（单内置用户：用户名/密码/disabled，无列表/增删改）、
  `oauth_binding_list/delete`（绑定列表仅 provider/subject/username）。
- **事件流**：走进程内 appservice 的事件订阅，与桌面端一致。

## 五、认证设计

1. **唯一内置用户**：设置页配置用户名 + argon2id 密码（覆盖式 upsert，全库唯一，空密码拒绝，  
   改密/禁用撤销旧会话）；拥有程序全部功能、无角色分级。会话 token 随机 32B、库存 SHA-256 哈希，  
   滑动窗口（剩余不足 30min 续到 12h，持续活跃可一直续期）；登录失败按 IP+用户名与 IP 双维度限速，  
   反代后可开启 `TrustProxy` 信任 XFF。未知用户名也做一次假 argon2 校验，避免计时枚举；  
   密码校验有并发上限（同时最多 4 个 argon2 校验，等待超时返回 429）；禁用判定放在口令校验之后  
   （不拿 403 泄露账号存在）；登录成功响应带 `Cache-Control: no-store`。
2. **OAuth（OIDC 授权码 + PKCE）**：
   - 回调解 `(provider, subject)`：命中且仍属于当前内置用户 → 签发会话；
   - 未命中 → claim 用户名与已配置内置用户一致才绑定 identity 并签发会话，否则 403；  
     **绝不自动创建任何账号**；已绑定 identity 若不属于当前内置用户同样拒绝；
   - 同一 provider 下一个账号只允许绑定一个 subject，换身份必须先在设置页解绑（防抢绑）；
   - `/start` 未认证且会外呼 IdP：按 IP 限流（每分钟 20 次）、discovery 缓存 10 分钟、  
     state 表上限 256 条（超限淘汰最旧），state 一次性、10 分钟有效；
   - 设置页支持绑定列表展示与解绑；`client_secret` 静态加密：AES-256-GCM（`internal/secretbox`），  
     主密钥随机 32B 存配置目录 `remote-secret.key`（0600，不依赖系统密钥环/DBus）；库内只存  
     `enc:v1:...` 密文、不落日志；读取时透明解密，旧库明文在加载时自动加密回写；密钥丢失/损坏只  
     清空 secret 并记日志，不阻断引擎启动；备份/迁移配置目录需连同 `remote-secret.key` 一起带走。

## 六、设置 UI（新页签「远程服务」）

`settings_dialog.go` 在「自适应」与「关于」之间插一页；locales 六语言 + `mygo generate` 重生成，
Web 端 `internal/webassets/dist/js/settings.js` 使用同一套文案（服务端从共享 `locales/` 返回 `/locales/<lang>.json`）。

1. 服务开关；模式单选（API / API + 静态资源）；选 `api_static` 时显示静态资源目录输入框（留空 = 内嵌资源）；
2. 监听地址 + 端口（`portcheck` 实时探测）；非回环绑定保存弹确认；TLS 证书/私钥路径输入与说明；
3. 认证面板（**只有一个内置用户，拥有全部功能**）：
   - 单用户配置面板：用户名 + 密码（覆盖式配置，掩码输入）；
   - OAuth 表单（启用开关 + provider / issuer / client_id / client_secret / scopes / 用户名 claim /
     三个可选自定义端点，附回调地址提示）+ 独立「保存 OAuth 配置」按钮（校验后落库，不逐键保存）；
   - OAuth 绑定列表：逐行展示 provider · username（subject）并附解绑按钮，Web 端同口径；
   - 开启反代信任时显示「反代信任已启用」只读状态行；
4. 服务状态行（已启用（地址）/已停止），保存后热重启提示；监听启动失败（端口占用等）在保存时弹错；
5. 设置保存副作用热重启监听（仿 `ApplyProxy`）；端口占用保留旧监听并报错到 UI。

## 七、分期与验收

### P1 — 骨架 + 唯一内置用户（单进程数据互通）

- [x] 设置字段 / `Normalize` / store 迁移（8 个远程字段）
- [x] 设置页「远程服务」页签（开关/模式/地址端口/单用户配置/状态行，六语言）
- [x] `internal/remotehttp` 监督者骨架 + 鉴权中间件 + 静态资源开关
- [x] 内置用户**进程内直连 appservice**（`httpx.NewInProcessHandler`，与主 `lgdm.sqlite` 数据互通）
- [x] 唯一内置用户配置 / 会话 / 登录限速（argon2id、会话续期、OAuth 绑定表）
- [x] `enginemgr.WatchIdle` 联动（远程启用不释放引擎）+ 引擎意外退出时托盘自动重拉
- [x] 引擎接线：`lgdm-engine` 启动监督者（`remotehttp.Manager`）+ 设置保存热重启；认证库 `auth.sqlite`
- [x] 契约新增管理方法：`remote_builtin_get/configure`、`oauth_binding_list/delete`
  （api/proto/两种传输/openapi 同步；`enginemgr` 转发这四个方法）
- [x] 验收：内置用户拥有全部 api 功能且与桌面数据互通；设置保存后监听热重启；端口占用报错不中断旧监听。

### P2 — OAuth

- [x] OIDC 授权码 + PKCE 流程（start/callback/会话签发）；state 一次性、10 分钟有效
- [x] 绑定唯一内置用户，**不自动创建任何账号**
- [x] 设置页表单式 OAuth 配置 + 绑定列表逐行解绑入口；契约管理方法 + `openapi.yaml` 同步 + 契约测试
- [x] 验收：绑定登录成功；账号不存在一律拒绝且不创建；state 重放被拒。

### P3 — 静态资源托管与 Web 前端

- [x] 静态资源托管（兑现 `api_static` 开关）：GET/HEAD、防路径穿越、不列目录、SPA 回退 `index.html`；
  静态资源免登录（登录页资源需可加载），业务/认证前缀仍由更具体路由优先处理；默认托管**内嵌前端资源**
  （`internal/webassets` go:embed），`RemoteStaticDir` 仅作显式覆盖（绝对路径 + 拒绝系统敏感目录 +
  隐藏文件不托管 + `os.Root` 防软链接逃逸）
- [x] 内嵌 Web 前端（`internal/webassets/dist/`）：纯手写 HTML + CSS + 原生 JS，无框架、无 CDN、无构建步骤；
  登录页 + 任务列表 + 任务详情 + 新建/编辑任务对话框 + 设置页（含远程服务页签）；六语言与桌面端共用
  同一套 key，深浅色主题跟随系统；窄屏布局与桌面端样式对齐
- [x] 新增公开只读端点 `GET /auth/methods`（只报 provider 名，不给 issuer/client_secret）
- [x] 新增只读端点 `GET /disk`（需会话）：报默认保存目录所在卷的可用/总容量，不报路径

### P4 — TLS 终止与 secret 加密

- [x] TLS 终止（`RemoteTLSCert`/`RemoteTLSKey`）：PEM 证书+私钥在构造期校验，`ServeTLS` 自动协商
  HTTP/2，最低 TLS 1.2；只填其一/证书无效在绑端口前报错；配置变更热重启且失败保留旧监听；
  同一路径上的证书文件更新通过文件指纹感知并重载
- [x] `client_secret` 静态加密（AES-256-GCM + 配置目录 0600 `remote-secret.key`，保存加密/加载解密/
  旧明文自动迁移/损坏清空不阻断启动）

### Review 修复（审计发现项）

- [x] 反代支持：`--remote-trust-proxy` CLI（托盘 → 引擎透传），登录限速采信 `X-Forwarded-For`、
  OAuth 回调地址采信 `X-Forwarded-Proto`；设置页提供「反代信任已启用」只读状态行
- [x] OAuth 绑定加固：同一 provider 下一个账号只允许一个 subject；`/start` 按 IP 限流（20/min）、
  discovery 缓存 10 分钟、state 上限 256
- [x] 登录入口加固：密码校验并发上限 4（超时 429）、禁用判定移到口令校验之后、登录成功响应
  `Cache-Control: no-store`、未知用户名统一 401 并走假 argon2
- [x] 非回环绑定校验：必须已配置内置用户（OAuth 只绑不建，不算认证来源）
- [x] 静态托管改为内嵌资源优先；目录覆盖加安全校验
- [x] 进程内业务通道只接受 POST
- [x] 设置页补齐：非回环地址写入前弹确认框、保存失败弹错且同一错误只弹一次、静态目录提示改为
  「留空托管内嵌资源」；远程页配置项齐全性由 UI 测试锁定
- [x] 移除多系统用户架构：删除系统认证（shadow crypt / `--remote-system-auth`）、setuid worker
  子进程、unix socket 隔离与按用户数据目录；认证库打开时清理旧 `kind='system'` 遗留数据；
  `OAuthBinding` 不再暴露 `kind` 字段
- [x] 去掉可访问目录配置：删除 `RemoteBuiltinConfig.paths`、`user_paths` 表（migrate 时 DROP）与
  OAuth `paths_claim`/`paths_claim_mode`；OAuth 配置由手写 JSON 改为桌面/Web 两端表单字段

## 测试基线

- `go build ./...`、`go vet ./...`、`go test -count=1 ./...`、`go test -race ./internal/ui/`
- 新增：认证/加密单测、契约方法与 `openapi.yaml` 一致性测试、
  `boundary_test` 确认 `remotehttp` 只进引擎不进托盘/UI。

## 验收清单（已执行验证）

> 下表记录实际跑过并**通过**的验证。命令均为 `go test -count=1 <包>`；全量
> `go build ./...`、相关包 `go vet` 均通过。

### 设置字段与数据模型

- [x] `internal/store/settings_remote_test.go::TestSettingsRemoteRoundTrip` — 8 个远程字段  
  （`RemoteEnabled/Mode/Host/Port/StaticDir/TLSCert/TLSKey/OAuthConfig`）写入后读回一致。
- [x] `internal/settings/settings_test.go::TestNormalizeRemoteSettings` — `Normalize` 对
  非法 `RemoteMode` 回落 `api`、空 `RemoteHost` 回落回环、越界端口夹取、非法
  `RemoteOAuthConfig` JSON 清空。
- [x] `TestNormalizeRemoteTLS` — TLS 路径首尾空白归一。
- [x] 涉及包测试：`go test ./internal/store/ ./internal/appservice/ ./internal/settings/` 通过。

### 内置用户与认证库

- [x] `internal/remoteauth/remoteauth_test.go::TestHashPassword` — argon2id 哈希正确、错密码不通过。
- [x] `TestSingleBuiltinUser` — 内置用户全库唯一（重复配置复用同一 ID、覆盖用户名/密码）；
  直查 `users` 表确认只有 1 行（不依赖带 `kind` 过滤的查询函数）。
- [x] `TestSessionLifecycle` — 会话签发、解析、撤销。
- [x] `TestSessionExpiryAndSliding` — 固定过期与滑动续期。
- [x] `TestOAuthBind` — identity 绑定、查找与解绑。
- [x] `TestLoginLimiter` / `TestLoginLimiterIPDimension` — 失败计数、临时封禁、IP 维度防绕过。
- [x] `TestOpenCleansLegacySystemUsers` — 旧版 `kind='system'` 用户及其会话、OAuth 绑定在打开认证库时
  清理，旧 `user_paths` 表被 DROP，只保留内置用户；遗留用户数据用**原始 SQL 计数**断言清理干净
  （查询函数带 `kind='builtin'` 过滤，用它断言会掩盖清理缺失），并查 `sqlite_master` 确认表已删除。
- [x] `TestConfigureBuiltinUserRejectsEmptyPassword` / `TestPasswordChangeRevokesSessions` —
  空密码拒绝；密码未变不踢会话、真改密撤销旧会话。
- [x] `go test ./internal/remoteauth/` 通过。

### 监督者与进程内 appservice

- [x] `internal/remotehttp/server_test.go::TestBuiltinUsesInProcessAppservice` — 唯一内置用户的
  请求在进程内直连 appservice：请求体按契约解码、响应回写，与主引擎数据互通。
- [x] `TestAuthRequired` — 业务端点无会话 token 返回 401。
- [x] `TestLoginBadPassword` / `TestUnknownUsernameReturns401` — 错误密码/未知用户返回 401。
- [x] `TestInvalidSessionTokenReturns401` — 伪造 token 返回 401，不因 `(nil,nil)` 解引用变 500。
- [x] `TestDisabledUserForbidden` / `TestLogoutRevokesSession` — 禁用用户 403；登出后旧 token 失效。
- [x] `TestNonLoopbackRequiresAuth` — 非回环绑定未配置内置用户时 `NewServer` 拒绝。
- [x] `TestBusinessEndpointRejectsGET` — 进程内业务通道 GET 返回 405。
- [x] `TestLoginRejectsWhenVerifiesSaturated` — 密码校验并发闸门占满时登录返回 429。
- [x] `TestGuardWriterPreservesFlusher` — 包装层透传 `http.Flusher`，流式响应可实时 flush。
- [x] `TestAuthMethodsReportsLoginMethods` — 只报 provider 名，不泄露 issuer/client_secret。

### 设置页 / 引擎接线 / 热重启

- [x] `internal/remotehttp/manager_test.go::TestManagerHotRestartAndBusyPortKeepsOld` —
  首次 Apply 起监听；占用目标端口时 Apply 返回错误且**旧监听继续可达**；关闭后地址清空。
- [x] `internal/appservice/remote_test.go::TestRemoteBuiltinManagement` — 首次配置必须有密码；
  读取不回传密码；密码留空改名不丢原密码。
- [x] `TestRemoteBuiltinDisabledState` — 首次配置请求禁用即落库；状态未变不重复写（改密码不把
  禁用改回启用）；显式启用/禁用均落库。
- [x] `TestOAuthBindingListAndDelete` — 绑定列表展示 provider/subject/username、解绑生效。
- [x] 契约一致性：`api.AllMethods` / `api.Spec` / proto / gRPC 客户端与服务端 /
  `openapi.yaml` 四项管理方法同步，`go test ./internal/rpc/...` 通过。
- [x] 远程设置字段补齐 proto 与 grpcx 转换（`remote_tls_cert`/`remote_tls_key` 为 59/60 号字段）。
- [x] `enginemgr.WatchIdle` 在 `RemoteEnabled` 时不回收引擎；托盘在远程启用时对意外退出做延迟重拉。
- [x] `internal/ui/settings_dialog_test.go::TestBuildSettingsContent_RemotePaneFields` —
  远程页签包含开关/模式/地址端口/TLS/状态行/内置用户/OAuth 配置与绑定/解绑；`api` 模式隐藏静态目录；
  未启用显示「已停止」。
- [x] `TestIsLoopbackHostUI` / `TestSettingsPersist_SurfacesSaveErrorOnce`。
- [x] `internal/ui/remote_oauth_form_test.go::TestOAuthFormRoundTrip` /
  `TestOAuthFormLegacyPathsDroppedAndValidation` / `TestBuildSettingsContent_RemoteOAuthExpanded` —
  表单 JSON 与 `remotehttp.ParseOAuthConfig` 往返一致、重复序列化文本稳定、旧 `paths_claim` 字段丢弃、
  缺 client_id / issuer 校验拦截、启用后表单字段展开。

### OAuth / 加密 / TLS

- [x] `internal/remotehttp/oauth_test.go::TestOAuthFlowBindsExistingBuiltin` —
  start 返回带 PKCE S256 的授权 URL；callback 换 token/claims、绑定 identity、
  签发会话；state 重放返回 400。
- [x] `TestOAuthFlowRejectsUnknownUser` — claim 用户名不是内置用户时 403 且不创建用户。
- [x] `TestOAuthCallbackRejectsDisabledUser` — 已绑定 identity 的禁用用户不能借 OAuth 拿到会话。
- [x] `TestOAuthFlowDoesNotBindDisabledUser` — 首次 OAuth 绑定遇到禁用账号直接 403，不留下 identity 行。
- [x] `TestOAuthRejectsSecondSubjectForSameUser` — 同一 provider 下另一 subject 同名 claim 登录 403。
- [x] `TestOAuthStartRateLimited` / `TestOAuthRedirectURIHonorsForwardedProto`。
- [x] `internal/secretbox/secretbox_test.go` — AES-256-GCM 往返/随机化、密钥文件 0600 与复用、
  篡改/换密钥拒绝、损坏密钥文件拒绝。
- [x] `internal/settings/remote_secret_test.go` — 库内 `client_secret` 为 `enc:v1:` 密文、
  `Load` 透明解密、旧明文自动加密迁移、坏密文清空不阻断。
- [x] `internal/remotehttp/tls_test.go::TestNewServerTLSValidation` / `TestServerServesHTTPS` /
  `TestManagerAppliesTLSAndKeepsOldOnBadCert` — 证书构造期校验、HTTPS 登录、明文被拒、
  坏证书保留旧监听、同路径续期重载、清空 TLS 回明文。

### 静态资源托管

- [x] `TestStaticModeServesFilesAndSPAFallback` — 根的 index.html、真实 JS 文件、SPA 无扩展名
  路由回退 index、缺失带扩展名资源 404、POST 405；认证端点与业务前缀不被静态托管接管。
- [x] `TestStaticModeRejectsTraversalOutsideRoot` / `TestStaticModeRejectsSymlinkOutsideRoot`。
- [x] `TestStaticModeServesEmbeddedAssets` / `TestStaticModeRejectsSensitiveDir` /
  `TestStaticModeRequiresValidDir`。

### 构建与静态检查

- [x] `go build ./...` 通过。
- [x] `go vet ./...` 通过。
- [x] `go test -count=1 ./...` 全量通过（含 `boundary_test`、`openapi.yaml` 与 DTO 一致性）。
- [x] `go test -race -count=1 ./internal/ui/ ./internal/remotehttp/ ./internal/remoteauth/ ./internal/appservice/` 通过。
- [x] `GOOS=windows GOARCH=amd64 go build ./...` 通过。

## 待定项

1. （已定）远程 API 暴露完整 DownloadService：唯一内置用户拥有全部功能、不做方法限制、不做角色分级。
2. （已定）OAuth 采用通用 OIDC 授权码 + PKCE，不绑定特定 provider 预设。
3. 真实 Nginx 反代链路部署级验证（`--remote-trust-proxy`、`X-Forwarded-For/Proto` 透传与限速维度）。
