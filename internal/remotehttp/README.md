# 远程 HTTP 服务（remotehttp）

`internal/remotehttp` 是远程 HTTP 服务的监督者：对外监听、认证、会话管理，并把业务
请求交给主引擎的 appservice。

它跑在**下载引擎进程**（`lgdm-engine`）内。服务只有一个内置用户；鉴权通过后请求
在**进程内**直连主引擎 appservice（`httpx.NewInProcessHandler`），与本地桌面用户
共用主 `lgdm.sqlite`、数据互通。没有多用户、worker 子进程或反向代理。

业务接口复用项目现成的 HTTP 传输（`internal/rpc/httpx`）暴露的
`/lgdm.v1.DownloadService/*`，监督者**不重新实现任何业务方法**——api 契约新增
方法时这里零改动、自动透传。

远程服务让 lgdm 可以在浏览器、手机或另一台电脑上管理下载任务。它是**可选**
功能：默认关闭，关闭时不监听任何端口。

## 依赖边界

| 方向 | 说明 |
| --- | --- |
| 依赖 | `internal/api`、`internal/rpc/httpx`、`internal/remoteauth`、`internal/secretbox`、`internal/webassets`、`internal/store`、`internal/logging`、`locales` |
| 被依赖 | `cmd/lgdm-engine`（启动监督者）、`internal/appservice`（远程管理方法） |

边界测试 `boundary_test` 确认本包**只进引擎进程，不进托盘与 UI**。

## 功能概览

| 能力 | 说明 |
| --- | --- |
| 仅 API 模式 | 只暴露业务 API（`/lgdm.v1.DownloadService/*`），适合自建前端接入 |
| API + 前端模式 | 额外托管内嵌 Web 前端，浏览器直接访问即可使用完整界面 |
| 唯一内置用户 | 只有一个内置账号，拥有程序全部功能，不做角色分级 |
| OAuth 登录 | OIDC 授权码 + PKCE，**只绑定到已存在的内置用户，不创建账号** |
| TLS 终止 | 配置 PEM 证书与私钥后自动协商 HTTP/2，最低 TLS 1.2 |
| 登录限速 | 按 IP 与「IP + 用户名」双维度限制失败尝试 |
| 反代支持 | 可信反向代理之后开启 `-remote-trust-proxy` |

## 配置

全部通过设置页「远程服务」页签配置（桌面端与 Web 端同一套字段）。

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `RemoteEnabled` | `false` | 服务开关 |
| `RemoteMode` | `api` | `api`（仅业务 API）/ `api_static`（另托管前端静态资源） |
| `RemoteHost` | `127.0.0.1` | 绑定地址 |
| `RemotePort` | `18710` | 绑定端口 |
| `RemoteStaticDir` | 空 | 静态资源目录覆盖；留空托管内嵌资源 |
| `RemoteTLSCert` / `RemoteTLSKey` | 空 | TLS 终止的 PEM 证书/私钥路径；两者都空 = 明文 |
| `RemoteOAuthConfig` | 空 | OAuth 配置 JSON，由设置页表单序列化生成 |

保存设置会**热重启**监听：新配置先构造并绑端口，成功后才停旧监听；绑失败（例如端口
被占用）时旧监听原样保留，错误直接弹到界面上。

归一规则（非法模式回落 `api`、空地址回落回环、越界端口回落默认、非法 OAuth JSON
清空）见 [internal/settings](../settings/README.md)。

### 非回环绑定

绑定到非回环地址（如 `0.0.0.0`）前必须已配置内置用户，保存时还会弹出安全警告。
原因很直接：非回环地址下服务对整个网络可达，认证是唯一防线。未配置内置用户时
`NewServer` 直接拒绝构造。

## `Manager` 与 `Server`

| 类型 | 职责 |
| --- | --- |
| `Manager` | 持有对外监听的生命周期，让设置保存后的热重启成为一次原子操作 |
| `Server` | 对外 HTTP 监听、路由、认证端点、静态资源托管、TLS 终止、登录限速、并发闸门 |

### 热重启

`Manager.Apply` 的顺序是：**先构造新配置并绑端口，成功后才停旧监听**。绑失败
（例如端口占用）时旧监听原样保留，错误通过 `settings.Save` 的返回值直达 UI。

