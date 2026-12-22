// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/remoteauth"
	"lgo_download_manager/internal/store"
)

// writeSelfSignedCert 生成一张可用 127.0.0.1 的临时自签证书，返回证书/私钥
// 文件路径与用于校验服务端的根证书池。
func writeSelfSignedCert(t *testing.T, dir string) (certPath, keyPath string, pool *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "lgdm-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPath = filepath.Join(dir, "server.crt")
	keyPath = filepath.Join(dir, "server.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	pool = x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) {
		t.Fatal("加载自签根证书失败")
	}
	return certPath, keyPath, pool
}

func httpsClient(pool *x509.CertPool) *http.Client {
	return &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{
			RootCAs:    pool,
			MinVersion: tls.VersionTLS12,
		}},
	}
}

func TestNewServerTLSValidation(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, _ := writeSelfSignedCert(t, dir)
	otherCert, otherKey, _ := writeSelfSignedCert(t, t.TempDir())
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	base := Config{Host: "127.0.0.1", Port: 18443, AuthDB: db, LocalHandler: &fakeService{}}

	// 都不填 → 不启用 TLS。
	s, err := NewServer(base)
	if err != nil || s.tlsConfig != nil {
		t.Fatalf("无证书应保持明文: err=%v tls=%v", err, s.tlsConfig)
	}
	cases := []struct {
		name      string
		cert, key string
	}{
		{"只给证书", certPath, ""},
		{"只给私钥", "", keyPath},
		{"证书不存在", filepath.Join(dir, "missing.crt"), keyPath},
		{"私钥不存在", certPath, filepath.Join(dir, "missing.key")},
		{"证书与私钥不匹配", certPath, otherKey},
		{"私钥文件内容坏", certPath, filepath.Join(otherCert, "..", "server.crt")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := base
			cfg.TLSCertFile, cfg.TLSKeyFile = c.cert, c.key
			if _, err := NewServer(cfg); err == nil {
				t.Fatalf("非法 TLS 配置应被拒绝: cert=%q key=%q", c.cert, c.key)
			}
		})
	}
}

func TestServerServesHTTPS(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, pool := writeSelfSignedCert(t, dir)
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ConfigureBuiltinUser("alice", "secret"); err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(Config{
		Host: "127.0.0.1", Port: 18443, AuthDB: db, LocalHandler: &fakeService{},
		TLSCertFile: certPath, TLSKeyFile: keyPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.ServeListener(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(6 * time.Second):
		}
	})

	addr := ln.Addr().String()
	body, _ := json.Marshal(map[string]string{"username": "alice", "password": "secret"})
	resp, err := httpsClient(pool).Post("https://"+addr+"/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("HTTPS 登录失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.TLS == nil {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("HTTPS 登录返回 %d (tls=%v): %s", resp.StatusCode, resp.TLS, raw)
	}
	var out struct{ Token string }
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Token == "" {
		t.Fatalf("HTTPS 登录未返回 token: %v", err)
	}

	// 同一端口不接受明文 HTTP 请求（TLS 服务器会返回 400 或直接断开）。
	plainResp, plainErr := (&http.Client{Timeout: 2 * time.Second}).Get("http://" + addr + "/auth/login")
	if plainErr == nil {
		defer plainResp.Body.Close()
		if plainResp.StatusCode == http.StatusOK {
			t.Fatal("TLS 端口不应接受明文 HTTP 请求")
		}
	}
}

func TestManagerAppliesTLSAndKeepsOldOnBadCert(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, pool := writeSelfSignedCert(t, dir)
	db, err := remoteauth.Open(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ConfigureBuiltinUser("alice", "secret"); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Config{AuthDB: db, LocalHandler: &fakeService{}})
	defer m.Close()

	port := freePort(t)
	st := store.Settings{
		RemoteEnabled: true, RemoteHost: "127.0.0.1", RemotePort: port, RemoteMode: api.RemoteModeAPI,
		RemoteTLSCert: certPath, RemoteTLSKey: keyPath,
	}
	if err := m.Apply(st); err != nil {
		t.Fatalf("启动 TLS 监听失败: %v", err)
	}
	addr := m.Addr()
	client := httpsClient(pool)
	probe := func() error {
		resp, err := client.Get("https://" + addr + "/auth/login")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.TLS == nil || (resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusOK) {
			return &probeError{status: resp.StatusCode, tls: resp.TLS != nil}
		}
		return nil
	}
	if err := probe(); err != nil {
		t.Fatalf("TLS 监听不可达: %v", err)
	}

	// 证书路径写错：Apply 报错，旧 HTTPS 监听保持在线。
	bad := st
	bad.RemoteTLSCert = filepath.Join(dir, "missing.crt")
	if err := m.Apply(bad); err == nil {
		t.Fatal("缺失证书的配置应报错")
	}
	if err := probe(); err != nil {
		t.Fatalf("失败配置后旧 TLS 监听掉线: %v", err)
	}
	// 只给一个路径同样是非法配置。
	bad2 := st
	bad2.RemoteTLSKey = ""
	if err := m.Apply(bad2); err == nil {
		t.Fatal("只配置证书应报错")
	}
	if err := probe(); err != nil {
		t.Fatalf("半套 TLS 配置后旧监听掉线: %v", err)
	}

	// 同一路径上的证书被续期覆盖：路径没变但内容变了，保存设置必须重载证书。
	time.Sleep(10 * time.Millisecond)
	_, _, newPool := writeSelfSignedCert(t, dir)
	if err := m.Apply(st); err != nil {
		t.Fatalf("证书续期后热重启失败: %v", err)
	}
	if err := probe(); err == nil {
		t.Fatal("旧证书证书池不应再通过新证书校验")
	}
	if resp, err := httpsClient(newPool).Get("https://" + addr + "/auth/login"); err != nil {
		t.Fatalf("新证书未生效: %v", err)
	} else {
		resp.Body.Close()
	}

	// 关闭 TLS 字段热重启为明文 HTTP。
	plain := st
	plain.RemoteTLSCert, plain.RemoteTLSKey = "", ""
	if err := m.Apply(plain); err != nil {
		t.Fatalf("关闭 TLS 失败: %v", err)
	}
	if err := probeHTTP(addr); err != nil {
		t.Fatalf("热重启为明文后不可达: %v", err)
	}
}

type probeError struct {
	status int
	tls    bool
}

func (e *probeError) Error() string {
	return "unexpected TLS probe response: status=" + itoa(e.status) + " tls=" + strings.ToLower(itoa(boolToInt(e.tls)))
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
