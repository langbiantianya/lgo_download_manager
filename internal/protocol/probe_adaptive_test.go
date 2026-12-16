// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package protocol

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", raw, err)
	}
	return u
}

func TestAdoptFinalURLReusesSameHostOnly(t *testing.T) {
	const origin = "https://origin.example/start"

	t.Run("同 host 复用终点", func(t *testing.T) {
		d := &httpBase{url: origin}
		resp := &http.Response{Request: &http.Request{URL: mustURL(t, "https://ORIGIN.example/cdn/file")}}
		final, cross := d.adoptFinalURL(resp)
		if final != "https://ORIGIN.example/cdn/file" {
			t.Fatalf("final = %q", final)
		}
		if cross {
			t.Fatal("同 host 不应标记跨 host")
		}
		if d.url != final {
			t.Fatalf("d.url = %q, want %q", d.url, final)
		}
	})

	t.Run("跨 host 不复用且不标记 final", func(t *testing.T) {
		d := &httpBase{url: origin}
		resp := &http.Response{Request: &http.Request{URL: mustURL(t, "https://other.example/file")}}
		final, cross := d.adoptFinalURL(resp)
		if final != "" || !cross {
			t.Fatalf("final=%q cross=%v, want \"\" / true", final, cross)
		}
		if d.url != origin {
			t.Fatalf("跨 host 后 d.url 不应改变: %q", d.url)
		}
	})

	t.Run("scheme 降级不复用", func(t *testing.T) {
		d := &httpBase{url: origin}
		resp := &http.Response{Request: &http.Request{URL: mustURL(t, "http://origin.example/file")}}
		final, cross := d.adoptFinalURL(resp)
		if final != "" || !cross {
			t.Fatalf("final=%q cross=%v, want \"\" / true", final, cross)
		}
		if d.url != origin {
			t.Fatalf("scheme 降级后 d.url 不应改变: %q", d.url)
		}
	})

	t.Run("同 host 不同端口不复用", func(t *testing.T) {
		d := &httpBase{url: "http://origin.example:8080/start"}
		resp := &http.Response{Request: &http.Request{URL: mustURL(t, "http://origin.example:9090/file")}}
		final, cross := d.adoptFinalURL(resp)
		if final != "" || !cross {
			t.Fatalf("final=%q cross=%v, want \"\" / true", final, cross)
		}
		if d.url != "http://origin.example:8080/start" {
			t.Fatalf("同 host 不同端口后 d.url 不应改变: %q", d.url)
		}
	})

	t.Run("默认端口与显式端口视为同源", func(t *testing.T) {
		d := &httpBase{url: "https://origin.example/start"}
		resp := &http.Response{Request: &http.Request{URL: mustURL(t, "https://ORIGIN.example:443/cdn/file")}}
		final, cross := d.adoptFinalURL(resp)
		if final == "" || cross {
			t.Fatalf("final=%q cross=%v, want final / false", final, cross)
		}
	})

	t.Run("缺失响应信息安全返回", func(t *testing.T) {
		d := &httpBase{url: origin}
		if final, cross := d.adoptFinalURL(nil); final != "" || cross {
			t.Fatalf("nil resp: final=%q cross=%v", final, cross)
		}
		if final, cross := d.adoptFinalURL(&http.Response{}); final != "" || cross {
			t.Fatalf("nil request: final=%q cross=%v", final, cross)
		}
		if final, cross := d.adoptFinalURL(&http.Response{Request: &http.Request{}}); final != "" || cross {
			t.Fatalf("nil request URL: final=%q cross=%v", final, cross)
		}
	})
}

