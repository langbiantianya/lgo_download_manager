// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/locales"
)

// editTaskForm 是「编辑任务」窗口的状态。
type editTaskForm struct {
	parent *mygo.Window
	svc    rpc.Client
	task   *api.Task
	win    *mygo.Window

	isBT       bool
	lockedPath bool

	scheduleStartEnabled bool
	scheduleStopEnabled  bool

	savePath      *ui.Signal[string]
	threads       *ui.Signal[string]
	priority      *ui.Signal[string]
	scheduleStart *taskScheduleInput
	scheduleStop  *taskScheduleInput
	group         *ui.Signal[string]
	downloadLimit *ui.Signal[string]
	uploadLimit   *ui.Signal[string]
	mirrors       *ui.Signal[string]
	trackers      *ui.Signal[string]
	userAgent     *ui.Signal[string]
	cookies       *ui.Signal[string]
	username      *ui.Signal[string]
	password      *ui.Signal[string]
	referer       *ui.Signal[string]
	headers       *ui.Signal[string]
	insecure      *ui.Signal[bool]

	showThreads  *ui.Signal[bool]
	showMirrors  *ui.Signal[bool]
	showTrackers *ui.Signal[bool]
	submitting   *ui.Signal[bool]
	submitLatch  atomic.Bool

	post func(func())
}

// taskEditLocked 报告保存路径/线程数是否锁定：任务正在运行、做种中或已有
// 下载进度时不允许修改，否则已有分片与 .part 文件会失去关联。
func taskEditLocked(t *api.Task) bool {
	if t == nil {
		return false
	}
	if t.Status == api.StatusDownloading || t.Status == api.StatusSeeding {
		return true
	}
	if t.Downloaded > 0 {
		return true
	}
	for _, n := range t.ChunkProgress {
		if n > 0 {
			return true
		}
	}
	return false
}

// taskEditScheduleStartAllowed 报告该状态下是否支持设置定时开始：与调度器
// 一致，只有等待中与暂停任务会响应定时开始。
func taskEditScheduleStartAllowed(status api.Status) bool {
	return status == api.StatusPending || status == api.StatusPaused
}

// taskEditScheduleStopAllowed 报告该状态下是否支持设置定时暂停：激活中或
// 等待/暂停（可被定时开始拉起）的任务有实际语义。
func taskEditScheduleStopAllowed(status api.Status) bool {
	switch status {
	case api.StatusPending, api.StatusDownloading, api.StatusPaused, api.StatusSeeding:
		return true
	default:
		return false
	}
}

// taskPriorityLabel 把 0/1/2 映射为当前语言的优先级标签。
func taskPriorityLabel(priority int) string {
	switch priority {
	case 2:
		return locales.AddTaskPriorityUrgent()
	case 1:
		return locales.AddTaskPriorityHigh()
	default:
		return locales.AddTaskPriorityNormal()
	}
}

// decodeTaskAuth 解析任务 AuthData（protocol.AuthOptions 的 JSON，
// 字段名为 PascalCase，ProxyMode 是整数枚举）为契约层结构。
func decodeTaskAuth(blob string) api.AuthOptions {
	if strings.TrimSpace(blob) == "" {
		return api.AuthOptions{}
	}
	var raw struct {
		Username           string          `json:"Username"`
		Password           string          `json:"Password"`
		UserAgent          string          `json:"UserAgent"`
		Cookies            string          `json:"Cookies"`
		Referer            string          `json:"Referer"`
		Headers            string          `json:"Headers"`
		FTPPassive         bool            `json:"FTPPassive"`
		InsecureSkipVerify bool            `json:"InsecureSkipVerify"`
		ProxyMode          json.RawMessage `json:"ProxyMode"`
		ProxyURL           string          `json:"ProxyURL"`
		ProxyBypass        string          `json:"ProxyBypass"`
		ProxyAutoConfigURL string          `json:"ProxyAutoConfigURL"`
	}
	if err := json.Unmarshal([]byte(blob), &raw); err != nil {
		return api.AuthOptions{}
	}
	mode := api.ProxyModeSystem
	if len(raw.ProxyMode) > 0 {
		var n int
		if err := json.Unmarshal(raw.ProxyMode, &n); err == nil {
			switch n {
			case 1:
				mode = api.ProxyModeDisabled
			case 2:
				mode = api.ProxyModeManual
			}
		} else {
			var modeText string
			if err := json.Unmarshal(raw.ProxyMode, &modeText); err == nil && modeText != "" {
				mode = api.ProxyMode(modeText)
			}
		}
	}
	return api.AuthOptions{
		Username:           raw.Username,
		Password:           raw.Password,
		UserAgent:          raw.UserAgent,
		Cookies:            raw.Cookies,
		Referer:            raw.Referer,
		Headers:            raw.Headers,
		FTPPassive:         raw.FTPPassive,
		InsecureSkipVerify: raw.InsecureSkipVerify,
		ProxyMode:          mode,
		ProxyURL:           raw.ProxyURL,
		ProxyBypass:        raw.ProxyBypass,
		ProxyAutoConfigURL: raw.ProxyAutoConfigURL,
	}
}

