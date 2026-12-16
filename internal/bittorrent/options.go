// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package bittorrent

import (
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/anacrolix/torrent"

	"lgo_download_manager/internal/logging"
)

// seqTick 是顺序下载窗口的推进周期。窗口内以 PiecePriorityNow/Next
// 引导客户端优先拉取最靠前的缺失分片，窗口外不设优先级；每次 tick
// 把窗口向前推过分片大小，足够让边下边播保持流畅。
const seqTick = 250 * time.Millisecond

// seqWindowPieces 是顺序下载同时保持高优先级的分片数。太小会频繁等待
// 下一片、太大就退化成并发下载，4 片在常见 256KiB~4MiB 分片下都够用。
const seqWindowPieces = 4

// pieceRange 是分片下标区间 [begin, end)。
type pieceRange struct {
	begin int
	end   int
}

// Handle 的任务级下载选项（顺序下载 / 选择性下载）。选项保存在句柄上，
// 元数据到达前调用也会在元数据就绪后生效（磁力链接）。
//
// SetSequential 开启/关闭顺序下载（边下边播）。关闭后回到常规的
// DownloadAll 语义（受选择性文件列表约束）。
func (h *Handle) SetSequential(on bool) {
	if h == nil || h.t == nil {
		return
	}
	h.optsMu.Lock()
	changed := h.sequential != on
	h.sequential = on
	if changed {
		h.optsVer++
	}
	h.optsMu.Unlock()
	if changed {
		h.signalDownloadLoop()
	}
}

// SetFilePriority 设置选择性下载的文件列表（种子内相对路径，按 '/' 分隔）。
// 列表为空表示下载种子内全部文件；列表中的路径支持完整落盘路径（含种子名
// 目录）或去掉种子名目录后的相对路径。元数据尚未到达时先记录，等拿到
// 元数据后生效。
func (h *Handle) SetFilePriority(files []string) error {
	if h == nil || h.t == nil {
		return nil
	}
	normalized := normalizeBTFileList(files)
	h.optsMu.Lock()
	if !equalStrings(h.files, normalized) {
		h.files = normalized
		h.optsVer++
	}
	h.optsMu.Unlock()
	h.signalDownloadLoop()
	return nil
}

// SelectedFiles 返回当前生效的选择性下载文件列表（空表示全部）。
func (h *Handle) SelectedFiles() []string {
	if h == nil || h.t == nil {
		return nil
	}
	h.optsMu.Lock()
	defer h.optsMu.Unlock()
	return append([]string(nil), h.files...)
}

// Sequential 报告当前是否开启顺序下载。
func (h *Handle) Sequential() bool {
	if h == nil || h.t == nil {
		return false
	}
	h.optsMu.Lock()
	defer h.optsMu.Unlock()
	return h.sequential
}

