// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/locales"
)

func TestDecodeTaskAuthPreservesFields(t *testing.T) {
	blob := `{"Username":"u","Password":"p","UserAgent":"UA/1","Cookies":"sid=1",` +
		`"Referer":"https://ref.example","Headers":"X-A: b","FTPPassive":true,` +
		`"InsecureSkipVerify":true,"ProxyMode":2,"ProxyURL":"http://proxy:8080","ProxyBypass":"localhost",` +
		`"ProxyAutoConfigURL":"wpad"}`
	got := decodeTaskAuth(blob)
	want := api.AuthOptions{
		Username: "u", Password: "p", UserAgent: "UA/1", Cookies: "sid=1",
		Referer: "https://ref.example", Headers: "X-A: b", FTPPassive: true,
		InsecureSkipVerify: true,
		ProxyMode:          api.ProxyModeManual, ProxyURL: "http://proxy:8080",
		ProxyBypass: "localhost", ProxyAutoConfigURL: "wpad",
	}
	if got != want {
		t.Fatalf("decodeTaskAuth = %+v, want %+v", got, want)
	}
	if got := decodeTaskAuth(`{"ProxyMode":1}`).ProxyMode; got != api.ProxyModeDisabled {
		t.Fatalf("ProxyMode 1 = %q, want disabled", got)
	}
	if got := decodeTaskAuth(`{"ProxyMode":0}`).ProxyMode; got != api.ProxyModeSystem {
		t.Fatalf("ProxyMode 0 = %q, want system", got)
	}
	if got := decodeTaskAuth(`{"ProxyMode":"disabled"}`).ProxyMode; got != api.ProxyModeDisabled {
		t.Fatalf("字符串 ProxyMode = %q, want disabled", got)
	}
	if got := decodeTaskAuth("not json"); got != (api.AuthOptions{}) {
		t.Fatalf("非法 JSON 应返回零值: %+v", got)
	}
}

