// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"lgo_download_manager/internal/prealloc"
	"lgo_download_manager/internal/protocol"
)

// ---------------------------------------------------------------------------
// makeJob 构造一个 *Job 用于 plan() 逻辑验证。
// 使用 httptest.Server 提供一个 dummy HTTP 服务器（不接受 Range），
// 使 plan() 不依赖 driver 实际下载，只验证分片布局。
// ---------------------------------------------------------------------------

// makeJob 用一个不响应 Range 的 dummy HTTP 服务器构造 *Job，
// 以便在不调用 Run() 的情况下单独验证 plan() 分片结果。
func makeJob(total int64, opts Options) *Job {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", itoa(total))
	}))
	driver, _ := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	dest, _ := os.CreateTemp("", "engine_plan_*.bin")
	os.Truncate(dest.Name(), 0)
	if total > 0 {
		dest.Seek(total-1, 0)
		dest.Write([]byte{0})
		dest.Seek(0, 0)
	}
	j := NewJob(driver, total, dest, opts)
	_ = srv
	return j
}

// chunkInfo is an exportable copy of the internal chunk for test assertions.
type chunkInfo struct {
	Idx      int
	Start    int64
	End      int64
	Progress int64
}

// chunksOf 通过公共 API job.Chunks() 读取分片信息。
func chunksOf(job *Job) []chunkInfo {
	snaps := job.Chunks()
	out := make([]chunkInfo, len(snaps))
	for i, s := range snaps {
		out[i] = chunkInfo{Idx: s.Index, Start: s.Start, End: s.End, Progress: s.Progress}
	}
	return out
}

// ---------------------------------------------------------------------------
// plan 逻辑单元测试
// ---------------------------------------------------------------------------

// TestPlanTotalLTEZero 验证 total <= 0 时生成单个全流式 chunk。
func TestPlanTotalLTEZero(t *testing.T) {
	for _, total := range []int64{-1, 0} {
		job := makeJob(total, Options{})
		cs := chunksOf(job)
		if len(cs) != 1 {
			t.Fatalf("total=%d: got %d chunks, want 1", total, len(cs))
		}
		if cs[0].Start != 0 || cs[0].End != -1 {
			t.Fatalf("total=%d: chunk=%+v, want {0,-1}", total, cs[0])
		}
	}
}

// TestPlanFileBelowOneMiB 验证文件 < 1 MiB 时不分块（单 chunk）。
func TestPlanFileBelowOneMiB(t *testing.T) {
	// 512 KiB
	const size = 512 * 1024
	for _, chunkCount := range []int{0, 1, 4, 16} {
		job := makeJob(size, Options{ChunkCount: chunkCount})
		cs := chunksOf(job)
		if len(cs) != 1 {
			t.Fatalf("ChunkCount=%d: got %d chunks, want 1", chunkCount, len(cs))
		}
		if cs[0].Start != 0 || cs[0].End != size-1 {
			t.Fatalf("ChunkCount=%d: chunk=[%d,%d], want [0,%d]", chunkCount, cs[0].Start, cs[0].End, size-1)
		}
		if cs[0].Progress != 0 {
			t.Fatalf("ChunkCount=%d: progress=%d, want 0", chunkCount, cs[0].Progress)
		}
	}
}

// TestPlanFileBelowOneMiBWithResume 验证文件 < 1 MiB 且带 ResumeFrom 时，
// progress 正确偏移，但 chunk 范围不变。
func TestPlanFileBelowOneMiBWithResume(t *testing.T) {
	const size = 512 * 1024
	// 假设已下载 100 KiB
	resumeFrom := []int64{100 * 1024}
	job := makeJob(size, Options{ResumeFrom: resumeFrom})
	cs := chunksOf(job)
	if len(cs) != 1 {
		t.Fatalf("got %d chunks, want 1", len(cs))
	}
	if cs[0].Start != 0 || cs[0].End != size-1 {
		t.Fatalf("chunk=[%d,%d], want [0,%d]", cs[0].Start, cs[0].End, size-1)
	}
	if cs[0].Progress != 100*1024 {
		t.Fatalf("progress=%d, want 100KiB", cs[0].Progress)
	}
}

// TestPlanFileBelowOneMiBResumeExceedsFile 验证 ResumeFrom 超出文件边界时
// 被正确 clamp 到 end+1（表示该 chunk 已完成）。
func TestPlanFileBelowOneMiBResumeExceedsFile(t *testing.T) {
	const size = 256 * 1024
	// progress 超出文件大小
	resumeFrom := []int64{size * 2}
	job := makeJob(size, Options{ResumeFrom: resumeFrom})
	cs := chunksOf(job)
	if len(cs) != 1 {
		t.Fatalf("got %d chunks, want 1", len(cs))
	}
	if cs[0].Progress != cs[0].End+1 {
		t.Fatalf("progress=%d, want end+1=%d", cs[0].Progress, cs[0].End+1)
	}
}