func (h *Handle) signalDownloadLoop() {
	if h == nil || h.wake == nil {
		return
	}
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// downloadOptions 是一次选项快照：版本号用于判断是否需要重新应用计划。
type downloadOptions struct {
	sequential bool
	files      []string
	version    uint64
}

func (h *Handle) downloadOptions() downloadOptions {
	h.optsMu.Lock()
	defer h.optsMu.Unlock()
	return downloadOptions{
		sequential: h.sequential,
		files:      append([]string(nil), h.files...),
		version:    h.optsVer,
	}
}

// downloadLoop 等待元数据就绪后应用下载计划：选项变化时重置优先级，
// 顺序下载在每个 tick 推进高优先级窗口。所有选项都在循环内统一应用，
// 避免多个 goroutine 并发修改同一个 Torrent 的优先级。
func (h *Handle) downloadLoop() {
	select {
	case <-h.t.GotInfo():
	case <-h.done:
		return
	}
	if h.t.Info() == nil {
		return
	}
	ticker := time.NewTicker(seqTick)
	defer ticker.Stop()

	var (
		appliedVersion uint64
		hasApplied     bool
		seq            seqState
	)
	for {
		select {
		case <-h.done:
			return
		default:
		}
		opts := h.downloadOptions()
		if !hasApplied || opts.version != appliedVersion {
			all, sel, active, ranges, ok := selectTorrentFiles(h.t, opts.files)
			if !ok {
				logging.Printf("bittorrent: requested bt_files matched no torrent files; downloading all")
			}
			h.applyBasePlan(all, sel, active, opts.sequential)
			seq = seqState{ranges: ranges}
			seq.cursor = firstRangeBegin(ranges)
			appliedVersion = opts.version
			hasApplied = true
		}
		if opts.sequential {
			h.advanceSequential(&seq)
		}
		var tick <-chan time.Time
		if opts.sequential {
			tick = ticker.C
		}
		select {
		case <-h.done:
			return
		case <-h.wake:
		case <-tick:
		}
	}
}

// applyBasePlan 重置分片级优先级，并按选择性下载设置文件优先级。
//
// 非顺序模式：选中文件（未设置选择时是全部文件）设为 Normal，其余为
// None；顺序模式：所有文件设为 None，由 advanceSequential 用分片级
// 优先级按窗口推进（文件优先级一旦是 Normal 就无法被分片级 None 压住）。
func (h *Handle) applyBasePlan(all, selected []*torrent.File, active, sequential bool) {
	t := h.t
	numPieces := int(t.NumPieces())
	if numPieces > 0 {
		// 清理之前顺序下载窗口留下的分片级优先级。File.SetPriority 与
		// Piece.SetPriority 是两套独立优先级（取最大值），需要分开重置。
		t.CancelPieces(0, numPieces)
	}
	picked := make(map[*torrent.File]struct{}, len(selected))
	for _, f := range selected {
		picked[f] = struct{}{}
	}
	for _, f := range all {
		_, isSelected := picked[f]
		prio := torrent.PiecePriorityNone
		if !sequential && (!active || isSelected) {
			prio = torrent.PiecePriorityNormal
		}
		f.SetPriority(prio)
	}
}

// seqState 是顺序下载窗口的推进状态，仅由 downloadLoop 访问。
type seqState struct {
	ranges []pieceRange
	cursor int
}

// advanceSequential 把高优先级窗口推进到当前最靠前的缺失分片。窗口内
// 第一片用 Now、其余用 Next，窗口外的分片由基线计划保持 None，从而
// 实现按分片顺序下载。
func (h *Handle) advanceSequential(st *seqState) {
	t := h.t
	if t.Info() == nil || len(st.ranges) == 0 {
		return
	}
	numPieces := int(t.NumPieces())
	window := make([]int, 0, seqWindowPieces)
	cursor := st.cursor
	for _, r := range st.ranges {
		if r.end <= cursor {
			continue
		}
		start := r.begin
		if start < cursor {
			start = cursor
		}
		if start >= numPieces {
			break
		}
		if cursor < start {
			cursor = start
		}
		end := r.end
		if end > numPieces {
			end = numPieces
		}
		for i := start; i < end && len(window) < seqWindowPieces; i++ {
			if pieceComplete(t, i) {
				// 该分片已完成并通过校验。游标与窗口一起前进，不必回头
				// 再扫已完整的分片；不能只看 PieceBytesMissing==0，因为
				// 字节写满但尚未校验/校验失败的分片它也会返回 0。
				if i == cursor {
					cursor++
				}
				continue
			}
			window = append(window, i)
		}
		if len(window) >= seqWindowPieces {
			break
		}
	}
	st.cursor = cursor
	for idx, i := range window {
		prio := torrent.PiecePriorityNext
		if idx == 0 {
			prio = torrent.PiecePriorityNow
		}
		t.Piece(i).SetPriority(prio)
	}
}

func firstRangeBegin(ranges []pieceRange) int {
	if len(ranges) == 0 {
		return 0
	}
	return ranges[0].begin
}

// normalizeBTFileList 规范化选择性下载路径：统一 '/' 分隔、去掉前导
// "./" 与重复项，丢弃非法路径（绝对路径、包含 ".." 的路径）。
func normalizeBTFileList(files []string) []string {
	if len(files) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(files))
	out := make([]string, 0, len(files))
	for _, f := range files {
		f = strings.TrimSpace(strings.ReplaceAll(f, "\\", "/"))
		for strings.HasPrefix(f, "./") {
			f = strings.TrimPrefix(f, "./")
		}
		f = strings.TrimPrefix(f, "/")
		f = path.Clean(f)
		if f == "" || f == "." || f == ".." || strings.HasPrefix(f, "../") {
			continue
		}
		if _, ok := seen[f]; ok {
			continue
		}
		seen[f] = struct{}{}
		out = append(out, f)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// equalStrings 比较两个字符串切片内容是否相同（顺序敏感）。
func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// selectTorrentFiles 按请求的文件路径筛选种子文件。返回全部文件表、筛选后
// 的文件表、是否启用了选择性下载（active）、这些文件覆盖的分片区间，以及
// 请求的路径是否至少命中了一个文件（ok）。未设置请求时返回全部文件且不
// 激活选择性下载。请求路径可写完整落盘路径（含种子名目录）或去掉种子名
// 目录后的相对路径。
func selectTorrentFiles(t *torrent.Torrent, want []string) (all, selected []*torrent.File, active bool, ranges []pieceRange, ok bool) {
	files := t.Files()
	if len(want) == 0 || len(files) == 0 {
		return files, files, false, allPieceRanges(t), true
	}
	name := t.Name()
	matched := make(map[*torrent.File]struct{}, len(want))
	for _, f := range files {
		full := normalizeMatchPath(f.Path())
		rel := full
		prefix := strings.TrimSuffix(filepath.ToSlash(name), "/") + "/"
		if strings.HasPrefix(full, prefix) {
			rel = strings.TrimPrefix(full, prefix)
		}
		for _, req := range want {
			if req == full || req == rel {
				matched[f] = struct{}{}
				break
			}
		}
	}
	if len(matched) == 0 {
		return files, files, false, allPieceRanges(t), false
	}
	selected = make([]*torrent.File, 0, len(matched))
	for _, f := range files {
		if _, yes := matched[f]; yes {
			selected = append(selected, f)
		}
	}
	ranges = mergePieceRanges(selected, int(t.NumPieces()))
	return files, selected, true, ranges, true
}

func normalizeMatchPath(p string) string {
	p = strings.TrimSpace(filepath.ToSlash(p))
	for strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "./")
	}
	return strings.TrimPrefix(p, "/")
}

