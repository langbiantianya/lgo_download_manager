// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"lgo_download_manager/internal/protocol"
)

// stubSourceDriver 是只用于源池测试的驱动替身。
type stubSourceDriver struct{}

func (stubSourceDriver) Probe(context.Context) (*protocol.DriverCapabilities, error) {
	return &protocol.DriverCapabilities{TotalSize: 4 * 64 * 1024, SupportRange: true}, nil
}
func (stubSourceDriver) DownloadChunk(context.Context, int64, int64, *os.File, func(int)) error {
	return nil
}
func (stubSourceDriver) DownloadFallback(context.Context, int64, *os.File, func(int)) error {
	return nil
}
func (stubSourceDriver) Close() error { return nil }

type scriptedSourceSelector struct {
	picks    []int
	lastExcl []bool
}

func (s *scriptedSourceSelector) PickSource(exclude []bool) int {
	s.lastExcl = append([]bool(nil), exclude...)
	if len(s.picks) == 0 {
		return -1
	}
	idx := s.picks[0]
	s.picks = s.picks[1:]
	return idx
}

func newSourcesTestJob(t *testing.T, sources []Source, selector SourceSelector, opts Options) *Job {
	t.Helper()
	dest, err := os.Create(filepath.Join(t.TempDir(), "out.bin"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dest.Close() })
	opts.Sources = sources
	opts.SourceSelector = selector
	if opts.ChunkCount == 0 {
		opts.ChunkCount = 4
	}
	if opts.MinChunkSize == 0 {
		opts.MinChunkSize = 512 * 1024
	}
	return NewJob(stubSourceDriver{}, 4*512*1024, dest, opts)
}

func TestAssignSourceForNewChunksAndResumedPinToPrimary(t *testing.T) {
	sel := &scriptedSourceSelector{picks: []int{1, 1, 1, 1}}
	sources := []Source{
		{Driver: stubSourceDriver{}, URL: "https://primary/x", SpliceSafe: true},
		{Driver: stubSourceDriver{}, URL: "https://mirror/x", SpliceSafe: true},
	}
	j := newSourcesTestJob(t, sources, sel, Options{})
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.chunks) != 4 {
		t.Fatalf("chunks = %d, want 4", len(j.chunks))
	}
	for i := range j.chunks {
		if j.chunks[i].src != 1 {
			t.Fatalf("chunk %d src = %d, want 1（策略选源）", i, j.chunks[i].src)
		}
	}

	// 带恢复进度的分片固定主源，不参与策略选源。
	sel2 := &scriptedSourceSelector{picks: []int{1}}
	j2 := newSourcesTestJob(t, sources, sel2, Options{
		ChunkSizes: []int64{0, 63*1024 - 1},
		ResumeFrom: []int64{10 * 1024},
	})
	j2.mu.Lock()
	defer j2.mu.Unlock()
	if len(j2.chunks) != 1 {
		t.Fatalf("chunks = %d, want 1", len(j2.chunks))
	}
	if j2.chunks[0].src != 0 {
		t.Fatalf("恢复分片 src = %d, want 0（固定主源）", j2.chunks[0].src)
	}
	if j2.chunks[0].initialResumed != 10*1024 {
		t.Fatalf("initialResumed = %d, want %d", j2.chunks[0].initialResumed, 10*1024)
	}
}

