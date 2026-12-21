// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package protocol

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/http/httpguts"

	"lgo_download_manager/internal/urlkind"
)

// chunkSize 是将响应体字节流式写入磁盘时使用的读取缓冲区大小。
// 256 KiB 在顺序吞吐与系统调用开销之间取得较好的折中。
const (
	chunkSize               = 256 * 1024
	maxHTTPConnections      = 64
	defaultBodyStallTimeout = 60 * time.Second
)

// bodyStallTimeoutNanos 保存当前停滞超时（纳秒）。默认 60 秒足以容忍
// 慢速链路和代理抖动，同时避免半开连接永久占用分片；可由设置动态调整。
var bodyStallTimeoutNanos atomic.Int64

func init() {
	bodyStallTimeoutNanos.Store(int64(defaultBodyStallTimeout))
}

// SetBodyStallTimeout 设置下载连接连续无新字节的停滞超时；<=0 恢复默认值。
func SetBodyStallTimeout(d time.Duration) {
	if d <= 0 {
		d = defaultBodyStallTimeout
	}
	bodyStallTimeoutNanos.Store(int64(d))
}

// BodyStallTimeout 返回当前停滞超时。
func BodyStallTimeout() time.Duration {
	return time.Duration(bodyStallTimeoutNanos.Load())
}

// tlsClientConfig 允许测试注入受信 CA。生产环境为 nil，使用系统根证书。
var tlsClientConfig *tls.Config

// bufPool 复用 chunkSize 大小的读缓冲。每个 DownloadChunk /
// DownloadFallback（以及引擎的每一次重试）都需要一块这样的缓冲，
// 现用现分配会持续制造 256 KiB 的堆垃圾并加重 GC。
// 池中元素类型为 *[]byte，其 len 恒为 chunkSize。
var bufPool = sync.Pool{
	New: func() interface{} {
		b := make([]byte, chunkSize)
		return &b
	},
}

// getBuf 取出一块长度为 chunkSize 的读缓冲，调用方必须用 putBuf 归还。
func getBuf() *[]byte {
	b, _ := bufPool.Get().(*[]byte)
	return b
}

// putBuf 归还读缓冲。尺寸被改动过的（长度为 0 或不再是 chunkSize）
// 直接丢弃，避免把异常缓冲混进池中。
func putBuf(b *[]byte) {
	if b == nil || len(*b) != chunkSize {
		return
	}
	bufPool.Put(b)
}

// httpBase 承担 httpDriver 与 webdavDriver 共有的部分：URL、鉴权选项、
// 底层 http.Client，以及 decorate / DownloadChunk / DownloadFallback /
// Close。两个驱动只在各自的 Probe 上有差异（HEAD + Range GET 对比
// PROPFIND）。
type httpBase struct {
	kind         string // 错误信息前缀："http" 或 "webdav"
	url          string
	auth         AuthOptions
	cli          *http.Client
	transport    *transportLease
	etag         string
	lastModified string
	probeTimeout time.Duration

	// h2Client/h2Transport 是 HTTP/2 回退：只有探测发现服务器只接受 h2
	// 时才会创建并切换，之后所有请求（含分片下载）都走它。
	h2Client    *http.Client
	h2Transport *transportLease
	// h2Once 用指针持有：httpBase 会被按值嵌入到具体驱动里，
	// 直接放 sync.Once 会让整个结构体不可复制（go vet copylocks）。
	h2Once *sync.Once
}

type transportKey struct {
	proxyMode   ProxyMode
	proxyURL    string
	proxyBypass string
	proxyPACURL string
	// http2 区分「只走 HTTP/1.1」与「允许 HTTP/2」两种传输。两者的连接
	// 池必须分开：h1 请求不能复用 h2 连接，否则多路复用会把全部分片
	// 挤进同一条 TCP 连接、共享一个拥塞窗口。
	http2 bool
	// insecure 区分是否跳过 HTTPS 证书校验，连接池必须按该设置隔离。
	insecure bool
}

type pooledTransport struct {
	tr       *http.Transport
	refs     int
	lastUsed time.Time
}

// transportLease 让每个驱动独占地“持有”一次共享 Transport。Close
// 只归还引用，不关闭仍被其它任务使用的连接池。
type transportLease struct {
	key  transportKey
	once sync.Once
}

const (
	maxCachedTransports    = 2
	defaultProbeRequestTTL = 10 * time.Second
	// probeThroughputMinSize 以下跳过探测测速：额外 0.5 MiB 流量对小文件
	// 不划算；同时避免测试里的小文件 mock 服务器被打扰。
	probeThroughputMinSize = 1 << 20
	// probeThroughputRangeSize 是探测测速时每段 Range 的长度。
	probeThroughputRangeSize = 256 << 10
)

var (
	transportPoolMu sync.Mutex
	transportPool   = make(map[transportKey]*pooledTransport)
)

