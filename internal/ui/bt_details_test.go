// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// 本文件已随 internal/ui 迁移到 mygo。删掉的用例与原因:
//   - TestShowChunkDetailsPicksBTPanel:它建真实窗口并枚举
//     fyne.CurrentApp().Driver().AllWindows();mygo.NewWindow 只能在 App
//     就绪后调用,单元测试里没有 App,协议分派改由 isBittorrentTask +
//     打开窗口时的分派逻辑本身保证。
//   - TestBTDetailsPanelRenders:依赖 Fyne 的 Canvas().Capture() 抓图。
//     改为用 ui.NewTester 渲染面板的信息区,断言关键文案确实画出来了。
//   - 断言 widget 内部结构(Label.Text / ProgressBar.Value)的写法,改为
//     读面板的信号(信号就是新实现里唯一的取值来源)。

package ui

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"

	"lgo_download_manager/locales"
)

// btStubService 只覆盖 BTTaskDetail：其余方法由 nopClient 给出无害默认值。
type btStubService struct {
	nopClient
	detail *api.BTDetail
	err    error

	setCalls []btSetCall
	setErr   error
}

type btSetCall struct {
	taskID string
	files  []string
}

func (s *btStubService) BTTaskDetail(string) (*api.BTDetail, error) {
	return s.detail, s.err
}

func (s *btStubService) SetBTFiles(taskID string, files []string) error {
	s.setCalls = append(s.setCalls, btSetCall{taskID: taskID, files: append([]string(nil), files...)})
	return s.setErr
}

// samplePieceBuckets 造一份分片热力图数据:前面四成已经下完,中间三成
// 下了一半(逐步推进),后面三成还没动。
func samplePieceBuckets() []uint8 {
	out := make([]uint8, 256)
	for i := range out {
		switch {
		case i < 102:
			out[i] = 255
		case i < 180:
			out[i] = uint8(255 - (i-102)*3)
		default:
			out[i] = 0
		}
	}
	return out
}

// sampleCompletePieceBuckets 造一份「完整分片热力图」数据:只有前四成
// 通过了哈希校验,其余区域尚无完整分片。
func sampleCompletePieceBuckets() []uint8 {
	out := make([]uint8, 256)
	for i := range out {
		if i < 102 {
			out[i] = 255
		}
	}
	return out
}

// TestBTDetailsPanelFeedsCompletePieceMosaic 校验完整分片热力图吃到的
// 就是 CompletePieceBuckets,而不是与字节进度混用同一份数据。
func TestBTDetailsPanelFeedsCompletePieceMosaic(t *testing.T) {
	p := newBTDetailsPanel(&api.Task{ID: "bt-1", Protocol: "BT"})
	d := sampleBTDetail()
	p.update(d)

	p.mu.Lock()
	got := append([]uint8(nil), p.completeBuckets...)
	p.mu.Unlock()
	if len(got) != len(d.CompletePieceBuckets) {
		t.Fatalf("complete mosaic buckets = %d, want %d", len(got), len(d.CompletePieceBuckets))
	}
	for i := range d.CompletePieceBuckets {
		if got[i] != d.CompletePieceBuckets[i] {
			t.Fatalf("complete bucket %d = %d, want %d", i, got[i], d.CompletePieceBuckets[i])
		}
	}
	// 两张热力图的数据必须不同:字节进度有中间渐变区,完整分片只有 0/255。
	if d.PieceBuckets[150] == d.CompletePieceBuckets[150] {
		t.Fatalf("采样数据意外相同,测不出两张图的区别: %d", d.PieceBuckets[150])
	}
}

// sampleBTDetail 造一份覆盖面板各字段的详情快照。
func sampleBTDetail() *api.BTDetail {
	return &api.BTDetail{
		Name:        "debian-13.7.0-amd64-netinst.iso",
		InfoHash:    "0123456789abcdef0123456789abcdef01234567",
		Total:       1000,
		Downloaded:  400,
		Uploaded:    200,
		SpeedBPS:    1024,
		UploadBPS:   512,
		Peers:       7,
		TotalPeers:  30,
		Seeders:     2,
		Leechers:    5,
		PieceLength: 256,
		Pieces:      10,
		PiecesDone:  4,
		Seeding:     true,
		Complete:    true,
		State:       api.BTStateSeeding,
		Trackers:    []string{"udp://tracker.example:6969/announce"},
		TrackerStatuses: []api.TrackerStatus{
			{URL: "udp://tracker.example:6969/announce", Status: "working", Successes: 2, Failures: 1},
		},
		PeerList: []api.PeerInfo{
			{Addr: "203.0.113.5:6881", Source: "tracker", Network: "tcp", DownBPS: 1024, UpBPS: 512, Downloaded: 4096, Uploaded: 1024, Pieces: 8},
		},
		PieceBuckets: samplePieceBuckets(),
		// 完整分片刻意少于字节进度:前四成已校验,其余虽下满但未校验。
		CompletePieceBuckets: sampleCompletePieceBuckets(),
		Files: []api.FileProgress{
			{Path: "debian-13.7.0-amd64-netinst.iso", Length: 1000, Completed: 400, Selected: true},
			{Path: "README", Length: 100, Completed: 100, Selected: true},
		},
	}
}