// buildEditTaskParams 把表单输入组装成 EditTask 参数。保留任务原有认证
// 中的其它字段，覆盖界面上可改的 UA/Cookies/认证头/TLS 选项；未改动的
// 原定时计划直接沿用，避免存量计划导致无法保存其它修改。
func buildEditTaskParams(t *api.Task, savePath, threads, priorityLabel, mirrors, trackers, ua, cookies, username, password, referer, headers, scheduleStart, scheduleStop, group, downloadLimit, uploadLimit string, insecure bool) (api.EditTaskParams, error) {
	if t == nil {
		return api.EditTaskParams{}, errors.New("ui: nil task")
	}
	savePath = strings.TrimSpace(savePath)
	if savePath == "" {
		return api.EditTaskParams{}, errors.New(locales.EditTaskEmptyPath())
	}
	isBT := isBittorrentTask(t)
	chunkCount := t.ChunkCount
	if !isBT {
		n, err := strconv.Atoi(strings.TrimSpace(threads))
		if err != nil || n <= 0 {
			return api.EditTaskParams{}, errors.New(locales.EditTaskThreadsInvalid())
		}
		chunkCount = n
	}
	var mirrorList []string
	if !isBT {
		mirrorList = parseMirrorURLs(mirrors)
	}
	var trackerList []string
	if isBT {
		trackerList = parseTrackerURLs(trackers)
	}
	startAt, stopAt, err := parseEditTaskSchedule(t, scheduleStart, scheduleStop, time.Now())
	if err != nil {
		return api.EditTaskParams{}, err
	}
	downloadLimitKiB, err := parseTaskLimitKiB(downloadLimit)
	if err != nil {
		return api.EditTaskParams{}, err
	}
	uploadLimitKiB, err := parseTaskLimitKiB(uploadLimit)
	if err != nil {
		return api.EditTaskParams{}, err
	}
	auth := decodeTaskAuth(t.AuthData)
	auth.UserAgent = ua
	auth.Cookies = cookies
	auth.Username = strings.TrimSpace(username)
	auth.Password = password
	auth.Referer = strings.TrimSpace(referer)
	auth.Headers = headers
	auth.InsecureSkipVerify = insecure
	return api.EditTaskParams{
		ID:               t.ID,
		SavePath:         savePath,
		ChunkCount:       chunkCount,
		Priority:         addTaskPriorityValue(priorityLabel),
		Mirrors:          mirrorList,
		BTTrackers:       trackerList,
		Auth:             auth,
		ScheduledStartAt: startAt,
		ScheduledStopAt:  stopAt,
		Group:            strings.TrimSpace(group),
		DownloadLimitKiB: downloadLimitKiB,
		UploadLimitKiB:   uploadLimitKiB,
	}, nil
}

// parseTrackerURLs 解析任务级 tracker 输入框：支持换行/逗号/空白分隔并去重，
// 最终由服务端校验 tracker URL 是否合法。
func parseTrackerURLs(raw string) []string {
	return parseMirrorURLs(raw)
}

