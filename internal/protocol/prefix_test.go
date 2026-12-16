// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package protocol

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// prefixFakeDriver 是只用于前缀校验测试的内存驱动。data 表示来源当前
// 内容；withDigest 为真时实现 RangeDigestSource 并返回 [start, end] 的
// sha256；badDigest 可强制返回一个错误摘要。
type prefixFakeDriver struct {
	data       []byte
	withDigest bool
	badDigest  bool
}

func (d *prefixFakeDriver) Probe(ctx context.Context) (*DriverCapabilities, error) {
	return &DriverCapabilities{TotalSize: int64(len(d.data)), SupportRange: true}, nil
}

func (d *prefixFakeDriver) DownloadChunk(ctx context.Context, start, end int64, file *os.File, onData func(n int)) error {
	return nil
}

func (d *prefixFakeDriver) DownloadFallback(ctx context.Context, offset int64, file *os.File, onData func(n int)) error {
	return nil
}

func (d *prefixFakeDriver) Close() error { return nil }

func (d *prefixFakeDriver) RangeDigest(ctx context.Context, start, end int64) (string, string, error) {
	if !d.withDigest {
		return "", "", nil
	}
	if start < 0 || end >= int64(len(d.data)) || end < start {
		return "", "", errors.New("out of range")
	}
	sum := sha256.Sum256(d.data[start : end+1])
	if d.badDigest {
		sum[0] ^= 0xff
	}
	return "sha-256", base64.StdEncoding.EncodeToString(sum[:]), nil
}

// prefixStreamDriver 只实现 ChunkStreamer，不提供区间摘要头，用于覆盖
// 抽检退化路径。
type prefixStreamDriver struct {
	data []byte
}

func (d *prefixStreamDriver) Probe(ctx context.Context) (*DriverCapabilities, error) {
	return &DriverCapabilities{TotalSize: int64(len(d.data)), SupportRange: true}, nil
}

func (d *prefixStreamDriver) DownloadChunk(ctx context.Context, start, end int64, file *os.File, onData func(n int)) error {
	return nil
}

func (d *prefixStreamDriver) DownloadFallback(ctx context.Context, offset int64, file *os.File, onData func(n int)) error {
	return nil
}

func (d *prefixStreamDriver) Close() error { return nil }

func (d *prefixStreamDriver) OpenChunk(ctx context.Context, start, end int64) (io.ReadCloser, error) {
	if start < 0 || end >= int64(len(d.data)) || end < start {
		return nil, errors.New("out of range")
	}
	return io.NopCloser(bytes.NewReader(d.data[start : end+1])), nil
}

func writePrefixFile(t *testing.T, content []byte) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "prefix.bin")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestVerifyReusablePrefixWithRangeDigest(t *testing.T) {
	data := make([]byte, 300<<10)
	for i := range data {
		data[i] = byte(i % 251)
	}
	driver := &prefixFakeDriver{data: data, withDigest: true}
	f := writePrefixFile(t, data)
	prefix := int64(128 << 10)

	if kept := VerifyReusablePrefix(context.Background(), driver, int64(len(data)), prefix, f); kept != prefix {
		t.Fatalf("matching prefix kept = %d, want %d", kept, prefix)
	}

	// 摘要不匹配（来源内容已变）：不得保留。
	driver.badDigest = true
	if kept := VerifyReusablePrefix(context.Background(), driver, int64(len(data)), prefix, f); kept != 0 {
		t.Fatalf("mismatched digest kept = %d, want 0", kept)
	}
}

