// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package protocol 定义每个传输驱动（driver）必须实现的统一接口，
// 以及它们共享的能力/选项结构体。具体的驱动实现位于同包的
// protocol_*.go 文件中。
//
// 接口职责划分：Probe 用于资源探测，
// DownloadChunk 用于多线程区间下载，DownloadFallback 用于
// 不支持 Range 的服务器下的单流下载。
package protocol

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrRangeUnavailable 表示服务器收到 Range 请求却返回了完整响应。
	// 继续按请求偏移写入会把文件写坏，因此调用方必须改用安全回退路径。
	ErrRangeUnavailable = errors.New("protocol: server ignored byte range")
	// ErrResumeUnavailable 表示当前来源无法从指定偏移恢复，但可以从 0
	// 重新开始。引擎收到它时应清零该流式分片，而不是制造文件空洞。
	ErrResumeUnavailable = errors.New("protocol: source cannot resume from offset")
	// ErrBodyStalled 表示响应头已到达，但响应体超过 stall timeout 没有
	// 返回任何新字节。它属于可重试的网络故障，而不是服务器业务错误。
	ErrBodyStalled = errors.New("protocol: response body stalled")
	// ErrDigestMismatch 表示完整下载文件与来源声明的摘要不一致。
	ErrDigestMismatch = errors.New("protocol: content digest mismatch")
	// ErrChunkDigestMismatch 表示某个分片内容与来源为该区间声明的摘要
	// 不一致。它属于可重试错误：引擎只需重下该分片而不是整个文件。
	ErrChunkDigestMismatch = errors.New("protocol: chunk content digest mismatch")
	// ErrInsufficientDiskSpace 由调度器在创建/预分配文件前返回。
	ErrInsufficientDiskSpace = errors.New("protocol: insufficient disk space")
	// ErrSourceChanged 表示来源内容在下载途中发生了变化（HTTP 校验器
	// 变化或 FTP MDTM 变化）。调用方不能把新旧字节拼在一起，必须回退
	// 到安全的全量重下（或 D4 多源换源）。
	ErrSourceChanged = errors.New("protocol: source changed")
)

// StatusError 携带驱动产生的 HTTP/WebDAV 状态码,供 engine 区分
// 「可重试」(5xx、网络瞬断)与「终止」(4xx、URL 错、不支持)。
// 驱动应通过 fmt.Errorf("...: %w", &StatusError{Code: 401}) 包装,
// 或调用 NewStatusError 直接构造。
type StatusError struct {
	Code       int
	Reason     string        // 底层驱动原始错误信息,用于诊断;非空时 Wrap 后仍会打印。
	RetryAfter time.Duration // 服务端建议的退避时间；0 表示没有提示。
}

func (e *StatusError) Error() string {
	if e.Reason != "" {
		return "protocol: status " + strconv.Itoa(e.Code) + ": " + e.Reason
	}
	return "protocol: status " + strconv.Itoa(e.Code)
}

// NewStatusError 构造一个带状态码的错误,reason 可为 nil。
func NewStatusError(code int, reason error) error {
	se := &StatusError{Code: code}
	if reason != nil {
		se.Reason = reason.Error()
	}
	return se
}

// NewStatusErrorWithRetryAfter 构造一个带 Retry-After 提示的状态错误。
func NewStatusErrorWithRetryAfter(code int, reason error, retryAfter time.Duration) error {
	se := &StatusError{Code: code, RetryAfter: retryAfter}
	if reason != nil {
		se.Reason = reason.Error()
	}
	return se
}

// RetryAfter 返回错误链中 StatusError 携带的退避提示。
func RetryAfter(err error) time.Duration {
	var se *StatusError
	if errors.As(err, &se) && se.RetryAfter > 0 {
		return se.RetryAfter
	}
	return 0
}

