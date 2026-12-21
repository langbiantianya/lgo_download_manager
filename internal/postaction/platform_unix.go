// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

//go:build !windows

package postaction

import "runtime"

func platformOpenFile(path string) error {
	if err := runCommand("xdg-open", []string{path}, nil); err == nil {
		return nil
	}
	return runCommand("open", []string{path}, nil)
}

func platformOpenFolder(dir string) error {
	return platformOpenFile(dir)
}

func platformPlaySound() error {
	if runtime.GOOS == "darwin" {
		return runCommand("afplay", []string{"/System/Library/Sounds/Glass.aiff"}, nil)
	}
	if err := runCommand("canberra-gtk-play", []string{"-i", "complete"}, nil); err == nil {
		return nil
	}
	return runCommand("paplay", []string{"/usr/share/sounds/freedesktop/stereo/complete.oga"}, nil)
}

func platformShutdown() error {
	if runtime.GOOS == "darwin" {
		return runCommand("osascript", []string{"-e", `tell app "System Events" to shut down`}, nil)
	}
	if err := runCommand("systemctl", []string{"poweroff"}, nil); err == nil {
		return nil
	}
	return runCommand("shutdown", []string{"-h", "now"}, nil)
}
