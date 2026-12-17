// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"lgo_download_manager/internal/bittorrent"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
	"lgo_download_manager/internal/urlkind"
)

// torrentProbeFetchTimeout 限制「探测阶段顺手读取疑似种子响应」的时长。
// 正常 .torrent 只有几十 KB，30 秒足够；超时或超限都会安全回退普通下载。
const torrentProbeFetchTimeout = 30 * time.Second

// looksLikeTorrentResponse 判断探测结果是否给出了明确的 torrent 提示。
// 只认明确的 Content-Type、.torrent 文件名或重定向终点后缀；泛化的
// application/octet-stream 留给下载完成后的内容嗅探兜底。
func looksLikeTorrentResponse(caps *protocol.DriverCapabilities) bool {
	if caps == nil {
		return false
	}
	return urlkind.IsTorrentContentType(caps.ContentType) ||
		urlkind.LooksLikeTorrentName(caps.Filename) ||
		urlkind.LooksLikeTorrentName(caps.FinalURL)
}

// tryConvertProbeTorrent 在探测阶段识别并转换 HTTP 响应实际为种子文件的
// 任务。返回 true 表示任务已原地转成 BT 任务（DB、内存与事件都已更新），
// 调用方应立即释放 HTTP 准备槽位并返回。任何读取/解析/落库失败都只记录
// 日志并返回 false，让任务按普通 HTTP 继续下载。
func (s *Scheduler) tryConvertProbeTorrent(
	taskID string,
	tk *store.Task,
	driver protocol.ProtocolDriver,
	caps *protocol.DriverCapabilities,
	prepareCtx context.Context,
) bool {
	if tk == nil || !looksLikeTorrentResponse(caps) {
		return false
	}
	streamer, ok := driver.(protocol.FullBodyStreamer)
	if !ok {
		return false
	}
	fetchCtx, cancel := context.WithTimeout(prepareCtx, torrentProbeFetchTimeout)
	defer cancel()
	body, _, err := streamer.OpenFull(fetchCtx)
	if err != nil {
		if prepareCtx.Err() == nil {
			logging.Printf("scheduler: inspect torrent response for %s: %v", tk.ID, err)
		}
		return false
	}
	data, readErr := io.ReadAll(io.LimitReader(body, bittorrent.MaxTorrentFileSize+1))
	closeErr := body.Close()
	if readErr != nil {
		if prepareCtx.Err() == nil {
			logging.Printf("scheduler: read torrent response for %s: %v", tk.ID, readErr)
		}
		return false
	}
	if closeErr != nil && prepareCtx.Err() == nil {
		logging.Printf("scheduler: close torrent response for %s: %v", tk.ID, closeErr)
	}
	if len(data) > bittorrent.MaxTorrentFileSize {
		logging.Printf("scheduler: torrent response for %s exceeds %d bytes; keeping regular download",
			tk.ID, bittorrent.MaxTorrentFileSize)
		return false
	}
	parsed, err := bittorrent.ParseTorrentFile(data)
	if err != nil {
		logging.Printf("scheduler: response for %s looks like torrent but is invalid: %v", tk.ID, err)
		return false
	}
	if prepareCtx.Err() != nil {
		return false
	}

	saveDir := convertedTorrentDir(tk.SavePath, parsed.Name)
	status := store.TaskStatus.Pending
	if s.prepareCancelled(taskID) {
		status = store.TaskStatus.Paused
	}
	if err := s.st.ConvertTaskToBittorrent(tk.ID, saveDir, parsed.InfoBytes, data, status); err != nil {
		logging.Printf("scheduler: convert task %s to bittorrent: %v", tk.ID, err)
		return false
	}
	oldPart := tk.SavePath + ".part"
	if err := os.Remove(oldPart); err != nil && !os.IsNotExist(err) {
		logging.Printf("scheduler: remove stale partial torrent download %s: %v", oldPart, err)
	}
	applyConvertedTorrentTask(tk, saveDir, status)
	if status == store.TaskStatus.Pending && s.prepareCancelled(taskID) {
		s.pauseConvertedTorrentTask(tk)
	}
	s.publish(Event{Why: "updated", Task: tk.Clone()})
	return true
}