// TestBTDetailsPanelShowsTorrentFacts 校验 BT 详情面板把种子的实时信息
// 填进对应的信号:infohash、分片、上下行速度、peer 构成、做种状态、
// tracker 与文件清单。
func TestBTDetailsPanelShowsTorrentFacts(t *testing.T) {
	setTestLocale(t, "zh-Hans")

	tk := &api.Task{
		ID:       "bt-1",
		URL:      "https://example.com/a.torrent",
		SavePath: filepath.Join("C:", "dl", "a"),
		Protocol: "BT",
	}
	p := newBTDetailsPanel(tk)
	d := sampleBTDetail()
	p.update(d)

	if got := p.lblName.Peek(); got != d.Name {
		t.Errorf("name = %q, want %q", got, d.Name)
	}
	if got := p.lblInfoHash.Peek(); got != d.InfoHash {
		t.Errorf("infohash = %q, want %q", got, d.InfoHash)
	}
	if got := p.lblTotal.Peek(); got != "1000 B" {
		t.Errorf("total = %q, want 1000 B", got)
	}
	if got := p.lblDownloaded.Peek(); got != "400 B" {
		t.Errorf("downloaded = %q, want 400 B", got)
	}
	if got := p.lblUploaded.Peek(); got != "200 B" {
		t.Errorf("uploaded = %q, want 200 B", got)
	}
	// 分享率 = 已上传 / 已下载 = 200/400。
	if got := p.lblRatio.Peek(); got != "0.50" {
		t.Errorf("ratio = %q, want 0.50", got)
	}
	if p.lblPeers.Peek() != "7" || p.lblTotalPeers.Peek() != "30" {
		t.Errorf("peers = %q/%q, want 7/30", p.lblPeers.Peek(), p.lblTotalPeers.Peek())
	}
	if p.lblSeeders.Peek() != "2" || p.lblLeechers.Peek() != "5" {
		t.Errorf("seeders/leechers = %q/%q, want 2/5", p.lblSeeders.Peek(), p.lblLeechers.Peek())
	}
	if got := p.lblPieceLen.Peek(); got != "256 B" {
		t.Errorf("piece length = %q, want 256 B", got)
	}
	if got := p.lblPieces.Peek(); got != "10" {
		t.Errorf("pieces = %q, want 10", got)
	}
	if got := p.lblPiecesDone.Peek(); got != "4 / 10" {
		t.Errorf("pieces done = %q, want 4 / 10", got)
	}
	if got, want := p.lblState.Peek(), locales.DetailsBtStateSeeding(); got != want {
		t.Errorf("state = %q, want the seeding label", got)
	}
	if len(p.trackerRows) != 1 || p.trackerRows[0].url.Peek() != d.Trackers[0] {
		t.Fatalf("tracker rows = %+v, want one row for %q", p.trackerRows, d.Trackers[0])
	}
	if got, want := p.trackerRows[0].status.Peek(), locales.DetailsBtTrackerWorking("2", "1"); got != want {
		t.Errorf("tracker status = %q, want %q", got, want)
	}
	if len(p.peerRows) != 1 || p.peerRows[0].addr.Peek() != "203.0.113.5:6881" {
		t.Fatalf("peer rows = %+v, want one row for 203.0.113.5:6881", p.peerRows)
	}
	// 文件清单:两个文件各一行,进度按已完成比例。
	if len(p.fileRows) != 2 {
		t.Fatalf("file rows = %d, want 2", len(p.fileRows))
	}
	if p.fileRows[0].path != d.Files[0].Path {
		t.Errorf("file name = %q, want %q", p.fileRows[0].path, d.Files[0].Path)
	}
	if got := p.fileRows[0].frac.Peek(); got != 0.4 {
		t.Errorf("file 0 progress = %v, want 0.4", got)
	}
	if got := p.fileRows[1].frac.Peek(); got != 1 {
		t.Errorf("file 1 progress = %v, want 1", got)
	}
}

