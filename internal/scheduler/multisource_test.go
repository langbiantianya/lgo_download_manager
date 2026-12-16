// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

func TestNormalizeMirrors(t *testing.T) {
	primary := "https://cdn.example.com/a.bin"
	raw := []string{
		" https://m1.example.com/a.bin ",
		"",
		"https://m1.example.com/a.bin",
		primary,
		"https://m2.example.com/a.bin",
	}
	got, err := normalizeMirrors(primary, protocol.ProtoHTTPS, raw)
	if err != nil {
		t.Fatalf("normalizeMirrors: %v", err)
	}
	want := []string{"https://m1.example.com/a.bin", "https://m2.example.com/a.bin"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("normalized = %v, want %v", got, want)
	}

	// 空镜像返回 nil。
	if got, err := normalizeMirrors(primary, protocol.ProtoHTTPS, nil); err != nil || got != nil {
		t.Fatalf("空 mirrors = %v/%v, want nil/nil", got, err)
	}
	// 全是空白/主源也返回 nil。
	if got, err := normalizeMirrors(primary, protocol.ProtoHTTPS, []string{" ", primary}); err != nil || got != nil {
		t.Fatalf("去重后为空 = %v/%v, want nil/nil", got, err)
	}
	// 协议类型必须一致（https 主源不能配 http 镜像）。
	if _, err := normalizeMirrors(primary, protocol.ProtoHTTPS, []string{"http://m1.example.com/a.bin"}); err == nil {
		t.Fatal("跨协议镜像应报错")
	}
	// 非法 URL 报错。
	if _, err := normalizeMirrors(primary, protocol.ProtoHTTPS, []string{"not a url"}); err == nil {
		t.Fatal("非法镜像 URL 应报错")
	}
	// BT 不支持镜像。
	if _, err := normalizeMirrors("magnet:?xt=urn:btih:x", protocol.ProtoBT, []string{"https://m1.example.com/a.bin"}); err == nil {
		t.Fatal("BT 任务带镜像应报错")
	}
}

func TestMultiSourceEnabled(t *testing.T) {
	sc, _ := newAdaptiveTestScheduler(t)
	httpTask := &store.Task{Protocol: string(protocol.ProtoHTTP), Mirrors: []string{"http://m/a"}}
	if !sc.multiSourceEnabled(httpTask, protocol.ProtoHTTP) {
		t.Fatal("默认自适应配置下带镜像的 HTTP 任务应启用多源")
	}
	if sc.multiSourceEnabled(&store.Task{Protocol: string(protocol.ProtoHTTP)}, protocol.ProtoHTTP) {
		t.Fatal("没有镜像不应启用多源")
	}
	btTask := &store.Task{Protocol: string(protocol.ProtoBT), Mirrors: []string{"http://m/a"}}
	if sc.multiSourceEnabled(btTask, protocol.ProtoBT) {
		t.Fatal("BT 任务不应启用多源")
	}
	sc.SetAdaptiveConfig(AdaptiveConfig{Enabled: true, MultiSource: false})
	if sc.multiSourceEnabled(httpTask, protocol.ProtoHTTP) {
		t.Fatal("multi_source 关闭时不应启用多源")
	}
	sc.SetAdaptiveConfig(AdaptiveConfig{Enabled: false, MultiSource: true})
	if sc.multiSourceEnabled(httpTask, protocol.ProtoHTTP) {
		t.Fatal("自适应总开关关闭时不应启用多源")
	}
}

func TestMirrorSpliceSafetyAndDigestConflict(t *testing.T) {
	caps := func(etag, alg, digest string) *protocol.DriverCapabilities {
		return &protocol.DriverCapabilities{ETag: etag, DigestAlgorithm: alg, Digest: digest}
	}
	if !mirrorSpliceSafe(caps(`"abc"`, "", ""), caps(`"abc"`, "", "")) {
		t.Error("强 ETag 相同应判定拼接安全")
	}
	if mirrorSpliceSafe(caps(`W/"abc"`, "", ""), caps(`W/"abc"`, "", "")) {
		t.Error("弱 ETag 即使相同也不能拼接半片")
	}
	if mirrorSpliceSafe(caps(`"abc"`, "", ""), caps(`"def"`, "", "")) {
		t.Error("ETag 不同不能拼接")
	}
	if mirrorSpliceSafe(caps(`"abc"`, "", ""), caps(`"abc"`, "", "")) != true {
		t.Error("强 ETag 相同应可拼接")
	}
	if !mirrorSpliceSafe(caps("", "sha256", "aa"), caps("", "sha256", "aa")) {
		t.Error("摘要一致应判定拼接安全")
	}
	if mirrorSpliceSafe(caps("", "sha256", "aa"), caps("", "sha256", "bb")) {
		t.Error("摘要不同不能拼接")
	}
	if mirrorSpliceSafe(caps(`"abc"`, "", ""), caps("", "", "")) {
		t.Error("镜像无校验器时不能拼接")
	}

	if !mirrorDigestConflict(caps("", "sha256", "aa"), caps("", "sha256", "bb")) {
		t.Error("同算法不同摘要应判定冲突")
	}
	if mirrorDigestConflict(caps("", "sha256", "aa"), caps("", "sha256", "aa")) {
		t.Error("同摘要不应判定冲突")
	}
	if mirrorDigestConflict(caps("", "sha256", "aa"), caps("", "md5", "bb")) {
		t.Error("不同算法不应判定冲突")
	}
	if mirrorDigestConflict(caps("", "sha256", "aa"), caps("", "", "")) {
		t.Error("镜像无摘要不应判定冲突")
	}
}

