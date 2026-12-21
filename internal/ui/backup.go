// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/locales"
)

const (
	backupFormatVersion  = 1
	taskBackupFileName   = "lgom-tasks.json"
	configBackupFileName = "lgom-config.json"
	// backupFileMaxBytes 防止误选超大文件时把整个文件读进内存。
	backupFileMaxBytes = 16 << 20
)

// taskBackupFile 是任务列表导出文件的顶层结构，version 用于后续兼容。
type taskBackupFile struct {
	Version    int               `json:"version"`
	ExportedAt time.Time         `json:"exported_at"`
	Tasks      []taskBackupEntry `json:"tasks"`
}

// taskBackupEntry 只保存重建任务所需的元数据，不带运行期进度与状态。
type taskBackupEntry struct {
	URL          string           `json:"url"`
	SavePath     string           `json:"save_path"`
	Protocol     api.ProtocolKind `json:"protocol,omitempty"`
	ChunkCount   int              `json:"chunk_count,omitempty"`
	MinChunkSize int64            `json:"min_chunk_size,omitempty"`
	Priority     int              `json:"priority,omitempty"`
	Mirrors      []string         `json:"mirrors,omitempty"`
	BTSequential bool             `json:"bt_sequential,omitempty"`
	BTFiles      []string         `json:"bt_files,omitempty"`
	BTTrackers   []string         `json:"bt_trackers,omitempty"`
	Auth         api.AuthOptions  `json:"auth"`
	// 定时计划同样属于任务元数据，导入时一并恢复。
	ScheduledStartAt time.Time `json:"scheduled_start_at,omitempty"`
	ScheduledStopAt  time.Time `json:"scheduled_stop_at,omitempty"`
	Group            string    `json:"group,omitempty"`
	DownloadLimitKiB int       `json:"download_limit_kib,omitempty"`
	UploadLimitKiB   int       `json:"upload_limit_kib,omitempty"`
}

// configBackupFile 是配置导出文件的顶层结构。
type configBackupFile struct {
	Version    int          `json:"version"`
	ExportedAt time.Time    `json:"exported_at"`
	Settings   api.Settings `json:"settings"`
}

func backupJSONFilter() mygo.FileFilter {
	return mygo.FileFilter{
		Name:       locales.BackupJSONFilter(),
		Extensions: []string{"json"},
		MIMETypes:  []string{"application/json"},
	}
}

func backupDefaultPath(name string) string {
	if dir := strings.TrimSpace(GlobalSettings.DefaultSaveDir); dir != "" {
		return filepath.Join(dir, name)
	}
	return name
}

func backupOpenDefaultPath() string {
	return strings.TrimSpace(GlobalSettings.DefaultSaveDir)
}

func backupTaskEntryFromTask(t *api.Task) taskBackupEntry {
	return taskBackupEntry{
		URL:              strings.TrimSpace(t.URL),
		SavePath:         t.SavePath,
		Protocol:         api.ProtocolKind(t.Protocol),
		ChunkCount:       t.ChunkCount,
		MinChunkSize:     t.MinChunkSize,
		Priority:         t.Priority,
		Mirrors:          append([]string(nil), t.Mirrors...),
		BTSequential:     t.BTSequential,
		BTFiles:          append([]string(nil), t.BTFiles...),
		BTTrackers:       append([]string(nil), t.BTTrackers...),
		Auth:             decodeTaskAuth(t.AuthData),
		ScheduledStartAt: t.ScheduledStartAt,
		ScheduledStopAt:  t.ScheduledStopAt,
		Group:            t.Group,
		DownloadLimitKiB: t.DownloadLimitKiB,
		UploadLimitKiB:   t.UploadLimitKiB,
	}
}

// encodeTaskBackup 把任务列表编码为带版本号的 JSON。
func encodeTaskBackup(tasks []*api.Task) ([]byte, error) {
	entries := make([]taskBackupEntry, 0, len(tasks))
	for _, t := range tasks {
		if t == nil || strings.TrimSpace(t.URL) == "" {
			continue
		}
		entries = append(entries, backupTaskEntryFromTask(t))
	}
	doc := taskBackupFile{
		Version:    backupFormatVersion,
		ExportedAt: time.Now().UTC(),
		Tasks:      entries,
	}
	return json.MarshalIndent(doc, "", "  ")
}

// decodeTaskBackup 解析并校验任务列表导出文件。
func decodeTaskBackup(data []byte) ([]taskBackupEntry, error) {
	var doc taskBackupFile
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode task backup: %w", err)
	}
	if doc.Version != backupFormatVersion {
		return nil, fmt.Errorf("unsupported task backup version: %d", doc.Version)
	}
	for i := range doc.Tasks {
		doc.Tasks[i].URL = strings.TrimSpace(doc.Tasks[i].URL)
		doc.Tasks[i].SavePath = strings.TrimSpace(doc.Tasks[i].SavePath)
		if doc.Tasks[i].URL == "" {
			return nil, fmt.Errorf("task backup entry %d: empty url", i)
		}
		if doc.Tasks[i].SavePath == "" {
			return nil, fmt.Errorf("task backup entry %d: empty save path", i)
		}
	}
	return doc.Tasks, nil
}