// TestBTDetailsPanelShowsSelectedFlags 校验文件清单展示后端的选中标记。
func TestBTDetailsPanelShowsSelectedFlags(t *testing.T) {
	setTestLocale(t, "zh-Hans")

	p := newBTDetailsPanel(&api.Task{ID: "bt-1", Protocol: "BT", Status: api.StatusDownloading})
	p.update(&api.BTDetail{Files: []api.FileProgress{
		{Path: "a.bin", Length: 10, Completed: 5, Selected: true},
		{Path: "b.bin", Length: 10, Completed: 0, Selected: false},
	}})
	if len(p.fileRows) != 2 {
		t.Fatalf("file rows = %d, want 2", len(p.fileRows))
	}
	if !p.fileRows[0].selected.Peek() || p.fileRows[1].selected.Peek() {
		t.Errorf("selected = %v/%v, want true/false", p.fileRows[0].selected.Peek(), p.fileRows[1].selected.Peek())
	}
	if !p.canSelectFiles.Peek() {
		t.Error("下载中任务应当允许切换文件选择")
	}
	p.updateTask(&api.Task{ID: "bt-1", Protocol: "BT", Status: api.StatusPaused})
	if p.canSelectFiles.Peek() {
		t.Error("暂停任务不应允许切换文件选择")
	}
}

// TestBTDetailsPanelToggleFileSelection 校验运行时切换选择性下载:
// 取消勾选会提交剩余文件列表;全部选中时提交空列表表示下载全部;
// 取消最后一个已被选中文件时回滚勾选并报错,不发请求。
func TestBTDetailsPanelToggleFileSelection(t *testing.T) {
	setTestLocale(t, "zh-Hans")

	tk := &api.Task{ID: "bt-1", Protocol: "BT", Status: api.StatusDownloading}
	svc := &btStubService{}
	p := newBTDetailsPanel(tk)
	p.svc = svc
	p.update(&api.BTDetail{Files: []api.FileProgress{
		{Path: "a.bin", Length: 10, Completed: 5, Selected: true},
		{Path: "b.bin", Length: 10, Completed: 0, Selected: true},
	}})

	// 模拟 checkbox 取消勾选 b.bin。
	p.fileRows[1].selected.Set(false)
	p.toggleBTFile("b.bin")
	if len(svc.setCalls) != 1 || svc.setCalls[0].taskID != "bt-1" {
		t.Fatalf("set_bt_files calls = %+v", svc.setCalls)
	}
	if got := svc.setCalls[0].files; len(got) != 1 || got[0] != "a.bin" {
		t.Fatalf("提交的文件列表 = %v, want [a.bin]", got)
	}
	if got := p.task.BTFiles; len(got) != 1 || got[0] != "a.bin" {
		t.Fatalf("本地 BTFiles = %v, want [a.bin]", got)
	}

	// 重新勾选 b.bin:全部选中 → 空列表表示下载全部。
	p.fileRows[1].selected.Set(true)
	p.toggleBTFile("b.bin")
	if len(svc.setCalls) != 2 || len(svc.setCalls[1].files) != 0 {
		t.Fatalf("全选提交 = %+v, want 空列表", svc.setCalls)
	}
	if len(p.task.BTFiles) != 0 {
		t.Fatalf("本地 BTFiles 应为空: %v", p.task.BTFiles)
	}

	// 取消最后一个选中文件:回滚勾选，不提交。
	p.fileRows[0].selected.Set(false)
	p.fileRows[1].selected.Set(false)
	p.toggleBTFile("a.bin")
	if len(svc.setCalls) != 2 {
		t.Fatalf("取消最后一个文件不应提交: %+v", svc.setCalls)
	}
	if !p.fileRows[0].selected.Peek() {
		t.Error("拒绝取消后应回滚勾选状态")
	}

	// 服务端失败时回滚勾选。
	p.fileRows[1].selected.Set(true)
	svc.setErr = errors.New("boom")
	p.fileRows[1].selected.Set(false)
	p.toggleBTFile("b.bin")
	if !p.fileRows[1].selected.Peek() {
		t.Error("提交失败后应回滚勾选状态")
	}
}

// TestBTDetailsPanelTracksFileCount 校验文件清单随元数据变化重建:磁力
// 链接刚起步时 0 个文件,拿到元数据后变成 N 个——行数不变时复用行对象,
// 行数变了才重建。
func TestBTDetailsPanelTracksFileCount(t *testing.T) {
	setTestLocale(t, "zh-Hans")

	p := newBTDetailsPanel(&api.Task{ID: "bt-1", Protocol: "BT"})
	p.update(&api.BTDetail{})
	if len(p.fileRows) != 0 {
		t.Fatalf("file rows before metadata = %d, want 0", len(p.fileRows))
	}
	p.update(sampleBTDetail())
	if len(p.fileRows) != 2 {
		t.Fatalf("file rows after metadata = %d, want 2", len(p.fileRows))
	}
	first := p.fileRows[0]
	p.update(sampleBTDetail())
	if len(p.fileRows) != 2 || p.fileRows[0] != first {
		t.Error("rows should be reused while the file count stays the same")
	}
}

