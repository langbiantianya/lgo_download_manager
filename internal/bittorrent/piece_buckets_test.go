// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package bittorrent

import "testing"

// TestAggregatePiecesBucketCount 校验桶数:分片不多时一块一桶,超过上限
// 就聚合到上限(热力图最多画那么多块,再多也看不出来)。
func TestAggregatePiecesBucketCount(t *testing.T) {
	complete := func(int) int64 { return 0 }
	if got := aggregatePieces(1024, 10*1024, 10, complete); len(got) != 10 {
		t.Errorf("buckets = %d, want 10", len(got))
	}
	if got := aggregatePieces(1024, 2000*1024, 2000, complete); len(got) != maxPieceBuckets {
		t.Errorf("buckets = %d, want %d", len(got), maxPieceBuckets)
	}
	// 边界:没有分片就没有桶。
	if got := aggregatePieces(1024, 0, 0, complete); got != nil {
		t.Errorf("buckets = %v, want nil", got)
	}
}

// TestAggregatePiecesCompletion 校验桶值就是「桶内已下载字节的占比」:
// 全满 255,全空 0,一半 127 左右。
func TestAggregatePiecesCompletion(t *testing.T) {
	cases := []struct {
		name    string
		missing func(int) int64
		want    uint8
	}{
		{"complete", func(int) int64 { return 0 }, 255},
		{"empty", func(int) int64 { return 1024 }, 0},
		{"half", func(int) int64 { return 512 }, 127},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := aggregatePieces(1024, 4*1024, 4, tc.missing)
			if len(got) != 4 {
				t.Fatalf("buckets = %d, want 4", len(got))
			}
			for i, v := range got {
				if v != tc.want {
					t.Errorf("bucket %d = %d, want %d", i, v, tc.want)
				}
			}
		})
	}
}

// TestAggregatePiecesWeightsByBytes 校验桶值按字节加权,不是按分片个数
// 平均:一个桶里一个整片 + 一个四分之三片,应该落在 7/8 附近——按分片
// 个数平均会算出 3/4。
func TestAggregatePiecesWeightsByBytes(t *testing.T) {
	// 2048 个分片 → 1024 个桶,每桶两个分片。
	const numPieces = 2048
	// 偶数片下满,奇数片还差 256 字节(共 1024)。
	missing := func(piece int) int64 {
		if piece%2 == 0 {
			return 0
		}
		return 256
	}
	got := aggregatePieces(1024, numPieces*1024, numPieces, missing)
	if len(got) != maxPieceBuckets {
		t.Fatalf("buckets = %d, want %d", len(got), maxPieceBuckets)
	}
	// (1024-0) + (1024-256) = 1792 / 2048 = 87.5% → 223。
	for i, v := range got {
		if v != 223 {
			t.Fatalf("bucket %d = %d, want 223", i, v)
		}
	}
}

// TestAggregatePiecesShortLastPiece 校验末片按实际长度算:末片通常比
// 其它片短,拿整片长度去比会把「末片还没下」算成「末片下了 62%」。
func TestAggregatePiecesShortLastPiece(t *testing.T) {
	// 3 个整片 + 一个 500 字节的末片(总长 3500)。
	missing := func(piece int) int64 {
		if piece == 3 {
			return 500
		}
		return 0
	}
	got := aggregatePieces(1000, 3500, 4, missing)
	if len(got) != 4 {
		t.Fatalf("buckets = %d, want 4", len(got))
	}
	if got[3] != 0 {
		t.Errorf("last bucket = %d, want 0 (the short last piece is untouched)", got[3])
	}
}

// TestAggregatePiecesSamplesHugeTorrent 校验分片极多时按等距抽样:抽样
// 只是估算,但桶数、完成度都要对,不能因为分片多就画不出来。
func TestAggregatePiecesSamplesHugeTorrent(t *testing.T) {
	const numPieces = maxPieceScan * 2
	complete := func(int) int64 { return 0 }
	got := aggregatePieces(1024, numPieces*1024, numPieces, complete)
	if len(got) != maxPieceBuckets {
		t.Fatalf("buckets = %d, want %d", len(got), maxPieceBuckets)
	}
	for i, v := range got {
		if v != 255 {
			t.Fatalf("bucket %d = %d, want 255", i, v)
		}
	}
	// 一半没下 → 0。
	empty := func(int) int64 { return 1024 }
	got = aggregatePieces(1024, numPieces*1024, numPieces, empty)
	for i, v := range got {
		if v != 0 {
			t.Fatalf("bucket %d = %d, want 0", i, v)
		}
	}
}