// encodeConfigBackup 把当前设置编码为带版本号的 JSON。
func encodeConfigBackup(s api.Settings) ([]byte, error) {
	doc := configBackupFile{
		Version:    backupFormatVersion,
		ExportedAt: time.Now().UTC(),
		Settings:   s,
	}
	return json.MarshalIndent(doc, "", "  ")
}

// decodeConfigBackup 解析并校验配置导出文件。
func decodeConfigBackup(data []byte) (api.Settings, error) {
	var doc configBackupFile
	if err := json.Unmarshal(data, &doc); err != nil {
		return api.Settings{}, fmt.Errorf("decode config backup: %w", err)
	}
	if doc.Version != backupFormatVersion {
		return api.Settings{}, fmt.Errorf("unsupported config backup version: %d", doc.Version)
	}
	return doc.Settings, nil
}

func readBackupFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > backupFileMaxBytes {
		return nil, fmt.Errorf("backup file is too large: %d bytes", info.Size())
	}
	return os.ReadFile(path)
}

// taskImportSummary 记录一次任务导入的统计与逐条失败原因。
type taskImportSummary struct {
	Imported int
	Skipped  int
	Failures []string
}

func (s taskImportSummary) message() string {
	msg := locales.SettingsImportTasksSummary(
		strconv.Itoa(s.Imported),
		strconv.Itoa(s.Skipped),
		strconv.Itoa(len(s.Failures)),
	)
	if len(s.Failures) > 0 {
		msg += "\n\n" + strings.Join(s.Failures, "\n")
	}
	return msg
}

// importTaskBackups 按导出条目逐条重建任务：同 URL（或同磁力 infohash）
// 的已存在任务跳过，新任务以「等待/暂停」语义加入而不自动开始下载。
func importTaskBackups(entries []taskBackupEntry, svc rpc.Client) (taskImportSummary, error) {
	if svc == nil {
		return taskImportSummary{}, errors.New("ui: nil rpc client")
	}
	existing, err := svc.List(api.FilterAll, api.SortCreatedAsc)
	if err != nil {
		return taskImportSummary{}, err
	}
	var sum taskImportSummary
	for _, e := range entries {
		if findDuplicateTask(existing, e.URL) != nil {
			sum.Skipped++
			continue
		}
		chunkCount := e.ChunkCount
		if chunkCount <= 0 {
			chunkCount = 4
		}
		input := api.AddTaskInput{
			URL:              e.URL,
			SavePath:         e.SavePath,
			Protocol:         e.Protocol,
			Auth:             e.Auth,
			ChunkCount:       chunkCount,
			MinChunkSize:     e.MinChunkSize,
			Priority:         e.Priority,
			Mirrors:          append([]string(nil), e.Mirrors...),
			BTSequential:     e.BTSequential,
			BTFiles:          append([]string(nil), e.BTFiles...),
			ScheduledStartAt: e.ScheduledStartAt,
			ScheduledStopAt:  e.ScheduledStopAt,
			Group:            e.Group,
			DownloadLimitKiB: e.DownloadLimitKiB,
			UploadLimitKiB:   e.UploadLimitKiB,
		}
		tk, err := svc.AddTask(input)
		if err != nil {
			sum.Failures = append(sum.Failures, fmt.Sprintf("%s: %v", e.URL, err))
			continue
		}
		sum.Imported++
		if tk != nil {
			if len(e.BTTrackers) > 0 {
				// AddTaskInput 没有任务级 tracker 字段，导入后通过
				// EditTask 补写；新任务尚未开始，允许编辑。
				if err := svc.EditTask(api.EditTaskParams{
					ID:               tk.ID,
					SavePath:         e.SavePath,
					ChunkCount:       chunkCount,
					Priority:         e.Priority,
					Mirrors:          append([]string(nil), e.Mirrors...),
					BTTrackers:       append([]string(nil), e.BTTrackers...),
					Auth:             e.Auth,
					ScheduledStartAt: e.ScheduledStartAt,
					ScheduledStopAt:  e.ScheduledStopAt,
					Group:            e.Group,
					DownloadLimitKiB: e.DownloadLimitKiB,
					UploadLimitKiB:   e.UploadLimitKiB,
				}); err != nil {
					sum.Failures = append(sum.Failures, fmt.Sprintf("%s: %v", e.URL, err))
				}
			}
			existing = append(existing, tk)
		}
	}
	return sum, nil
}

func ensureJSONExt(path string) string {
	if path == "" || strings.EqualFold(filepath.Ext(path), ".json") {
		return path
	}
	return path + ".json"
}