// TestBTDetailsPanelInactive 校验任务不在运行时状态切到「会话已结束」,
// 并把原因写进提示行。
func TestBTDetailsPanelInactive(t *testing.T) {
	setTestLocale(t, "zh-Hans")

	p := newBTDetailsPanel(&api.Task{ID: "bt-1", Protocol: "BT"})
	p.fetch(&btStubService{err: errors.New("not active")}, "bt-1")
	if got, want := p.lblState.Peek(), locales.DetailsBtStateInactive(); got != want {
		t.Errorf("state = %q, want the inactive label", got)
	}
	if p.lblNote.Peek() == "" {
		t.Error("the failure reason should be shown to the user")
	}
}

// TestBTFormatHelpers 校验面板里的格式化辅助:0 字节要显示成 "0 B",
// 分享率在还没下载任何东西时是 "-"。
func TestBTFormatHelpers(t *testing.T) {
	if got := formatBytes(0); got != "0 B" {
		t.Errorf("formatBytes(0) = %q, want 0 B", got)
	}
	if got := formatBytes(1024); got != "1.0 KB" {
		t.Errorf("formatBytes(1024) = %q, want 1.0 KB", got)
	}
	cases := []struct {
		uploaded, downloaded int64
		want                 string
	}{
		{100, 0, "-"},
		{0, 0, "-"},
		{200, 400, "0.50"},
		{400, 400, "1.00"},
		{100, 400, "0.25"},
	}
	for _, c := range cases {
		if got := btFormatRatio(c.uploaded, c.downloaded); got != c.want {
			t.Errorf("btFormatRatio(%d, %d) = %q, want %q", c.uploaded, c.downloaded, got, c.want)
		}
	}
}

// TestBTStateText 表驱动:做种 > 已完成 > 下载中。
func TestBTStateText(t *testing.T) {
	setTestLocale(t, "zh-Hans")
	cases := []struct {
		name string
		d    *api.BTDetail
		want string
	}{
		{"seeding", &api.BTDetail{Seeding: true, Complete: true}, locales.DetailsBtStateSeeding()},
		{"complete", &api.BTDetail{Complete: true}, locales.DetailsBtStateComplete()},
		{"downloading", &api.BTDetail{}, locales.DetailsBtStateDownloading()},
		{"downloading despite seeding bit", &api.BTDetail{Seeding: true}, locales.DetailsBtStateDownloading()},
		{"metadata", &api.BTDetail{State: api.BTStateMetadata}, locales.DetailsBtStateMetadata()},
		{"searching", &api.BTDetail{State: api.BTStateSearching}, locales.DetailsBtStateSearching()},
		{"stalled", &api.BTDetail{State: api.BTStateStalled}, locales.DetailsBtStateStalled()},
		{"state downloading", &api.BTDetail{State: api.BTStateDownloading}, locales.DetailsBtStateDownloading()},
		{"state completed", &api.BTDetail{State: api.BTStateCompleted}, locales.DetailsBtStateComplete()},
		{"state seeding", &api.BTDetail{State: api.BTStateSeeding}, locales.DetailsBtStateSeeding()},
	}
	for _, c := range cases {
		if got, want := btStateText(c.d), c.want; got != want {
			t.Errorf("%s: btStateText = %q, want %q", c.name, got, want)
		}
	}
}

// TestBTDetailsPanelFeedsPieceMosaic 校验分片进度真的被面板收下:热力图
// 只能在视图里创建,所以视图建好之前面板要先把桶存着(这里断言存下来的
// 桶与快照一致),建好后由 piecesView 补喂。
func TestBTDetailsPanelFeedsPieceMosaic(t *testing.T) {
	p := newBTDetailsPanel(&api.Task{ID: "bt-1", Protocol: "BT"})
	d := sampleBTDetail()
	p.update(d)

	p.mu.Lock()
	got := append([]uint8(nil), p.buckets...)
	p.mu.Unlock()
	if len(got) != len(d.PieceBuckets) {
		t.Fatalf("mosaic buckets = %d, want %d", len(got), len(d.PieceBuckets))
	}
	for i := range d.PieceBuckets {
		if got[i] != d.PieceBuckets[i] {
			t.Fatalf("bucket %d = %d, want %d", i, got[i], d.PieceBuckets[i])
		}
	}
}

