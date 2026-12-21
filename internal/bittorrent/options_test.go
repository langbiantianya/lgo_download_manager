// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package bittorrent

import (
	"bytes"
	"context"
	"crypto/sha1"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

func TestNormalizeBTFileList(t *testing.T) {
	got := normalizeBTFileList([]string{
		" docs/a.bin ",
		"./docs/a.bin",
		"docs\\b.bin",
		"docs/a.bin",
		"",
		"/",
		"../escape",
		"/abs/path",
		"docs/../../escape",
	})
	want := []string{"docs/a.bin", "docs/b.bin", "abs/path"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("normalizeBTFileList = %v, want %v", got, want)
	}
	if got := normalizeBTFileList(nil); got != nil {
		t.Errorf("nil input = %v, want nil", got)
	}
	// 只包含越界路径时全部丢弃，返回 nil。
	if got := normalizeBTFileList([]string{"../x", "a/../../y"}); got != nil {
		t.Errorf("all invalid = %v, want nil", got)
	}
}

func TestEqualStrings(t *testing.T) {
	if !equalStrings(nil, nil) || !equalStrings([]string{"a", "b"}, []string{"a", "b"}) {
		t.Error("equal slices reported unequal")
	}
	if equalStrings([]string{"a"}, []string{"a", "b"}) || equalStrings([]string{"a", "b"}, []string{"b", "a"}) {
		t.Error("unequal slices reported equal")
	}
}

func TestMergePieceRanges(t *testing.T) {
	// 无法构造独立的 *torrent.File，这里只验证空输入与越界保护。
	if got := mergePieceRanges(nil, 4); got != nil {
		t.Errorf("nil files = %v, want nil", got)
	}
	if got := mergePieceRanges([]*torrent.File{{}}, 0); got != nil {
		t.Errorf("zero numPieces = %v, want nil", got)
	}
}

// testMultiFileTorrent 构造一个多文件种子：pack/docs/a.bin 与 pack/docs/b.bin。
func testMultiFileTorrent(t *testing.T, a, b []byte, pieceLength int64) (*metainfo.MetaInfo, []byte) {
	t.Helper()
	info := metainfo.Info{
		Name:        "pack",
		PieceLength: pieceLength,
		Files: []metainfo.FileInfo{
			{Length: int64(len(a)), Path: []string{"docs", "a.bin"}},
			{Length: int64(len(b)), Path: []string{"docs", "b.bin"}},
		},
	}
	all := append(append([]byte(nil), a...), b...)
	for off := int64(0); off < int64(len(all)); off += pieceLength {
		end := off + pieceLength
		if end > int64(len(all)) {
			end = int64(len(all))
		}
		sum := sha1.Sum(all[off:end])
		info.Pieces = append(info.Pieces, sum[:]...)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatalf("marshal info: %v", err)
	}
	mi := &metainfo.MetaInfo{InfoBytes: infoBytes}
	data, err := bencode.Marshal(mi)
	if err != nil {
		t.Fatalf("marshal metainfo: %v", err)
	}
	return mi, data
}

// TestHandleAddTrackers 验证任务级 tracker 能在句柄创建后追加并体现在
// 运行时元数据中，空字符串会被忽略。
func TestHandleAddTrackers(t *testing.T) {
	requireLoopback(t)
	_, data := makeSingleFileTorrent(t, "add-trackers.bin", fakePayload(16<<10), 4<<10)
	m, err := New(Config{MaxPeersPerTorrent: 4, EnableDHT: false, EnablePEX: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer m.Close()
	h, err := m.AddTorrentBytes(context.Background(), data, t.TempDir())
	if err != nil {
		t.Fatalf("AddTorrentBytes: %v", err)
	}
	defer h.Close()

	h.AddTrackers([]string{" udp://extra.example:6969/announce ", "", "http://backup.example/announce"})
	got := map[string]bool{}
	for _, tier := range h.Trackers() {
		for _, tr := range tier {
			got[tr] = true
		}
	}
	for _, want := range []string{"udp://extra.example:6969/announce", "http://backup.example/announce"} {
		if !got[want] {
			t.Errorf("Trackers() 缺少 %q: %v", want, got)
		}
	}
	if got[""] {
		t.Error("空 tracker 不应被添加")
	}
}

// TestHandleOptionsBeforeMetadata 验证磁力链接在元数据未到时设置顺序/选择
// 下载选项不会 panic，选项被记录且文件列表被规范化。
func TestHandleOptionsBeforeMetadata(t *testing.T) {
	requireLoopback(t)
	m, err := New(Config{MaxPeersPerTorrent: 4, EnableDHT: false, EnablePEX: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer m.Close()

	const magnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=No%20Peers"
	h, err := m.AddMagnet(context.Background(), magnet, t.TempDir())
	if err != nil {
		t.Fatalf("AddMagnet: %v", err)
	}
	defer h.Close()

	h.SetSequential(true)
	if !h.Sequential() {
		t.Error("Sequential() = false after SetSequential(true)")
	}
	h.SetSequential(false)
	if h.Sequential() {
		t.Error("Sequential() = true after SetSequential(false)")
	}
	if err := h.SetFilePriority([]string{"./docs/a.bin", "docs/a.bin", " ../bad "}); err != nil {
		t.Fatalf("SetFilePriority: %v", err)
	}
	if got := h.SelectedFiles(); !reflect.DeepEqual(got, []string{"docs/a.bin"}) {
		t.Errorf("SelectedFiles = %v, want [docs/a.bin]", got)
	}
	// 空列表恢复全部。
	if err := h.SetFilePriority(nil); err != nil {
		t.Fatalf("SetFilePriority(nil): %v", err)
	}
	if got := h.SelectedFiles(); got != nil {
		t.Errorf("SelectedFiles after clear = %v, want nil", got)
	}
	// 元数据未到时 Snapshot 仍只报告空文件表而不崩。
	if snap := h.Snapshot(); len(snap.Files) != 0 {
		t.Errorf("snapshot before metadata files = %+v", snap.Files)
	}
}

// TestSelectiveDownloadSnapshot 验证选择性下载生效后 Snapshot/Detail 只
// 统计选中文件，Complete 只看选中文件覆盖的分片。
func TestSelectiveDownloadSnapshot(t *testing.T) {
	requireLoopback(t)
	a := fakePayload(96 << 10)
	b := fakePayload(160 << 10)
	_, data := testMultiFileTorrent(t, a, b, 32<<10)

	m, err := New(Config{MaxPeersPerTorrent: 4, EnableDHT: false, EnablePEX: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer m.Close()
	h, err := m.AddTorrentBytes(context.Background(), data, t.TempDir())
	if err != nil {
		t.Fatalf("AddTorrentBytes: %v", err)
	}
	defer h.Close()
	h.StartDownloading()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.WaitInfo(ctx); err != nil {
		t.Fatalf("WaitInfo: %v", err)
	}
	// 初始未选择：统计全部文件。
	snap := h.Snapshot()
	if snap.Total != int64(len(a)+len(b)) || len(snap.Files) != 2 {
		t.Fatalf("all files snapshot total=%d files=%d, want %d/2", snap.Total, len(snap.Files), len(a)+len(b))
	}

	if err := h.SetFilePriority([]string{"docs/a.bin"}); err != nil {
		t.Fatalf("SetFilePriority: %v", err)
	}
	// downloadLoop 异步应用计划，轮询直到 Snapshot 收敛到选中文件。
	deadline := time.Now().Add(10 * time.Second)
	for {
		snap = h.Snapshot()
		if snap.Total == int64(len(a)) && len(snap.Files) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("selective snapshot did not converge: total=%d files=%+v", snap.Total, snap.Files)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if snap.Files[0].Length != int64(len(a)) {
		t.Errorf("selected file length = %d, want %d", snap.Files[0].Length, len(a))
	}
	if snap.Complete {
		t.Error("selected file reported complete before any data arrived")
	}
	detail := h.Detail()
	if detail.Total != int64(len(a)) || len(detail.Files) != 2 {
		t.Fatalf("detail total=%d files=%d, want %d/2 (完整文件列表 + 选中标记)", detail.Total, len(detail.Files), len(a))
	}
	if !detail.Files[0].Selected || detail.Files[1].Selected {
		t.Errorf("detail 选中标记 = %v/%v, want true/false", detail.Files[0].Selected, detail.Files[1].Selected)
	}

	// 用带种子名目录的完整路径也能命中同一文件。
	if err := h.SetFilePriority([]string{"pack/docs/b.bin"}); err != nil {
		t.Fatalf("SetFilePriority(full): %v", err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for {
		snap = h.Snapshot()
		if snap.Total == int64(len(b)) && len(snap.Files) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("full-path selection did not converge: total=%d files=%+v", snap.Total, snap.Files)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 未知路径回退为下载全部文件。
	if err := h.SetFilePriority([]string{"no/such/file.bin"}); err != nil {
		t.Fatalf("SetFilePriority(unknown): %v", err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for {
		snap = h.Snapshot()
		if snap.Total == int64(len(a)+len(b)) && len(snap.Files) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("unknown selection did not fall back to all: total=%d files=%+v", snap.Total, snap.Files)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestSequentialDownloadCompletes 用本地做种端验证顺序下载选项不会破坏
// 正常传输：开启顺序下载后仍能拿到完整内容。
func TestSequentialDownloadCompletes(t *testing.T) {
	requireLoopback(t)
	content := fakePayload(512<<10 + 77)
	mi, torrentBytes := makeSingleFileTorrent(t, "seq.bin", content, 64<<10)

	seedDir, err := os.MkdirTemp("", "lgdm-bt-seq-seed-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeAllWithRetry(t, seedDir) })
	if err := os.WriteFile(filepath.Join(seedDir, "seq.bin"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	scfg := torrent.NewDefaultClientConfig()
	scfg.DataDir = seedDir
	scfg.ListenPort = 0
	scfg.NoDHT = true
	scfg.DisablePEX = true
	scfg.Seed = true
	scfg.NoDefaultPortForwarding = true
	seeder, err := torrent.NewClient(scfg)
	if err != nil {
		t.Fatal(err)
	}
	defer seeder.Close()
	st, err := seeder.AddTorrent(mi)
	if err != nil {
		t.Fatal(err)
	}
	<-st.GotInfo()
	if err := st.VerifyData(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for !st.Complete().Bool() {
		if time.Now().After(deadline) {
			t.Fatal("seeder not complete after verify")
		}
		time.Sleep(20 * time.Millisecond)
	}
	peerAddr := ""
	for _, a := range seeder.ListenAddrs() {
		if tcp, ok := a.(*net.TCPAddr); ok {
			peerAddr = net.JoinHostPort("127.0.0.1", strconv.Itoa(tcp.Port))
			break
		}
	}
	if peerAddr == "" {
		t.Fatal("seeder has no TCP listen address")
	}

	dlDir := t.TempDir()
	m, err := New(Config{
		MaxPeersPerTorrent: 8,
		EnableDHT:          false,
		EnablePEX:          false,
		SeedRatio:          0,
	})
	if err != nil {
		t.Fatalf("manager: %v", err)
	}
	defer m.Close()
	h, err := m.AddTorrentBytes(context.Background(), torrentBytes, dlDir)
	if err != nil {
		t.Fatalf("AddTorrentBytes: %v", err)
	}
	defer h.Close()
	h.SetSequential(true)
	h.StartDownloading()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := h.WaitInfo(ctx); err != nil {
		t.Fatalf("WaitInfo: %v", err)
	}
	h.t.AddPeers([]torrent.PeerInfo{{
		Addr:    torrent.StringAddr(peerAddr),
		Source:  torrent.PeerSourceDirect,
		Trusted: true,
	}})

	deadline = time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		snap := h.Snapshot()
		if snap.Total > 0 && snap.Complete {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	snap := h.Snapshot()
	if !snap.Complete {
		t.Fatalf("sequential download did not complete: %+v", snap)
	}
	got, err := os.ReadFile(filepath.Join(dlDir, "seq.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("downloaded content differs from source")
	}
}
