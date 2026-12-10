// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package engine

import "testing"

// benchmarkChunkCount 用一个 1 GiB 文件在 16 并发、1 MiB 最小分片下产生
// 的分片数：256 片（16 线程 × 每线程上限 16）。
const benchmarkJobBytes = int64(1) << 30

// BenchmarkChunkProgressReuse 衡量一次进度采样的开销：复用调用方缓冲，
// 不应产生任何堆分配。
func BenchmarkChunkProgressReuse(b *testing.B) {
	j := makeJob(benchmarkJobBytes, Options{ChunkCount: 16, MinChunkSize: 1 << 20})
	buf := make([]int64, 0, 256)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf = j.ChunkProgress(buf)
	}
}

// BenchmarkChunksSnapshot 是改造前的做法：每拍分配一份完整快照数组，
// 作为对照基准。
func BenchmarkChunksSnapshot(b *testing.B) {
	j := makeJob(benchmarkJobBytes, Options{ChunkCount: 16, MinChunkSize: 1 << 20})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = j.Chunks()
	}
}