func TestHTTPProbeReusesSameHostRedirectTarget(t *testing.T) {
	const size = 4096
	payload := make([]byte, size)
	for i := range payload {
		payload[i] = byte(i)
	}
	var (
		mu         sync.Mutex
		startHits  int
		realHits   int
		realRanges []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			mu.Lock()
			startHits++
			mu.Unlock()
			http.Redirect(w, r, "/real", http.StatusFound)
		case "/real":
			mu.Lock()
			realHits++
			if rng := r.Header.Get("Range"); rng != "" {
				realRanges = append(realRanges, rng)
			}
			mu.Unlock()
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Length", strconv.Itoa(size))
				w.Header().Set("Accept-Ranges", "bytes")
				w.WriteHeader(http.StatusOK)
				return
			}
			var first, last int64
			if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &first, &last); err != nil {
				http.Error(w, "bad range", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", first, last, size))
			w.Header().Set("Content-Length", strconv.FormatInt(last-first+1, 10))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[first : last+1])
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	drv, err := newHTTPDriver(srv.URL+"/start", AuthOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer drv.Close()

	caps, err := drv.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	wantFinal := srv.URL + "/real"
	if caps.FinalURL != wantFinal {
		t.Fatalf("FinalURL = %q, want %q", caps.FinalURL, wantFinal)
	}
	if caps.CrossHostRedirect {
		t.Fatal("同 host 重定向不应标记 CrossHostRedirect")
	}
	if caps.TTFB <= 0 {
		t.Fatalf("TTFB = %v, want > 0", caps.TTFB)
	}
	if caps.TotalSize != size || !caps.SupportRange {
		t.Fatalf("caps 能力不对: size=%d range=%v", caps.TotalSize, caps.SupportRange)
	}

	mu.Lock()
	startBefore := startHits
	mu.Unlock()
	if startBefore != 1 {
		t.Fatalf("探测期间 /start 命中 %d 次, want 1（HEAD 跟随重定向一次）", startBefore)
	}

	dest, err := os.Create(filepath.Join(t.TempDir(), "chunk.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	if err := drv.DownloadChunk(context.Background(), 0, 1023, dest, nil); err != nil {
		t.Fatalf("DownloadChunk: %v", err)
	}
	mu.Lock()
	startAfter := startHits
	realAfter := realHits
	mu.Unlock()
	if startAfter != startBefore {
		t.Fatalf("下载分片仍走了 /start（命中 %d 次）——未复用同 host 终点", startAfter)
	}
	if realAfter < 3 {
		t.Fatalf("/real 命中 %d 次, want ≥3（HEAD、Range 探测、下载分片）", realAfter)
	}
}

func TestHTTPProbeCrossHostRedirectNotAdopted(t *testing.T) {
	const size = 1024
	payload := make([]byte, size)
	var (
		mu       sync.Mutex
		startHit int
		// targetURL 在 originSrv 建立后赋值为目标服务器的 localhost 形式，
		// 让两端 Hostname 不同（127.0.0.1 vs localhost）。
		targetURL string
	)
	// 用两个不同 hostname 构造跨 host 重定向：127.0.0.1 与 localhost 指向
	// 同一回环地址但 Hostname() 不同，能真实走完整探测流程。
	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		startHit++
		mu.Unlock()
		http.Redirect(w, r, targetURL, http.StatusFound)
	}))
	defer originSrv.Close()
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(size))
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", size))
		w.Header().Set("Content-Length", "1")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[:1])
	}))
	defer targetSrv.Close()
	targetURL = strings.Replace(targetSrv.URL, "127.0.0.1", "localhost", 1)

	drv, err := newHTTPDriver(originSrv.URL+"/start", AuthOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer drv.Close()

	caps, err := drv.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if caps.FinalURL != "" {
		t.Fatalf("跨 host 重定向不应填充 FinalURL: %q", caps.FinalURL)
	}
	if !caps.CrossHostRedirect {
		t.Fatal("跨 host 重定向应标记 CrossHostRedirect")
	}
	if caps.TotalSize != size {
		t.Fatalf("TotalSize = %d, want %d", caps.TotalSize, size)
	}
	mu.Lock()
	before := startHit
	mu.Unlock()
	if before < 1 {
		t.Fatal("探测未经过原始 /start")
	}
	// 分片下载必须继续从原始 URL 发起，让标准库照常执行跨域剥离逻辑。
	dest, err := os.Create(filepath.Join(t.TempDir(), "chunk.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	if err := drv.DownloadChunk(context.Background(), 0, 0, dest, nil); err != nil {
		t.Fatalf("DownloadChunk: %v", err)
	}
	mu.Lock()
	after := startHit
	mu.Unlock()
	if after <= before {
		t.Fatal("分片下载绕过了原始 URL —— 跨 host 终点不应被复用")
	}
}

func probeThroughputServer(t *testing.T, size int64, failOtherRanges bool) (*httptest.Server, func() []string) {
	t.Helper()
	payload := make([]byte, size)
	var (
		mu     sync.Mutex
		ranges []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusOK)
			return
		}
		rng := r.Header.Get("Range")
		mu.Lock()
		ranges = append(ranges, rng)
		mu.Unlock()
		if rng != "bytes=0-0" && failOtherRanges {
			http.Error(w, "range not available", http.StatusInternalServerError)
			return
		}
		var first, last int64
		if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &first, &last); err != nil || first < 0 || last >= size {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", first, last, size))
		w.Header().Set("Content-Length", strconv.FormatInt(last-first+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[first : last+1])
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), ranges...)
	}
}

func TestHTTPProbeMeasuresThroughputOnLargeRangeCapableSource(t *testing.T) {
	const size int64 = 2 << 20
	srv, ranges := probeThroughputServer(t, size, false)
	drv := makeHTTPDriver(srv.URL)
	defer drv.Close()

	caps, err := drv.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if caps.ProbeThroughput <= 0 {
		t.Fatalf("ProbeThroughput = %v, want > 0", caps.ProbeThroughput)
	}
	if caps.TTFB <= 0 {
		t.Fatalf("TTFB = %v, want > 0", caps.TTFB)
	}
	const wantRange = int64(probeThroughputRangeSize)
	first := fmt.Sprintf("bytes=0-%d", wantRange-1)
	second := fmt.Sprintf("bytes=%d-%d", size-wantRange, size-1)
	got := ranges()
	for _, want := range []string{"bytes=0-0", first, second} {
		found := false
		for _, r := range got {
			if r == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("未发起 Range %q；实际请求: %v", want, got)
		}
	}
}

func TestHTTPProbeSkipsThroughputForSmallFile(t *testing.T) {
	const size int64 = 4096
	srv, ranges := probeThroughputServer(t, size, false)
	drv := makeHTTPDriver(srv.URL)
	defer drv.Close()

	caps, err := drv.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if caps.ProbeThroughput != 0 {
		t.Fatalf("小文件不应探测测速: ProbeThroughput=%v", caps.ProbeThroughput)
	}
	got := ranges()
	if len(got) != 1 || got[0] != "bytes=0-0" {
		t.Fatalf("小文件探测 Range 请求 = %v, want 仅 [bytes=0-0]", got)
	}
}

func TestHTTPProbeThroughputFailureIsNonFatal(t *testing.T) {
	const size int64 = 2 << 20
	srv, _ := probeThroughputServer(t, size, true)
	drv := makeHTTPDriver(srv.URL)
	defer drv.Close()

	caps, err := drv.Probe(context.Background())
	if err != nil {
		t.Fatalf("测速失败不应导致探测失败: %v", err)
	}
	if caps.TotalSize != size || !caps.SupportRange {
		t.Fatalf("探测能力不完整: %+v", caps)
	}
	if caps.ProbeThroughput != 0 {
		t.Fatalf("测速失败应留 0, got %v", caps.ProbeThroughput)
	}
}