`configKey` 里除了开关、地址、端口、模式、静态目录外，还包含 TLS 证书/私钥文件的
**状态指纹**（路径 + mtime + 大小）。仅路径相同不能说明证书没变，否则续期覆盖文件
后保存设置会被误判为「无变更」而跳过热重启。

### 模式

```go
const (
    ModeAPI       Mode = "api"        // 只暴露业务 API
    ModeAPIStatic Mode = "api_static" // API + 托管前端静态资源
)
```

## 端点

| 端点 | 鉴权 | 说明 |
| --- | --- | --- |
| `POST /auth/login` | 公开 | 用户名密码登录，签发会话 |
| `POST /auth/logout` | 需会话 | 撤销当前会话 |
| `GET /auth/me` | 需会话 | 当前会话用户信息 |
| `GET /auth/methods` | 公开 | 登录方式发现：是否支持密码、OAuth provider 名 |
| `GET /auth/oauth/{provider}/start` | 公开 | 发起 OAuth 授权，返回授权 URL |
| `GET /auth/oauth/{provider}/callback` | 公开 | OAuth 回调，换 token 并签发会话 |
| `GET /disk` | 需会话 | 默认保存目录所在卷的可用/总容量（不报路径） |
| `GET /version` | 需会话 | 构建版本号 / 提交号 / 构建时间（设置页「关于」用） |
| `GET /logs` | 需会话 | 最近日志末尾若干行（只读；无日志文件时回 `{"unset":true}`） |
| `POST /torrent` | 需会话 | 上传 `.torrent` 文件到服务端 `TorrentDir`，返回本地路径（Web 端「添加种子」用） |
| `POST /lgdm.v1.DownloadService/<方法>` | 需会话 | 业务 API |

`/auth/methods` 只暴露 provider 名，不给 issuer / client_id / client_secret。

业务通道**只接受 POST**。

### 契约新增的管理方法

`remote_builtin_get`、`remote_builtin_configure`（单内置用户的用户名/密码/禁用状态，
无列表、无增删改）、`oauth_binding_list`、`oauth_binding_delete`。

## 认证

### 唯一内置用户

服务只有一个内置用户，在设置页配置用户名与密码：

- 密码用 argon2id 哈希存储，覆盖式配置，全库唯一，空密码拒绝；
- 改密或禁用会撤销该用户的旧会话；
- 会话 token 随机 32 字节，库存 SHA-256 哈希，滑动窗口续期（剩余不足 30 分钟
  续到 12 小时，持续活跃可一直续期）。

内置用户代表普通使用者，**拥有程序的全部功能**：不做角色分级、不限制任何 API
方法，也不做目录级 ACL。存储与会话的实现见 [internal/remoteauth](../remoteauth/README.md)。

### 登录加固

- 登录失败按「IP + 用户名」与「IP」两个维度限速；
- 未知用户名也走一次假 argon2 校验，避免通过响应时间枚举账号；
- 密码校验有并发上限（同时最多 4 个 argon2 校验），闸门占满时返回 429；
- 禁用判定放在口令校验**之后**，不用 403 泄露账号是否存在；
- 登录成功响应带 `Cache-Control: no-store`。

### OAuth（OIDC 授权码 + PKCE）

- 回调解按 `(provider, subject)` 查绑定：命中且仍属于当前内置用户 → 签发会话；
- 未命中时，claim 的用户名必须与已配置的内置用户一致才绑定并签发会话，否则 403；
  **绝不自动创建任何账号**；
- 同一 provider 下一个账号只允许绑定一个 subject，换身份必须先在设置页解绑；
- `/start` 未认证且会外呼 IdP：按 IP 限流（每分钟 20 次）、discovery 缓存 10 分钟、
  state 表上限 256 条（超限淘汰最旧），state 一次性、10 分钟有效。

`client_secret` 落库前用 AES-256-GCM 加密（[internal/secretbox](../secretbox/README.md)，
密文带 `enc:v1:` 前缀），主密钥是随机 32 字节、存在配置目录的 `remote-secret.key`
（0600，不依赖系统密钥环或 DBus）。库内只存密文、不落日志；读取时透明解密，旧库里
的明文在加载时自动加密回写。密钥丢失或损坏只清空 secret 并记日志，不阻断引擎启动。

