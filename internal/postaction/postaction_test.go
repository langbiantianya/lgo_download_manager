// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package postaction

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"lgo_download_manager/internal/api"
)

type stubCalls struct {
	cmdName  string
	cmdArgs  []string
	cmdEnv   []string
	cmdCalls int
	openFile string
	openDir  string
	sound    int
	shutdown int
}

func stubPostAction(t *testing.T) *stubCalls {
	t.Helper()
	calls := &stubCalls{}
	oldRun, oldOpenFile, oldOpenDir := runCommand, openFileFn, openDirFn
	oldSound, oldShutdown := playSoundFn, shutdownFn
	t.Cleanup(func() {
		runCommand, openFileFn, openDirFn = oldRun, oldOpenFile, oldOpenDir
		playSoundFn, shutdownFn = oldSound, oldShutdown
	})
	runCommand = func(name string, args []string, env []string) error {
		calls.cmdCalls++
		calls.cmdName = name
		calls.cmdArgs = append([]string(nil), args...)
		calls.cmdEnv = append([]string(nil), env...)
		return nil
	}
	openFileFn = func(path string) error { calls.openFile = path; return nil }
	openDirFn = func(dir string) error { calls.openDir = dir; return nil }
	playSoundFn = func() error { calls.sound++; return nil }
	shutdownFn = func() error { calls.shutdown++; return nil }
	return calls
}