func TestBuildEditTaskParams(t *testing.T) {
	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Protocol: "https", ChunkCount: 2, Priority: 0,
		AuthData: `{"Username":"u","Password":"p","UserAgent":"old","Cookies":"old=1","Referer":"https://ref","FTPPassive":true,"ProxyMode":2,"ProxyURL":"http://proxy","ProxyBypass":"lan","ProxyAutoConfigURL":"wpad"}`,
	}
	params, err := buildEditTaskParams(task, " /tmp/b.bin ", " 8 ", locales.AddTaskPriorityUrgent(),
		"https://mirror.example.com/b.bin\nhttps://mirror2.example.com/b.bin", "udp://ignored.example:6969/announce",
		"UA/2", "sid=2", " u2 ", "p2", " https://ref2 ", "X-B: c", "", "", " Work ", "100", "50", true)
	if err != nil {
		t.Fatalf("buildEditTaskParams: %v", err)
	}
	if params.ID != "t1" || params.SavePath != "/tmp/b.bin" || params.ChunkCount != 8 || params.Priority != 2 || params.Group != "Work" {
		t.Fatalf("params = %+v", params)
	}
	if params.DownloadLimitKiB != 100 || params.UploadLimitKiB != 50 {
		t.Fatalf("params limits = %d/%d, want 100/50", params.DownloadLimitKiB, params.UploadLimitKiB)
	}
	if _, err := buildEditTaskParams(task, "/tmp/x", "4", locales.AddTaskPriorityNormal(), "", "", "", "", "", "", "", "", "", "", "", "-1", "", false); err == nil {
		t.Fatal("负下载限速应报错")
	}
	if _, err := buildEditTaskParams(task, "/tmp/x", "4", locales.AddTaskPriorityNormal(), "", "", "", "", "", "", "", "", "", "", "", "", "bad", false); err == nil {
		t.Fatal("非法上传限速应报错")
	}
	if len(params.Mirrors) != 2 || params.Mirrors[0] != "https://mirror.example.com/b.bin" || params.Mirrors[1] != "https://mirror2.example.com/b.bin" {
		t.Fatalf("Mirrors = %v", params.Mirrors)
	}
	if len(params.BTTrackers) != 0 {
		t.Fatalf("非 BT 任务不应提交 BTTrackers: %v", params.BTTrackers)
	}
	if params.Auth.Username != "u2" || params.Auth.Password != "p2" || params.Auth.Referer != "https://ref2" ||
		params.Auth.Headers != "X-B: c" || !params.Auth.InsecureSkipVerify ||
		!params.Auth.FTPPassive || params.Auth.ProxyMode != api.ProxyModeManual ||
		params.Auth.ProxyURL != "http://proxy" || params.Auth.ProxyBypass != "lan" ||
		params.Auth.ProxyAutoConfigURL != "wpad" {
		t.Fatalf("认证字段处理不对: %+v", params.Auth)
	}
	if params.Auth.UserAgent != "UA/2" || params.Auth.Cookies != "sid=2" {
		t.Fatalf("UA/Cookies 未更新: %+v", params.Auth)
	}

	if _, err := buildEditTaskParams(task, "  ", "4", locales.AddTaskPriorityNormal(), "", "", "", "", "", "", "", "", "", "", "", "", "", false); err == nil {
		t.Fatal("空保存路径应报错")
	}
	if _, err := buildEditTaskParams(task, "/tmp/x", "zero", locales.AddTaskPriorityNormal(), "", "", "", "", "", "", "", "", "", "", "", "", "", false); err == nil {
		t.Fatal("非法线程数应报错")
	}
	if _, err := buildEditTaskParams(task, "/tmp/x", "0", locales.AddTaskPriorityNormal(), "", "", "", "", "", "", "", "", "", "", "", "", "", false); err == nil {
		t.Fatal("线程数为 0 应报错")
	}

	bt := &api.Task{
		ID: "bt1", URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		SavePath: "/tmp/bt", Protocol: "BT", ChunkCount: 7,
	}
	bp, err := buildEditTaskParams(bt, "/tmp/bt2", "99", locales.AddTaskPriorityHigh(),
		"https://mirror.example.com/x", "udp://task.example:6969/announce\nudp://task.example:6969/announce\nhttp://task2.example/announce",
		"UA", "c=1", "", "", "", "", "", "", "", "", "", false)
	if err != nil {
		t.Fatalf("BT buildEditTaskParams: %v", err)
	}
	if bp.ChunkCount != 7 || len(bp.Mirrors) != 0 || bp.Priority != 1 {
		t.Fatalf("BT params = %+v", bp)
	}
	if len(bp.BTTrackers) != 2 || bp.BTTrackers[0] != "udp://task.example:6969/announce" || bp.BTTrackers[1] != "http://task2.example/announce" {
		t.Fatalf("BT BTTrackers = %v", bp.BTTrackers)
	}
}

type editTaskSvc struct {
	nopClient
	mu      sync.Mutex
	params  []api.EditTaskParams
	err     error
	gotCall chan api.EditTaskParams
}

func (s *editTaskSvc) EditTask(p api.EditTaskParams) error {
	s.mu.Lock()
	s.params = append(s.params, p)
	s.mu.Unlock()
	if s.gotCall != nil {
		s.gotCall <- p
	}
	return s.err
}