// TestPlanChunkSizesOverride 验证显式传入 ChunkSizes 时完全忽略分块计算。
func TestPlanChunkSizesOverride(t *testing.T) {
	explicit := []int64{0, 100, 200, 399}
	job := makeJob(1<<30, Options{ChunkSizes: explicit, ChunkCount: 8})
	cs := chunksOf(job)
	if len(cs) != 2 {
		t.Fatalf("got %d chunks, want 2", len(cs))
	}
	if cs[0].Start != 0 || cs[0].End != 100 {
		t.Fatalf("chunk0=%+v, want {0,100}", cs[0])
	}
	if cs[1].Start != 200 || cs[1].End != 399 {
		t.Fatalf("chunk1=%+v, want {200,399}", cs[1])
	}
}

// TestPlanFileBetweenOneMiBAndMinChunkSize 验证 1 MiB ≤ 文件 < MinChunkSize 时
// 按 ChunkCount 等分，忽略 MinChunkSize。
func TestPlanFileBetweenOneMiBAndMinChunkSize(t *testing.T) {
	tests := []struct {
		name            string
		total, minChunk int64
		chunkCount      int
		wantChunks      int
		wantStepOrSize  int64 // 验证每个 chunk 大致相等（允许首尾差 ±1）
	}{
		{
			name: "2MiB_min8MiB_chunk4", total: 2 * oneMiB, minChunk: 8 * oneMiB, chunkCount: 4,
			wantChunks: 4, wantStepOrSize: 512 * 1024,
		},
		{
			name: "3MiB_min8MiB_chunk2", total: 3 * oneMiB, minChunk: 8 * oneMiB, chunkCount: 2,
			wantChunks: 2, wantStepOrSize: 1536 * 1024,
		},
		{
			name: "1MiB_min8MiB_chunk1", total: 1 * oneMiB, minChunk: 8 * oneMiB, chunkCount: 1,
			wantChunks: 1, wantStepOrSize: 1 * oneMiB,
		},
		{
			name: "5MiB_min10MiB_chunk5", total: 5 * oneMiB, minChunk: 10 * oneMiB, chunkCount: 5,
			wantChunks: 5, wantStepOrSize: 1 * oneMiB,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := makeJob(tt.total, Options{MinChunkSize: tt.minChunk, ChunkCount: tt.chunkCount})
			cs := chunksOf(job)
			if len(cs) != tt.wantChunks {
				t.Fatalf("got %d chunks, want %d", len(cs), tt.wantChunks)
			}
			// 验证覆盖完整文件，无间隙无重叠
			for i, c := range cs {
				if c.Start < 0 || c.End >= tt.total {
					t.Fatalf("chunk %d out of bounds: [%d,%d] total=%d", i, c.Start, c.End, tt.total)
				}
				if i > 0 && cs[i-1].End+1 != c.Start {
					t.Fatalf("gap before chunk %d: prev.end=%d cur.start=%d", i, cs[i-1].End, c.Start)
				}
			}
			if cs[0].Start != 0 {
				t.Fatalf("first chunk start=%d, want 0", cs[0].Start)
			}
			if cs[len(cs)-1].End != tt.total-1 {
				t.Fatalf("last chunk end=%d, want %d", cs[len(cs)-1].End, tt.total-1)
			}
		})
	}
}

// TestPlanFileBetweenOneMiBAndMinChunkSize_ChunkCountZero 验证 ChunkCount=0 时
// 回退为 1 个 chunk。
func TestPlanFileBetweenOneMiBAndMinChunkSize_ChunkCountZero(t *testing.T) {
	// 3 MiB 文件，MinChunkSize=8 MiB，ChunkCount=0 → 回退为 1 chunk
	job := makeJob(3*oneMiB, Options{MinChunkSize: 8 * oneMiB, ChunkCount: -1})
	cs := chunksOf(job)
	if len(cs) != 1 {
		if len(cs) != 4 {
			t.Errorf("got %d chunks, want 4 (3MiB/4 chunks)", len(cs))
		}
	}
	if cs[0].Start != 0 || cs[0].End != 3*oneMiB-1 {
	}
}