// tryConvertDownloadedTorrent 在普通任务完成落盘后检查文件是否为 .torrent。
// 只有体积在限制内且（扩展名或首字节 bencode 字典 d）可疑时才读取解析。
// 成功后在同一把 flush 互斥下完成 DB 原子转换、清除旧进度并删除刚下载
// 的种子文件；返回 true 时调用方应直接返回，由 goroutine 清理槽位后
// promotePending 按 BT 规则启动任务。
func (s *Scheduler) tryConvertDownloadedTorrent(tk *store.Task, rj *runningJob, ctx context.Context) bool {
	if tk == nil || tk.SavePath == "" {
		return false
	}
	info, err := os.Stat(tk.SavePath)
	if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > bittorrent.MaxTorrentFileSize {
		return false
	}
	hinted := urlkind.LooksLikeTorrentName(tk.SavePath)
	if !hinted {
		f, err := os.Open(tk.SavePath)
		if err != nil {
			return false
		}
		var head [1]byte
		n, readErr := io.ReadFull(f, head[:])
		_ = f.Close()
		if readErr != nil || n != 1 || head[0] != 'd' {
			return false
		}
	}
	data, err := os.ReadFile(tk.SavePath)
	if err != nil {
		logging.Printf("scheduler: read downloaded file for torrent check: %v", err)
		return false
	}
	parsed, err := bittorrent.ParseTorrentFile(data)
	if err != nil {
		if hinted {
			logging.Printf("scheduler: downloaded .torrent file %s is invalid; keeping it as a regular file: %v",
				tk.SavePath, err)
		}
		return false
	}

	oldPath := tk.SavePath
	saveDir := convertedTorrentDir(oldPath, parsed.Name)
	status := store.TaskStatus.Pending
	if ctx != nil && ctx.Err() != nil {
		status = store.TaskStatus.Paused
	}

	s.flushMu.Lock()
	if rj != nil {
		rj.dirtyMu.Lock()
		rj.dirty.Store(false)
		rj.dirtyMu.Unlock()
	}
	if err := s.st.ConvertTaskToBittorrent(tk.ID, saveDir, parsed.InfoBytes, data, status); err != nil {
		s.flushMu.Unlock()
		logging.Printf("scheduler: convert downloaded torrent task %s: %v", tk.ID, err)
		return false
	}
	if err := os.Remove(oldPath); err != nil && !os.IsNotExist(err) {
		logging.Printf("scheduler: remove converted torrent file %s: %v", oldPath, err)
	}
	applyConvertedTorrentTask(tk, saveDir, status)
	if status == store.TaskStatus.Pending && ctx != nil && ctx.Err() != nil {
		s.pauseConvertedTorrentTask(tk)
	}
	s.flushMu.Unlock()
	s.publish(Event{Why: "updated", Task: tk.Clone()})
	return true
}

// convertedTorrentDir 为转换后的 BT 任务挑选任务目录：沿用原保存路径的
// 父目录，用种子名作为目录名，并把原任务自身的文件/.part 视为可回收，
// 不因它们存在而误判冲突。
func convertedTorrentDir(oldSavePath, torrentName string) string {
	parent := filepath.Dir(oldSavePath)
	name := urlkind.SafeDirName(torrentName, "bt-task")
	oldPath := oldSavePath
	oldPart := oldSavePath + ".part"
	taken := func(p string) bool {
		if p == oldPath || p == oldPart {
			return false
		}
		_, err := os.Lstat(p)
		return err == nil
	}
	candidate := filepath.Join(parent, name)
	if !taken(candidate) && !taken(candidate+".part") {
		return candidate
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for n := 1; n < 10000; n++ {
		candidate = filepath.Join(parent, stem+"("+strconv.Itoa(n)+")"+ext)
		if !taken(candidate) && !taken(candidate+".part") {
			return candidate
		}
	}
	return filepath.Join(parent, name)
}

// applyConvertedTorrentTask 把转换结果写回内存任务快照，字段重置范围与
// store.ConvertTaskToBittorrent 的事务 SQL 保持一致。
func applyConvertedTorrentTask(tk *store.Task, saveDir string, status store.Status) {
	tk.Protocol = string(protocol.ProtoBT)
	tk.SavePath = saveDir
	tk.TotalSize = 0
	tk.Downloaded = 0
	tk.SupportRange = false
	tk.ETag = ""
	tk.LastModified = ""
	tk.DigestAlgorithm = ""
	tk.Digest = ""
	tk.IsAllocated = false
	tk.ChunkProgress = []int64{}
	tk.ChunkRanges = []int64{}
	tk.Status = status
	tk.ErrorMessage = ""
	tk.ErrorKind = ""
	tk.CompletedAt = time.Time{}
	tk.BTFile = ""
	tk.Mirrors = nil
	tk.BTSequential = false
	tk.BTFiles = nil
	tk.FinalURL = ""
	tk.ETASeconds = 0
	tk.ETALow = 0
	tk.ETAHigh = 0
	tk.UpdatedAt = time.Now().UTC()
}

// pauseConvertedTorrentTask 处理「转换与暂停并发」：任务已转成 BT 但用户
// 已请求暂停时，把状态从 Pending 改为 Paused，避免 promotePending 又把它
// 自动拉起来。
func (s *Scheduler) pauseConvertedTorrentTask(tk *store.Task) {
	if err := s.st.UpdateTaskProgress(tk.ID, 0, []int64{}, store.TaskStatus.Paused, ""); err != nil {
		logging.Printf("scheduler: pause converted torrent task %s: %v", tk.ID, err)
		return
	}
	tk.Status = store.TaskStatus.Paused
	tk.UpdatedAt = time.Now().UTC()
}