// HTTPStatus 返回错误链中第一个 StatusError 的状态码;若不存在则返回 -1。
func HTTPStatus(err error) int {
	if err == nil {
		return -1
	}
	var se *StatusError
	if errors.As(err, &se) {
		return se.Code
	}
	// 兜底:历史错误字符串中含 "status NNN" 字样。允许驱动未升级到
	// StatusError 时仍然可被 engine 分类,直到所有驱动迁移完。
	msg := err.Error()
	const key = "status "
	if idx := strings.LastIndex(msg, key); idx >= 0 {
		rest := msg[idx+len(key):]
		end := 0
		for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
			end++
		}
		if end > 0 {
			if n, perr := strconv.Atoi(rest[:end]); perr == nil {
				return n
			}
		}
	}
	return -1
}

// IsTerminal 判断该错误是否应立刻终止下载(不可重试)。
// 4xx 与 401/403/404 等业务错误一律终止;5xx 与网络瞬断留给重试逻辑。
func IsTerminal(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(err, ErrRangeUnavailable) || errors.Is(err, ErrSourceChanged) {
		return true
	}
	if errors.Is(err, ErrDigestMismatch) {
		return true
	}
	if os.IsNotExist(err) || os.IsPermission(err) {
		return true
	}
	if code := FTPStatus(err); code >= 0 {
		return !ftpRetryable(code)
	}
	// 与 HTTP 状态码无关的终态分类：磁盘满、认证失败、找不到资源等
	// 重试也不会成功，立刻上抛而不是耗尽重试预算。
	switch ClassifyError(err).Kind {
	case "disk_full", "permission", "authentication", "not_found", "forbidden", "tls_certificate", "checksum_mismatch":
		return true
	}
	code := HTTPStatus(err)
	if code < 0 {
		return false
	}
	// 这些 4xx 明确表示临时限流/请求超时，继续退避重试比直接失败
	// 更符合用户预期。其余 4xx 仍视为 URL/认证/权限等永久错误。
	switch code {
	case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
		return false
	}
	return code >= 400 && code < 500
}

// ErrUnexpectedEOF 是驱动与引擎共用的“响应体短于承诺”错误。
var ErrUnexpectedEOF = io.ErrUnexpectedEOF

// DriverCapabilities 是 Probe 成功执行后的结果——包含足够多的元数据，
// 供引擎规划下载方式。
type DriverCapabilities struct {
	TotalSize       int64  // 总字节长度；未知时为 -1
	SupportRange    bool   // 服务器是否支持 Range / FTP REST
	ServerInfo      string // 自由形式的 banner / 服务器响应头
	Filename        string // 服务器建议的文件名（Content-Disposition）
	ContentType     string // HTTP/WebDAV 响应的原始 Content-Type
	ETag            string // HTTP 响应 ETag，用于跨会话校验资源版本
	LastModified    string // HTTP Last-Modified / FTP MDTM，用于没有强 ETag 时的版本校验
	DigestAlgorithm string // 规范化后的摘要算法：sha256、sha512 或 md5
	Digest          string // 原始摘要头中的 base64/hex 编码值

	// TTFB 是探测阶段测得的响应首字节/首响应头延迟；0 表示未测量。
	TTFB time.Duration
	// ProbeThroughput 是探测阶段用两段短 Range 并发测得的真实吞吐
	// （字节/秒）；0 表示未测量（例如来源不支持 Range 或文件太小）。
	ProbeThroughput float64
	// FinalURL 是重定向链终点地址。只有终点与原始 URL 同 host
	// （且未降级 scheme）时才会填充并被驱动复用于后续分片请求；
	// 跨 host 重定向不会复用，避免把 Authorization 发给本不该收到的服务器。
	FinalURL string
	// CrossHostRedirect 表示探测时发生了跨 host 重定向（端点未复用）。
	CrossHostRedirect bool
	// HTTP2Only 表示该源只接受 HTTP/2，客户端已切换到 h2 传输。
	HTTP2Only bool
}

