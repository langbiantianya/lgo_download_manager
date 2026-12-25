// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

//go:build !windows

package urllauncher

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// readTimeout 是单个 URL 帧的读取上限:防止空连接长期占用 goroutine 与 fd。
const readTimeout = 5 * time.Second

// defaultBaseDir 返回 Unix 平台的运行期目录。
func defaultBaseDir() string {
	dir, err := os.UserHomeDir()
	if err != nil || dir == "" {
		dir = "/tmp"
	}
	return filepath.Join(dir, ".local", "share", "lgo_download_manager")
}

// AcquireLock attempts to acquire an exclusive flock on the lock file.
// Returns isPrimary=true if this instance holds the lock.
// Returns isPrimary=false, release=nil, err=nil if another instance holds the lock.
func AcquireLock() (isPrimary bool, release func(), err error) {
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return false, nil, fmt.Errorf("creating base dir: %w", err)
	}

	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return false, nil, fmt.Errorf("opening lock file: %w", err)
	}

	// Try to acquire exclusive flock (non-blocking with F_SETLK)
	lockErr := syscall.FcntlFlock(uintptr(lockFile.Fd()), syscall.F_SETLK, &syscall.Flock_t{
		Type:   syscall.F_WRLCK,
		Whence: 0,
		Start:  0,
		Len:    0,
	})
	if lockErr != nil {
		// Another instance holds the lock
		lockFile.Close()
		return false, nil, nil
	}

	release = func() {
		syscall.FcntlFlock(uintptr(lockFile.Fd()), syscall.F_SETLK, &syscall.Flock_t{
			Type:   syscall.F_UNLCK,
			Whence: 0,
			Start:  0,
			Len:    0,
		})
		lockFile.Close()
		os.Remove(lockPath)
	}
	return true, release, nil
}

// ListenAndServe starts a Unix socket server on socketPath and calls onURL
// for each received URL.
func ListenAndServe(onURL func(url string)) error {
	return ListenAndServeControl(onURL, nil)
}

// ListenAndServeControl 在 URL 回调之外额外接收「确保引擎启动」请求。
func ListenAndServeControl(onURL func(url string), onEnsure func()) error {
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return fmt.Errorf("creating base dir: %w", err)
	}

	// Remove stale socket
	os.Remove(socketPath)

	ln, err := net.ListenUnix("unix", &net.UnixAddr{
		Name: socketPath,
		Net:  "unix",
	})
	if err != nil {
		return fmt.Errorf("listen unix: %w", err)
	}

	// 权限与 rpc/addr.Listen 保持一致(0o600):只有当前用户能连接,否则同机
	// 任意本地用户都能往下载队列里投递 URL。
	if err := syscall.Chmod(socketPath, 0o600); err != nil {
		ln.Close()
		return fmt.Errorf("chmod socket: %w", err)
	}

	var wg sync.WaitGroup
	for {
		conn, err := ln.AcceptUnix()
		if err != nil {
			return fmt.Errorf("accept unix: %w", err)
		}
		wg.Add(1)
		go func(c *net.UnixConn) {
			defer wg.Done()
			defer c.Close()
			handleConn(c, onURL, onEnsure)
		}(conn)
	}
}

func handleConn(c *net.UnixConn, onURL func(url string), onEnsure func()) {
	// 空连接不得无限占用 goroutine/fd:整帧读取(4 字节长度 + 负载)必须
	// 在 readTimeout 内完成。
	if err := c.SetReadDeadline(time.Now().Add(readTimeout)); err != nil {
		return
	}

	frame, err := readFrame(c)
	if err != nil {
		return
	}
	dispatchForwardFrame(frame, onURL, onEnsure)
}

// SendURL connects to the socket and sends the URL using length-prefixed JSON.
func SendURL(url string) error {
	return sendForwardFrame(forwardFrame{URL: url})
}

// SendEnsureEngine asks the running primary instance to ensure its download engine.
func SendEnsureEngine() error {
	return sendForwardFrame(forwardFrame{EnsureEngine: true})
}

func sendForwardFrame(frame forwardFrame) error {
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{
		Name: socketPath,
		Net:  "unix",
	})
	if err != nil {
		return fmt.Errorf("dial unix: %w", err)
	}
	defer conn.Close()

	return writeFrame(conn, frame)
}