// exportTasksBackup 取回全部任务列表并写入用户选择的 JSON 文件。
func exportTasksBackup(svc rpc.Client, parent *mygo.Window) {
	if svc == nil {
		return
	}
	go func() {
		tasks, err := svc.List(api.FilterAll, api.SortCreatedAsc)
		if err != nil {
			showError(parent, err)
			return
		}
		data, err := encodeTaskBackup(tasks)
		if err != nil {
			showError(parent, err)
			return
		}
		path, err := saveFileDialog(mygo.SaveDialogOptions{
			Parent:      errorParent(parent),
			Title:       locales.SettingsExportTasksBtn(),
			DefaultPath: backupDefaultPath(taskBackupFileName),
			Filters:     []mygo.FileFilter{backupJSONFilter()},
		})
		if err != nil {
			showError(parent, err)
			return
		}
		if path == "" {
			return
		}
		if err := os.WriteFile(ensureJSONExt(path), data, 0o644); err != nil {
			showError(parent, err)
		}
	}()
}

// exportConfigBackup 把当前设置镜像写入用户选择的 JSON 文件。
func exportConfigBackup(parent *mygo.Window) {
	snapshot := GlobalSettings
	go func() {
		data, err := encodeConfigBackup(snapshot)
		if err != nil {
			showError(parent, err)
			return
		}
		path, err := saveFileDialog(mygo.SaveDialogOptions{
			Parent:      errorParent(parent),
			Title:       locales.SettingsExportConfigBtn(),
			DefaultPath: backupDefaultPath(configBackupFileName),
			Filters:     []mygo.FileFilter{backupJSONFilter()},
		})
		if err != nil {
			showError(parent, err)
			return
		}
		if path == "" {
			return
		}
		if err := os.WriteFile(ensureJSONExt(path), data, 0o644); err != nil {
			showError(parent, err)
		}
	}()
}

// importTasksBackup 选择任务列表 JSON 文件，确认后导入并刷新列表。
func importTasksBackup(svc rpc.Client, parent *mygo.Window, onChange func()) {
	if svc == nil {
		return
	}
	go func() {
		paths, err := openFileDialog(mygo.OpenDialogOptions{
			Parent:      errorParent(parent),
			Title:       locales.SettingsImportTasksBtn(),
			DefaultPath: backupOpenDefaultPath(),
			Filters:     []mygo.FileFilter{backupJSONFilter()},
		})
		if err != nil {
			showError(parent, err)
			return
		}
		if len(paths) == 0 {
			return
		}
		data, err := readBackupFile(paths[0])
		if err != nil {
			showError(parent, err)
			return
		}
		entries, err := decodeTaskBackup(data)
		if err != nil {
			showError(parent, err)
			return
		}
		postMain(func() {
			showConfirmDialog(parent,
				locales.SettingsImportTasksConfirmTitle(),
				locales.SettingsImportTasksConfirmMessage(strconv.Itoa(len(entries))),
				locales.SettingsImportTasksConfirmBtn(),
				func() {
					go func() {
						sum, err := importTaskBackups(entries, svc)
						postMain(func() {
							if onChange != nil {
								onChange()
							}
							if err != nil {
								showError(parent, err)
								return
							}
							showInfoDialog(parent, locales.SettingsImportTasksDoneTitle(), sum.message())
						})
					}()
				})
		})
	}()
}

// importConfigBackup 选择配置 JSON 文件，确认后覆盖当前设置并刷新界面。
func importConfigBackup(svc rpc.Client, parent *mygo.Window, onChange func(), onAfterImport func()) {
	if svc == nil {
		return
	}
	go func() {
		paths, err := openFileDialog(mygo.OpenDialogOptions{
			Parent:      errorParent(parent),
			Title:       locales.SettingsImportConfigBtn(),
			DefaultPath: backupOpenDefaultPath(),
			Filters:     []mygo.FileFilter{backupJSONFilter()},
		})
		if err != nil {
			showError(parent, err)
			return
		}
		if len(paths) == 0 {
			return
		}
		data, err := readBackupFile(paths[0])
		if err != nil {
			showError(parent, err)
			return
		}
		next, err := decodeConfigBackup(data)
		if err != nil {
			showError(parent, err)
			return
		}
		postMain(func() {
			showConfirmDialog(parent,
				locales.SettingsImportConfigConfirmTitle(),
				locales.SettingsImportConfigConfirmMessage(),
				locales.SettingsImportConfigConfirmBtn(),
				func() {
					go func() {
						err := svc.SaveSettings(next)
						postMain(func() {
							if err != nil {
								showError(parent, err)
								return
							}
							GlobalSettings = next
							if onChange != nil {
								onChange()
							}
							if onAfterImport != nil {
								onAfterImport()
							}
							showInfoDialog(parent, locales.SettingsImportConfigDoneTitle(), locales.SettingsImportConfigDoneMessage())
						})
					}()
				})
		})
	}()
}