func allPieceRanges(t *torrent.Torrent) []pieceRange {
	n := int(t.NumPieces())
	if n <= 0 {
		return nil
	}
	return []pieceRange{{begin: 0, end: n}}
}

// mergePieceRanges 把一组文件覆盖的分片区间排序合并。anonacrolix 的
// Files() 按偏移升序，但这里仍做一次排序以保证边界重叠合并正确。
func mergePieceRanges(files []*torrent.File, numPieces int) []pieceRange {
	if len(files) == 0 || numPieces <= 0 {
		return nil
	}
	raw := make([]pieceRange, 0, len(files))
	for _, f := range files {
		b, e := f.BeginPieceIndex(), f.EndPieceIndex()
		if b < 0 {
			b = 0
		}
		if e > numPieces {
			e = numPieces
		}
		if b >= e {
			continue
		}
		raw = append(raw, pieceRange{begin: b, end: e})
	}
	if len(raw) == 0 {
		return nil
	}
	// 按 begin 插入排序（文件数通常不大）。
	for i := 1; i < len(raw); i++ {
		for j := i; j > 0 && raw[j].begin < raw[j-1].begin; j-- {
			raw[j], raw[j-1] = raw[j-1], raw[j]
		}
	}
	out := []pieceRange{raw[0]}
	for _, r := range raw[1:] {
		last := &out[len(out)-1]
		if r.begin <= last.end {
			if r.end > last.end {
				last.end = r.end
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

// selectedFilesForRead 返回 Snapshot/Detail 应展示的文件列表：启用选择性
// 下载时只包含选中的文件（进度只统计它们），否则返回全部。
func (h *Handle) selectedFilesForRead() (files []*torrent.File, active bool, ranges []pieceRange) {
	h.optsMu.Lock()
	want := append([]string(nil), h.files...)
	h.optsMu.Unlock()
	_, sel, active, rg, _ := selectTorrentFiles(h.t, want)
	return sel, active, rg
}

// pieceComplete 报告分片是否已完成并通过哈希校验。PieceBytesMissing
// 在「字节写满但尚未校验」时也可能为 0，不能用来判定完成。
func pieceComplete(t *torrent.Torrent, i int) bool {
	if t == nil || i < 0 || i >= int(t.NumPieces()) {
		return true
	}
	st := t.Piece(i).State()
	return st.Ok && st.Complete
}

// allPiecesComplete 报告给定分片区间内所有分片是否都已校验完成。
func allPiecesComplete(t *torrent.Torrent, ranges []pieceRange) bool {
	if len(ranges) == 0 {
		// 选中文件均为 0 字节（没有任何分片）：没有需要下载的内容。
		return true
	}
	for _, r := range ranges {
		for i := r.begin; i < r.end; i++ {
			if !pieceComplete(t, i) {
				return false
			}
		}
	}
	return true
}