func newHTTPTransport(auth AuthOptions, allowHTTP2 bool) *http.Transport {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	var tlsCfg *tls.Config
	if tlsClientConfig != nil || auth.InsecureSkipVerify {
		if tlsClientConfig != nil {
			tlsCfg = tlsClientConfig.Clone()
		} else {
			tlsCfg = &tls.Config{}
		}
		if auth.InsecureSkipVerify {
			tlsCfg.InsecureSkipVerify = true
		}
	}
	return &http.Transport{
		Proxy:                 proxyFunc(auth),
		DialContext:           dialer.DialContext,
		MaxIdleConns:          maxHTTPConnections,
		MaxIdleConnsPerHost:   maxHTTPConnections,
		MaxConnsPerHost:       maxHTTPConnections,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		// 自定义 DialContext 会让 Transport 保守地关闭 HTTP/2 自动协商，
		// 因此这里显式控制。默认只走 HTTP/1.1：HTTP/2 会把全部分片多路
		// 复用到同一条 TCP 连接上，共享一个拥塞窗口并叠加队头阻塞，聚合
		// 速率受限且抖动明显。服务器只接受 h2 时探测阶段会切换到 h2。
		ForceAttemptHTTP2: allowHTTP2,
		// 下载必须保存服务器提供的原始字节，不能让 Transport 自动解压
		// gzip/br 响应，否则 Range 偏移和 Content-Length 都会失真。
		DisableCompression: true,
		TLSClientConfig:    tlsCfg,
	}
}

func acquireHTTPTransport(rawAuth AuthOptions, allowHTTP2 bool) (*http.Transport, *transportLease) {
	auth := effectiveAuth(rawAuth)
	key := transportKey{
		proxyMode:   auth.ProxyMode,
		proxyURL:    strings.TrimSpace(auth.ProxyURL),
		proxyBypass: strings.TrimSpace(auth.ProxyBypass),
		proxyPACURL: strings.TrimSpace(auth.ProxyAutoConfigURL),
		http2:       allowHTTP2,
		insecure:    auth.InsecureSkipVerify,
	}
	now := time.Now()

	transportPoolMu.Lock()
	defer transportPoolMu.Unlock()
	entry := transportPool[key]
	if entry == nil {
		entry = &pooledTransport{tr: newHTTPTransport(auth, allowHTTP2)}
		transportPool[key] = entry
	}
	entry.refs++
	entry.lastUsed = now
	evictIdleTransportsLocked()
	return entry.tr, &transportLease{key: key}
}

func releaseHTTPTransport(lease *transportLease) {
	if lease == nil {
		return
	}
	lease.once.Do(func() {
		transportPoolMu.Lock()
		defer transportPoolMu.Unlock()
		entry := transportPool[lease.key]
		if entry == nil {
			return
		}
		if entry.refs > 0 {
			entry.refs--
		}
		entry.lastUsed = time.Now()
		evictIdleTransportsLocked()
	})
}

// evictIdleTransportsLocked 最多保留少量常见代理配置。代理设置每次
// 变更都会产生新 key；无界缓存会让旧连接池长期占用 fd 和内存。
func evictIdleTransportsLocked() {
	for len(transportPool) > maxCachedTransports {
		var (
			oldestKey transportKey
			oldest    *pooledTransport
		)
		for key, entry := range transportPool {
			if entry.refs != 0 {
				continue
			}
			if oldest == nil || entry.lastUsed.Before(oldest.lastUsed) {
				oldestKey = key
				oldest = entry
			}
		}
		if oldest == nil {
			return
		}
		delete(transportPool, oldestKey)
		oldest.tr.CloseIdleConnections()
	}
}

// newHTTPBase 构造两个 HTTP 语义驱动共用的客户端。kind 仅用于错误信息前缀。
//
// 这里刻意不设置 http.Client.Timeout——整体时限由引擎传入的 ctx 控制，
// 客户端级超时会在慢速大文件下载中途无差别掐断连接。但 Transport 必须
// 自带拨号与响应头超时：否则服务器接受 TCP 连接却迟迟不发响应头时，
// 任务会永久挂住（ctx 只有在引擎主动取消时才生效）。
func newHTTPBase(kind, raw string, auth AuthOptions) (httpBase, error) {
	if raw == "" {
		return httpBase{}, fmt.Errorf("%s: empty url", kind)
	}
	tr, lease := acquireHTTPTransport(auth, false)
	return httpBase{
		kind:         kind,
		url:          raw,
		auth:         auth,
		cli:          &http.Client{Transport: tr, Timeout: 0},
		transport:    lease,
		probeTimeout: defaultProbeRequestTTL,
		h2Once:       &sync.Once{},
	}, nil
}

// decorate 将用户选项应用到新请求上：User-Agent、Cookies、Referer，
// 以及（可选的）Basic Auth。仅当用户名与密码任一方非空时才会发送
// Basic Auth。
func (d *httpBase) decorate(req *http.Request) {
	applyCustomHeaders(req.Header, d.auth.Headers)
	// 关闭自动解压还不够：没有显式标识时服务器仍可选择编码后的表示。
	// Range 偏移必须对应磁盘上的原始字节，因此要求 identity。
	req.Header.Set("Accept-Encoding", "identity")
	if d.auth.UserAgent != "" {
		req.Header.Set("User-Agent", d.auth.UserAgent)
	}
	if d.auth.Cookies != "" {
		req.Header.Set("Cookie", d.auth.Cookies)
	}
	if d.auth.Referer != "" {
		req.Header.Set("Referer", d.auth.Referer)
	}
	if d.auth.Username != "" || d.auth.Password != "" {
		req.SetBasicAuth(d.auth.Username, d.auth.Password)
	}
}