func TestVerifyReusablePrefixFallsBackToSampling(t *testing.T) {
	data := make([]byte, 512<<10)
	for i := range data {
		data[i] = byte((i*7 + 3) % 251)
	}
	driver := &prefixStreamDriver{data: data}
	f := writePrefixFile(t, data)
	prefix := int64(384 << 10)

	if kept := VerifyReusablePrefix(context.Background(), driver, int64(len(data)), prefix, f); kept != prefix {
		t.Fatalf("sampled matching prefix kept = %d, want %d", kept, prefix)
	}

	// 改坏第一个窗口里的一个字节：抽检必须发现不一致。
	bad := append([]byte(nil), data...)
	bad[10] ^= 0xff
	f2 := writePrefixFile(t, bad)
	if kept := VerifyReusablePrefix(context.Background(), driver, int64(len(data)), prefix, f2); kept != 0 {
		t.Fatalf("corrupt local prefix kept = %d, want 0", kept)
	}

	// 改坏末尾窗口里的字节同样应被发现。
	bad2 := append([]byte(nil), data...)
	bad2[prefix-5] ^= 0xff
	f3 := writePrefixFile(t, bad2)
	if kept := VerifyReusablePrefix(context.Background(), driver, int64(len(data)), prefix, f3); kept != 0 {
		t.Fatalf("corrupt tail prefix kept = %d, want 0", kept)
	}

	// 来源内容变化后与本地不一致，也不得保留。
	changed := append([]byte(nil), data...)
	changed[0] ^= 0xff
	driver2 := &prefixStreamDriver{data: changed}
	if kept := VerifyReusablePrefix(context.Background(), driver2, int64(len(data)), prefix, f); kept != 0 {
		t.Fatalf("changed source kept = %d, want 0", kept)
	}
}

func TestVerifyReusablePrefixSmallPrefixSingleWindow(t *testing.T) {
	data := []byte("small prefix content for verification")
	driver := &prefixStreamDriver{data: data}
	f := writePrefixFile(t, data)
	prefix := int64(len(data) - 1)
	if kept := VerifyReusablePrefix(context.Background(), driver, int64(len(data)), prefix, f); kept != prefix {
		t.Fatalf("kept = %d, want %d", kept, prefix)
	}
	bad := append([]byte(nil), data...)
	bad[prefix-1] = 'X'
	if bad[prefix-1] == data[prefix-1] {
		bad[prefix-1] = 'Y'
	}
	f2 := writePrefixFile(t, bad[:prefix])
	if kept := VerifyReusablePrefix(context.Background(), driver, int64(len(data)), prefix, f2); kept != 0 {
		t.Fatalf("corrupt small prefix kept = %d, want 0", kept)
	}
}

func TestVerifyReusablePrefixEdgeCases(t *testing.T) {
	driver := &prefixStreamDriver{data: []byte("abc")}
	f := writePrefixFile(t, []byte("abc"))
	if kept := VerifyReusablePrefix(context.Background(), nil, 3, 2, f); kept != 0 {
		t.Errorf("nil driver kept = %d, want 0", kept)
	}
	if kept := VerifyReusablePrefix(context.Background(), driver, 3, 2, nil); kept != 0 {
		t.Errorf("nil file kept = %d, want 0", kept)
	}
	if kept := VerifyReusablePrefix(context.Background(), driver, 3, 0, f); kept != 0 {
		t.Errorf("zero prefix kept = %d, want 0", kept)
	}
	if kept := VerifyReusablePrefix(context.Background(), driver, 0, 2, f); kept != 0 {
		t.Errorf("zero total kept = %d, want 0", kept)
	}
	// prefix 超过 total 时按 total 截断。
	if kept := VerifyReusablePrefix(context.Background(), driver, 3, 100, f); kept != 3 {
		t.Errorf("clamped prefix kept = %d, want 3", kept)
	}
}