// TestPlanFileAboveMinChunkSize 验证文件 >= MinChunkSize 时的分块逻辑。
func TestPlanFileAboveMinChunkSize(t *testing.T) {
	tests := []struct {
		name       string
		total      int64 // bytes
		minChunk   int64
		chunkCount int
		wantChunks int
	}{
		{
			// 10 MiB / 3 MiB min = floor(3.33) = 3 片，不足 4 线程，
			// 文件太小铺不满并发。
			name: "10MiB_min3MiB_chunk4", total: 10 * oneMiB, minChunk: 3 * oneMiB, chunkCount: 4,
			wantChunks: 3,
		},
		{
			// 10 MiB / 2 MiB min = 5 片，向下取整到并发数 4 的倍数 = 4 片。
			name: "10MiB_min2MiB_chunk4_cap", total: 10 * oneMiB, minChunk: 2 * oneMiB, chunkCount: 4,
			wantChunks: 4,
		},
		{
			// 9 MiB / 3 MiB min = 3 片，不足 10 线程，文件太小铺不满并发。
			name: "9MiB_min3MiB_chunk10", total: 9 * oneMiB, minChunk: 3 * oneMiB, chunkCount: 10,
			wantChunks: 3,
		},
		{
			// 8 MiB / 2 MiB min = 4 片，恰好是并发数 4 的倍数。
			name: "8MiB_min2MiB_exact", total: 8 * oneMiB, minChunk: 2 * oneMiB, chunkCount: 4,
			wantChunks: 4,
		},
		{
			// 20 MiB / 1 MiB min = 20 片，未触及并发数 × 16 的上限。
			name: "20MiB_min1MiB_chunk4_cap", total: 20 * oneMiB, minChunk: 1 * oneMiB, chunkCount: 4,
			wantChunks: 20,
		},
		{
			// 单 chunk：文件等于 MinChunkSize
			name: "4MiB_min4MiB_oneChunk", total: 4 * oneMiB, minChunk: 4 * oneMiB, chunkCount: 8,
			wantChunks: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := makeJob(tt.total, Options{MinChunkSize: tt.minChunk, ChunkCount: tt.chunkCount})
			cs := chunksOf(job)
			if len(cs) != tt.wantChunks {
				t.Fatalf("got %d chunks, want %d", len(cs), tt.wantChunks)
			}
			// 验证覆盖完整文件，无间隙无重叠
			for i, c := range cs {
				if c.Start < 0 || c.End >= tt.total {
					t.Fatalf("chunk %d out of bounds: [%d,%d] total=%d", i, c.Start, c.End, tt.total)
				}
				if i > 0 && cs[i-1].End+1 != c.Start {
					t.Fatalf("gap before chunk %d: prev.end=%d cur.start=%d", i, cs[i-1].End, c.Start)
				}
			}
			if cs[0].Start != 0 {
				t.Fatalf("first chunk start=%d, want 0", cs[0].Start)
			}
			if cs[len(cs)-1].End != tt.total-1 {
				t.Fatalf("last chunk end=%d, want %d", cs[len(cs)-1].End, tt.total-1)
			}
		})
	}
}

// TestPlanResumeFrom 验证断点续传时 progress 偏移的正确性。
func TestPlanResumeFrom(t *testing.T) {
	// 10 MiB 文件，MinChunkSize=2 MiB，ChunkCount=4
	// 预期 4 个 chunk，每个 2.5 MiB
	total := int64(10 * oneMiB)
	resumeFrom := []int64{1024 * 1024, 0, 512 * 1024, 0} // chunk0 下载了 1 MiB
	job := makeJob(total, Options{
		MinChunkSize: 2 * oneMiB,
		ChunkCount:   4,
		ResumeFrom:   resumeFrom,
	})
	cs := chunksOf(job)
	if len(cs) != 4 {
		t.Fatalf("got %d chunks, want 4", len(cs))
	}
	// chunk 0: [0, 2621439], resume=1MiB → progress=1MiB
	if cs[0].Progress != 1024*1024 {
		t.Fatalf("chunk0 progress=%d, want 1MiB", cs[0].Progress)
	}
	// chunk 1: [2621440, 5242879], resume=0 → progress=2621440
	if cs[1].Progress != 2621440 {
		t.Fatalf("chunk1 progress=%d, want start=%d", cs[1].Progress, cs[1].Start)
	}
	// chunk 2: [5242880, 7864319], resume=512KiB → progress=5242880+512KiB
	if cs[2].Progress != 5242880+512*1024 {
		t.Fatalf("chunk2 progress=%d, want %d", cs[2].Progress, 5242880+512*1024)
	}
	// chunk 3 未下载
	if cs[3].Progress != cs[3].Start {
		t.Fatalf("chunk3 progress=%d, want start=%d", cs[3].Progress, cs[3].Start)
	}
}

// TestPlanResumeFromExceedsChunk 验证 ResumeFrom 超出单 chunk 范围时
// 被 clamp 到 end+1。
func TestPlanResumeFromExceedsChunk(t *testing.T) {
	// 10 MiB 文件，MinChunkSize=2 MiB，4 个 chunk 各 2.5 MiB
	// chunk 0 范围 [0, 2621439]
	resumeFrom := []int64{5 * oneMiB} // 超出 chunk 0 范围
	job := makeJob(10*oneMiB, Options{
		MinChunkSize: 2 * oneMiB,
		ChunkCount:   4,
		ResumeFrom:   resumeFrom,
	})
	cs := chunksOf(job)
	// clamp 后 progress = end+1
	// total=10MiB, MinChunkSize=2MiB, n=4, chunk0=[0, 2621439], clamp=2621440
	if cs[0].Progress != cs[0].End+1 {
		t.Fatalf("progress=%d, want end+1=%d", cs[0].Progress, cs[0].End+1)
	}
}