// skippedCustomHeaders 是扩展透传时不能照搬的请求头：逐跳头由传输层管理，
// Host/Content-Length 由 net/http 计算，接受编码与 Range 关系到分片字节
// 的正确性，不能被用户覆盖。
var skippedCustomHeaders = map[string]struct{}{
	"host":              {},
	"connection":        {},
	"proxy-connection":  {},
	"keep-alive":        {},
	"transfer-encoding": {},
	"te":                {},
	"trailer":           {},
	"upgrade":           {},
	"content-length":    {},
	"accept-encoding":   {},
	"range":             {},
	"if-range":          {},
}

// applyCustomHeaders 解析 "Name: value" 行格式的自定义请求头并附加到 h。
// 非法头名/头值或逐跳头被静默跳过，不让单个坏头毁掉整个下载。
func applyCustomHeaders(h http.Header, raw string) {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if name == "" || !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			continue
		}
		if _, skip := skippedCustomHeaders[strings.ToLower(name)]; skip {
			continue
		}
		h.Add(name, value)
	}
}

// setValidators 记录探测阶段拿到的资源校验器。后续 Range 请求使用
// If-Range，把“文件在下载途中发生了变化”交给服务器原子判断。
func (d *httpBase) setValidators(etag, lastModified string) {
	d.etag = strings.TrimSpace(etag)
	d.lastModified = strings.TrimSpace(lastModified)
}

// ifRangeValue 优先使用强 ETag；弱 ETag 不能用于 If-Range，此时退回
// Last-Modified。Weak/strong 判断遵循 HTTP 的 W/ 前缀约定。
func (d *httpBase) ifRangeValue() string {
	etag := strings.TrimSpace(d.etag)
	if etag != "" && !strings.HasPrefix(strings.ToUpper(etag), "W/") {
		return etag
	}
	return strings.TrimSpace(d.lastModified)
}

func (d *httpBase) applyIfRange(req *http.Request) {
	if validator := d.ifRangeValue(); validator != "" {
		req.Header.Set("If-Range", validator)
	}
}

// responseValidatorsMatch 防守式校验 206 响应携带的版本元数据。
// 部分代理会破坏 If-Range 语义；若响应明确带了不同的 ETag，宁可触发
// 安全的全量重下，也不能把新旧资源的字节拼在一起。
func (d *httpBase) responseValidatorsMatch(resp *http.Response) bool {
	expectedETag := strings.TrimSpace(d.etag)
	responseETag := strings.TrimSpace(resp.Header.Get("ETag"))
	if expectedETag != "" && responseETag != "" {
		return responseETag == expectedETag
	}
	expectedLM := strings.TrimSpace(d.lastModified)
	responseLM := strings.TrimSpace(resp.Header.Get("Last-Modified"))
	if expectedLM != "" && responseLM != "" {
		return responseLM == expectedLM
	}
	return true
}

func captureValidators(caps *DriverCapabilities, header http.Header) {
	caps.ETag = strings.TrimSpace(header.Get("ETag"))
	caps.LastModified = strings.TrimSpace(header.Get("Last-Modified"))
}

func captureDigest(caps *DriverCapabilities, header http.Header) {
	alg, digest := ParseDigestHeader(
		header.Get("Content-Digest"),
		header.Get("Repr-Digest"),
		header.Get("Digest"),
	)
	if alg == "" {
		if legacyMD5 := strings.TrimSpace(header.Get("Content-MD5")); legacyMD5 != "" {
			alg, digest = "md5", legacyMD5
		}
	}
	caps.DigestAlgorithm = alg
	caps.Digest = digest
}

// newHTTPStatusError 把响应状态和 Retry-After 一起传给引擎，避免 429/503
// 只能按固定指数退避撞服务器。
func newHTTPStatusError(action string, resp *http.Response) error {
	return NewStatusErrorWithRetryAfter(resp.StatusCode,
		fmt.Errorf("%s: status %d", action, resp.StatusCode),
		parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()))
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		const maxSeconds = int64(24 * time.Hour / time.Second)
		if seconds > maxSeconds {
			seconds = maxSeconds
		}
		return time.Duration(seconds) * time.Second
	}
	when, err := http.ParseTime(value)
	if err != nil || !when.After(now) {
		return 0
	}
	return when.Sub(now)
}

// newRangeRequest 构造一个带 Range 头的 GET 请求。
func (d *httpBase) newRangeRequest(ctx context.Context, start, end int64) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url, nil)
	if err != nil {
		return nil, fmt.Errorf("%s chunk build: %w", d.kind, err)
	}
	d.decorate(req)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	d.applyIfRange(req)
	return req, nil
}