// ParseDigestHeader 从常见 HTTP 摘要头中选择优先级最高的可用摘要。
// 支持 RFC 9530 的 Content-Digest/Repr-Digest、旧版 Digest 与
// Content-MD5。未知算法会被忽略；多个算法同时出现时按 sha512、sha256、
// md5 的强度顺序选择。
func ParseDigestHeader(values ...string) (algorithm, digest string) {
	candidates := map[string]string{}
	for _, value := range values {
		for _, part := range splitDigestFields(value) {
			eq := strings.IndexByte(part, '=')
			if eq <= 0 {
				continue
			}
			alg := normalizeDigestAlgorithm(part[:eq])
			if alg == "" {
				continue
			}
			encoded := strings.Trim(strings.TrimSpace(part[eq+1:]), `:"`)
			if encoded != "" {
				candidates[alg] = encoded
			}
		}
	}
	for _, alg := range []string{"sha512", "sha256", "md5"} {
		if value := candidates[alg]; value != "" {
			return alg, value
		}
	}
	return "", ""
}

func splitDigestFields(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	out := parts[:0]
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func normalizeDigestAlgorithm(raw string) string {
	alg := strings.ToLower(strings.TrimSpace(raw))
	alg = strings.Trim(alg, `"`)
	switch alg {
	case "sha-256", "sha256":
		return "sha256"
	case "sha-512", "sha512":
		return "sha512"
	case "md5":
		return "md5"
	default:
		return ""
	}
}

// VerifyFileDigest 流式校验本地文件。仅在来源明确声明了完整表示摘要时
// 调用；不认识的算法或无法解码的摘要会安全地跳过，避免误拦正常下载。
func VerifyFileDigest(path, algorithm, expected string) error {
	alg := normalizeDigestAlgorithm(algorithm)
	expected = strings.TrimSpace(expected)
	if alg == "" || expected == "" {
		return nil
	}
	var h hash.Hash
	switch alg {
	case "sha256":
		h = sha256.New()
	case "sha512":
		h = sha512.New()
	case "md5":
		h = md5.New()
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("verify %s digest: %w", alg, err)
	}
	defer f.Close()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("verify %s digest read: %w", alg, err)
	}
	want, err := decodeDigestValue(expected, alg)
	if err != nil {
		return nil
	}
	if !equalBytes(h.Sum(nil), want) {
		return fmt.Errorf("%w: %s", ErrDigestMismatch, alg)
	}
	return nil
}

