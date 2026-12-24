# 密钥静态加密（secretbox）

`internal/secretbox` 提供本机配置密钥的对称加密：**AES-256-GCM**。

目前只用于静态落盘的敏感字段（OAuth `client_secret`），**不用于跨机传输**。

## 密文格式

```text
enc:v1:<base64(nonce || ciphertext+tag)>
```

前缀 `enc:v1:` 便于与历史明文区分，也是自动迁移的判据。

## 主密钥

主密钥是随机 32 字节，**不做 KDF**（它本身就是随机密钥，直接当 AES-256 密钥用），
保存在配置目录的 `remote-secret.key` 里：

- 目录权限 0700，文件权限 0600；
- 不依赖系统密钥环或 DBus——无桌面会话的服务器与容器同样可用；
- 用 `O_EXCL` 原子创建，两个进程同时首次创建时靠 `EEXIST` 竞争，拿到错误的一方
  回退读取已有密钥，不会生成出第二把不同的密钥；
- 读取时若发现权限过宽会主动收紧到 0600。

密文用 AAD 绑定到本用途（`lgo_download_manager/remote_oauth_client_secret/v1`），
避免同一主密钥加密的其他字段被替换进来。

## 接口

```go
func OpenDir(dir string) (*Box, error)
func (b *Box) Encrypt(plaintext string) (string, error)
func (b *Box) Decrypt(value string) (string, error)
func IsEncrypted(value string) bool
```

- `Encrypt` 对空串原样返回（不加密空值）；
- `Decrypt` 对**不带前缀**的值视为历史明文，原样返回——这是自动迁移的基础；
- `Decrypt` 失败（密钥不匹配或数据损坏）返回明确错误，不返回空串。

## 失败处理

密钥丢失或损坏**只清空 secret 并记日志**，不阻断引擎启动。旧库里的明文在加载时
自动加密回写。

> **备份提醒**：迁移或备份配置目录时必须连同 `remote-secret.key` 一起带走，否则
> 已保存的 `client_secret` 无法解密。

## 测试

```sh
go test -v ./internal/secretbox/
```

覆盖：加解密往返与随机化（同一明文两次加密结果不同）、密钥文件权限为 0600 与复用、
篡改密文与换密钥均被拒绝、损坏的密钥文件被拒绝。