// TestAggregateCompletePiecesBucketCount 校验完整分片桶的桶数规则与
// aggregatePieces 一致:不多时一片一桶,超过上限就聚合到上限。
func TestAggregateCompletePiecesBucketCount(t *testing.T) {
	complete := func(int) bool { return true }
	if got := aggregateCompletePieces(1024, 10*1024, 10, complete); len(got) != 10 {
		t.Errorf("buckets = %d, want 10", len(got))
	}
	if got := aggregateCompletePieces(1024, 2000*1024, 2000, complete); len(got) != maxPieceBuckets {
		t.Errorf("buckets = %d, want %d", len(got), maxPieceBuckets)
	}
	if got := aggregateCompletePieces(1024, 0, 0, complete); got != nil {
		t.Errorf("buckets = %v, want nil", got)
	}
	if got := aggregateCompletePieces(1024, 4*1024, 4, nil); got != nil {
		t.Errorf("buckets = %v, want nil", got)
	}
}

// TestAggregateCompletePiecesRatio 校验完整分片桶的值只统计「已通过
// 校验」的分片:全完整 255,全不完整 0,一半完整约 127。
func TestAggregateCompletePiecesRatio(t *testing.T) {
	// 4 片,前两片完整,后两片未完整 → 每桶(一片)前 255 后 0。
	complete := func(i int) bool { return i < 2 }
	got := aggregateCompletePieces(1024, 4*1024, 4, complete)
	if len(got) != 4 {
		t.Fatalf("buckets = %d, want 4", len(got))
	}
	for i, v := range got {
		want := uint8(255)
		if i >= 2 {
			want = 0
		}
		if v != want {
			t.Errorf("bucket %d = %d, want %d", i, v, want)
		}
	}
	// 一个桶里两片,只有一片完整 → 约一半。
	got = aggregateCompletePieces(1024, 2*1024, 2, func(i int) bool { return i == 0 })
	if len(got) != 2 || got[0] != 255 || got[1] != 0 {
		t.Errorf("buckets = %v, want [255 0]", got)
	}
}

// TestAggregateCompletePiecesShortLastPiece 校验末片按真实长度折算:
// 末片只有半片长,只完整末片时该桶应计满 255,而不是被整片长度稀释。
func TestAggregateCompletePiecesShortLastPiece(t *testing.T) {
	// 5 片各占一桶:前 4 片各 1024,末片 512,总 4608。
	complete := func(i int) bool { return i == 4 }
	got := aggregateCompletePieces(1024, 4*1024+512, 5, complete)
	if len(got) != 5 {
		t.Fatalf("buckets = %d, want 5", len(got))
	}
	for i, v := range got {
		want := uint8(0)
		if i == 4 {
			want = 255
		}
		if v != want {
			t.Errorf("bucket %d = %d, want %d", i, v, want)
		}
	}
}

func TestAggregatePiecesNonDivisibleNoEmptyTailBuckets(t *testing.T) {
	complete := func(int) int64 { return 0 }
	got := aggregatePieces(1024, 2000*1024, 2000, complete)
	if len(got) != maxPieceBuckets {
		t.Fatalf("buckets = %d, want %d", len(got), maxPieceBuckets)
	}
	for i, v := range got {
		if v != 255 {
			t.Fatalf("bucket %d = %d, want 255（尾部桶不应留空）", i, v)
		}
	}

	gotC := aggregateCompletePieces(1024, 1025*1024, 1025, func(int) bool { return true })
	if len(gotC) != maxPieceBuckets {
		t.Fatalf("complete buckets = %d, want %d", len(gotC), maxPieceBuckets)
	}
	for i, v := range gotC {
		if v != 255 {
			t.Fatalf("complete bucket %d = %d, want 255", i, v)
		}
	}
}