// chunkResponse 发起请求并校验它确实是对应区间的 206 响应。
// 校验失败时响应体已被关闭，调用方拿到的只有错误。
func (d *httpBase) chunkResponse(req *http.Request, start, end int64) (*http.Response, error) {
	resp, err := d.cli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s chunk do: %w", d.kind, err)
	}
	if resp.StatusCode == http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s chunk: %w", d.kind, ErrRangeUnavailable)
	}
	if resp.StatusCode != http.StatusPartialContent {
		resp.Body.Close()
		return nil, newHTTPStatusError(d.kind+" chunk", resp)
	}
	if !d.responseValidatorsMatch(resp) {
		resp.Body.Close()
		return nil, fmt.Errorf("%s chunk: resource validator changed: %w", d.kind, ErrRangeUnavailable)
	}
	rangeStart, rangeEnd, _, ok := parseContentRange(resp.Header.Get("Content-Range"))
	if !ok || rangeStart != start || rangeEnd != end {
		resp.Body.Close()
		return nil, fmt.Errorf("%s chunk: invalid Content-Range %q for requested [%d,%d]",
			d.kind, resp.Header.Get("Content-Range"), start, end)
	}
	expected := end - start + 1
	if resp.ContentLength >= 0 && resp.ContentLength != expected {
		resp.Body.Close()
		return nil, fmt.Errorf("%s chunk: Content-Length %d, want %d", d.kind, resp.ContentLength, expected)
	}
	return resp, nil
}

// DownloadChunk 以 "Range: bytes=start-end" 发起 GET，
// 并将响应体从 `start` 偏移处开始写入 file。每次 Read 后，
// 都会以本次追加的字节数调用 onData（便于实时进度展示）。
func (d *httpBase) DownloadChunk(ctx context.Context, start, end int64, file *os.File, onData func(n int)) error {
	if start < 0 || end < start {
		return fmt.Errorf("%s chunk: invalid range [%d,%d]", d.kind, start, end)
	}
	req, err := d.newRangeRequest(ctx, start, end)
	if err != nil {
		return err
	}
	resp, err := d.chunkResponse(req, start, end)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	expected := end - start + 1
	body := newBodyStallGuard(ctx, resp.Body, BodyStallTimeout())
	defer body.Close()
	n, err := CopyRangeBody(body, file, start, expected, onData)
	if err != nil {
		return fmt.Errorf("%s chunk read: %w", d.kind, err)
	}
	if n != expected {
		return fmt.Errorf("%s chunk: wrote %d bytes, want %d: %w", d.kind, n, expected, ErrUnexpectedEOF)
	}
	return nil
}

// OpenFull 实现 FullBodyStreamer：发起完整 GET 并返回尚未读取的响应流。
// 非 200 响应与意外的 206 都作为错误返回；响应体带停滞保护，调用方关闭
// 返回的 ReadCloser 即可释放连接与内部 context。
func (d *httpBase) OpenFull(ctx context.Context) (io.ReadCloser, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("%s full build: %w", d.kind, err)
	}
	d.decorate(req)
	resp, err := d.cli.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("%s full do: %w", d.kind, err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusPartialContent {
			return nil, 0, fmt.Errorf("%s full: unexpected partial response", d.kind)
		}
		return nil, 0, newHTTPStatusError(d.kind+" full", resp)
	}
	return newBodyStallGuard(ctx, resp.Body, BodyStallTimeout()), resp.ContentLength, nil
}

// OpenChunk 实现 ChunkStreamer：打开区间响应流但不读取，供引擎预取。
//
// 预取的价值在于「响应头与连接建立」这一段延迟被当前分片的传输时间
// 掩盖；因此这里不做任何读取，读完与关闭都交给调用方。
func (d *httpBase) OpenChunk(ctx context.Context, start, end int64) (io.ReadCloser, error) {
	body, _, _, err := d.OpenChunkWithDigest(ctx, start, end)
	return body, err
}

// OpenChunkWithDigest 实现 ChunkDigestStreamer：在打开区间流的同时返回
// 响应头声明的区间摘要。只取 Content-Digest/Digest/Content-MD5（它们描述
// 本次响应体，即请求区间的字节）；Repr-Digest 描述完整表示，不能用于
// 分片级校验。
func (d *httpBase) OpenChunkWithDigest(ctx context.Context, start, end int64) (io.ReadCloser, string, string, error) {
	if start < 0 || end < start {
		return nil, "", "", fmt.Errorf("%s chunk: invalid range [%d,%d]", d.kind, start, end)
	}
	req, err := d.newRangeRequest(ctx, start, end)
	if err != nil {
		return nil, "", "", err
	}
	resp, err := d.chunkResponse(req, start, end)
	if err != nil {
		return nil, "", "", err
	}
	alg, digest := parseRangeDigestHeader(resp.Header)
	return newBodyStallGuard(ctx, resp.Body, BodyStallTimeout()), alg, digest, nil
}