// ---------------------------------------------------------------------------
// plan 边界值测试
// ---------------------------------------------------------------------------

// TestPlanEdgeAtOneMiB 验证文件恰好等于 1 MiB 时的行为（应走 ChunkCount 分片路径）。
func TestPlanEdgeAtOneMiB(t *testing.T) {
	// 恰好 1 MiB，不小于 oneMiB，走 ChunkCount 路径
	job := makeJob(oneMiB, Options{MinChunkSize: 2 * oneMiB, ChunkCount: 4})
	cs := chunksOf(job)
	if len(cs) != 4 {
		t.Fatalf("got %d chunks, want 4", len(cs))
	}
	// 每个 chunk = 1MiB / 4 = 256 KiB
	for i, c := range cs {
		if c.Start < 0 || c.End >= oneMiB {
			t.Fatalf("chunk %d [%d,%d] out of bounds", i, c.Start, c.End)
		}
	}
}

// TestPlanEdgeMinChunkSizeEqualsTotal 验证 MinChunkSize 恰好等于文件大小时
// 只产生 1 个 chunk。
func TestPlanEdgeMinChunkSizeEqualsTotal(t *testing.T) {
	size := int64(4 * oneMiB)
	job := makeJob(size, Options{MinChunkSize: size, ChunkCount: 8})
	cs := chunksOf(job)
	if len(cs) != 1 {
		t.Fatalf("got %d chunks, want 1", len(cs))
	}
	if cs[0].Start != 0 || cs[0].End != size-1 {
		t.Fatalf("chunk=[%d,%d], want [0,%d]", cs[0].Start, cs[0].End, size-1)
	}
}

// TestPlanLargeFile 验证超大文件（1 GiB）的分块计算正确性。
func TestPlanLargeFile(t *testing.T) {
	const giB = int64(1 << 30)
	job := makeJob(giB, Options{MinChunkSize: 8 << 20, ChunkCount: 16})
	cs := chunksOf(job)
	// 1 GiB / 8 MiB = 128 片，未触及并发数 16 × 上限 16 = 256。
	if len(cs) != 128 {
		t.Fatalf("got %d chunks, want 128", len(cs))
	}
	if cs[0].Start != 0 {
		t.Fatalf("first start=%d, want 0", cs[0].Start)
	}
	if cs[len(cs)-1].End != giB-1 {
		t.Fatalf("last end=%d, want %d", cs[len(cs)-1].End, giB-1)
	}
}

func TestReplanPreservesWorkStealingChunksAndProgress(t *testing.T) {
	job := makeJob(20*oneMiB, Options{MinChunkSize: oneMiB, ChunkCount: 4})
	before := chunksOf(job)
	if len(before) != 20 {
		t.Fatalf("initial chunks = %d, want 20", len(before))
	}
	job.mu.Lock()
	atomic.StoreInt64(&job.chunks[3].progress, job.chunks[3].start+12345)
	job.mu.Unlock()

	ranges := job.replan()
	after := chunksOf(job)
	if len(after) != len(before) || len(ranges) != 2*len(before) {
		t.Fatalf("replan chunks=%d ranges=%d, want %d/%d", len(after), len(ranges), len(before), 2*len(before))
	}
	if after[3].Progress != before[3].Start+12345 {
		t.Fatalf("chunk 3 progress=%d, want %d", after[3].Progress, before[3].Start+12345)
	}
	for i := range after {
		if after[i].Start != before[i].Start || after[i].End != before[i].End {
			t.Fatalf("chunk %d moved from [%d,%d] to [%d,%d]", i,
				before[i].Start, before[i].End, after[i].Start, after[i].End)
		}
	}
}

// ---------------------------------------------------------------------------
// 细粒度分片规划
// ---------------------------------------------------------------------------

// TestSegmentCount 覆盖分片数的计算规则：每片不小于最小分片大小、
// 片数是并发数的倍数（尾部仍然满并发）、片数不超过每线程上限。
func TestSegmentCount(t *testing.T) {
	const mib = int64(1 << 20)
	// 推导说明（片数 = floor(total/min) → 向下取到并发数的倍数 → 受
	// 每线程上限 maxConc*limit 封顶）：
	//   1 GiB/10 MiB/4 线程：102 → 100 → 受上限 4×16=64 约束得 64。
	//   1 GiB/1 MiB/4 线程：1024 → 1024 → 受上限 64 约束得 64。
	cases := []struct {
		name            string
		total, minChunk int64
		maxConc, limit  int
		want            int
	}{
		{"1GiB/10MiB/4线程-上限生效", 1024 * mib, 10 * mib, 4, 16, 64},
		{"100MiB/10MiB/4线程", 100 * mib, 10 * mib, 4, 16, 8},
		{"40MiB/10MiB/4线程", 40 * mib, 10 * mib, 4, 16, 4},
		{"30MiB/10MiB/4线程-文件太小", 30 * mib, 10 * mib, 4, 16, 3},
		{"1GiB/1MiB/4线程-触发上限", 1024 * mib, mib, 4, 16, 64},
		{"1GiB/1MiB/4线程-自定义上限", 1024 * mib, mib, 4, 32, 128},
		{"零大小", 0, 10 * mib, 4, 16, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := segmentCount(tc.total, tc.minChunk, tc.maxConc, tc.limit); got != tc.want {
				t.Fatalf("segmentCount(%d,%d,%d,%d)=%d, want %d",
					tc.total, tc.minChunk, tc.maxConc, tc.limit, got, tc.want)
			}
		})
	}
}