func TestParseAction(t *testing.T) {
	cases := map[string]string{
		"":            api.PostDownloadActionNone,
		" open_file ": api.PostDownloadActionOpenFile,
		"run_script":  api.PostDownloadActionRunScript,
		"shutdown":    api.PostDownloadActionShutdown,
		"bogus":       api.PostDownloadActionNone,
	}
	for raw, want := range cases {
		if got := ParseAction(raw); got != want {
			t.Errorf("ParseAction(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestRunOpenActions(t *testing.T) {
	calls := stubPostAction(t)
	httpTask := &api.Task{ID: "h1", URL: "https://example.com/a.zip", SavePath: "/downloads/a.zip", Protocol: "HTTPS"}

	if err := Run(Config{Action: api.PostDownloadActionOpenFile}, httpTask, Hooks{}); err != nil {
		t.Fatalf("open file: %v", err)
	}
	if calls.openFile != "/downloads/a.zip" || calls.openDir != "" {
		t.Fatalf("open file target = %q/%q", calls.openFile, calls.openDir)
	}

	calls.openFile = ""
	if err := Run(Config{Action: api.PostDownloadActionOpenFolder}, httpTask, Hooks{}); err != nil {
		t.Fatalf("open folder: %v", err)
	}
	if calls.openDir != "/downloads" {
		t.Fatalf("open folder target = %q, want /downloads", calls.openDir)
	}

	btSingle := &api.Task{
		ID: "bt1", URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		SavePath: "/downloads/ubuntu", Protocol: string(api.ProtoBT), BTFile: "sub/ubuntu.iso",
	}
	calls.openFile = ""
	if err := Run(Config{Action: api.PostDownloadActionOpenFile}, btSingle, Hooks{}); err != nil {
		t.Fatalf("open BT file: %v", err)
	}
	wantFile := filepath.Join("/downloads/ubuntu", "sub", "ubuntu.iso")
	if calls.openFile != wantFile {
		t.Fatalf("open BT file target = %q, want %q", calls.openFile, wantFile)
	}
	calls.openFile = ""
	if err := Run(Config{Action: api.PostDownloadActionOpenFile}, &api.Task{
		ID: "bt2", URL: btSingle.URL, SavePath: "/downloads/multi", Protocol: string(api.ProtoBT),
	}, Hooks{}); err != nil {
		t.Fatalf("open BT folder fallback: %v", err)
	}
	if calls.openFile != "" || calls.openDir != "/downloads/multi" {
		t.Fatalf("BT multi open_file = file %q dir %q, want dir", calls.openFile, calls.openDir)
	}
}

func TestRunScriptAction(t *testing.T) {
	calls := stubPostAction(t)
	task := &api.Task{
		ID: "t1", URL: "https://example.com/a.zip", SavePath: "/downloads/a.zip", Protocol: "HTTPS",
	}
	if err := Run(Config{Action: api.PostDownloadActionRunScript, Script: "/tmp/hook.sh"}, task, Hooks{}); err != nil {
		t.Fatalf("run script: %v", err)
	}
	if calls.cmdName != "sh" {
		t.Fatalf("cmd = %q, want sh", calls.cmdName)
	}
	wantArgs := []string{"/tmp/hook.sh", "/downloads/a.zip", "/downloads", "a.zip", task.URL}
	if strings.Join(calls.cmdArgs, "|") != strings.Join(wantArgs, "|") {
		t.Fatalf("args = %v, want %v", calls.cmdArgs, wantArgs)
	}
	env := strings.Join(calls.cmdEnv, "\n")
	for _, want := range []string{
		"LGDM_TASK_PATH=/downloads/a.zip",
		"LGDM_TASK_DIR=/downloads",
		"LGDM_TASK_NAME=a.zip",
		"LGDM_TASK_URL=" + task.URL,
	} {
		if !strings.Contains(env, want) {
			t.Errorf("env missing %q", want)
		}
	}

	if err := Run(Config{Action: api.PostDownloadActionRunScript, Script: "   "}, task, Hooks{}); err == nil {
		t.Fatal("empty/space script should fail")
	}

	runCommand = func(string, []string, []string) error { return errors.New("boom") }
	if err := Run(Config{Action: api.PostDownloadActionRunScript, Script: "/tmp/hook"}, task, Hooks{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("script error = %v, want wrapped boom", err)
	}
}

func TestRunMiscActionsAndErrors(t *testing.T) {
	calls := stubPostAction(t)
	task := &api.Task{ID: "t1", URL: "https://example.com/a.zip", SavePath: "/downloads/a.zip", Protocol: "HTTPS"}
	if err := Run(Config{Action: api.PostDownloadActionPlaySound}, task, Hooks{}); err != nil || calls.sound != 1 {
		t.Fatalf("play sound: err=%v calls=%d", err, calls.sound)
	}
	if err := Run(Config{Action: api.PostDownloadActionShutdown}, task, Hooks{}); err != nil || calls.shutdown != 1 {
		t.Fatalf("shutdown: err=%v calls=%d", err, calls.shutdown)
	}
	exited := 0
	if err := Run(Config{Action: api.PostDownloadActionExit}, task, Hooks{OnExit: func() { exited++ }}); err != nil || exited != 1 {
		t.Fatalf("exit: err=%v exited=%d", err, exited)
	}
	if err := Run(Config{Action: api.PostDownloadActionNone}, nil, Hooks{}); err != nil {
		t.Fatalf("none with nil task: %v", err)
	}
	if err := Run(Config{Action: api.PostDownloadActionOpenFile}, nil, Hooks{}); err == nil {
		t.Fatal("open_file with nil task should fail")
	}
	if err := Run(Config{Action: api.PostDownloadActionOpenFolder}, &api.Task{ID: "x"}, Hooks{}); err == nil {
		t.Fatal("open_folder with empty save path should fail")
	}
}

func TestTrackerDedupesCompletedEvents(t *testing.T) {
	tracker := NewTracker()
	task := &api.Task{ID: "t1"}
	if tracker.ShouldRun(api.Event{Why: "completed", Task: task}) != true {
		t.Fatal("first completed should run")
	}
	if tracker.ShouldRun(api.Event{Why: "completed", Task: task}) {
		t.Fatal("duplicate completed should not run again")
	}
	if tracker.ShouldRun(api.Event{Why: "started", Task: task}) {
		t.Fatal("started should not run")
	}
	if !tracker.ShouldRun(api.Event{Why: "completed", Task: task}) {
		t.Fatal("completed after started should run again")
	}
	if tracker.ShouldRun(api.Event{Why: "progress", Task: task}) {
		t.Fatal("progress should not run")
	}
	if tracker.ShouldRun(api.Event{Why: "completed", Task: nil}) {
		t.Fatal("nil task should not run")
	}
}