> **备份提醒**：迁移或备份配置目录时必须连同 `remote-secret.key` 一起带走，否则
> 已保存的 OAuth `client_secret` 无法解密。

## 静态资源托管

默认托管**内嵌**的 Web 前端（[internal/webassets](../webassets/README.md)，构建期
`go:embed` 进二进制），运行期不读文件系统。

显式配置 `StaticDir` 时以目录为准（自建前端或私有部署），但要先过安全校验：

- 必须是绝对路径、存在且是目录；
- 不能位于系统敏感目录之下（`/etc`、`/proc`、`/usr` 等）——静态托管是免登录的，
  指到敏感位置等于开出一个匿名读文件接口；
- 隐藏文件（`.` 开头）一律 404；
- 用 `os.Root` 打开目录，软链接不能把读取带出根目录。

未命中且**无扩展名**的路径回退 `index.html`（支持 SPA 路由），带扩展名但未命中返回
404。静态资源免登录（登录页资源需要能加载），业务与认证前缀由更具体的路由优先
处理。

`/locales/<lang>.json` 不在 `dist/` 里放副本：静态目录缺文件时回退到共享的内嵌
语言包 `locales/`（静态目录里有同名文件则以静态目录为准）。

## TLS 终止

`TLSCertFile` / `TLSKeyFile` 是 PEM 证书与私钥路径，两者都为空表示明文 HTTP，
只填其一在绑端口前就报错。证书在构造期用 `LoadX509KeyPair` 校验，`ServeTLS`
自动协商 HTTP/2，最低 TLS 1.2。

## 反向代理

在可信反向代理之后部署时，用 `-remote-trust-proxy` 开启对 `X-Forwarded-For` 与
`X-Forwarded-Proto` 的采信：前者用于登录限速的客户端 IP 判定，后者用于 OAuth
回调地址的协议推导。

未开启时这两个头一律忽略——否则客户端可以随意伪造 XFF 绕过限速。

真实 Nginx 反代链路的部署级验证仍是待定项。

## 与进程模型的关系

- 远程服务与本地桌面用户**共享主引擎进程**，业务请求进程内直连主 appservice，
  没有反向代理、没有 worker 子进程、没有按用户隔离的数据目录；
- 认证库 `auth.sqlite` 与任务库 `lgdm.sqlite` 分离；
- 启用远程服务期间 `enginemgr.WatchIdle` **不释放**引擎；引擎崩溃时托盘自动重拉
  （主动退出不重拉）；
- 远程监听独立于内部 RPC 通道，与托盘 ↔ UI / 托盘 ↔ 引擎两条内部通道互不干扰。

## 安全边界

| 边界 | 现状 |
| --- | --- |
| 多用户 / 角色分级 | 没有。唯一内置用户拥有全部功能 |
| 目录级 ACL | 没有。内置用户可访问全部功能，无可访问目录配置 |
| 传输加密 | 默认明文 HTTP；需要加密时配置 TLS 证书，或在反代层终止 TLS |
| 限速绕过 | 反代后需开启 `-remote-trust-proxy`，否则 XFF 被忽略 |
| OAuth 自动建号 | 不允许。只绑定到已存在的内置用户 |

## 安全加固

| 风险 | 处理 |
| --- | --- |
| 非回环绑定 | `NewServer` 拒绝——未配置内置用户时直接失败 |
| 登录暴力破解 | `remoteauth.LoginLimiter` 按 IP 与「IP + 用户名」双维度限速 |
| 密码校验 DoS | argon2id 每次占 64 MiB，验证并发闸门为 4，超时返回 429 |
| XFF 伪造 | 默认忽略 `X-Forwarded-For`；只有开启 `TrustProxy` 才采信 |
| 账号枚举 | 未知用户名也做一次假 argon2 校验；禁用判定放在口令校验之后 |
| OAuth 抢绑 | 同一 provider 下一个账号只允许绑定一个 subject |

`TrustProxy` 由托盘的 `-remote-trust-proxy` 透传到引擎。

## 测试

```sh
go test -v ./internal/remotehttp/
```

覆盖：内置用户进程内直连 appservice、鉴权与会话生命周期、OAuth 绑定与拒绝路径、
TLS 构造期校验与热重载、静态托管（SPA 回退 / 目录逃逸 / 软链接逃逸 / 敏感目录
拒绝）、端口占用时保留旧监听。