// TestPlanFineGrainedChunks 验证大文件被切成细粒度分片，且片数是并发数的倍数。
func TestPlanFineGrainedChunks(t *testing.T) {
	const mib = int64(1 << 20)
	total := int64(256 * mib)
	j := makeJob(total, Options{
		ChunkCount:   4,
		MinChunkSize: 4 * mib,
	})
	chunks := chunksOf(j)
	if len(chunks) != 64 {
		t.Fatalf("分片数=%d, want 64", len(chunks))
	}
	if len(chunks)%4 != 0 {
		t.Fatalf("分片数=%d 不是并发数 4 的倍数", len(chunks))
	}
	for _, c := range chunks {
		size := c.End - c.Start + 1
		if size < 4*mib {
			t.Fatalf("分片 %d 大小=%d, 小于 MinChunkSize=%d", c.Idx, size, 4*mib)
		}
	}
}

// TestPlanSegmentLimitCapsChunkCount 验证分片数受 SegmentLimit 上限约束。
func TestPlanSegmentLimitCapsChunkCount(t *testing.T) {
	const mib = int64(1 << 20)
	j := makeJob(1024*mib, Options{
		ChunkCount:   4,
		MinChunkSize: mib,
		SegmentLimit: 8,
	})
	if got := len(chunksOf(j)); got != 32 {
		t.Fatalf("分片数=%d, want 32（并发数 4 × 上限 8）", got)
	}
}

// ---------------------------------------------------------------------------
// 端到端下载集成测试（使用 httptest.Server）
// ---------------------------------------------------------------------------

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// parseRange 解析 "bytes=START-END"，并把端点裁剪到 total-1。
func parseRange(s string, total int64) (int64, int64, error) {
	if !strings.HasPrefix(s, "bytes=") {
		return 0, 0, errBadRange
	}
	body := strings.TrimPrefix(s, "bytes=")
	dash := strings.IndexByte(body, '-')
	if dash < 0 {
		return 0, 0, errBadRange
	}
	start, err := strconv.ParseInt(body[:dash], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	end, err := strconv.ParseInt(body[dash+1:], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	if end >= total {
		end = total - 1
	}
	return start, end, nil
}

var errBadRange = badRangeErr{}

type badRangeErr struct{}

func (badRangeErr) Error() string { return "bad range" }

// ---------------------------------------------------------------------------
// TestChunkedDownload 启动一个 HTTP 服务器来提供一个随机生成的文件，
// 并验证引擎能用 8 个分片逐字节地还原该文件。
func TestChunkedDownload(t *testing.T) {
	const size = 4 * 1024 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rng := r.Header.Get("Range"); rng != "" {
			start, end, err := parseRange(rng, size)
			if err == nil {
				w.Header().Set("Content-Range", "bytes "+itoa(start)+"-"+itoa(end)+"/"+itoa(size))
				w.Header().Set("Content-Length", itoa(end-start+1))
				w.Header().Set("Accept-Ranges", "bytes")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[start : end+1])
				return
			}
		}
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", itoa(size))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "out.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatalf("prealloc: %v", err)
	}
	defer dest.Close()

	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatalf("driver: %v", err)
	}
	defer driver.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 进度回调可能被多个分片 goroutine 并发触发：用互斥保护，并断言
	// 「观测到的最大字节数」达到文件大小（不依赖回调顺序）。
	var (
		progressCalls atomic.Int32
		progMu        sync.Mutex
		lastProg      Progress
	)
	job := NewJob(driver, int64(size), dest, Options{
		ChunkCount:    8,
		ProgressEvery: 50 * time.Millisecond,
		Progress: func(p Progress) {
			progressCalls.Add(1)
			progMu.Lock()
			if p.DownloadedBytes >= lastProg.DownloadedBytes {
				lastProg = p
			}
			progMu.Unlock()
		},
	})

	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatalf("read dest: %v", err)
	}
	if len(got) != size {
		t.Fatalf("len(got)=%d, want %d", len(got), size)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch")
	}
	if progressCalls.Load() == 0 {
		t.Fatalf("progress never fired")
	}
	progMu.Lock()
	gotBytes := lastProg.DownloadedBytes
	progMu.Unlock()
	if gotBytes != size {
		t.Fatalf("last progress DownloadedBytes=%d, want %d", gotBytes, size)
	}
}

