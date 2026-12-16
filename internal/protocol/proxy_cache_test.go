// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package protocol

import (
	"sync/atomic"
	"testing"
	"time"

	"lgo_download_manager/internal/protocol/sysproxy"
)

// expireSystemProxyCache 模拟缓存到期，避免测试里真的等待。
func expireSystemProxyCache() {
	systemProxyMu.Lock()
	systemProxyExpires = time.Now().Add(-time.Millisecond)
	systemProxyMu.Unlock()
}

func systemProxyCacheTTLRemaining() time.Duration {
	systemProxyMu.Lock()
	defer systemProxyMu.Unlock()
	return time.Until(systemProxyExpires)
}

func TestSystemProxyFailureRetriesQuickly(t *testing.T) {
	clearProxyEnvironment(t)
	var calls atomic.Int32
	previous := detectSystemProxy
	detectSystemProxy = func() (sysproxy.Config, bool) {
		calls.Add(1)
		return sysproxy.Config{}, false
	}
	t.Cleanup(func() {
		detectSystemProxy = previous
		InvalidateSystemProxyCache()
	})
	InvalidateSystemProxyCache()

	if snap := cachedSystemProxy(); snap != nil {
		t.Fatalf("first failed probe snapshot = %+v, want nil", snap)
	}
	if left := systemProxyCacheTTLRemaining(); left > systemProxyRetryTTL+time.Second {
		t.Fatalf("failed probe cached for %v, want about %v", left, systemProxyRetryTTL)
	}

	// 开机自启早期会话总线就绪后，下一次短间隔重试应立即拿到代理，
	// 而不是继续直连 30 秒。
	detectSystemProxy = func() (sysproxy.Config, bool) {
		calls.Add(1)
		return sysproxy.Config{ProxyURL: "http://127.0.0.1:7890"}, true
	}
	expireSystemProxyCache()
	snap := cachedSystemProxy()
	if snap == nil || snap.httpProxy != "http://127.0.0.1:7890" {
		t.Fatalf("recovered snapshot = %+v", snap)
	}
	if calls.Load() != 2 {
		t.Fatalf("detector calls = %d, want 2", calls.Load())
	}
}

func TestSystemProxyKeepsLastGoodOnTransientFailure(t *testing.T) {
	clearProxyEnvironment(t)
	previous := detectSystemProxy
	t.Cleanup(func() {
		detectSystemProxy = previous
		InvalidateSystemProxyCache()
	})
	InvalidateSystemProxyCache()

	good := sysproxy.Config{ProxyURL: "http://127.0.0.1:7890"}
	detectSystemProxy = func() (sysproxy.Config, bool) {
		return good, true
	}
	if snap := cachedSystemProxy(); snap == nil || !snap.hasRouting() {
		t.Fatalf("initial snapshot = %+v", snap)
	}

	// 短暂探测失败（gsettings 暂时不可用）时继续沿用上次成功的代理。
	detectSystemProxy = func() (sysproxy.Config, bool) {
		return sysproxy.Config{}, false
	}
	expireSystemProxyCache()
	snap := cachedSystemProxy()
	if snap == nil || snap.httpProxy != "http://127.0.0.1:7890" {
		t.Fatalf("transient failure dropped last good proxy: %+v", snap)
	}
	if left := systemProxyCacheTTLRemaining(); left > systemProxyRetryTTL+time.Second {
		t.Fatalf("fallback snapshot cached for %v, want short retry TTL", left)
	}

	// 明确的无代理结果必须清掉 lastGood，不能一直沿用旧代理。
	detectSystemProxy = func() (sysproxy.Config, bool) {
		return sysproxy.Config{}, true
	}
	expireSystemProxyCache()
	snap = cachedSystemProxy()
	if snap == nil || snap.hasRouting() {
		t.Fatalf("explicit empty config snapshot = %+v", snap)
	}
	detectSystemProxy = func() (sysproxy.Config, bool) {
		return sysproxy.Config{}, false
	}
	expireSystemProxyCache()
	if snap := cachedSystemProxy(); snap != nil {
		t.Fatalf("after explicit empty, failure should not restore stale proxy: %+v", snap)
	}
}

func TestInvalidateSystemProxyCacheClearsLastGood(t *testing.T) {
	clearProxyEnvironment(t)
	previous := detectSystemProxy
	t.Cleanup(func() {
		detectSystemProxy = previous
		InvalidateSystemProxyCache()
	})
	InvalidateSystemProxyCache()

	detectSystemProxy = func() (sysproxy.Config, bool) {
		return sysproxy.Config{ProxyURL: "http://127.0.0.1:7890"}, true
	}
	cachedSystemProxy()

	InvalidateSystemProxyCache()
	detectSystemProxy = func() (sysproxy.Config, bool) {
		return sysproxy.Config{}, false
	}
	if snap := cachedSystemProxy(); snap != nil {
		t.Fatalf("InvalidateSystemProxyCache left last good snapshot: %+v", snap)
	}
}
