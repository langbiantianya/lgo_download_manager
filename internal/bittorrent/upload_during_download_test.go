// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package bittorrent

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
)

func rawClientTCPAddr(t *testing.T, cl *torrent.Client) string {
	t.Helper()
	for _, a := range cl.ListenAddrs() {
		if tcp, ok := a.(*net.TCPAddr); ok {
			return net.JoinHostPort("127.0.0.1", strconv.Itoa(tcp.Port))
		}
	}
	t.Fatal("client has no TCP listen address")
	return ""
}

// TestUploadWhileDownloadingWithDownloadLimit 回归用例：设置全局下载限速
// 后，限速器令牌耗尽时客户端仍必须接受新 peer 连接，并在下载未完成时向
// 其他 leecher 上传已经拿到的分片。此前把共享限速挂到客户端级
// DownloadRateLimiter 上，上游会因令牌耗尽拒绝所有新连接，导致下载中
// 无法上传。
func TestUploadWhileDownloadingWithDownloadLimit(t *testing.T) {
	requireLoopback(t)

	content := fakePayload(8 << 20)
	const pieceLength = 64 << 10
	mi, torrentBytes := makeSingleFileTorrent(t, "u.bin", content, pieceLength)

	seedDir, err := os.MkdirTemp("", "lgdm-bt-upload-seed-")
	if err != nil {
		t.Fatalf("seed dir: %v", err)
	}
	t.Cleanup(func() { removeAllWithRetry(t, seedDir) })
	if err := os.WriteFile(filepath.Join(seedDir, "u.bin"), content, 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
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
		t.Fatalf("seeder client: %v", err)
	}
	defer seeder.Close()
	st, err := seeder.AddTorrent(mi)
	if err != nil {
		t.Fatalf("seeder add: %v", err)
	}
	<-st.GotInfo()
	if err := st.VerifyData(); err != nil {
		t.Fatalf("seeder verify: %v", err)
	}
	seedDeadline := time.Now().Add(15 * time.Second)
	for !st.Complete().Bool() {
		if time.Now().After(seedDeadline) {
			t.Fatalf("seeder not complete after verify: pieces=%d completed=%d", st.NumPieces(), st.BytesCompleted())
		}
		time.Sleep(20 * time.Millisecond)
	}
	seedAddr := rawClientTCPAddr(t, seeder)

	// 256 KiB/s 的下载限速：1 MiB 突发窗口很快被消耗完，之后令牌在 0 附近
	// 波动（每次读分片欠约 16 KiB，最多几十毫秒即可补回），既触发旧实现
	// 「令牌耗尽即拒绝新连接」的条件，又不会让控制消息的读取被长时间拖住。
	m, err := New(Config{
		MaxPeersPerTorrent: 8,
		EnableDHT:          false,
		EnablePEX:          false,
		SeedRatio:          2,
		DownloadLimit:      256 << 10,
	})
	if err != nil {
		t.Fatalf("manager: %v", err)
	}
	defer m.Close()
	h, err := m.AddTorrentBytes(context.Background(), torrentBytes, t.TempDir())
	if err != nil {
		t.Fatalf("add torrent: %v", err)
	}
	defer h.Close()
	h.StartDownloading()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.WaitInfo(ctx); err != nil {
		t.Fatalf("WaitInfo: %v", err)
	}
	h.t.AddPeers([]torrent.PeerInfo{{
		Addr:    torrent.StringAddr(seedAddr),
		Source:  torrent.PeerSourceDirect,
		Trusted: true,
	}})

	// 先在本地准备好 leecher，等令牌耗尽后立刻发起连接，避免准备客户端
	// 期间令牌回正导致旧实现侥幸接受连接。
	lcfg := torrent.NewDefaultClientConfig()
	lcfg.DataDir = t.TempDir()
	lcfg.ListenPort = 0
	lcfg.NoDHT = true
	lcfg.DisablePEX = true
	lcfg.NoDefaultPortForwarding = true
	leecher, err := torrent.NewClient(lcfg)
	if err != nil {
		t.Fatalf("leecher client: %v", err)
	}
	defer leecher.Close()
	mi2, err := metainfo.Load(bytes.NewReader(torrentBytes))
	if err != nil {
		t.Fatalf("load metainfo: %v", err)
	}
	t2, err := leecher.AddTorrent(mi2)
	if err != nil {
		t.Fatalf("leecher add: %v", err)
	}
	<-t2.GotInfo()
	t2.DownloadAll()

	deadline := time.Now().Add(20 * time.Second)
	for {
		snap := h.Snapshot()
		if snap.Complete {
			t.Fatalf("downloaded completed before upload check: %+v", snap)
		}
		if snap.Downloaded >= 1<<20 && h.dl.Tokens() <= 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("download limiter never drained: downloaded=%d tokens=%f",
				snap.Downloaded, h.dl.Tokens())
		}
		time.Sleep(10 * time.Millisecond)
	}
	managerAddr := rawClientTCPAddr(t, m.cl)
	t2.AddPeers([]torrent.PeerInfo{{
		Addr:    torrent.StringAddr(managerAddr),
		Source:  torrent.PeerSourceDirect,
		Trusted: true,
	}})

	deadline = time.Now().Add(15 * time.Second)
	for {
		st2 := t2.Stats()
		rawDL := st2.BytesReadData.Int64()
		if rawDL > 0 && h.UploadedData() > 0 {
			snap := h.Snapshot()
			if snap.Complete {
				t.Fatalf("downloading torrent unexpectedly completed: %+v", snap)
			}
			if snap.Downloaded <= 0 || snap.Downloaded >= int64(len(content)) {
				t.Fatalf("downloaded = %d, want partial (< %d)", snap.Downloaded, len(content))
			}
			return
		}
		if h.Snapshot().Complete {
			t.Fatal("downloaded completed while waiting for upload")
		}
		if time.Now().After(deadline) {
			t.Fatalf("downloading torrent did not upload to new peer: downloaded=%d uploaded=%d peerRead=%d tokens=%f managerPeers=%d leecherPeers=%d",
				h.Snapshot().Downloaded, h.UploadedData(), rawDL, h.dl.Tokens(),
				len(h.t.PeerConns()), len(t2.PeerConns()))
		}
		time.Sleep(50 * time.Millisecond)
	}
}