// RangeDigest 实现 RangeDigestSource：请求指定区间但只读取响应头声明的
// 区间摘要，不读取响应体。
func (d *httpBase) RangeDigest(ctx context.Context, start, end int64) (string, string, error) {
	if start < 0 || end < start {
		return "", "", fmt.Errorf("%s range digest: invalid range [%d,%d]", d.kind, start, end)
	}
	req, err := d.newRangeRequest(ctx, start, end)
	if err != nil {
		return "", "", err
	}
	resp, err := d.chunkResponse(req, start, end)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	alg, digest := parseRangeDigestHeader(resp.Header)
	return alg, digest, nil
}

// parseRangeDigestHeader 解析区间响应上的摘要头。忽略 Repr-Digest（它是
// 完整表示的摘要，不是区间字节的摘要）。
func parseRangeDigestHeader(header http.Header) (algorithm, digest string) {
	alg, dig := ParseDigestHeader(
		header.Get("Content-Digest"),
		header.Get("Digest"),
	)
	if alg == "" {
		if legacyMD5 := strings.TrimSpace(header.Get("Content-MD5")); legacyMD5 != "" {
			alg, dig = "md5", legacyMD5
		}
	}
	return alg, dig
}

// DownloadFallback 是针对不支持 Range 的服务器的单流回退方案，
// 从 `offset` 偏移处开始写入。
func (d *httpBase) DownloadFallback(ctx context.Context, offset int64, file *os.File, onData func(n int)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url, nil)
	if err != nil {
		return fmt.Errorf("%s fallback build: %w", d.kind, err)
	}
	d.decorate(req)
	if offset > 0 {
		// 无 Range 的流式回退本应从 0 开始。先尝试标准续传；如果服务端
		// 返回 200，调用方必须显式重置，而不能把响应开头写到 offset。
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		d.applyIfRange(req)
	}

	resp, err := d.cli.Do(req)
	if err != nil {
		return fmt.Errorf("%s fallback do: %w", d.kind, err)
	}
	defer resp.Body.Close()
	writeOffset := int64(0)
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if offset == 0 {
			return fmt.Errorf("%s fallback: unexpected partial response", d.kind)
		}
		if !d.responseValidatorsMatch(resp) {
			return fmt.Errorf("%s fallback: resource validator changed: %w", d.kind, ErrResumeUnavailable)
		}
		start, _, _, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != offset {
			return fmt.Errorf("%s fallback: invalid Content-Range %q for offset %d",
				d.kind, resp.Header.Get("Content-Range"), offset)
		}
		writeOffset = offset
	case http.StatusOK:
		if offset > 0 {
			return fmt.Errorf("%s fallback: %w", d.kind, ErrResumeUnavailable)
		}
	default:
		return newHTTPStatusError(d.kind+" fallback", resp)
	}

	body := newBodyStallGuard(ctx, resp.Body, BodyStallTimeout())
	defer body.Close()
	n, err := CopyRangeBody(body, file, writeOffset, -1, onData)
	if err != nil {
		return fmt.Errorf("%s fallback read: %w", d.kind, err)
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return fmt.Errorf("%s fallback: wrote %d bytes, want %d: %w", d.kind, n, resp.ContentLength, ErrUnexpectedEOF)
	}
	return nil
}

// CopyRangeBody 从 off 开始写响应体；limit < 0 表示不限长度。
// 对分片路径，必须只读取本分片剩余字节，绝不能越过 end 写入相邻分片。
//
// 导出给引擎的预取路径使用：预取流由驱动打开后，由引擎负责把它写到
// 目标文件的对应偏移。
func CopyRangeBody(r io.Reader, file *os.File, off, limit int64, onData func(int)) (int64, error) {
	bufp := getBuf()
	defer putBuf(bufp)
	buf := *bufp
	var written int64
	for limit < 0 || written < limit {
		readBuf := buf
		if limit >= 0 {
			remaining := limit - written
			if int64(len(readBuf)) > remaining {
				readBuf = readBuf[:remaining]
			}
		}
		n, rerr := r.Read(readBuf)
		if n > 0 {
			if _, werr := file.WriteAt(readBuf[:n], off+written); werr != nil {
				return written, werr
			}
			written += int64(n)
			if onData != nil {
				onData(n)
			}
		}
		if rerr == io.EOF {
			return written, nil
		}
		if rerr != nil {
			return written, rerr
		}
	}
	return written, nil
}

// bodyStallGuard 同时监听响应体空闲时长和调用方 context。Read 阻塞时
// 无法靠循环里的 select 检查定时器，因此定时器触发后会关闭 body，把
// 阻塞 Read 唤醒；任何成功读到的字节都会重置计时器。
//
// 计时器惰性武装：首次 Read 之前不计时。预取打开的响应流可能要先等
// 当前分片读完（这段时间不属于「网络停摆」），构造即计时会把它误杀。
type bodyStallGuard struct {
	body    io.ReadCloser
	cancel  context.CancelFunc
	timeout time.Duration
	stalled atomic.Bool
	reading atomic.Bool

	mu    sync.Mutex
	timer *time.Timer
}