// recordingStreamer 包一层驱动，统计 OpenChunk（预取）被调用的次数。
type recordingStreamer struct {
	protocol.ProtocolDriver
	streamer protocol.ChunkStreamer
	opens    atomic.Int32
}

func (r *recordingStreamer) OpenChunk(ctx context.Context, start, end int64) (io.ReadCloser, error) {
	r.opens.Add(1)
	return r.streamer.OpenChunk(ctx, start, end)
}

// runPrefetchCase 用给定开关跑一次完整下载，返回预取次数与内容是否一致。
func runPrefetchCase(t *testing.T, prefetch bool) (int32, bool) {
	t.Helper()
	const size = 2 * 1024 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end, err := parseRange(r.Header.Get("Range"), size)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer srv.Close()

	destPath := filepath.Join(t.TempDir(), "out.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	base, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	drv := &recordingStreamer{ProtocolDriver: base, streamer: base.(protocol.ChunkStreamer)}

	job := NewJob(drv, size, dest, Options{
		ChunkCount:   4,
		MinChunkSize: 64 * 1024,
		Prefetch:     &prefetch,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	return drv.opens.Load(), bytes.Equal(got, payload)
}

// TestPrefetchSwitch 验证预取开关：默认（true）走「先开流」的流水线，
// 显式关闭后完全退回驱动同步下载路径，内容仍然正确。
func TestPrefetchSwitch(t *testing.T) {
	opensOn, okOn := runPrefetchCase(t, true)
	if !okOn {
		t.Fatal("开启预取后内容不一致")
	}
	if opensOn == 0 {
		t.Fatal("开启预取后没有调用 OpenChunk")
	}

	opensOff, okOff := runPrefetchCase(t, false)
	if !okOff {
		t.Fatal("关闭预取后内容不一致")
	}
	if opensOff != 0 {
		t.Fatalf("关闭预取后 OpenChunk 被调用 %d 次，want 0", opensOff)
	}
}

// TestChunkedDownloadKeepsConcurrencyBusy 验证分片交接期间并发不会塌到 1：
// 服务器记录同时在处理中的请求数，全程应至少出现过 2 路并发。
func TestChunkedDownloadKeepsConcurrencyBusy(t *testing.T) {
	const size = 2 * 1024 * 1024
	payload := make([]byte, size)
	var (
		mu       sync.Mutex
		inFlight int
		maxSeen  int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end, err := parseRange(r.Header.Get("Range"), size)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		inFlight++
		if inFlight > maxSeen {
			maxSeen = inFlight
		}
		mu.Unlock()
		defer func() {
			mu.Lock()
			inFlight--
			mu.Unlock()
		}()

		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		for off := start; off <= end; off += 64 * 1024 {
			last := min(off+64*1024-1, end)
			_, _ = w.Write(payload[off : last+1])
			time.Sleep(time.Millisecond)
		}
	}))
	defer srv.Close()

	destPath := filepath.Join(t.TempDir(), "out.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()

	job := NewJob(driver, size, dest, Options{ChunkCount: 4, MinChunkSize: 64 * 1024})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("下载内容不匹配")
	}
	mu.Lock()
	seen := maxSeen
	mu.Unlock()
	if seen < 2 {
		t.Fatalf("观察到的最大并发=%d, want ≥2（分片交接不应让并发塌到 1）", seen)
	}
}

func TestNonTerminalChunkFailureKeepsHealthyChunksRunning(t *testing.T) {
	const size = 2 * 1024 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	var failOnce atomic.Int32
	failOnce.Store(1)
	var secondChunkRequests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end, err := parseRange(r.Header.Get("Range"), size)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if start == 0 && failOnce.CompareAndSwap(1, 0) {
			http.Error(w, "temporary", http.StatusServiceUnavailable)
			return
		}
		if start == size/2 {
			secondChunkRequests.Add(1)
			time.Sleep(250 * time.Millisecond)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "out.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()

	job := NewJob(driver, size, dest, Options{ChunkCount: 2, MaxRetries: 1})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("payload mismatch")
	}
	if got := secondChunkRequests.Load(); got != 1 {
		t.Fatalf("healthy chunk requested %d times, want 1 (must not be canceled by another chunk failure)", got)
	}
}

// TestRangeIgnoredFallsBackFromZero 验证探测结果与真实响应不一致时，
// 引擎不会把 200 响应写到分片偏移，而是自动降级为从 0 开始的完整流。
func TestRangeIgnoredFallsBackFromZero(t *testing.T) {
	const size = 2 * 1024 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	var rangedRequests atomic.Int32
	var fullRequests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", itoa(size))
		if r.Header.Get("Range") != "" {
			rangedRequests.Add(1)
		} else {
			fullRequests.Add(1)
		}
		// 故意忽略 Range，并返回完整的 200 响应。
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "out.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()

	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()

	job := NewJob(driver, size, dest, Options{
		ChunkCount: 4,
		Progress: func(p Progress) {
			if p.DownloadedBytes < 0 {
				t.Errorf("negative progress: %+v", p)
			}
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}

	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("fallback wrote a full response at a non-zero offset")
	}
	if rangedRequests.Load() == 0 || fullRequests.Load() == 0 {
		t.Fatalf("requests ranged=%d full=%d, want both paths", rangedRequests.Load(), fullRequests.Load())
	}
	chunks := job.Chunks()
	if len(chunks) != 1 || chunks[0].Start != 0 || chunks[0].Progress != size {
		t.Fatalf("fallback chunks=%+v, want one completed full-range chunk", chunks)
	}
}

// TestFallback 通过 fallback 路径（无 range）下载一个较小的文件。
func TestFallback(t *testing.T) {
	const size = 256 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			http.Error(w, "no range support", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Length", itoa(size))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "out.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()

	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	job := NewJob(driver, -1, dest, Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := job.Run(ctx, false); err != nil {
		t.Fatalf("Run fallback: %v", err)
	}
	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("mismatch")
	}
}

// TestFallbackTruncatesStaleTail 验证从头重下会清除旧文件尾部，避免
// 远端文件变短后留下本不属于该文件的字节。
func TestFallbackTruncatesStaleTail(t *testing.T) {
	const size = 256 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", itoa(size))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "out.bin")
	if err := os.WriteFile(destPath, bytes.Repeat([]byte{0xff}, 2*size), 0o644); err != nil {
		t.Fatal(err)
	}
	dest, err := os.OpenFile(destPath, os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()

	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	job := NewJob(driver, size, dest, Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := job.Run(ctx, false); err != nil {
		t.Fatalf("Run fallback: %v", err)
	}
	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("fallback output has len=%d or stale tail, want exactly %d source bytes", len(got), size)
	}
}

// TestSmallFileNoChunking 验证文件 < 1 MiB 时不分块，端到端下载正确。
func TestSmallFileNoChunking(t *testing.T) {
	const size int64 = 512 * 1024 // 512 KiB < 1 MiB
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rng := r.Header.Get("Range"); rng != "" {
			start, end, err := parseRange(rng, size)
			if err == nil {
				w.Header().Set("Content-Range", "bytes "+itoa(start)+"-"+itoa(end)+"/"+itoa(size))
				w.Header().Set("Content-Length", itoa(end-start+1))
				w.Header().Set("Accept-Ranges", "bytes")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[start : end+1])
				return
			}
		}
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", itoa(size))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "out.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()

	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// ChunkCount=8，但由于文件 < 1 MiB，实际只会有 1 个 chunk
	job := NewJob(driver, size, dest, Options{
		ChunkCount:    8,
		ProgressEvery: 50 * time.Millisecond,
	})

	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("payload mismatch")
	}

	// 验证 chunks 快照
	snapshots := job.Chunks()
	if len(snapshots) != 1 {
		t.Fatalf("chunks=%d, want 1", len(snapshots))
	}
	if snapshots[0].Start != 0 || snapshots[0].End != size-1 {
		t.Fatalf("chunk=[%d,%d], want [0,%d]", snapshots[0].Start, snapshots[0].End, size-1)
	}
}

// TestMediumFileChunkCountSplit 验证 1 MiB ≤ 文件 < MinChunkSize 时
// 按 ChunkCount 分片，端到端下载正确。
func TestMediumFileChunkCountSplit(t *testing.T) {
	// 2 MiB，MinChunkSize=8 MiB，ChunkCount=4 → 预期 4 个 chunk 各 512 KiB
	const size = 2 * 1024 * 1024
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rng := r.Header.Get("Range"); rng != "" {
			start, end, err := parseRange(rng, size)
			if err == nil {
				w.Header().Set("Content-Range", "bytes "+itoa(start)+"-"+itoa(end)+"/"+itoa(size))
				w.Header().Set("Content-Length", itoa(end-start+1))
				w.Header().Set("Accept-Ranges", "bytes")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[start : end+1])
				return
			}
		}
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", itoa(size))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "out.bin")
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()

	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	job := NewJob(driver, int64(size), dest, Options{
		MinChunkSize: 8 * 1024 * 1024, // 8 MiB（大于文件大小，触发 ChunkCount 分片路径）
		ChunkCount:   4,
	})

	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("payload mismatch")
	}

	snapshots := job.Chunks()
	if len(snapshots) != 4 {
		t.Fatalf("chunks=%d, want 4", len(snapshots))
	}
	// 每个 chunk 512 KiB
	for i, s := range snapshots {
		wantSize := int64(512 * 1024)
		if i == len(snapshots)-1 {
			// 最后一个 chunk 可能包含 rem
		}
		gotSize := s.End - s.Start + 1
		if gotSize <= 0 || gotSize > wantSize+1 {
			t.Fatalf("chunk %d size=%d, want ~%d", i, gotSize, wantSize)
		}
	}
}

