# 远程认证库（remoteauth）

`internal/remoteauth` 持有远程 HTTP 服务的认证数据：**唯一内置用户**、会话与
OAuth 身份绑定。

它使用**独立的认证库** `auth.sqlite`，与任务库 `lgdm.sqlite` 分离：认证信息不与
下载任务混在一起，两者的生命周期与备份策略可以各自独立。

调用方是 [internal/remotehttp](../remotehttp/README.md) 的监督者；本包只管认证数据
的存取，不涉及监听、路由与静态托管。

## 依赖边界

只依赖 `internal/api` 与标准库（SQLite 驱动、argon2id、crypto）。不依赖契约之外的
任何业务包，也不依赖 `internal/rpc`。

## 表结构

| 表 | 字段 | 说明 |
| --- | --- | --- |
| `users` | `id`、`username UNIQUE`、`kind`、`password_hash`、`disabled`、`created_at` | 单内置用户，部分唯一索引保证 `kind='builtin'` 行全库唯一 |
| `sessions` | `token_hash`、`user_id`、`expires_at` | 会话 |
| `oauth_identities` | `provider`、`subject`、`user_id` | OAuth 身份绑定 |

`kind` 列保留用于兼容旧库。打开旧库时会清理历史遗留的 `kind='system'` 用户及其
会话与绑定，并 DROP 废弃的 `user_paths` 表。

认证库目录权限 0700，文件权限 0600。

## 内置用户

```go
func (a *DB) ConfigureBuiltinUser(username, password string) (*User, error)
func (a *DB) GetBuiltinUser() (*User, error)
func (a *DB) GetUserByUsername(username string) (*User, error)
func (a *DB) SetPassword(userID, password string) error
func (a *DB) SetDisabled(userID string, disabled bool) error
```

- 密码用 argon2id 哈希：`HashPassword` / `VerifyPassword`；
- 配置是**覆盖式**的：重复配置复用同一个 ID，改名或改密都作用于同一行；
- 空密码拒绝；
- 真改密或禁用会撤销该用户的旧会话；密码未变不踢会话。

`ConfigureBuiltinUser` 只返回用户名与状态，**不回传密码**。

## 会话

```go
func (a *DB) IssueSession(userID string) (string, error)
func (a *DB) ResolveSession(token string) (*User, error)
func (a *DB) RevokeSession(token string) error
func (a *DB) RevokeUserSessions(userID string) error
```

- token 随机 32 字节，**库存 SHA-256 哈希**（不存明文）；
- 滑动窗口续期：剩余不足 30 分钟时续到 12 小时，持续活跃可一直续期。

登录成功时服务端带 `Cache-Control: no-store` 响应头，避免会话被缓存。

## OAuth 身份绑定

```go
func (a *DB) FindIdentityBySubject(provider, subject string) (*User, error)
func (a *DB) BindIdentity(provider, subject, userID string) error
func (a *DB) DeleteIdentity(provider, subject string) error
func (a *DB) ListIdentities() ([]Identity, error)
func (a *DB) IdentityForUser(provider, userID string) (*Identity, error)
```

同一 provider 下一个账号只允许绑定一个 subject，换身份必须先解绑（防抢绑）。
OAuth 流程本身在 `internal/remotehttp` 实现，本包只管绑定数据的存取。

绑定规则（由监督者执行）：

- 回调解按 `(provider, subject)` 查绑定：命中且仍属于当前内置用户 → 签发会话；
- 未命中时，claim 的用户名必须与已配置的内置用户一致才绑定并签发会话，否则 403；
  **绝不自动创建任何账号**；
- 已绑定 identity 若不属于当前内置用户同样拒绝。

## 登录限速

`LoginLimiter` 按两个维度计数：

| 维度 | 作用 |
| --- | --- |
| `ip + username` | 同一账号从同一 IP 的失败尝试 |
| `ip` | 同一 IP 换着账号试 |

双维度的意义：只按账号限速，换个账号名就能绕过；只按 IP 限速，NAT 后面的人会
互相连累。

## 密码校验的加固

认证相关的加固逻辑分布在监督者（`internal/remotehttp`）与本包之间：

| 加固 | 位置 |
| --- | --- |
| argon2id 哈希与校验 | 本包 `HashPassword` / `VerifyPassword` |
| 登录失败双维度限速 | 本包 `LoginLimiter` |
| 未知用户名也做一次假 argon2 校验，避免通过响应时间枚举账号 | 监督者 |
| 密码校验并发上限 4，闸门占满时返回 429 | 监督者（`verifySem`） |
| 禁用判定放在口令校验**之后**，不用 403 泄露账号是否存在 | 监督者 |

argon2id 每次校验要占 64 MiB，不限量并发等于把监督者变成 DoS 放大器——所以
并发闸门是必须的，不是优化。

## 测试

```sh
go test -v ./internal/remoteauth/
```

覆盖：argon2id 哈希与校验、内置用户全库唯一、会话签发/解析/撤销、固定过期与滑动
续期、OAuth 绑定与查找、登录限速的两个维度、空密码拒绝、改密撤销会话，以及旧库
遗留 `kind='system'` 用户与 `user_paths` 表的清理。