func newBodyStallGuard(parent context.Context, body io.ReadCloser, timeout time.Duration) *bodyStallGuard {
	_, cancel := context.WithCancel(parent)
	return &bodyStallGuard{body: body, cancel: cancel, timeout: timeout}
}

// arm 惰性启动或重置停滞计时器。
func (g *bodyStallGuard) arm() {
	if g.timeout <= 0 || g.stalled.Load() {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stalled.Load() {
		return
	}
	if g.timer == nil {
		g.timer = time.AfterFunc(g.timeout, g.onStall)
		return
	}
	g.timer.Reset(g.timeout)
}

// onStall 在计时器到期时关闭响应体，唤醒阻塞中的 Read。
//
// 数据处理、磁盘写入和限速等待不属于「网络响应停滞」：若到期时调用方
// 正在处理上一块数据（reading 为 false），只放弃这一轮计时，下一次
// Read 会重新武装。
func (g *bodyStallGuard) onStall() {
	if !g.reading.CompareAndSwap(true, false) {
		return
	}
	g.stalled.Store(true)
	g.cancel()
	_ = g.body.Close()
}

func (g *bodyStallGuard) Read(p []byte) (int, error) {
	g.arm()
	g.reading.Store(true)
	n, err := g.body.Read(p)
	g.reading.Store(false)
	if g.stalled.Load() {
		return n, ErrBodyStalled
	}
	return n, err
}

func (g *bodyStallGuard) Close() error {
	g.mu.Lock()
	if g.timer != nil {
		g.timer.Stop()
	}
	g.mu.Unlock()
	g.cancel()
	return g.body.Close()
}

// enableHTTP2Fallback 切换到 HTTP/2 传输。只有探测阶段确认服务器只
// 接受 HTTP/2 时才调用；调用之后所有请求（包括分片下载）都走 h2。
func (d *httpBase) enableHTTP2Fallback() {
	if d.h2Once == nil {
		d.h2Once = &sync.Once{}
	}
	d.h2Once.Do(func() {
		tr, lease := acquireHTTPTransport(d.auth, true)
		d.h2Transport = lease
		d.h2Client = &http.Client{Transport: tr, Timeout: 0}
	})
	if d.h2Client != nil {
		d.cli = d.h2Client
	}
}

// Close 归还共享 Transport 引用（h1 与可能存在的 h2 各一份）。
// 可以重复调用。
func (d *httpBase) Close() error {
	releaseHTTPTransport(d.transport)
	releaseHTTPTransport(d.h2Transport)
	return nil
}

// isHTTP2OnlyError 判断错误是否表示服务器只接受 HTTP/2。
//
// 常见形态：HTTP/1.1 请求打到 h2-only 端口时回包不可解析
// （"malformed HTTP response ... PRI * HTTP/2.0"）、TLS ALPN 协商不上
// （"no application protocol"），或直接返回 505。
func isHTTP2OnlyError(err error) bool {
	if err == nil {
		return false
	}
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusHTTPVersionNotSupported {
		return true
	}
	msg := err.Error()
	if strings.Contains(msg, "no application protocol") {
		return true
	}
	if strings.Contains(msg, "malformed HTTP response") && strings.Contains(msg, "HTTP/2") {
		return true
	}
	return false
}

// httpDriver 为 HTTP 与 HTTPS 实现 ProtocolDriver：用 HEAD（失败时
// 回退为 1 字节的 Range GET）探测，再按字节区间分片下载。
type httpDriver struct {
	httpBase
}

// newHTTPDriver 是由 New(...) 调用的工厂入口。
func newHTTPDriver(raw string, auth AuthOptions) (ProtocolDriver, error) {
	base, err := newHTTPBase("http", raw, auth)
	if err != nil {
		return nil, err
	}
	return &httpDriver{httpBase: base}, nil
}

// Probe 探测资源能力。默认使用 HTTP/1.1（每个分片独立 TCP 连接）；
// 若服务器只接受 HTTP/2，则切换到 h2 传输后重试一次。
func (d *httpDriver) Probe(ctx context.Context) (*DriverCapabilities, error) {
	caps, err := d.probeOnce(ctx)
	if err != nil && isHTTP2OnlyError(err) {
		d.enableHTTP2Fallback()
		caps, err = d.probeOnce(ctx)
		if err == nil && caps != nil {
			caps.HTTP2Only = true
		}
	}
	return caps, err
}

// probeOnce 是 Probe 的单次探测实现。
func (d *httpDriver) probeOnce(ctx context.Context) (*DriverCapabilities, error) {
	headCtx := ctx
	cancelHead := func() {}
	if d.probeTimeout > 0 {
		headCtx, cancelHead = context.WithTimeout(ctx, d.probeTimeout)
	}
	req, err := http.NewRequestWithContext(headCtx, http.MethodHead, d.url, nil)
	if err != nil {
		cancelHead()
		return nil, fmt.Errorf("http probe build: %w", err)
	}
	d.decorate(req)

	resp, err := d.cli.Do(req)
	if err != nil {
		cancelHead()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// 部分服务器屏蔽 HEAD；改用最小的区间 GET 重试。
		return d.probeWithRange(ctx)
	}
	defer cancelHead()
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return nil, newHTTPStatusError("http probe", resp)
	}

	finalURL, crossHost := d.adoptFinalURL(resp)
	caps := &DriverCapabilities{
		ServerInfo:        strings.Join(resp.Header["Server"], ", "),
		SupportRange:      supportsRanges(resp),
		TotalSize:         parseInt64(resp.Header.Get("Content-Length")),
		Filename:          dispositionFilename(resp.Header.Values("Content-Disposition")),
		ContentType:       resp.Header.Get("Content-Type"),
		FinalURL:          finalURL,
		CrossHostRedirect: crossHost,
	}
	captureValidators(caps, resp.Header)
	captureDigest(caps, resp.Header)
	// 用最小的实际 Range GET 验证能力。部分服务器会错误声明
	// Accept-Ranges，或由代理吞掉 Range；仅看 HEAD 头不足以保证安全。
	rangeCaps, rangeErr := d.probeWithRange(ctx)
	if rangeErr != nil {
		if caps.TotalSize < 0 {
			return nil, rangeErr
		}
		caps.SupportRange = false
		d.setValidators(caps.ETag, caps.LastModified)
		return caps, nil
	}
	caps.SupportRange = rangeCaps.SupportRange
	if caps.TotalSize < 0 {
		caps.TotalSize = rangeCaps.TotalSize
	}
	if rangeCaps.TTFB > 0 {
		caps.TTFB = rangeCaps.TTFB
	}
	if rangeCaps.FinalURL != "" {
		caps.FinalURL = rangeCaps.FinalURL
	}
	if rangeCaps.CrossHostRedirect {
		caps.CrossHostRedirect = true
	}
	if rangeCaps.ETag != "" {
		caps.ETag = rangeCaps.ETag
	}
	if rangeCaps.LastModified != "" {
		caps.LastModified = rangeCaps.LastModified
	}
	// Range GET 才代表后续下载实际会拿到的响应。若 HEAD 与 GET
	// 对 Content-Disposition 给出不同结果，以后者为准；GET 未提供时
	// 仍保留 HEAD 的建议名。
	if rangeCaps.Filename != "" {
		caps.Filename = rangeCaps.Filename
	}
	if rangeCaps.ContentType != "" {
		caps.ContentType = rangeCaps.ContentType
	}
	// 只有 HEAD 的 200 响应才可信地代表完整表示摘要。1 字节 Range
	// 响应上的 Content-Digest 可能只是该分片的摘要，不能用于整文件校验。
	d.setValidators(caps.ETag, caps.LastModified)
	// 模拟真实分片的短 Range 测一次带宽上界，给自适应并发一个可信的
	// 初始值。失败不影响探测结果（留 0 表示未知）。
	if caps.SupportRange && caps.TotalSize >= probeThroughputMinSize {
		if rate := d.measureProbeThroughput(ctx, caps.TotalSize); rate > 0 {
			caps.ProbeThroughput = rate
		}
	}
	return caps, nil
}

