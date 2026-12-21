// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

//go:build windows

package postaction

import (
	"fmt"
	"syscall"
	"unsafe"
)

var shell32 = syscall.NewLazyDLL("shell32.dll")
var procShellExecuteW = shell32.NewProc("ShellExecuteW")

const swShownormal = 1

func shellOpen(target string) error {
	pathPtr, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return fmt.Errorf("shellOpen(%s): %w", target, err)
	}
	verbPtr, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return fmt.Errorf("shellOpen(%s): verb utf16: %w", target, err)
	}
	r, _, _ := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(pathPtr)),
		0,
		0,
		uintptr(swShownormal),
	)
	if r <= 32 {
		return fmt.Errorf("ShellExecuteW(%s) failed: code %d", target, r)
	}
	return nil
}

func platformOpenFile(path string) error  { return shellOpen(path) }
func platformOpenFolder(dir string) error { return shellOpen(dir) }
func platformPlaySound() error {
	return runCommand("powershell", []string{"-NoProfile", "-Command", "[console]::beep(880,200)"}, nil)
}
func platformShutdown() error {
	return runCommand("shutdown", []string{"/s", "/t", "0"}, nil)
}