func newEditTaskForm(parent *mygo.Window, t *api.Task, svc rpc.Client) *editTaskForm {
	isBT := isBittorrentTask(t)
	auth := decodeTaskAuth(t.AuthData)
	now := time.Now()
	stopFallback := now.Add(2 * time.Hour)
	if !t.ScheduledStartAt.IsZero() {
		stopFallback = t.ScheduledStartAt.Local().Add(time.Hour)
	}
	scheduleStart := newTaskScheduleInput(t.ScheduledStartAt, now.Add(time.Hour))
	scheduleStop := newTaskScheduleInput(t.ScheduledStopAt, stopFallback)
	startEnabled := taskEditScheduleStartAllowed(t.Status)
	stopEnabled := taskEditScheduleStopAllowed(t.Status)
	scheduleStart.setDisabled(!startEnabled)
	scheduleStop.setDisabled(!stopEnabled)
	lockedPath := taskEditLocked(t)
	if !lockedPath && t.Status == api.StatusPending && svc != nil && svc.IsPreparing(t.ID) {
		lockedPath = true
	}
	return &editTaskForm{
		parent:               parent,
		svc:                  svc,
		task:                 t,
		isBT:                 isBT,
		lockedPath:           lockedPath,
		scheduleStartEnabled: startEnabled,
		scheduleStopEnabled:  stopEnabled,
		savePath:             ui.NewSignal(t.SavePath),
		threads:              ui.NewSignal(strconv.Itoa(t.ChunkCount)),
		priority:             ui.NewSignal(taskPriorityLabel(t.Priority)),
		scheduleStart:        scheduleStart,
		scheduleStop:         scheduleStop,
		group:                ui.NewSignal(t.Group),
		downloadLimit:        ui.NewSignal(strconv.Itoa(t.DownloadLimitKiB)),
		uploadLimit:          ui.NewSignal(strconv.Itoa(t.UploadLimitKiB)),
		mirrors:              ui.NewSignal(strings.Join(t.Mirrors, "\n")),
		trackers:             ui.NewSignal(strings.Join(t.BTTrackers, "\n")),
		userAgent:            ui.NewSignal(auth.UserAgent),
		cookies:              ui.NewSignal(auth.Cookies),
		username:             ui.NewSignal(auth.Username),
		password:             ui.NewSignal(auth.Password),
		referer:              ui.NewSignal(auth.Referer),
		headers:              ui.NewSignal(auth.Headers),
		insecure:             ui.NewSignal(auth.InsecureSkipVerify),
		showThreads:          ui.NewSignal(!isBT),
		showMirrors:          ui.NewSignal(!isBT),
		showTrackers:         ui.NewSignal(isBT),
		submitting:           ui.NewSignal(false),
		post:                 postMain,
	}
}

func (f *editTaskForm) view() {
	ui.Column().
		Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Padding(s.Pad(8, 12)), s.Gap(12))).
		Children(func() {
			ui.ScrollView().Style(s.Grow(1)).Children(func() {
				ui.Form(func() {
					pathLabel := locales.AddTaskSavePathLabel()
					if f.isBT {
						pathLabel = locales.AddTaskSaveDirLabel()
					}
					ui.Field(pathLabel, func() {
						ui.Row().Style(s.Gap(8)).Children(func() {
							ui.TextInput(f.savePath).
								OnSubmit(f.submit).
								Disabled(f.lockedPath).
								Style(s.Grow(1), s.MinWidth(240))
							ui.Button(locales.AddTaskBrowse()).
								OnClick(f.browse).
								Disabled(f.lockedPath)
						})
					}).Description(func() string {
						if f.lockedPath {
							return locales.EditTaskLockedHint()
						}
						return ""
					})

					ui.DynamicOn(f.showThreads.Get, func(show bool) {
						if !show {
							return
						}
						ui.Field(locales.EditTaskThreadsLabel(), func() {
							ui.TextInput(f.threads).Disabled(f.lockedPath)
						})
					})

					ui.Field(locales.AddTaskPriorityLabel(), func() {
						ui.Select(f.priority, []string{
							locales.AddTaskPriorityNormal(),
							locales.AddTaskPriorityHigh(),
							locales.AddTaskPriorityUrgent(),
						})
					})

					ui.Field(locales.AddTaskScheduleStartLabel(), func() {
						f.scheduleStart.view()
					}).Description(func() string {
						if !f.scheduleStartEnabled {
							return locales.EditTaskScheduleStartLockedHint()
						}
						return locales.AddTaskSchedulePickerHint()
					})
					ui.Field(locales.AddTaskScheduleStopLabel(), func() {
						f.scheduleStop.view()
					}).Description(func() string {
						if !f.scheduleStopEnabled {
							return locales.EditTaskScheduleStopLockedHint()
						}
						return ""
					})
					ui.Field(locales.AddTaskGroupLabel(), func() {
						ui.TextInput(f.group).
							Placeholder(locales.AddTaskGroupPlaceholder())
					})

					ui.Field(locales.AddTaskDownloadLimitLabel(), func() {
						ui.TextInput(f.downloadLimit).
							Placeholder(locales.AddTaskLimitPlaceholder())
					})
					ui.Field(locales.AddTaskUploadLimitLabel(), func() {
						ui.TextInput(f.uploadLimit).
							Placeholder(locales.AddTaskLimitPlaceholder())
					}).Description(func() string { return locales.AddTaskLimitHint() })

					ui.DynamicOn(f.showMirrors.Get, func(show bool) {
						if !show {
							return
						}
						ui.Field(locales.AddTaskMirrorsLabel(), func() {
							ui.TextArea(f.mirrors).
								Placeholder(locales.AddTaskMirrorsPlaceholder()).
								Lines(2, 4)
						})
					})

					ui.Field(locales.EditTaskUserAgentLabel(), func() {
						ui.TextInput(f.userAgent)
					})

					ui.Field(locales.EditTaskCookiesLabel(), func() {
						ui.TextArea(f.cookies).Lines(2, 4)
					})

					ui.Field(locales.TaskAuthUsernameLabel(), func() {
						ui.TextInput(f.username)
					})
					ui.Field(locales.TaskAuthPasswordLabel(), func() {
						ui.TextInput(f.password)
					})
					ui.Field(locales.TaskAuthRefererLabel(), func() {
						ui.TextInput(f.referer)
					})
					ui.Field(locales.TaskAuthHeadersLabel(), func() {
						ui.TextArea(f.headers).
							Placeholder(locales.TaskAuthHeadersPlaceholder()).
							Lines(2, 4)
					})
					ui.Field(locales.TaskAuthInsecureTLSLabel(), func() {
						ui.Switch(f.insecure, "")
					})
				})
			})

			ui.Row().Style(s.Justify(s.End), s.Gap(8)).Children(func() {
				ui.Button(locales.AddTaskCancel()).
					OnClick(f.close).
					Disabled(func() bool { return f.submitting.Get() })
				ui.PrimaryButton(locales.EditTaskSave()).
					OnClick(f.submit).
					Disabled(func() bool { return f.submitting.Get() })
			})
		})
}

