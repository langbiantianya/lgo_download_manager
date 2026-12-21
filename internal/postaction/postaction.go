// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package postaction 在任务完成后执行用户配置的桌面动作（打开文件/文件夹、
// 运行脚本、播放提示音、退出程序或关机）。
package postaction

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/urlkind"
)

// Config 是完成后动作配置。
type Config struct {
	Action string
	Script string
}

// Hooks 是可注入的进程级动作，由托盘主进程提供。
type Hooks struct {
	OnExit func()
}

// 以下函数抽成可替换变量便于测试，不真正启动外部程序。
var (
	runCommand  = defaultRunCommand
	openFileFn  = platformOpenFile
	openDirFn   = platformOpenFolder
	playSoundFn = platformPlaySound
	shutdownFn  = platformShutdown
)

func defaultRunCommand(name string, args []string, env []string) error {
	cmd := exec.Command(name, args...)
	if len(env) > 0 {
		cmd.Env = env
	}
	return cmd.Run()
}

// ParseAction 归一动作取值；未知值按「无动作」处理。
func ParseAction(raw string) string {
	action := strings.TrimSpace(raw)
	for _, known := range api.AllPostDownloadActions() {
		if action == known {
			return action
		}
	}
	return api.PostDownloadActionNone
}

// Tracker 记录已完成动作的任务，避免同一任务重复触发（例如 BT 下载完成
// 时先发一次 completed，做种结束后再发一次 completed）。
type Tracker struct {
	done map[string]struct{}
}

// NewTracker 创建空的事件去重状态。
func NewTracker() *Tracker {
	return &Tracker{done: make(map[string]struct{})}
}

// ShouldRun 报告本次事件是否应触发完成后动作。
func (t *Tracker) ShouldRun(ev api.Event) bool {
	if t == nil {
		return ev.Why == "completed" && ev.Task != nil
	}
	if ev.Task == nil || ev.Task.ID == "" {
		return false
	}
	switch ev.Why {
	case "added", "started", "deleted":
		delete(t.done, ev.Task.ID)
		return false
	case "completed":
		if _, ok := t.done[ev.Task.ID]; ok {
			return false
		}
		t.done[ev.Task.ID] = struct{}{}
		return true
	default:
		return false
	}
}

type target struct {
	file string
	dir  string
	name string
	url  string
}

func targetForTask(t *api.Task) target {
	url := strings.TrimSpace(t.URL)
	path := strings.TrimSpace(t.SavePath)
	name := filepath.Base(path)
	if path == "" || name == "." || name == string(filepath.Separator) {
		name = url
	}
	tg := target{file: path, name: name, url: url}
	if path != "" {
		tg.dir = filepath.Dir(path)
		if isBittorrentTask(t) {
			tg.dir = path
			if f := strings.TrimSpace(t.BTFile); f != "" {
				tg.file = filepath.Join(path, filepath.FromSlash(f))
			} else {
				tg.file = path
			}
		}
	}
	return tg
}

func isBittorrentTask(t *api.Task) bool {
	if t == nil {
		return false
	}
	if t.Protocol == string(api.ProtoBT) {
		return true
	}
	if t.Protocol != "" {
		return false
	}
	return urlkind.IsBitTorrent(t.URL)
}

func scriptCommand(script string, args []string) (string, []string) {
	switch strings.ToLower(filepath.Ext(script)) {
	case ".bat", ".cmd":
		if runtime.GOOS == "windows" {
			return "cmd", append([]string{"/C", script}, args...)
		}
	case ".ps1":
		if runtime.GOOS == "windows" {
			return "powershell", append([]string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script}, args...)
		}
	case ".sh":
		if runtime.GOOS != "windows" {
			return "sh", append([]string{script}, args...)
		}
	}
	return script, args
}

func taskEnv(tg target) []string {
	env := append([]string(nil), os.Environ()...)
	env = append(env,
		"LGDM_TASK_PATH="+tg.file,
		"LGDM_TASK_DIR="+tg.dir,
		"LGDM_TASK_NAME="+tg.name,
		"LGDM_TASK_URL="+tg.url,
	)
	return env
}

// Run 执行配置的完成后动作。
func Run(cfg Config, task *api.Task, hooks Hooks) error {
	action := ParseAction(cfg.Action)
	if action == api.PostDownloadActionNone {
		return nil
	}
	if task == nil {
		return errors.New("postaction: nil task")
	}
	tg := targetForTask(task)
	switch action {
	case api.PostDownloadActionOpenFile:
		if tg.file == "" {
			return errors.New("postaction: empty task path")
		}
		if isBittorrentTask(task) && strings.TrimSpace(task.BTFile) == "" {
			if tg.dir == "" {
				return errors.New("postaction: empty task directory")
			}
			return openDirFn(tg.dir)
		}
		return openFileFn(tg.file)
	case api.PostDownloadActionOpenFolder:
		if tg.dir == "" {
			return errors.New("postaction: empty task directory")
		}
		return openDirFn(tg.dir)
	case api.PostDownloadActionRunScript:
		script := strings.TrimSpace(cfg.Script)
		if script == "" {
			return errors.New("postaction: empty script path")
		}
		name, args := scriptCommand(script, []string{tg.file, tg.dir, tg.name, tg.url})
		if err := runCommand(name, args, taskEnv(tg)); err != nil {
			return fmt.Errorf("postaction: run script: %w", err)
		}
		return nil
	case api.PostDownloadActionPlaySound:
		return playSoundFn()
	case api.PostDownloadActionExit:
		if hooks.OnExit != nil {
			hooks.OnExit()
		}
		return nil
	case api.PostDownloadActionShutdown:
		return shutdownFn()
	default:
		return nil
	}
}