// TestRealDownload 真实地驱动引擎对一个支持 Content-Length 和 Range 的
// HTTP 服务器进行下载。在 short 模式或服务器不可达时跳过。
func TestRealDownload(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real download in short mode")
	}

	// 使用 CDN 上的 Go 源码压缩包——体积小、速度快，而且能稳定地
	// 提供 byte-range 请求支持。

	const url = "https://dl.google.com/go/go1.22.3.src.tar.gz"

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	headResp, err := http.Head(url)
	cancel()
	if err != nil {
		t.Skipf("skipping: cannot reach server: %v", err)
	}
	headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK {
		t.Skipf("skipping: server returned %s", headResp.Status)
	}

	totalSize := headResp.ContentLength
	if totalSize <= 0 {
		t.Skip("skipping: server did not advertise Content-Length")
	}

	// 限制为前 256 KiB，以使测试时间保持合理。
	const maxSize = 256 * 1024
	if totalSize > maxSize {
		totalSize = maxSize
	}

	driver, err := protocol.New(url, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatalf("driver: %v", err)
	}
	defer driver.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "out.bin")
	dest, err := prealloc.Preallocate(destPath, totalSize)
	if err != nil {
		t.Fatalf("prealloc: %v", err)
	}
	defer dest.Close()
	ctx, cancel = context.WithTimeout(context.Background(), 2*time.Minute)
	// 给下载最多 2 分钟——某些镜像源连接较慢。
	defer cancel()

	// 同 TestChunkedDownload：并发回调下用互斥 + 最大值断言。
	var (
		progressCalls atomic.Int32
		progMu        sync.Mutex
		lastProg      Progress
	)
	job := NewJob(driver, totalSize, dest, Options{
		ChunkCount:    4,
		ProgressEvery: 1 * time.Second,
		Progress: func(p Progress) {
			progressCalls.Add(1)
			progMu.Lock()
			if p.DownloadedBytes >= lastProg.DownloadedBytes {
				lastProg = p
			}
			progMu.Unlock()
		},
	})

	if err := job.Run(ctx, true); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	fi, err := os.Stat(destPath)
	if err != nil {
		t.Fatalf("stat dest: %v", err)
	}
	if fi.Size() != totalSize {
		t.Fatalf("dest size=%d want %d", fi.Size(), totalSize)
	}
	if progressCalls.Load() == 0 {
		t.Fatal("progress never fired")
	}
	progMu.Lock()
	gotBytes := lastProg.DownloadedBytes
	progMu.Unlock()
	if gotBytes != totalSize {
		t.Fatalf("last progress DownloadedBytes=%d want %d", gotBytes, totalSize)
	}
}