func TestPrefixSampleWindows(t *testing.T) {
	w := prefixSampleWindows(100)
	if len(w) != 1 || w[0][0] != 0 || w[0][1] != 99 {
		t.Errorf("small prefix windows = %v", w)
	}
	const prefix = 4 << 20
	w = prefixSampleWindows(prefix)
	if len(w) != prefixSampleCount {
		t.Fatalf("windows count = %d, want %d", len(w), prefixSampleCount)
	}
	if w[0][0] != 0 {
		t.Errorf("first window start = %d, want 0", w[0][0])
	}
	last := w[len(w)-1]
	if last[1] != prefix-1 || last[0] != prefix-prefixSampleWindow {
		t.Errorf("last window = %v, want ending at %d", last, prefix-1)
	}
	for i, win := range w {
		if win[1]-win[0]+1 != prefixSampleWindow {
			t.Errorf("window %d size = %d, want %d", i, win[1]-win[0]+1, prefixSampleWindow)
		}
		if i > 0 && win[0] <= w[i-1][0] {
			t.Errorf("windows not increasing: %v", w)
		}
	}
}

func TestVerifyFileRangeDigest(t *testing.T) {
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	path := filepath.Join(t.TempDir(), "chunk.bin")
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	sum := sha256.Sum256(payload[4:20])
	encoded := base64.StdEncoding.EncodeToString(sum[:])
	if err := VerifyFileRangeDigest(f, 4, 19, "sha-256", encoded); err != nil {
		t.Fatalf("valid chunk digest: %v", err)
	}
	// 十六进制摘要同样支持。
	hexDigest := hex.EncodeToString(sum[:])
	if err := VerifyFileRangeDigest(f, 4, 19, "sha256", hexDigest); err != nil {
		t.Fatalf("hex chunk digest: %v", err)
	}
	// 不匹配必须是 ErrChunkDigestMismatch。
	if err := VerifyFileRangeDigest(f, 4, 19, "sha256", base64.StdEncoding.EncodeToString(make([]byte, 32))); !errors.Is(err, ErrChunkDigestMismatch) {
		t.Fatalf("mismatch err = %v, want ErrChunkDigestMismatch", err)
	}
	// 未声明 / 无法解码的摘要按跳过处理。
	if err := VerifyFileRangeDigest(f, 4, 19, "", encoded); err != nil {
		t.Errorf("empty algorithm err = %v, want nil", err)
	}
	if err := VerifyFileRangeDigest(f, 4, 19, "sha256", ""); err != nil {
		t.Errorf("empty digest err = %v, want nil", err)
	}
	if err := VerifyFileRangeDigest(f, 4, 19, "sha256", "not-valid-base64!!"); err != nil {
		t.Errorf("undecodable digest err = %v, want nil", err)
	}
}

// 确保错误分类把分片摘要不匹配归为可重试而非终态。
func TestChunkDigestMismatchIsRetryable(t *testing.T) {
	if IsTerminal(ErrChunkDigestMismatch) {
		t.Fatal("ErrChunkDigestMismatch must be retryable")
	}
}

func TestChunkDigestMismatchIsClassifiedRetryable(t *testing.T) {
	info := ClassifyError(ErrChunkDigestMismatch)
	if info.Kind != "chunk_checksum_mismatch" || !info.Retryable {
		t.Fatalf("ClassifyError(ErrChunkDigestMismatch) = %+v, want chunk_checksum_mismatch retryable", info)
	}
	if IsTerminal(ErrChunkDigestMismatch) {
		t.Fatal("ErrChunkDigestMismatch 不应是终态错误")
	}
	// 整文件摘要不匹配仍必须是终态。
	if !IsTerminal(ErrDigestMismatch) {
		t.Fatal("ErrDigestMismatch 应保持终态")
	}
}

func TestVerifyFileRangeDigestSkipsMalformedDigestLength(t *testing.T) {
	data := []byte("0123456789abcdef0123456789abcdef")
	f := writePrefixFile(t, data)
	// 长度不合法的 base64 摘要按「未声明」处理，返回 nil 而不是误报不匹配。
	if err := VerifyFileRangeDigest(f, 0, int64(len(data)-1), "sha256", "YWJj"); err != nil {
		t.Fatalf("malformed digest should be skipped, got %v", err)
	}
}