// rangeTestServer 提供一个支持 HEAD 与 Range 的静态内容服务器。
// allowRange 返回 false 的 Range 请求会得到 404，用于模拟主源下载中途失效。
func rangeTestServer(t *testing.T, payload []byte, etag string, reject func(start, end int64) bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", etag)
		w.Header().Set("Accept-Ranges", "bytes")
		size := int64(len(payload))
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
			w.WriteHeader(http.StatusOK)
			return
		}
		if rng := r.Header.Get("Range"); rng != "" {
			start, end := parseBytesRange(t, rng, size)
			if reject != nil && reject(start, end) {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[start : end+1])
			return
		}
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestBuildMirrorSourcePoolFiltersAndMarksSpliceSafe(t *testing.T) {
	payload := bytes.Repeat([]byte("a"), 100)
	good := rangeTestServer(t, payload, `"abc"`, nil)
	badSize := rangeTestServer(t, []byte("small"), `"abc"`, nil)
	noRange := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 忽略 Range，始终返回完整内容 → SupportRange=false。
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	t.Cleanup(noRange.Close)
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	t.Cleanup(dead.Close)

	sc, _ := newAdaptiveTestScheduler(t)
	const primaryURL = "http://primary.example.com/a.bin"
	primaryDriver, err := protocol.New(primaryURL, protocol.ProtoHTTP, protocol.Auth{})
	if err != nil {
		t.Fatal(err)
	}
	defer primaryDriver.Close()
	tk := &store.Task{
		ID:       "multi-filter",
		URL:      primaryURL,
		Protocol: string(protocol.ProtoHTTP),
		Mirrors:  []string{badSize.URL, noRange.URL, dead.URL, good.URL},
	}
	primaryCaps := &protocol.DriverCapabilities{
		TotalSize:    int64(len(payload)),
		SupportRange: true,
		ETag:         `"abc"`,
	}
	pool := sc.buildMirrorSourcePool(context.Background(), tk, protocol.ProtoHTTP,
		protocol.AuthOptions{}, primaryDriver, primaryCaps, AdaptiveConfig{Enabled: true})
	if len(pool) != 2 {
		t.Fatalf("源池 = %d 个源, want 2（主源 + 唯一一致镜像）", len(pool))
	}
	defer func() {
		for _, src := range pool[1:] {
			if src.Driver != nil {
				_ = src.Driver.Close()
			}
		}
	}()
	if pool[0].URL != primaryURL || !pool[0].SpliceSafe {
		t.Errorf("主源 = %+v", pool[0])
	}
	if pool[1].URL != good.URL || !pool[1].SpliceSafe {
		t.Errorf("筛选后的镜像 = %+v, want %s 且拼接安全", pool[1], good.URL)
	}
	if _, ok := sc.profiles.Lookup(good.URL, int64(len(payload))); !ok {
		t.Error("可用镜像探测后应写入源画像")
	}
}

func TestSchedulerFailsOverToMirror(t *testing.T) {
	const size = 2 << 20
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	var primaryFails atomic.Int64
	var mirrorChunkReqs atomic.Int64
	primary := rangeTestServer(t, payload, `"same"`, func(start, end int64) bool {
		width := end - start + 1
		// 放行探测请求：1 字节区间探测与 256KiB 探测测速。
		if start == 0 && end == 0 {
			return false
		}
		if width == 256<<10 {
			return false
		}
		primaryFails.Add(1)
		return true
	})
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"same"`)
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.Itoa(size))
			w.WriteHeader(http.StatusOK)
			return
		}
		rng := r.Header.Get("Range")
		if rng == "" {
			w.Header().Set("Content-Length", strconv.Itoa(size))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
			return
		}
		start, end := parseBytesRange(t, rng, size)
		if end-start+1 == 64<<10 {
			mirrorChunkReqs.Add(1)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	t.Cleanup(mirror.Close)

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sc := New(st)
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		sc.Run(ctx)
		close(runDone)
	}()
	defer func() {
		cancel()
		<-runDone
	}()

	tk, err := sc.Add(AddTaskInput{
		URL:          primary.URL,
		SavePath:     filepath.Join(dir, "out.bin"),
		Protocol:     protocol.ProtoHTTP,
		ChunkCount:   8,
		MinChunkSize: 64 << 10,
		Mirrors:      []string{mirror.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tk.Mirrors) != 1 || tk.Mirrors[0] != mirror.URL {
		t.Fatalf("任务镜像未落库: %v", tk.Mirrors)
	}
	ch, unsub := sc.Subscribe()
	defer unsub()
	if err := sc.Start(tk.ID); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(20 * time.Second)
	done := false
	for time.Now().Before(deadline) && !done {
		select {
		case ev := <-ch:
			if ev.Task != nil && ev.Task.ID == tk.ID && (ev.Why == "completed" || ev.Why == "failed") {
				if ev.Why != "completed" {
					t.Fatalf("任务未成功完成: %s err=%s", ev.Why, ev.Task.ErrorMessage)
				}
				done = true
			}
		case <-time.After(200 * time.Millisecond):
		}
	}
	if !done {
		t.Fatal("等待任务完成超时")
	}
	got, err := os.ReadFile(tk.SavePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("多源换源后文件内容不一致")
	}
	if primaryFails.Load() == 0 {
		t.Error("主源没有收到失败的分片请求，换源路径未被覆盖")
	}
	if mirrorChunkReqs.Load() == 0 {
		t.Error("镜像没有承接分片下载")
	}
}