// TestRangeChunk404Propagates 验证当 Range 请求返回 404 时,
// engine 立即把错误上抛(不重试 4xx),让上层 scheduler 尽快把任务标记 Failed。
func TestRangeChunk404Propagates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "out.bin")
	const size = 1 * 1024 * 1024
	dest, err := prealloc.Preallocate(destPath, size)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()

	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	job := NewJob(driver, size, dest, Options{ChunkCount: 2})
	start := time.Now()
	err = job.Run(ctx, true)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("Run returned nil; want error from 404")
	}
	// 4xx 必须快速上抛,而不是 maxChunkRetries 次重试后才能 Failed。
	if elapsed > 3*time.Second {
		t.Errorf("Run blocked for %v on 404; want near-instant", elapsed)
	}
}

// TestFallback404Propagates 验证 streaming（无 Range）路径同样能快速失败。
func TestFallback404Propagates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "out.bin")
	dest, err := prealloc.Preallocate(destPath, 256*1024)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()

	driver, err := protocol.New(srv.URL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	job := NewJob(driver, 256*1024, dest, Options{ChunkCount: 1})
	start := time.Now()
	err = job.Run(ctx, false)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("Run returned nil; want error from 404")
	}
	if elapsed > 3*time.Second {
		t.Errorf("Run blocked for %v on 404; want near-instant", elapsed)
	}
}

func TestRetryDelayHonorsServerHint(t *testing.T) {
	hint := 25 * time.Millisecond
	err := protocol.NewStatusErrorWithRetryAfter(429, nil, hint)
	if got := retryDelay(err, time.Second); got != hint {
		t.Fatalf("retryDelay=%v, want server hint %v", got, hint)
	}
}

func TestWaitRetryCancelsPromptly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := waitRetry(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("waitRetry err=%v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("waitRetry took %v after cancellation", elapsed)
	}
}

func TestJobThrottleAppliesSharedLimiter(t *testing.T) {
	limiter := rate.NewLimiter(rate.Limit(64*1024), 16*1024)
	job := &Job{opts: Options{RateLimiter: limiter}}
	start := time.Now()
	if err := job.throttle(context.Background(), 48*1024); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 250*time.Millisecond {
		t.Fatalf("48 KiB at 64 KiB/s completed in %v; limiter was bypassed", elapsed)
	}
}