func TestTryFailoverResetsProgressForUnsafeSplice(t *testing.T) {
	sources := []Source{
		{Driver: stubSourceDriver{}, URL: "https://primary/x", SpliceSafe: true},
		{Driver: stubSourceDriver{}, URL: "https://mirror/x", SpliceSafe: false},
	}
	j := newSourcesTestJob(t, sources, nil, Options{})
	j.mu.Lock()
	c := &j.chunks[0]
	c.start, c.end = 0, 64*1024-1
	c.progress = 100
	c.initialResumed = 40
	c.src = 0
	j.mu.Unlock()
	bytesDone := atomic.Int64{}
	bytesDone.Store(60)
	resumed := atomic.Int64{}
	resumed.Store(40)

	if !j.tryFailover(0, protocol.ErrSourceChanged, &bytesDone, &resumed) {
		t.Fatal("源变化应触发换源")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if c.src != 1 || len(c.deadSrcs) != 1 || c.deadSrcs[0] != 0 || c.srcFails != 0 {
		t.Fatalf("换源状态不对: src=%d dead=%v fails=%d", c.src, c.deadSrcs, c.srcFails)
	}
	if c.progress != c.start || c.initialResumed != 0 {
		t.Fatalf("非拼接安全源切换应整片回退: progress=%d initialResumed=%d", c.progress, c.initialResumed)
	}
	if bytesDone.Load() != 0 || resumed.Load() != 0 {
		t.Fatalf("累计量未扣回: bytesDone=%d resumed=%d", bytesDone.Load(), resumed.Load())
	}
}

func TestTryFailoverKeepsProgressWhenBothSpliceSafe(t *testing.T) {
	sources := []Source{
		{Driver: stubSourceDriver{}, URL: "https://primary/x", SpliceSafe: true},
		{Driver: stubSourceDriver{}, URL: "https://mirror/x", SpliceSafe: true},
	}
	j := newSourcesTestJob(t, sources, nil, Options{})
	j.mu.Lock()
	c := &j.chunks[0]
	c.start, c.end = 0, 64*1024-1
	c.progress = 100
	c.initialResumed = 40
	j.mu.Unlock()
	bytesDone := atomic.Int64{}
	bytesDone.Store(60)
	resumed := atomic.Int64{}
	resumed.Store(40)

	if !j.tryFailover(0, protocol.ErrRangeUnavailable, &bytesDone, &resumed) {
		t.Fatal("应触发换源")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if c.progress != 100 || c.initialResumed != 40 {
		t.Fatalf("拼接安全换源不应回退: progress=%d initialResumed=%d", c.progress, c.initialResumed)
	}
	if bytesDone.Load() != 60 || resumed.Load() != 40 {
		t.Fatalf("拼接安全换源不应扣减累计量: bytesDone=%d resumed=%d", bytesDone.Load(), resumed.Load())
	}
}

// 即使两端启动时都判定为 splicing 安全，源内容变化（ErrSourceChanged）
// 后旧源已下载的半片字节也属于旧版本，换源时必须整片回退。
func TestTryFailoverResetsProgressOnSourceChangedEvenWhenBothSpliceSafe(t *testing.T) {
	sources := []Source{
		{Driver: stubSourceDriver{}, URL: "https://primary/x", SpliceSafe: true},
		{Driver: stubSourceDriver{}, URL: "https://mirror/x", SpliceSafe: true},
	}
	j := newSourcesTestJob(t, sources, nil, Options{})
	j.mu.Lock()
	c := &j.chunks[0]
	c.start, c.end = 0, 64*1024-1
	c.progress = 100
	c.initialResumed = 40
	j.mu.Unlock()
	bytesDone := atomic.Int64{}
	bytesDone.Store(60)
	resumed := atomic.Int64{}
	resumed.Store(40)

	if !j.tryFailover(0, protocol.ErrSourceChanged, &bytesDone, &resumed) {
		t.Fatal("源变化应触发换源")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if c.progress != c.start || c.initialResumed != 0 {
		t.Fatalf("源变化换源应整片回退: progress=%d initialResumed=%d", c.progress, c.initialResumed)
	}
	if bytesDone.Load() != 0 || resumed.Load() != 0 {
		t.Fatalf("累计量未扣回: bytesDone=%d resumed=%d", bytesDone.Load(), resumed.Load())
	}
}

func TestTryFailoverAfterThreeConsecutiveFails(t *testing.T) {
	sources := []Source{
		{Driver: stubSourceDriver{}, URL: "https://primary/x", SpliceSafe: true},
		{Driver: stubSourceDriver{}, URL: "https://mirror/x", SpliceSafe: true},
	}
	j := newSourcesTestJob(t, sources, nil, Options{})
	transient := errors.New("connection reset")
	if j.tryFailover(0, transient, nil, nil) {
		t.Fatal("第 1 次瞬断不应换源")
	}
	if j.tryFailover(0, transient, nil, nil) {
		t.Fatal("第 2 次瞬断不应换源")
	}
	if !j.tryFailover(0, transient, nil, nil) {
		t.Fatal("同源同片连续 3 次失败应换源")
	}
	if got := j.chunkSource(0); got != 1 {
		t.Fatalf("换源后 src = %d, want 1", got)
	}
}

func TestTryFailoverNoAlternativeKeepsSource(t *testing.T) {
	sources := []Source{
		{Driver: stubSourceDriver{}, URL: "https://primary/x", SpliceSafe: true},
		{Driver: stubSourceDriver{}, URL: "https://mirror/x", SpliceSafe: true},
	}
	sel := &scriptedSourceSelector{picks: []int{-1}}
	j := newSourcesTestJob(t, sources, sel, Options{})
	if j.tryFailover(0, protocol.ErrSourceChanged, nil, nil) {
		t.Fatal("无可用替代源时不应声称已换源")
	}
	if got := j.chunkSource(0); got != 0 {
		t.Fatalf("无替代源时 src 应保持 0, got %d", got)
	}
	if len(sel.lastExcl) != 2 || !sel.lastExcl[0] || sel.lastExcl[1] {
		t.Fatalf("传递给策略的排除表不对: %v", sel.lastExcl)
	}
}

func TestResetChunkAttemptProgressRollsBackOnlyCurrentAttempt(t *testing.T) {
	sources := []Source{
		{Driver: stubSourceDriver{}, URL: "https://primary/x", SpliceSafe: true},
	}
	j := newSourcesTestJob(t, sources, nil, Options{})
	j.mu.Lock()
	c := &j.chunks[0]
	c.start = 0
	c.progress = 100
	c.initialResumed = 40
	j.mu.Unlock()
	bytesDone := atomic.Int64{}
	bytesDone.Store(30)

	// 本次尝试从 70 写到 100，摘要失败后只回退到 70，保留已恢复/已验证的 40 字节。
	j.resetChunkAttemptProgress(0, 70, &bytesDone)
	j.mu.Lock()
	gotProgress, gotResumed := c.progress, c.initialResumed
	j.mu.Unlock()
	if gotProgress != 70 {
		t.Fatalf("progress = %d, want 70", gotProgress)
	}
	if gotResumed != 40 {
		t.Fatalf("initialResumed = %d, want 40", gotResumed)
	}
	if bytesDone.Load() != 0 {
		t.Fatalf("bytesDone = %d, want 0", bytesDone.Load())
	}
	// 起点不大于 attemptStart 时不变。
	bytesDone.Store(5)
	j.resetChunkAttemptProgress(0, 70, &bytesDone)
	j.mu.Lock()
	gotProgress = c.progress
	j.mu.Unlock()
	if gotProgress != 70 || bytesDone.Load() != 5 {
		t.Fatalf("no-op reset changed state: progress=%d bytesDone=%d", gotProgress, bytesDone.Load())
	}
}