// TestBTDetailsPanelViewBuilds 用无头测试器渲染信息区,断言关键文案确实
// 出现在画面上——信号对了但视图摆错(元素根本没建)时只有渲染能发现。
func TestBTDetailsPanelViewBuilds(t *testing.T) {
	setTestLocale(t, "zh-Hans")

	tk := &api.Task{
		ID:       "bt-1",
		URL:      "https://example.com/a.torrent",
		SavePath: filepath.Join("C:", "dl", "a"),
		Protocol: "BT",
	}
	p := newBTDetailsPanel(tk)
	d := sampleBTDetail()
	p.update(d)

	tt := ui.NewTester(func() { p.infoView() }, 780, 720)
	tt.Frame()

	if !tt.HasText(d.Name) {
		t.Errorf("name %q is not rendered", d.Name)
	}
	if !tt.HasText("1000 B") {
		t.Error("total size is not rendered")
	}
	if !tt.HasText(d.Files[0].Path) {
		t.Errorf("file %q is not rendered", d.Files[0].Path)
	}
	if !tt.HasText("203.0.113.5:6881") {
		t.Error("connected peer is not rendered")
	}
	if !tt.HasText(d.Trackers[0]) {
		t.Errorf("tracker %q is not rendered", d.Trackers[0])
	}
	if !tt.HasText(locales.DetailsBtTrackerWorking("2", "1")) {
		t.Error("tracker status is not rendered")
	}
}

// TestBTDetailsPanelPageScrolls 校验 BT 详情整页可滚动:字段、tracker、
// 文件清单与两张分片热力图都在同一个滚动容器里,内容超出窗口高度时
// 滚轮能把下方分区滚进视口,而不是被窗口裁掉。
func TestBTDetailsPanelPageScrolls(t *testing.T) {
	setTestLocale(t, "zh-Hans")

	p := newBTDetailsPanel(&api.Task{ID: "bt-1", Protocol: "BT", SavePath: filepath.Join("C:", "dl", "a")})
	d := sampleBTDetail()
	p.update(d)

	tt := ui.NewTester(p.contentView, 780, 720)
	t.Cleanup(tt.Close)
	tt.Frame()

	title, ok := tt.Find(d.Name)
	if !ok {
		t.Fatalf("name %q is not rendered", d.Name)
	}
	complete, ok := tt.Find(locales.DetailsBtSectionPiecesComplete())
	if !ok {
		t.Fatalf("complete pieces section is not rendered")
	}
	if complete.Y < 720 {
		t.Fatalf("complete pieces section starts at y=%v, want off-screen to exercise scrolling", complete.Y)
	}

	tt.Scroll(ui.Point{X: 390, Y: 360}, 0, 2000)
	tt.Frame()

	title, _ = tt.Find(d.Name)
	complete, ok = tt.Find(locales.DetailsBtSectionPiecesComplete())
	if !ok {
		t.Fatalf("complete pieces section disappeared after scrolling")
	}
	if title.Y >= 0 {
		t.Errorf("page did not scroll: title moved to y=%v, want off the top", title.Y)
	}
	if complete.Y >= 720 || complete.Y+complete.H <= 0 {
		t.Errorf("complete pieces section at y=%v h=%v, want scrolled into the viewport", complete.Y, complete.H)
	}
}

// TestBTTrackerStatusText 表驱动:working/error/idle 三种 tracker 状态。
func TestBTTrackerStatusText(t *testing.T) {
	setTestLocale(t, "zh-Hans")
	cases := []struct {
		name string
		ts   api.TrackerStatus
		want string
	}{
		{"working", api.TrackerStatus{Status: "working", Successes: 3, Failures: 1}, locales.DetailsBtTrackerWorking("3", "1")},
		{"error", api.TrackerStatus{Status: "error", Message: "timeout", Successes: 1, Failures: 2}, locales.DetailsBtTrackerError("timeout", "1", "2")},
		{"error empty message", api.TrackerStatus{Status: "error"}, locales.DetailsBtTrackerError("-", "0", "0")},
		{"idle", api.TrackerStatus{Status: "idle"}, locales.DetailsBtTrackerIdle()},
		{"unknown", api.TrackerStatus{Status: "weird"}, locales.DetailsBtTrackerIdle()},
	}
	for _, c := range cases {
		if got, want := btTrackerStatusText(c.ts), c.want; got != want {
			t.Errorf("%s: btTrackerStatusText = %q, want %q", c.name, got, want)
		}
	}
}