func TestEditTaskFormSubmit(t *testing.T) {
	setTestLocale(t, "en")
	oldWin := globalWin
	t.Cleanup(func() { globalWin = oldWin })
	globalWin = nil

	svc := &editTaskSvc{gotCall: make(chan api.EditTaskParams, 1)}
	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusPaused, Protocol: "https", ChunkCount: 2,
		AuthData: `{"UserAgent":"old","Cookies":"old=1"}`,
	}
	f := newEditTaskForm(nil, task, svc)
	if f.lockedPath {
		t.Fatal("无进度任务不应锁定路径")
	}
	if !f.showThreads.Peek() || !f.showMirrors.Peek() {
		t.Fatal("HTTP 任务应显示线程数与镜像字段")
	}
	f.savePath.Set("/tmp/b.bin")
	f.threads.Set("6")
	f.priority.Set(locales.AddTaskPriorityHigh())
	f.mirrors.Set("https://mirror.example.com/b.bin")
	f.userAgent.Set("UA/2")
	f.cookies.Set("sid=2")
	f.username.Set("u2")
	f.password.Set("p2")
	f.referer.Set("https://ref2")
	f.headers.Set("X-B: c")
	f.group.Set("Movies")
	f.downloadLimit.Set("120")
	f.uploadLimit.Set("30")
	f.insecure.Set(true)

	done := make(chan struct{})
	f.post = func(fn func()) {
		fn()
		close(done)
	}
	f.submit()
	var got api.EditTaskParams
	select {
	case got = <-svc.gotCall:
	case <-time.After(2 * time.Second):
		t.Fatal("没有调用 EditTask")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("提交回调没有完成")
	}
	if got.ID != "t1" || got.SavePath != "/tmp/b.bin" || got.ChunkCount != 6 || got.Priority != 1 || got.Group != "Movies" {
		t.Fatalf("提交参数 = %+v", got)
	}
	if got.DownloadLimitKiB != 120 || got.UploadLimitKiB != 30 {
		t.Fatalf("提交限速 = %d/%d, want 120/30", got.DownloadLimitKiB, got.UploadLimitKiB)
	}
	if got.Auth.UserAgent != "UA/2" || got.Auth.Cookies != "sid=2" ||
		got.Auth.Username != "u2" || got.Auth.Password != "p2" ||
		got.Auth.Referer != "https://ref2" || got.Auth.Headers != "X-B: c" || !got.Auth.InsecureSkipVerify {
		t.Fatalf("提交认证 = %+v", got.Auth)
	}
	if f.submitting.Peek() {
		t.Fatal("提交完成后应恢复按钮可用")
	}

	// 失败时保持窗口打开并允许重试。
	svc2 := &editTaskSvc{gotCall: make(chan api.EditTaskParams, 1), err: errors.New("boom")}
	f2 := newEditTaskForm(nil, task, svc2)
	done2 := make(chan struct{})
	f2.post = func(fn func()) {
		fn()
		close(done2)
	}
	f2.submit()
	select {
	case <-svc2.gotCall:
	case <-time.After(2 * time.Second):
		t.Fatal("失败路径没有调用 EditTask")
	}
	select {
	case <-done2:
	case <-time.After(2 * time.Second):
		t.Fatal("失败回调没有完成")
	}
	if f2.submitting.Peek() || f2.submitLatch.Load() {
		t.Fatal("失败后应释放提交锁与按钮状态")
	}
}

func TestEditTaskFormRejectsRunningTask(t *testing.T) {
	setTestLocale(t, "en")
	oldWin := globalWin
	t.Cleanup(func() { globalWin = oldWin })
	globalWin = nil

	svc := &editTaskSvc{gotCall: make(chan api.EditTaskParams, 1)}
	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusDownloading, Protocol: "https", ChunkCount: 2,
	}
	f := newEditTaskForm(nil, task, svc)
	f.submit()
	if len(svc.params) != 0 {
		t.Fatalf("运行中的任务不应发起 EditTask: %+v", svc.params)
	}
	if f.submitLatch.Load() || f.submitting.Peek() {
		t.Fatal("拒绝提交后应释放提交状态")
	}
}

func TestEditTaskFormLockedAndBTVisibility(t *testing.T) {
	setTestLocale(t, "en")
	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.bin", SavePath: "/tmp/a.bin",
		Status: api.StatusDownloading, Downloaded: 10, ChunkCount: 4,
		ChunkProgress: []int64{5, 5, 0, 0},
	}
	f := newEditTaskForm(nil, task, nopClient{})
	if !f.lockedPath {
		t.Fatal("已有进度的任务应锁定保存路径/线程数")
	}
	bt := &api.Task{
		ID: "bt1", URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		SavePath: "/tmp/bt", Status: api.StatusPaused, Protocol: "BT", ChunkCount: 4,
	}
	bf := newEditTaskForm(nil, bt, nopClient{})
	if bf.showThreads.Peek() || bf.showMirrors.Peek() {
		t.Fatal("BT 任务不应显示线程数与镜像字段")
	}
	if !bf.showTrackers.Peek() {
		t.Fatal("BT 任务应显示任务级 tracker 字段")
	}
	if f.showTrackers.Peek() {
		t.Fatal("HTTP 任务不应显示任务级 tracker 字段")
	}
	if bf.lockedPath {
		t.Fatal("无进度的 BT 任务不应锁定保存目录")
	}
	bfTT := ui.NewTester(func() { ui.View(bf.view) }, 640, 620)
	bfTT.Frame()
}