func decodeDigestValue(value, algorithm string) ([]byte, error) {
	value = strings.Trim(strings.TrimSpace(value), `:"`)
	hexLength := 0
	size := 0
	switch algorithm {
	case "sha512":
		hexLength = sha512.Size * 2
		size = sha512.Size
	case "sha256":
		hexLength = sha256.Size * 2
		size = sha256.Size
	case "md5":
		hexLength = md5.Size * 2
		size = md5.Size
	}
	valid := func(decoded []byte, err error) ([]byte, error) {
		if err != nil {
			return nil, err
		}
		if size > 0 && len(decoded) != size {
			return nil, fmt.Errorf("invalid %s digest length %d, want %d", algorithm, len(decoded), size)
		}
		return decoded, nil
	}
	// 十六进制摘要常常也满足 base64 字符集。先按算法对应的十六进制
	// 长度解码，避免把合法的 hex 值误解成另一种编码。
	if len(value) == hexLength {
		if decoded, err := hex.DecodeString(value); err == nil {
			return valid(decoded, nil)
		}
	}
	if decoded, err := base64.StdEncoding.DecodeString(value); err == nil {
		return valid(decoded, nil)
	}
	if decoded, err := base64.RawStdEncoding.DecodeString(value); err == nil {
		return valid(decoded, nil)
	}
	return valid(hex.DecodeString(value))
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

// AuthOptions 封装凭据以及驱动能够遵循的请求修饰开关。
// 字段与具体协议无关；驱动会忽略其不理解的字段。
type AuthOptions struct {
	Username  string
	Password  string
	UserAgent string
	Cookies   string
	Referer   string
	// Headers 是浏览器扩展透传的原始请求头（每行 "Name: value"）。
	// HTTP/WebDAV 驱动会过滤逐跳头后附加到每个请求上；显式的
	// UserAgent/Cookies/Referer/Basic Auth 优先于同名头。
	Headers    string
	FTPPassive bool // 仅对 FTP 生效
	// InsecureSkipVerify 跳过 HTTPS 证书校验，仅对 HTTP/HTTPS/WebDAV 生效。
	InsecureSkipVerify bool

	// ProxyMode 控制代理解析方式：System（默认）/ Disabled / Manual。
	// 零值表示未指定，由 effectiveAuth 在驱动创建时合并全局默认。
	// 仅对 HTTP/HTTPS/WebDAV 驱动生效。
	ProxyMode ProxyMode

	// ProxyURL 是 Manual 模式下的代理地址，格式为
	// "http://[user:pass@]host:port" 或 "socks5://[user:pass@]host:port"。
	// 仅对 HTTP/HTTPS/WebDAV 驱动生效；空值在 Manual 模式下视同直连。
	ProxyURL string

	// ProxyBypass 是逗号分隔的主机/域名后缀列表，这些目标直连而不
	// 经过代理。空字符串表示不绕过任何目标。
	ProxyBypass string

	// ProxyAutoConfigURL 是显式 PAC 脚本地址；特殊值 "wpad" 表示
	// 尝试标准 WPAD 主机地址 http://wpad/wpad.dat。仅 System 模式使用。
	ProxyAutoConfigURL string
}

// ProtocolDriver 是每个传输实现必须满足的接口。所有方法都必须
// 遵循传入 context 的取消/截止语义。
type ProtocolDriver interface {
	// Probe 检查资源并报告其能力。对于需要认证的 URL，
	// 这是执行握手的最合适位置。
	Probe(ctx context.Context) (*DriverCapabilities, error)

	// DownloadChunk 获取 [start, end]（含）区间内的字节，
	// 并写入到 file 的 offset `start` 位置。每次成功读取后，
	// 都会调用 onData 回调并传入本次追加的字节数。
	// 实现应当校验读取字节数并确保顺序正确。
	DownloadChunk(ctx context.Context, start, end int64, file *os.File, onData func(n int)) error

	// DownloadFallback 从 `offset` 处开始以单流方式拉取资源
	// 并追加到文件中（服务器不支持 Range）。作为多线程
	// 下载路径的回退方案使用。
	DownloadFallback(ctx context.Context, offset int64, file *os.File, onData func(n int)) error

	// Close 释放所有池化的连接与资源。
	Close() error
}

// ChunkStreamer 是 ProtocolDriver 的可选能力：打开一个字节区间的响应流
// 但不读取。引擎用它实现「预取」——在读取当前分片的同时把下一个分片的
// 请求发出去，等当前分片读完后，下一个分片的响应头早已到达，字节可以
// 直接开流，分片交接处不再有速度空档。
//
// 未实现该接口的驱动（例如 FTP）自动退回同步下载路径，行为不变。
type ChunkStreamer interface {
	// OpenChunk 打开 [start, end] 区间的响应流。返回的 ReadCloser
	// 由调用方负责关闭；关闭会同时中止底层请求。
	OpenChunk(ctx context.Context, start, end int64) (io.ReadCloser, error)
}

// FullBodyStreamer 是 ProtocolDriver 的可选能力：以完整 GET 响应流打开
// 资源，返回响应体与 Content-Length（未知为 -1）。调用方负责关闭。
// 它用于在不落盘的前提下读取疑似 .torrent 的小型响应，调用方必须自行
// 限制读取长度。
type FullBodyStreamer interface {
	OpenFull(ctx context.Context) (io.ReadCloser, int64, error)
}
