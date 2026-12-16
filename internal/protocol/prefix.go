// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package protocol

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"crypto/sha512"
	"fmt"
	"hash"
	"io"
	"os"
)

// RangeDigestSource 是驱动的可选能力：返回某个字节区间响应声明的摘要
// （Content-Digest / Digest / Content-MD5，而不是整文件表示摘要）。
// 目前 HTTP/HTTPS/WebDAV 驱动实现。
type RangeDigestSource interface {
	RangeDigest(ctx context.Context, start, end int64) (algorithm, digest string, err error)
}

// ChunkDigestStreamer 是 ChunkStreamer 的扩展：打开区间流的同时返回响应
// 头里声明的区间摘要（没有时为空串）。引擎用它在分片下载完成后校验该
// 分片内容，不一致时只重下该分片。
type ChunkDigestStreamer interface {
	ChunkStreamer
	OpenChunkWithDigest(ctx context.Context, start, end int64) (body io.ReadCloser, algorithm, digest string, err error)
}

const (
	prefixSampleWindow = 64 << 10
	prefixSampleCount  = 5
)

// VerifyReusablePrefix 校验本地文件前 prefix 字节是否仍与来源当前内容
// 一致。返回实际可保留的字节数：等于 prefix 表示一致，0 表示无法确认或
// 不一致，调用方应按全量重下处理。
//
// 校验优先使用来源对 [0, prefix) Range 响应声明的摘要头；服务器不提供
// 区间摘要时，退化为在已下载前缀上抽取若干 64 KiB 窗口逐字节比对。
func VerifyReusablePrefix(ctx context.Context, driver ProtocolDriver, total, prefix int64, file *os.File) int64 {
	if driver == nil || file == nil || prefix <= 0 || total <= 0 {
		return 0
	}
	if prefix > total {
		prefix = total
	}
	if rd, ok := driver.(RangeDigestSource); ok {
		alg, digest, err := rd.RangeDigest(ctx, 0, prefix-1)
		if err == nil && alg != "" && digest != "" {
			want, derr := decodeDigestValue(digest, normalizeDigestAlgorithm(alg))
			if derr == nil {
				if err := hashFilePrefix(file, alg, prefix, want); err != nil {
					return 0
				}
				return prefix
			}
		}
	}
	// 没有可用的区间摘要头：抽检窗口。
	streamer, ok := driver.(ChunkStreamer)
	if !ok {
		return 0
	}
	for _, w := range prefixSampleWindows(prefix) {
		size := w[1] - w[0] + 1
		local := make([]byte, size)
		if _, err := file.ReadAt(local, w[0]); err != nil {
			return 0
		}
		body, err := streamer.OpenChunk(ctx, w[0], w[1])
		if err != nil {
			return 0
		}
		remote := make([]byte, size)
		_, rerr := io.ReadFull(body, remote)
		_ = body.Close()
		if rerr != nil {
			return 0
		}
		if !bytes.Equal(local, remote) {
			return 0
		}
	}
	return prefix
}

// prefixSampleWindows 生成覆盖前缀首尾与中间位置的固定大小窗口区间
// [start, end]（含端点）。前缀很小时只取一个覆盖整个前缀的窗口。
func prefixSampleWindows(prefix int64) [][2]int64 {
	if prefix <= prefixSampleWindow {
		return [][2]int64{{0, prefix - 1}}
	}
	maxStart := prefix - prefixSampleWindow
	starts := make([]int64, 0, prefixSampleCount)
	for i := 0; i < prefixSampleCount-1; i++ {
		// 在 [0, maxStart] 上等距取样，最后一个窗口单独固定在末尾。
		starts = append(starts, maxStart*int64(i)/int64(prefixSampleCount-1))
	}
	starts = append(starts, maxStart)
	seen := make(map[int64]struct{}, len(starts))
	out := make([][2]int64, 0, len(starts))
	for _, s := range starts {
		if s < 0 {
			s = 0
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, [2]int64{s, s + prefixSampleWindow - 1})
	}
	return out
}

// hashFilePrefix 计算文件前 length 字节的摘要并与 want 比较。不一致返回
// ErrDigestMismatch。
func hashFilePrefix(file *os.File, algorithm string, length int64, want []byte) error {
	alg := normalizeDigestAlgorithm(algorithm)
	if alg == "" {
		return fmt.Errorf("unsupported digest algorithm %q", algorithm)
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
	if _, err := io.Copy(h, io.NewSectionReader(file, 0, length)); err != nil {
		return err
	}
	if !equalBytes(h.Sum(nil), want) {
		return fmt.Errorf("%w: prefix %s", ErrDigestMismatch, alg)
	}
	return nil
}

// VerifyFileRangeDigest 计算本地文件 [start, end]（含）区间的摘要并与
// 来源声明的区间摘要比较。算法未知或摘要为空时返回 nil（跳过校验）。
func VerifyFileRangeDigest(file *os.File, start, end int64, algorithm, digest string) error {
	if file == nil || start < 0 || end < start {
		return nil
	}
	alg := normalizeDigestAlgorithm(algorithm)
	digest = trimDigest(digest)
	if alg == "" || digest == "" {
		return nil
	}
	want, err := decodeDigestValue(digest, alg)
	if err != nil {
		// 无法解码的摘要按「未声明」处理，避免误伤正常下载。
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
	default:
		return nil
	}
	if _, err := io.Copy(h, io.NewSectionReader(file, start, end-start+1)); err != nil {
		return err
	}
	if !equalBytes(h.Sum(nil), want) {
		return fmt.Errorf("%w: chunk %s", ErrChunkDigestMismatch, alg)
	}
	return nil
}

// trimDigest 去掉摘要值两端的引号/冒号/空白，与 ParseDigestHeader 的
// 清理规则保持一致。
func trimDigest(s string) string {
	for len(s) > 0 {
		c := s[0]
		if c == ' ' || c == '\t' || c == '"' || c == ':' {
			s = s[1:]
			continue
		}
		break
	}
	for len(s) > 0 {
		c := s[len(s)-1]
		if c == ' ' || c == '\t' || c == '"' || c == ':' {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	return s
}