func (f *editTaskForm) browse() {
	if f.lockedPath {
		return
	}
	cur := f.savePath.Peek()
	base := filepath.Base(cur)
	startDir := filepath.Dir(cur)
	if f.isBT {
		startDir = cur
	}
	if startDir == "" || startDir == "." {
		startDir = GlobalSettings.DefaultSaveDir
	}
	parent := f.parent
	go func() {
		paths, err := openFileDialog(mygo.OpenDialogOptions{
			Parent:            parent,
			Title:             locales.AddTaskBrowse(),
			DefaultPath:       startDir,
			Directory:         true,
			CreateDirectories: true,
		})
		if err != nil {
			showError(parent, err)
			return
		}
		if len(paths) == 0 {
			return
		}
		f.post(func() {
			if f.isBT {
				f.savePath.Set(paths[0])
				return
			}
			f.savePath.Set(filepath.Join(paths[0], base))
		})
	}()
}

func (f *editTaskForm) submit() {
	if !f.submitLatch.CompareAndSwap(false, true) {
		return
	}
	params, err := buildEditTaskParams(
		f.task,
		f.savePath.Peek(),
		f.threads.Peek(),
		f.priority.Peek(),
		f.mirrors.Peek(),
		f.trackers.Peek(),
		f.userAgent.Peek(),
		f.cookies.Peek(),
		strings.TrimSpace(f.username.Peek()),
		f.password.Peek(),
		strings.TrimSpace(f.referer.Peek()),
		f.headers.Peek(),
		f.scheduleStart.raw(),
		f.scheduleStop.raw(),
		f.group.Peek(),
		f.downloadLimit.Peek(),
		f.uploadLimit.Peek(),
		f.insecure.Peek(),
	)
	if err != nil {
		f.submitLatch.Store(false)
		showError(f.parent, err)
		return
	}
	f.submitting.Set(true)
	svc := f.svc
	go func() {
		err := svc.EditTask(params)
		f.post(func() {
			f.submitting.Set(false)
			f.submitLatch.Store(false)
			if err != nil {
				showError(f.parent, err)
				return
			}
			f.close()
		})
	}()
}

func (f *editTaskForm) close() {
	if f.win != nil {
		f.win.Close()
	}
}

// showEditTaskDialog 打开编辑任务窗口。
func showEditTaskDialog(t *api.Task, svc rpc.Client, parent *mygo.Window) *editTaskForm {
	if t == nil || svc == nil {
		return nil
	}
	f := newEditTaskForm(parent, t, svc)
	f.win = mygo.NewWindow(mygo.WindowOptions{
		Title:     locales.EditTaskTitle(),
		Width:     560,
		Height:    620,
		MinWidth:  460,
		MinHeight: 360,
		Parent:    parent,
		Content:   ui.View(f.view),
	})
	f.post = f.win.Update
	f.win.Show()
	return f
}