// adoptFinalURL 记录重定向链终点，并在安全时把它设为后续请求的地址。
//
// 只有终点与原始 URL 同 host 且 scheme 未降级时才直接复用终点——标准库
// 在跨域重定向时会剥离 Authorization/Cookie，若我们绕过重定向直连终点，
// 等于把凭据发给本不该收到的服务器。跨域时保留原始 URL 让重定向照常发生。
func (d *httpBase) adoptFinalURL(resp *http.Response) (final string, crossHost bool) {
	if resp == nil || resp.Request == nil || resp.Request.URL == nil {
		return "", false
	}
	f := resp.Request.URL
	final = f.String()
	orig, err := url.Parse(d.url)
	if err != nil || orig.Hostname() == "" {
		return "", false
	}
	// 按同源（scheme + host + 有效端口）判断，不能只比 Hostname：
	// http://host:8080 重定向到 http://host:9090 仍是不同源，标准库会
	// 剥离 Authorization/Cookie，直接复用终点会把凭据发给另一个服务。
	if !sameOrigin(orig, f) {
		return "", true
	}
	if final != d.url {
		d.url = final
	}
	return final, false
}

// sameOrigin 报告两个 URL 是否同源；省略端口时按 scheme 的默认端口补齐。
func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	if !strings.EqualFold(a.Scheme, b.Scheme) {
		return false
	}
	return strings.EqualFold(originHostPort(a), originHostPort(b))
}

func originHostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// measureProbeThroughput 并发发起两段不重叠的短 Range，用总字节/墙钟时间
// 估算真实吞吐（字节/秒）。任何一段失败都返回 0（未知），绝不影响探测。
func (d *httpBase) measureProbeThroughput(ctx context.Context, total int64) float64 {
	size := int64(probeThroughputRangeSize)
	if size > total/4 {
		size = total / 4
	}
	if size <= 0 {
		return 0
	}
	ranges := [2][2]int64{{0, size - 1}, {total - size, total - 1}}
	type result struct {
		n   int64
		err error
	}
	ch := make(chan result, 2)
	start := time.Now()
	for _, r := range ranges {
		go func(first, last int64) {
			req, err := d.newRangeRequest(ctx, first, last)
			if err != nil {
				ch <- result{err: err}
				return
			}
			resp, err := d.cli.Do(req)
			if err != nil {
				ch <- result{err: err}
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusPartialContent {
				ch <- result{err: fmt.Errorf("probe throughput: status %d", resp.StatusCode)}
				return
			}
			want := last - first + 1
			n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, want))
			ch <- result{n: n, err: err}
		}(r[0], r[1])
	}
	var totalBytes int64
	for i := 0; i < 2; i++ {
		res := <-ch
		if res.err != nil || res.n != size {
			return 0
		}
		totalBytes += res.n
	}
	elapsed := time.Since(start)
	if elapsed <= 0 || totalBytes <= 0 {
		return 0
	}
	return float64(totalBytes) / elapsed.Seconds()
}

// probeWithRange 发起 1 字节的区间 GET，以促使服务器同时返回
// Content-Length 与 Accept-Ranges 字段。
func (d *httpBase) probeWithRange(ctx context.Context) (*DriverCapabilities, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url, nil)
	if err != nil {
		return nil, fmt.Errorf("http probe range build: %w", err)
	}
	d.decorate(req)
	req.Header.Set("Range", "bytes=0-0")

	started := time.Now()
	resp, err := d.cli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("http probe range do: %w", err)
	}
	ttfb := time.Since(started)
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return nil, newHTTPStatusError("http probe range", resp)
	}
	finalURL, crossHost := d.adoptFinalURL(resp)
	caps := &DriverCapabilities{
		SupportRange:      resp.StatusCode == http.StatusPartialContent,
		ServerInfo:        strings.Join(resp.Header["Server"], ", "),
		Filename:          dispositionFilename(resp.Header.Values("Content-Disposition")),
		ContentType:       resp.Header.Get("Content-Type"),
		TTFB:              ttfb,
		FinalURL:          finalURL,
		CrossHostRedirect: crossHost,
	}
	captureValidators(caps, resp.Header)
	d.setValidators(caps.ETag, caps.LastModified)
	if caps.SupportRange {
		start, end, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != 0 || end != 0 {
			caps.SupportRange = false
		} else {
			caps.TotalSize = total
		}
	} else {
		caps.TotalSize = parseInt64(resp.Header.Get("Content-Length"))
	}
	// 最多消费 1 字节。服务端若忽略 Range 返回 200，不能把整个文件
	// 在“探测”阶段下载到 io.Discard。
	_, _ = io.CopyN(io.Discard, resp.Body, 1)
	return caps, nil
}

// dispositionFilename 从可能重复或为空的响应头中取第一个有效文件名。
func dispositionFilename(values []string) string {
	for _, value := range values {
		if name := urlkind.FilenameFromContentDisposition(value); name != "" {
			return name
		}
	}
	return ""
}

// supportsRanges 在服务器声明支持区间下载时返回 true。
// "bytes" 是规范取值；部分服务器返回 "1"，或干脆不返回该头。
func supportsRanges(resp *http.Response) bool {
	v := strings.ToLower(resp.Header.Get("Accept-Ranges"))
	if v == "" {
		return false
	}
	return v == "bytes" || v == "1"
}

// parseInt64 解析一个可能为空的头字段值为 int64，缺失或非法时返回 -1。
func parseInt64(s string) int64 {
	if s == "" {
		return -1
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// parseTotalFromContentRange 解析形如 "bytes 0-0/12345" 的 Content-Range，
// 返回完整的总字节数 12345。
func parseTotalFromContentRange(s string) int64 {
	_, _, total, ok := parseContentRange(s)
	if !ok {
		return -1
	}
	return total
}

// parseContentRange 解析 "bytes START-END/TOTAL"；TOTAL 为 "*" 时返回 -1。
func parseContentRange(s string) (start, end, total int64, ok bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(strings.ToLower(s), "bytes ") {
		return 0, 0, 0, false
	}
	s = strings.TrimSpace(s[len("bytes "):])
	slash := strings.IndexByte(s, '/')
	if slash < 0 {
		return 0, 0, 0, false
	}
	bounds := strings.TrimSpace(s[:slash])
	dash := strings.IndexByte(bounds, '-')
	if dash < 0 {
		return 0, 0, 0, false
	}
	start, err := strconv.ParseInt(strings.TrimSpace(bounds[:dash]), 10, 64)
	if err != nil || start < 0 {
		return 0, 0, 0, false
	}
	end, err = strconv.ParseInt(strings.TrimSpace(bounds[dash+1:]), 10, 64)
	if err != nil || end < start {
		return 0, 0, 0, false
	}
	totalText := strings.TrimSpace(s[slash+1:])
	if totalText == "*" {
		total = -1
	} else {
		total, err = strconv.ParseInt(totalText, 10, 64)
		if err != nil || total <= end {
			return 0, 0, 0, false
		}
	}
	return start, end, total, true
}
