// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"lgo_download_manager/internal/bittorrent"
	"lgo_download_manager/internal/engine"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/protocol"
	"lgo_download_manager/internal/store"
)

// btProgressEvery 是 BT 任务的进度采样周期。BT 的字节数由客户端在连接层
// 累加,采样过于频繁没有意义;1s 足够 UI 平滑刷新进度与速度。
const btProgressEvery = time.Second

// btMetadataLogEvery 是「等待元数据」日志的间隔:磁力链接长时间没有
// peer 时周期性记一条,便于区分「网络不通」与「卡死」。
const btMetadataLogEvery = 30 * time.Second

// btUploadPersistEvery 是下载期间累计上传量的落库间隔。BT 下载时也会
// 向 peer 上传已有的分片,这段上传量属于任务的历史,中途崩溃不能丢;
// 间隔太长会丢太多,太短则写库太频繁。
const btUploadPersistEvery = 15 * time.Second

// seedRotateCheckEvery 是做种轮换的检查周期。轮换间隔本身由设置
// BTSeedRotateMin(分钟)决定,这里只负责周期性检查是否到点,粒度无需太细。
const seedRotateCheckEvery = 15 * time.Second

// 做种轮换权重各因子的取值边界。每个因子都是「越大越优先」的正数,
// 夹取可以避免单一因子把权重压到 0 或拉到极端值。
const (
	seedColdMax    = 3.0  // coldFactor 的最大加成
	seedRatioMax   = 3.0  // ratioFactor 的最大加成
	seedSkipStep   = 0.5  // 每连续轮空一次增加的权重
	seedSkipCap    = 8    // 轮空计数参与加权的上限
	seedAgingMax   = 5.0  // agingFactor 的上限
	seedDemandMin  = 0.25 // 无人下载时的最低需求权重(不降到 0)
	seedDemandFull = 2.0  // 达到多少下载者时需求权重为 1
	seedForceBonus = 2.0  // 手动恢复做种的权重加成
)

// seedClock 与 seedRandFloat 可在测试中替换,使做种轮换不依赖真实时间与
// 真随机数。生产环境沿用 time.Now 与 math/rand 的全局源(并发安全)。
var (
	seedClock     = time.Now
	seedRandFloat = rand.Float64
)

// startSeedMonitor 可在测试中替换,避免用零值句柄启动真实分享率轮询。
// 在 init 中赋值以避开 monitor→dropSeedIf→promoteSeedQueue→本变量的
// 包级初始化环。
var startSeedMonitor func(s *Scheduler, taskID string, h *bittorrent.Handle, total int64)

func init() {
	startSeedMonitor = func(s *Scheduler, taskID string, h *bittorrent.Handle, total int64) {
		go s.monitorSeedRatio(taskID, h, total)
	}
}

// BittorrentConfigFrom 把持久化设置映射为 BT 客户端配置。
// 供引擎进程启动时与保存设置时调用。
func BittorrentConfigFrom(s store.Settings) bittorrent.Config {
	return bittorrent.Config{
		ListenPort:         s.BTPort,
		MaxPeersPerTorrent: s.EffectiveBTMaxPeers(),
		// BT 下载/上传限速不再来自独立的 BT 设置：BT 下载与 HTTP 任务
		// 共享全局下行预算，BT 上传使用独立的全局上行预算；调度器在
		// 每次带宽重算时通过每个种子的 Handle.SetLimits 下发分配额与
		// 单任务限速。这里保持 0（不限速），避免客户端首次构造时应用
		// 旧语义的独立限速。
		DownloadLimit:      0,
		UploadLimit:        0,
		EnableDHT:          s.BTDHT,
		EnablePEX:          s.BTPEX,
		SeedRatio:          s.BTSeedRatio,
		SeedTimeLimit:      time.Duration(s.BTSeedTimeLimitMin) * time.Minute,
		MaxSeeding:         s.EffectiveBTMaxSeeding(),
		MaxUploading:       s.EffectiveBTMaxUploading(),
		SeedRotateMin:      s.EffectiveBTSeedRotateMin(),
		SeedMinDwellMin:    s.EffectiveBTSeedMinDwellMin(),
		MaxConcurrentTasks: s.EffectiveBTMaxConcurrent(),
		ExtraTrackers:      SplitTrackers(s.BTTrackers),
		// 内存相关参数:设置层存 MiB/KiB/个数,这里换算成上游的字节数。
		MaxUnverifiedBytes:             int64(s.EffectiveBTMaxUnverifiedMiB()) << 20,
		MaxAllocPeerRequestDataPerConn: s.EffectiveBTMaxPeerReqKiB() << 10,
		TorrentPeersHighWater:          s.EffectiveBTPeersHighWater(),
		Encryption:                     s.BTEncryption,
		DisableHTTPTracker:             !s.BTHTTPTracker,
		DisableUDPTracker:              !s.BTUDPTracker,
		IPv6Mode:                       s.BTIPv6Mode,
		DisableLSD:                     !s.BTLocalDiscovery,
		DisableUTP:                     !s.BTUTP,
		EnableUPnP:                     s.BTUPnP,
		HTTPProxy:                      protocol.HTTPProxyFunc(),
		PeerProxy:                      protocol.PeerProxyFunc(),
	}
}

// SplitTrackers 把设置里的附加 tracker 串(逗号/分号/空白/换行分隔)
// 拆成列表,顺带过滤空项。
func SplitTrackers(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', ';', '\n', '\r', '\t', ' ':
			return true
		}
		return false
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// SetBittorrentConfig 应用最新的 BT 设置。没有 BT 任务时不会创建客户端;
// 已有客户端时限速立刻生效,端口/DHT/PEX 等构造期参数在客户端可安全重建
// (没有任务在跑)时立即生效,否则延后到最后一个任务结束。
func (s *Scheduler) SetBittorrentConfig(cfg bittorrent.Config) {
	s.btMu.Lock()
	m := s.bt
	s.btCfg = cfg
	s.btMu.Unlock()
	s.mu.Lock()
	s.btMaxConcurrent = cfg.MaxConcurrentTasks
	s.mu.Unlock()
	// 关闭做种时立即停止自动做种的句柄并把这些任务收尾为 Completed;
	// 手动恢复做种的任务不受分享率与做种开关影响，继续保留。
	// 分享率调小由各任务的监控 goroutine 在下一个采样周期读到新值后生效。
	s.rebalanceSeeds()
	if m != nil {
		m.ApplyConfig(cfg)
	}
	// BT 并发上限可能被调大,立即尝试提升排队的 Pending 任务。
	s.promotePending()
	// ApplyConfig 会按 Config 的初值重置客户端限速（这里是 0/不限速），
	// 立刻重算一次全局预算，把 BT 下载/上传额度写回客户端。
	s.rebalanceBandwidth()
}

// bittorrentClient 返回共享的 BT 客户端管理器,首次调用时按当前配置创建。
func (s *Scheduler) bittorrentClient() (*bittorrent.Manager, error) {
	s.btMu.Lock()
	defer s.btMu.Unlock()
	if s.bt != nil {
		return s.bt, nil
	}
	m, err := bittorrent.New(s.btCfg)
	if err != nil {
		return nil, err
	}
	s.bt = m
	return m, nil
}

// CloseBittorrent 关闭 BT 客户端(退出流程调用),所有种子连接随之断开。
func (s *Scheduler) CloseBittorrent() {
	s.btMu.Lock()
	m := s.bt
	s.bt = nil
	s.btMu.Unlock()
	// 先关闭做种句柄,让分享率监控 goroutine 收到 Done 后退出;
	// 再关闭客户端统一释放剩余连接。退出时保留任务的 Seeding 状态,
	// 下次引擎启动由 ResumeCompletedSeeds 继续做种。
	s.dropAllSeeds()
	if m != nil {
		if err := m.Close(); err != nil {
			logging.Printf("scheduler: close bittorrent client: %v", err)
		}
	}
}

// ---- BT 句柄登记表 ----

// registerBTHandle 把 BT 任务的句柄登记进详情查询表。
//
// 登记覆盖「下载中」与「做种中」两种状态:做种时任务状态为 Seeding,
// 客户端仍在为它上传,详情面板要能看到实时的上传速度与 peer 构成。
func (s *Scheduler) registerBTHandle(taskID string, h *bittorrent.Handle) {
	if taskID == "" || h == nil {
		return
	}
	s.btTasksMu.Lock()
	defer s.btTasksMu.Unlock()
	if s.btTasks == nil {
		s.btTasks = map[string]*bittorrent.Handle{}
	}
	s.btTasks[taskID] = h
}

// unregisterBTHandle 把句柄从详情查询表摘除。h 为 nil 表示无条件摘除;
// 否则只在登记的仍是同一个句柄时才摘,避免误删同一任务的新句柄。
func (s *Scheduler) unregisterBTHandle(taskID string, h *bittorrent.Handle) {
	s.btTasksMu.Lock()
	defer s.btTasksMu.Unlock()
	cur, ok := s.btTasks[taskID]
	if !ok {
		return
	}
	if h != nil && cur != h {
		return
	}
	delete(s.btTasks, taskID)
}

// ---- BT 上传量记账 ----
//
// BT 客户端只统计「本次会话」上传的字节数,重启或重新做种后这个数字会
// 从零开始。任务的累计上传量(= 分享率的分子)必须跨会话延续,否则:
//   - 分享率达标判定会在恢复做种后重新从 0 算,已经上传过的量作废;
//   - 详情面板的「已上传 / 分享率」在重启后归零,用户看到的是重置后的
//     计数而不是任务真实的累计值。
//
// 因此调度器为每个 BT 任务记一份「会话基数」:会话开始前任务已累计的
// 上传字节数(来自落库的 bt_uploaded)。累计上传量 = 基数 + 本次会话的
// 上传量,落库与展示都用这个口径。

// setBTUploadBase 记录任务本次会话开始前已累计的上传字节数。
//
// 基数只增不减:恢复做种时读到的持久化值可能比内存里的旧基数小
// (例如刚被别的路径写过库),用较大的那个更安全。
func (s *Scheduler) setBTUploadBase(taskID string, base int64) {
	if taskID == "" || base < 0 {
		return
	}
	s.btUploadMu.Lock()
	if s.btUploadBase == nil {
		s.btUploadBase = map[string]int64{}
	}
	if cur, ok := s.btUploadBase[taskID]; !ok || base > cur {
		s.btUploadBase[taskID] = base
	}
	s.btUploadMu.Unlock()
}

// btUploadBaseOf 返回任务本次会话开始前已累计的上传字节数。
func (s *Scheduler) btUploadBaseOf(taskID string) int64 {
	s.btUploadMu.Lock()
	defer s.btUploadMu.Unlock()
	return s.btUploadBase[taskID]
}

// clearBTUploadState 丢弃任务的上传量记账(重置或删除任务时调用)。
func (s *Scheduler) clearBTUploadState(taskID string) {
	s.btUploadMu.Lock()
	delete(s.btUploadBase, taskID)
	delete(s.btUploadedHigh, taskID)
	s.btUploadMu.Unlock()
}

// btCumulativeUploaded 返回任务的累计上传字节数:会话基数 + 本次客户端
// 会话已上传的字节。h 为 nil 时只返回基数。
func (s *Scheduler) btCumulativeUploaded(taskID string, h *bittorrent.Handle) int64 {
	base := s.btUploadBaseOf(taskID)
	if h == nil {
		return base
	}
	return base + h.UploadedData()
}

// ExportTorrent 返回 BT 任务可导出的 .torrent 字节。优先用活动句柄的
// 完整元数据，其次用落库缓存；本地/远程 .torrent 来源的任务尚未启动或
// 尚未缓存时再尝试读取原种子文件。磁力链接在元数据到达前返回错误。
func (s *Scheduler) ExportTorrent(ctx context.Context, taskID string) ([]byte, error) {
	if s.st == nil {
		return nil, fmt.Errorf("scheduler: store is not configured")
	}
	tk, err := s.st.GetTask(taskID)
	if err != nil {
		return nil, fmt.Errorf("scheduler: load task %s: %w", taskID, err)
	}
	if !IsBittorrentTask(tk) {
		return nil, fmt.Errorf("scheduler: task %s is not a bittorrent task", taskID)
	}
	s.btTasksMu.Lock()
	h := s.btTasks[taskID]
	s.btTasksMu.Unlock()
	if h != nil {
		if data := h.MetainfoBytes(); len(data) > 0 {
			return data, nil
		}
	}
	info, fullMeta, err := s.st.LoadTorrentMeta(taskID)
	if err != nil {
		return nil, fmt.Errorf("scheduler: load torrent meta: %w", err)
	}
	if len(info) > 0 || len(fullMeta) > 0 {
		if data, merr := bittorrent.MetainfoBytesFromStored(fullMeta, info); merr == nil {
			return data, nil
		} else {
			logging.Printf("scheduler: stored torrent meta unusable: %v", merr)
		}
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(tk.URL)), "magnet:") {
		if ctx == nil {
			ctx = context.Background()
		}
		octx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		data, ok, ferr := torrentFileBytes(octx, tk.URL)
		if ferr != nil {
			return nil, ferr
		}
		if ok && len(data) > 0 {
			norm, nerr := bittorrent.MetainfoBytesFromStored(data, nil)
			if nerr != nil {
				return nil, nerr
			}
			return norm, nil
		}
	}
	return nil, fmt.Errorf("scheduler: torrent metadata for task %s is not available yet", taskID)
}

// SetBTFiles 更新 BT 任务的选择性下载文件列表并立即应用到活动句柄。
// files 为空表示下载种子内全部文件；只允许修改尚未完成/做种的任务。
func (s *Scheduler) SetBTFiles(taskID string, files []string) error {
	if s == nil || s.st == nil {
		return errors.New("scheduler: unavailable")
	}
	normalized, err := normalizeBTFiles(files)
	if err != nil {
		return err
	}
	tk, err := s.st.GetTask(taskID)
	if err != nil {
		return fmt.Errorf("scheduler: %w", err)
	}
	if !IsBittorrentTask(tk) {
		return fmt.Errorf("scheduler: task %s is not a bittorrent task", taskID)
	}
	if tk.Status == store.TaskStatus.Completed || tk.Status == store.TaskStatus.Seeding {
		return errors.New("scheduler: cannot change file selection after completion")
	}
	s.btTasksMu.Lock()
	h := s.btTasks[taskID]
	s.btTasksMu.Unlock()
	if h == nil || h.Closed() {
		return fmt.Errorf("scheduler: bt task %s is not active", taskID)
	}
	if err := s.st.UpdateTaskBTFiles(taskID, normalized); err != nil {
		return fmt.Errorf("scheduler: persist bt files: %w", err)
	}
	if err := h.SetFilePriority(normalized); err != nil {
		return err
	}
	if fresh, ferr := s.st.GetTask(taskID); ferr == nil && fresh != nil {
		s.publish(Event{Why: "updated", Task: fresh.Clone()})
	}
	return nil
}

// BTTaskDetail 返回 BT 任务的实时详情快照(种子哈希、分片、上下行速度、
// peer 构成、tracker 与文件清单)。
//
// 这些数据是易变的(peer 数每秒都在变),刻意不进 store.Task——那是落库的
// 静态快照。任务已完成但句柄已关闭(分享率达标、关闭做种、程序重启)
// 时,回退到最后一次快照或按落库种子元数据重建,保证详情面板仍能看到
// BT 信息;其它未运行状态(未启动、已暂停)返回错误,UI 据此把面板切到
// 「会话已结束」。
func (s *Scheduler) BTTaskDetail(taskID string) (*bittorrent.Detail, error) {
	s.btTasksMu.Lock()
	h := s.btTasks[taskID]
	s.btTasksMu.Unlock()
	if h != nil {
		d := h.Detail()
		// 客户端统计只算本次会话:换成任务累计上传量(含会话基数),
		// 分享率才是「任务累计上传 / 已下载」而不是「本次会话上传」。
		d.Uploaded = s.btCumulativeUploaded(taskID, h)
		if detailHasInfo(&d) {
			s.rememberBTDetail(taskID, &d)
			return &d, nil
		}
		if !h.Closed() {
			return &d, nil
		}
	}
	if s.st != nil {
		if tk, err := s.st.GetTask(taskID); err == nil && tk != nil &&
			IsBittorrentTask(tk) &&
			(tk.Status == store.TaskStatus.Completed || tk.Status == store.TaskStatus.Seeding) {
			if d := s.completedBTDetail(taskID, tk); d != nil {
				return d, nil
			}
		}
	}
	return nil, fmt.Errorf("scheduler: bt task %s is not active", taskID)
}

// ---- BT 详情快照缓存与离线重建 ----

// cloneBTDetail 深拷贝一份详情快照,避免缓存与调用方/实时采样共享切片。
func cloneBTDetail(d *bittorrent.Detail) *bittorrent.Detail {
	if d == nil {
		return nil
	}
	c := *d
	c.PieceBuckets = append([]uint8(nil), d.PieceBuckets...)
	c.CompletePieceBuckets = append([]uint8(nil), d.CompletePieceBuckets...)
	c.Files = append([]bittorrent.FileProgress(nil), d.Files...)
	c.Trackers = append([]string(nil), d.Trackers...)
	c.TrackerStatuses = append([]bittorrent.TrackerStatus(nil), d.TrackerStatuses...)
	c.PeerList = append([]bittorrent.PeerInfo(nil), d.PeerList...)
	return &c
}

// detailHasInfo 判断详情快照是否包含可展示的种子信息(而不是空壳)。
func detailHasInfo(d *bittorrent.Detail) bool {
	return d != nil && (d.Name != "" || d.InfoHash != "" || d.Total > 0 || len(d.Files) > 0)
}

// rememberBTDetail 保存某任务最近一次有效的详情快照。
func (s *Scheduler) rememberBTDetail(taskID string, d *bittorrent.Detail) {
	if taskID == "" || !detailHasInfo(d) {
		return
	}
	c := cloneBTDetail(d)
	s.btDetailsMu.Lock()
	if s.btDetails == nil {
		s.btDetails = map[string]*bittorrent.Detail{}
	}
	s.btDetails[taskID] = c
	s.btDetailsMu.Unlock()
}

// rememberLiveBTDetail 在关闭句柄前把当前实时详情落进缓存。
func (s *Scheduler) rememberLiveBTDetail(taskID string, h *bittorrent.Handle) {
	if h == nil || h.Closed() {
		return
	}
	d := h.Detail()
	// 客户端统计只算本次会话:补上会话基数才是任务真正的累计上传量。
	d.Uploaded = s.btCumulativeUploaded(taskID, h)
	s.rememberBTDetail(taskID, &d)
}

// cachedBTDetail 返回缓存的详情副本;没有时返回 nil。
func (s *Scheduler) cachedBTDetail(taskID string) *bittorrent.Detail {
	s.btDetailsMu.Lock()
	defer s.btDetailsMu.Unlock()
	return cloneBTDetail(s.btDetails[taskID])
}

// forgetBTDetail 丢弃某任务的详情缓存(删除/取消任务时调用)。
// 顺带清掉上传量记账:任务都没了,会话基数与高水位留着只会挡住下一次
// 同 ID 任务的写库。
func (s *Scheduler) forgetBTDetail(taskID string) {
	s.btDetailsMu.Lock()
	delete(s.btDetails, taskID)
	s.btDetailsMu.Unlock()
	s.clearBTUploadState(taskID)
}

// completedBTDetail 为已完成但已无活动句柄的任务构造静态详情:优先用
// 最后一份实时快照,其次按落库的种子元数据与任务进度重建。
func (s *Scheduler) completedBTDetail(taskID string, tk *store.Task) *bittorrent.Detail {
	if d := s.cachedBTDetail(taskID); d != nil {
		// 缓存可能来自下载途中或做种中:任务已不再有活动句柄,速度归零、
		// 状态固定为已完成且不在做种。
		d.SpeedBPS = 0
		d.UploadBPS = 0
		d.Seeding = false
		d.Complete = true
		d.State = bittorrent.StateCompleted
		// 缓存里的上传量是缓存那一刻的累计值,库里记的是最新的累计值
		// (做种停止时才落库),取较大的那个。
		if tk != nil && tk.BTUploaded > d.Uploaded {
			d.Uploaded = tk.BTUploaded
		}
		return d
	}
	d := s.btDetailFromStore(tk)
	if d != nil {
		s.rememberBTDetail(taskID, d)
	}
	return d
}

// btDetailFromStore 用落库的种子元数据(taskID -> bt_metainfo)与任务进度
// 重建静态详情。已完成的 BT 任务因此即使没有活动句柄也能展示名称、
// 哈希、tracker、分片信息、分片热力图与文件清单。
func (s *Scheduler) btDetailFromStore(tk *store.Task) *bittorrent.Detail {
	if tk == nil || s.st == nil {
		return nil
	}
	d := &bittorrent.Detail{}
	info, fullMeta, err := s.st.LoadTorrentMeta(tk.ID)
	if err != nil {
		logging.Printf("scheduler: load bt meta for detail: %v", err)
	}
	if sum, perr := bittorrent.ParseStoredMeta(fullMeta, info); perr == nil {
		d.Name = sum.Name
		d.InfoHash = sum.InfoHash
		d.Trackers = sum.Trackers
		d.PieceLength = sum.PieceLength
		d.Pieces = sum.Pieces
		d.Total = sum.Total
		// 列出全部文件并标记选中状态;进度统计仍只累计选中的文件。
		allow := make(map[string]struct{}, len(tk.BTFiles))
		for _, f := range tk.BTFiles {
			rel := strings.TrimPrefix(strings.ReplaceAll(f, "\\", "/"), "./")
			allow[rel] = struct{}{}
		}
		progressIdx := 0
		for _, f := range sum.Files {
			rel := f.Path
			if d.Name != "" {
				rel = strings.TrimPrefix(f.Path, strings.TrimSuffix(d.Name, "/")+"/")
			}
			selected := len(allow) == 0
			if !selected {
				if _, ok := allow[rel]; ok {
					selected = true
				} else if _, ok2 := allow[f.Path]; ok2 {
					selected = true
				}
			}
			done := int64(0)
			if selected {
				if tk.Status == store.TaskStatus.Completed || tk.Status == store.TaskStatus.Seeding {
					done = f.Length
				} else if progressIdx < len(tk.ChunkProgress) {
					done = tk.ChunkProgress[progressIdx]
					if done < 0 {
						done = 0
					}
					if done > f.Length {
						done = f.Length
					}
				}
				progressIdx++
				d.Downloaded += done
			}
			d.Files = append(d.Files, bittorrent.FileProgress{
				Path:      f.Path,
				Length:    f.Length,
				Completed: done,
				Selected:  selected,
			})
		}
	}
	if d.Name == "" {
		d.Name = filepath.Base(tk.SavePath)
	}
	if tk.TotalSize > 0 {
		d.Total = tk.TotalSize
	}
	// 累计上传量来自落库的 bt_uploaded:没有活动句柄时(分享率达标、
	// 手动停止做种、程序重启)客户端统计不可用,分享率要靠它延续。
	d.Uploaded = tk.BTUploaded
	if tk.Status == store.TaskStatus.Completed || tk.Status == store.TaskStatus.Seeding {
		d.Complete = true
		d.State = bittorrent.StateCompleted
		if tk.TotalSize > 0 {
			d.Downloaded = tk.TotalSize
		} else if d.Downloaded == 0 && tk.Downloaded > 0 {
			d.Downloaded = tk.Downloaded
			d.Total = tk.Downloaded
		}
		d.PieceBuckets = bittorrent.CompleteBuckets(d.Pieces)
		d.CompletePieceBuckets = bittorrent.CompleteBuckets(d.Pieces)
	} else if d.Downloaded == 0 && tk.Downloaded > 0 {
		d.Downloaded = tk.Downloaded
	}
	if !detailHasInfo(d) {
		return nil
	}
	return d
}

// ---- 做种任务簿记 ----

// keepSeeding 把「已下载完成但按设置继续做种」的句柄登记下来:任务从此
// 不再占用并发槽位(状态为 Seeding),客户端保持上传,直到分享率达标、
// 关闭做种或用户删除任务。关闭做种时返回 false,调用方需要照常关闭句柄。
// 达到同时做种上限时,新完成的种子进入等待队列并暂停上传;已有种子
// 达到分享率释放名额后,队列按 FIFO 顺序接替上传。
func (s *Scheduler) keepSeeding(taskID string, h *bittorrent.Handle, total int64) bool {
	return s.keepSeedingFrom(taskID, h, total, 0)
}

// keepSeedingFrom 与 keepSeeding 相同,但允许带入本次进程启动前已经持久化
// 的累计上传量 baseUploaded,使重启后的做种接续原分享率判断。
func (s *Scheduler) keepSeedingFrom(taskID string, h *bittorrent.Handle, total, baseUploaded int64) bool {
	return s.keepSeedingMode(taskID, h, total, baseUploaded, false)
}

// keepSeedingMode 登记做种句柄。force 为 true 时表示用户手动恢复做种,
// 跳过分享率与做种开关检查,一直上传到用户手动停止。
func (s *Scheduler) keepSeedingMode(taskID string, h *bittorrent.Handle, total, baseUploaded int64, force bool) bool {
	return s.keepSeedingAt(taskID, h, total, baseUploaded, force, s.btSeedStartedAt(taskID))
}

// keepSeedingAt 与 keepSeedingMode 相同，但显式指定做种起始时间，便于
// 测试覆盖时间上限与跨重启计时。
func (s *Scheduler) keepSeedingAt(taskID string, h *bittorrent.Handle, total, baseUploaded int64, force bool, startedAt time.Time) bool {
	autoCap, totalCap, ratio, timeLimit := s.seedCaps()
	if total <= 0 {
		return false
	}
	if !force {
		if ratio <= 0 || seedRatioReached(baseUploaded+h.UploadedData(), total, ratio) {
			return false
		}
		if seedTimeLimitReached(startedAt, timeLimit) {
			return false
		}
	}
	// 会话基数同步给上传量记账:详情面板与分享率都用它做基数,恢复做种
	// 时带上库里已持久化的累计上传量,不会从零重新统计。
	s.setBTUploadBase(taskID, baseUploaded)

	s.seedsMu.Lock()
	if s.btSeeds == nil {
		s.btSeeds = map[string]*seedEntry{}
	}
	old := s.removeSeedLocked(taskID)
	downloadLimitKiB, uploadLimitKiB := 0, 0
	if s.st != nil {
		if tk, err := s.st.GetTask(taskID); err == nil && tk != nil {
			downloadLimitKiB = tk.DownloadLimitKiB
			uploadLimitKiB = tk.UploadLimitKiB
		}
	}
	entry := &seedEntry{
		handle: h, total: total, baseUploaded: baseUploaded, startedAt: startedAt, force: force,
		downloadLimitKiB: downloadLimitKiB, uploadLimitKiB: uploadLimitKiB,
	}
	s.btSeeds[taskID] = entry
	queued := !s.canUploadLocked(entry, autoCap, totalCap)
	if queued {
		h.DisallowUpload()
		s.btSeedQueue = append(s.btSeedQueue, taskID)
	} else {
		h.AllowUpload()
		entry.lastSelected = seedClock()
		s.btSeedOrder = append(s.btSeedOrder, taskID)
	}
	s.seedsMu.Unlock()
	if old != nil && old.handle != nil && old.handle != h {
		old.handle.Close()
	}
	// 监控 goroutine 在登记时启动一次(含排队种子),不随上传名额的
	// 升降反复启停:排队种子也要落库上传量、也要按时长上限收尾。
	// 同一句柄重复登记时复用已有监控,避免重复启动。
	if old == nil || old.handle != h {
		startSeedMonitor(s, taskID, h, total)
	}
	if queued {
		logging.Printf("scheduler: bt task %s queued for seeding (auto limit %d, upload limit %d)", taskID, autoCap, totalCap)
		s.notifySeedingChanged()
		return true
	}
	s.notifySeedingChanged()
	return true
}

// seedCaps 返回做种名额上限与做种策略:
//   - autoCap:   BTMaxSeeding, 自动做种(非 force)可占用的上传名额;
//   - totalCap:  BTMaxUploading, 同时上传的种子总数(含 force)。
//
// <=0 时退回默认值;MaxUploading 未配置时退回 autoCap。
func (s *Scheduler) seedCaps() (autoCap, totalCap int, ratio float64, timeLimit time.Duration) {
	s.btMu.Lock()
	ratio = s.btCfg.SeedRatio
	autoCap = s.btCfg.MaxSeeding
	totalCap = s.btCfg.MaxUploading
	timeLimit = s.btCfg.SeedTimeLimit
	s.btMu.Unlock()
	if autoCap <= 0 {
		autoCap = store.DefaultBTMaxSeeding
	}
	if totalCap <= 0 {
		totalCap = autoCap
	}
	return autoCap, totalCap, ratio, timeLimit
}

// countAutoSeedsLocked 统计给定集合里非 force 的种子数。调用方需持有 seedsMu。
func (s *Scheduler) countAutoSeedsLocked(ids []string) int {
	n := 0
	for _, id := range ids {
		if e := s.btSeeds[id]; e != nil && !e.force {
			n++
		}
	}
	return n
}

// canUploadLocked 判断种子能否获得一个上传名额。force 种子豁免自动做种
// 名额(autoCap),但仍受同时上传名额(totalCap)约束。调用方需持有 seedsMu。
func (s *Scheduler) canUploadLocked(e *seedEntry, autoCap, totalCap int) bool {
	if len(s.btSeedOrder) >= totalCap {
		return false
	}
	if e != nil && e.force {
		return true
	}
	return s.countAutoSeedsLocked(s.btSeedOrder) < autoCap
}

// seedRotationInterval 返回轮换间隔;<=0 表示关闭轮换(退回 FIFO)。
func (s *Scheduler) seedRotationInterval() time.Duration {
	s.btMu.Lock()
	m := s.btCfg.SeedRotateMin
	s.btMu.Unlock()
	if m <= 0 {
		return 0
	}
	return time.Duration(m) * time.Minute
}

// seedMinDwell 返回最短驻留时间;<=0 表示不保护。
func (s *Scheduler) seedMinDwell() time.Duration {
	s.btMu.Lock()
	m := s.btCfg.SeedMinDwellMin
	s.btMu.Unlock()
	if m <= 0 {
		return 0
	}
	return time.Duration(m) * time.Minute
}

// activeSeedingTaskIDs 返回当前真正在对外做种的任务(已获准上传,不含因
// 同时做种上限而排队等待的种子)。句柄已关闭的残留项不计入。
func (s *Scheduler) activeSeedingTaskIDs() map[string]struct{} {
	s.seedsMu.Lock()
	defer s.seedsMu.Unlock()
	ids := make(map[string]struct{}, len(s.btSeedOrder))
	for _, id := range s.btSeedOrder {
		e := s.btSeeds[id]
		if e == nil || e.handle == nil || e.handle.Closed() {
			continue
		}
		ids[id] = struct{}{}
	}
	return ids
}

// notifySeedingChanged 通知订阅者做种集合发生变化。任务状态事件已携带
// 最新的 Seeding/Completed 状态,这个无任务事件让缓存了做种集合的视图
// 仍能重新取数确认。
func (s *Scheduler) notifySeedingChanged() {
	s.publish(Event{Why: "seeding"})
	// 做种集合变化会改变 BT 上传预算的分摊对象，立即重算一次限速。
	s.rebalanceBandwidth()
}

// removeSeedLocked 从活动集合与等待队列中删除记录;调用方需持有 seedsMu。
// 返回值仅用于调用方在释放锁后关闭句柄。
func (s *Scheduler) removeSeedLocked(taskID string) *seedEntry {
	e := s.btSeeds[taskID]
	if e == nil {
		return nil
	}
	delete(s.btSeeds, taskID)
	s.btSeedOrder = removeString(s.btSeedOrder, taskID)
	s.btSeedQueue = removeString(s.btSeedQueue, taskID)
	return e
}

// removeString 返回去掉 target 后的新切片,避免调用方持有旧底层数组。
func removeString(list []string, target string) []string {
	out := list[:0]
	for _, s := range list {
		if s != target {
			out = append(out, s)
		}
	}
	return out
}

// seedRatioCheckEvery 是分享率采样周期。做种上传本身由客户端维护,
// 这里只读取累计上传字节,5s 的检查频率足够且不会增加明显开销。
const seedRatioCheckEvery = 5 * time.Second

// monitorSeedRatio 周期性检查累计上传量,达到当前分享率后停止做种。
// 每次采样都读取最新配置,因此用户在设置里调小分享率或关闭做种后
// 不需要重启任务。句柄被删除/替换时 Done 关闭,goroutine 自行退出。
func (s *Scheduler) monitorSeedRatio(taskID string, h *bittorrent.Handle, total int64) {
	if total <= 0 {
		return
	}
	ticker := time.NewTicker(seedRatioCheckEvery)
	defer ticker.Stop()
	for {
		select {
		case <-h.Done():
			return
		case <-ticker.C:
			// 句柄可能在进入本分支的同时被删除/替换;先确认仍存活再读统计。
			select {
			case <-h.Done():
				return
			default:
			}
			s.btMu.Lock()
			ratio := s.btCfg.SeedRatio
			timeLimit := s.btCfg.SeedTimeLimit
			s.btMu.Unlock()
			s.seedsMu.Lock()
			force := false
			var startedAt time.Time
			if e := s.btSeeds[taskID]; e != nil && e.handle == h {
				force = e.force
				startedAt = e.startedAt
			}
			s.seedsMu.Unlock()
			uploaded := s.seedUploadedBytes(taskID, h)
			s.persistBTUploaded(taskID, uploaded)
			if force {
				// 手动恢复做种：忽略分享率与做种开关，等待 StopSeeding 停止。
				continue
			}
			if ratio <= 0 {
				if s.dropSeedIf(taskID, h) {
					s.finishSeeding(taskID)
				}
				return
			}
			if seedRatioReached(uploaded, total, ratio) {
				if s.dropSeedIf(taskID, h) {
					logging.Printf("scheduler: bt task %s reached seed ratio %.2f; stopping seed", taskID, ratio)
					s.finishSeeding(taskID)
				}
				return
			}
			if seedTimeLimitReached(startedAt, timeLimit) {
				if s.dropSeedIf(taskID, h) {
					logging.Printf("scheduler: bt task %s reached seed time limit %s; stopping seed", taskID, timeLimit)
					s.finishSeeding(taskID)
				}
				return
			}
		}
	}
}

// seedRatioReached 判断上传量是否达到 total*ratio。ratio<=0 时不做种。
func seedRatioReached(uploaded, total int64, ratio float64) bool {
	return ratio > 0 && total > 0 && float64(uploaded) >= float64(total)*ratio
}

// seedTimeLimitReached 判断做种时长是否达到上限。limit<=0 或缺少起始
// 时间时视为不限制。
func seedTimeLimitReached(startedAt time.Time, limit time.Duration) bool {
	return limit > 0 && !startedAt.IsZero() && time.Since(startedAt) >= limit
}

// btSeedStartedAt 返回任务的做种起始时间：优先沿用落库的首次完成时间，
// 使做种时长上限跨重启仍然有效；缺失时以当前时刻起算。
func (s *Scheduler) btSeedStartedAt(taskID string) time.Time {
	if s != nil && s.st != nil && taskID != "" {
		if tk, err := s.st.GetTask(taskID); err == nil && tk != nil && !tk.CompletedAt.IsZero() {
			return tk.CompletedAt
		}
	}
	return time.Now()
}

// seedUploadedBytes 返回任务本次做种周期内的累计上传量(含重启前持久化
// 的基数)。句柄已被替换或不存在时只计算当前句柄本身的增量。
func (s *Scheduler) seedUploadedBytes(taskID string, h *bittorrent.Handle) int64 {
	s.seedsMu.Lock()
	base := int64(0)
	if e := s.btSeeds[taskID]; e != nil && e.handle == h {
		base = e.baseUploaded
	}
	s.seedsMu.Unlock()
	if h == nil {
		return base
	}
	return base + h.UploadedData()
}

// persistBTUploaded 把累计上传量写入任务表,重启后据此延续分享率判断。
//
// 只增不减:同一任务上更小的值一定是过期快照(例如恢复做种时读到的旧
// 任务行),写回去会把计数拉低——那正是「重置后再统计」。
func (s *Scheduler) persistBTUploaded(taskID string, uploaded int64) {
	if s.st == nil || taskID == "" || uploaded < 0 {
		return
	}
	s.btUploadMu.Lock()
	if prev, ok := s.btUploadedHigh[taskID]; ok && uploaded <= prev {
		s.btUploadMu.Unlock()
		return
	}
	if s.btUploadedHigh == nil {
		s.btUploadedHigh = map[string]int64{}
	}
	s.btUploadedHigh[taskID] = uploaded
	s.btUploadMu.Unlock()
	if err := s.st.UpdateTaskBTUploaded(taskID, uploaded); err != nil {
		logging.Printf("scheduler: persist bt uploaded bytes: %v", err)
	}
}

// dropSeedIf 仅在 taskID 仍指向 h 时停止做种,避免误关同一任务的新句柄。
func (s *Scheduler) dropSeedIf(taskID string, h *bittorrent.Handle) bool {
	s.seedsMu.Lock()
	e := s.btSeeds[taskID]
	if e == nil || e.handle != h {
		s.seedsMu.Unlock()
		return false
	}
	s.removeSeedLocked(taskID)
	s.seedsMu.Unlock()
	s.persistBTUploaded(taskID, e.baseUploaded+h.UploadedData())
	// 句柄即将关闭:先保存最后一份详情供面板继续展示,再从查询表摘除。
	s.rememberLiveBTDetail(taskID, h)
	s.unregisterBTHandle(taskID, h)
	h.Close()
	s.promoteSeedQueue()
	s.notifySeedingChanged()
	return true
}

// dropSeed 停止某个任务的做种(任务被删除/取消时调用)。
func (s *Scheduler) dropSeed(taskID string) {
	s.seedsMu.Lock()
	e := s.removeSeedLocked(taskID)
	s.seedsMu.Unlock()
	if e != nil && e.handle != nil {
		s.persistBTUploaded(taskID, e.baseUploaded+e.handle.UploadedData())
		s.unregisterBTHandle(taskID, e.handle)
		e.handle.Close()
	}
	promoted := s.promoteSeedQueue()
	if e != nil || promoted {
		s.notifySeedingChanged()
	}
}

// dropAllSeeds 停止所有做种句柄并返回被停止的任务 ID。退出流程只用它
// 释放句柄而保留 Seeding 状态;关闭做种时由 stopAllSeeds 负责收尾状态。
func (s *Scheduler) dropAllSeeds() []string {
	s.seedsMu.Lock()
	seeds := s.btSeeds
	s.btSeeds = map[string]*seedEntry{}
	s.btSeedOrder = nil
	s.btSeedQueue = nil
	s.seedsMu.Unlock()
	ids := make([]string, 0, len(seeds))
	for taskID, e := range seeds {
		ids = append(ids, taskID)
		if e != nil && e.handle != nil {
			s.persistBTUploaded(taskID, e.baseUploaded+e.handle.UploadedData())
			s.unregisterBTHandle(taskID, e.handle)
			e.handle.Close()
		}
	}
	if len(seeds) > 0 {
		s.notifySeedingChanged()
	}
	return ids
}

// stopAllSeeds 停止全部做种并把对应任务转为 Completed(关闭做种时调用)。
func (s *Scheduler) stopAllSeeds() {
	for _, taskID := range s.dropAllSeeds() {
		s.finishSeeding(taskID)
	}
}

// stopAutoSeeds 只停止自动做种的句柄并把对应任务转为 Completed，保留
// 用户手动恢复做种的强制种子。
func (s *Scheduler) stopAutoSeeds() {
	type stoppedSeed struct {
		taskID string
		entry  *seedEntry
	}
	var removed []stoppedSeed
	s.seedsMu.Lock()
	for taskID, e := range s.btSeeds {
		if e != nil && e.force {
			continue
		}
		s.removeSeedLocked(taskID)
		removed = append(removed, stoppedSeed{taskID: taskID, entry: e})
	}
	s.seedsMu.Unlock()
	for _, r := range removed {
		if r.entry != nil && r.entry.handle != nil {
			s.persistBTUploaded(r.taskID, r.entry.baseUploaded+r.entry.handle.UploadedData())
			s.rememberLiveBTDetail(r.taskID, r.entry.handle)
			s.unregisterBTHandle(r.taskID, r.entry.handle)
			r.entry.handle.Close()
		}
		s.finishSeeding(r.taskID)
	}
	if len(removed) > 0 {
		s.promoteSeedQueue()
		s.notifySeedingChanged()
	}
}

// finishSeeding 在做种结束后把任务从 Seeding 转为 Completed。条件更新
// 只匹配仍在 Seeding 的行,避免覆盖同一任务已被重置/暂停/删除后的状态。
func (s *Scheduler) finishSeeding(taskID string) bool {
	if s == nil || s.st == nil || taskID == "" {
		return false
	}
	changed, err := s.st.CompleteSeeding(taskID)
	if err != nil {
		logging.Printf("scheduler: bt mark completed after seeding %s: %v", taskID, err)
		return false
	}
	if !changed {
		return false
	}
	if tk, err := s.st.GetTask(taskID); err == nil && tk != nil {
		s.publish(Event{Why: "completed", Task: tk})
	}
	return true
}

// markTaskSeeding 把旧版本遗留的 Completed 做种任务转为持久化 Seeding
// 状态,使筛选、详情回退与重启恢复都能按状态识别。
func (s *Scheduler) markTaskSeeding(tk *store.Task) {
	if s == nil || s.st == nil || tk == nil || tk.Status == store.TaskStatus.Seeding {
		return
	}
	if err := s.st.UpdateTaskProgress(tk.ID, tk.Downloaded, tk.ChunkProgress, store.TaskStatus.Seeding, ""); err != nil {
		logging.Printf("scheduler: persist bt seeding status %s: %v", tk.ID, err)
		return
	}
	tk.Status = store.TaskStatus.Seeding
	if tk2, err := s.st.GetTask(tk.ID); err == nil && tk2 != nil {
		s.publish(Event{Why: "updated", Task: tk2})
	}
}

// promoteSeedQueue 在有名额时把等待队列中的种子提升为上传状态。
// 自动做种受 BTMaxSeeding 约束,force 种子豁免该约束但同样受
// BTMaxUploading 的同时上传名额约束。
// 监控 goroutine 在种子登记时就已经启动,这里不再重复启动。
// 返回值表示是否有等待中的种子被提升为上传状态(或到期的自动种子被移除)。
func (s *Scheduler) promoteSeedQueue() bool {
	autoCap, totalCap, ratio, timeLimit := s.seedCaps()

	type promoted struct {
		taskID string
		entry  *seedEntry
	}
	type dropped struct {
		taskID string
		entry  *seedEntry
	}
	var started []promoted
	var droppedAuto []dropped
	s.seedsMu.Lock()
	queue := s.btSeedQueue
	s.btSeedQueue = nil
	for _, taskID := range queue {
		e := s.btSeeds[taskID]
		if e == nil || e.handle == nil || e.handle.Closed() {
			// 已关闭的句柄既不能上传也不该占名额,直接摘除,避免轮换把它
			// 挪回等待队列后又被重新提升。
			s.removeSeedLocked(taskID)
			continue
		}
		if !e.force && (ratio <= 0 || seedTimeLimitReached(e.startedAt, timeLimit)) {
			s.removeSeedLocked(taskID)
			droppedAuto = append(droppedAuto, dropped{taskID: taskID, entry: e})
			continue
		}
		if !s.canUploadLocked(e, autoCap, totalCap) {
			s.btSeedQueue = append(s.btSeedQueue, taskID)
			continue
		}
		e.handle.AllowUpload()
		e.lastSelected = seedClock()
		e.skips = 0
		s.btSeedOrder = append(s.btSeedOrder, taskID)
		started = append(started, promoted{taskID: taskID, entry: e})
	}
	s.seedsMu.Unlock()
	for _, d := range droppedAuto {
		if d.entry != nil && d.entry.handle != nil {
			s.persistBTUploaded(d.taskID, d.entry.baseUploaded+d.entry.handle.UploadedData())
			s.rememberLiveBTDetail(d.taskID, d.entry.handle)
			s.unregisterBTHandle(d.taskID, d.entry.handle)
			d.entry.handle.Close()
		}
		s.finishSeeding(d.taskID)
	}
	return len(started) > 0 || len(droppedAuto) > 0
}

// rebalanceSeeds 在同时做种上限变化后调整活动集合:上限调小时把超出的
// 活动种子移入等待队列并暂停上传;调大时立即补位。关闭做种时先停止
// 所有自动种子，手动恢复的强制种子仍按上限参与调度。
//
// 两级上限:先按 BTMaxUploading 裁剪总上传名额(含 force),再按
// BTMaxSeeding 裁剪自动做种名额(force 不计入,也不会被这一级降级)。
func (s *Scheduler) rebalanceSeeds() {
	autoCap, totalCap, ratio, _ := s.seedCaps()
	if ratio <= 0 {
		s.stopAutoSeeds()
	}

	demoted := false
	s.seedsMu.Lock()
	for len(s.btSeedOrder) > totalCap {
		taskID := s.btSeedOrder[len(s.btSeedOrder)-1]
		s.btSeedOrder = s.btSeedOrder[:len(s.btSeedOrder)-1]
		if e := s.btSeeds[taskID]; e != nil && e.handle != nil {
			e.handle.DisallowUpload()
			// 从活动集合尾部往前移入时前插,保持等待队列按原活动顺序 FIFO。
			s.btSeedQueue = append([]string{taskID}, s.btSeedQueue...)
			demoted = true
		}
	}
	for s.countAutoSeedsLocked(s.btSeedOrder) > autoCap {
		idx := -1
		for i := len(s.btSeedOrder) - 1; i >= 0; i-- {
			if e := s.btSeeds[s.btSeedOrder[i]]; e != nil && !e.force {
				idx = i
				break
			}
		}
		if idx < 0 {
			break
		}
		taskID := s.btSeedOrder[idx]
		s.btSeedOrder = append(s.btSeedOrder[:idx], s.btSeedOrder[idx+1:]...)
		if e := s.btSeeds[taskID]; e != nil && e.handle != nil {
			e.handle.DisallowUpload()
			s.btSeedQueue = append([]string{taskID}, s.btSeedQueue...)
			demoted = true
		}
	}
	s.seedsMu.Unlock()
	promoted := s.promoteSeedQueue()
	if demoted || promoted {
		s.notifySeedingChanged()
	}
}

// maybeRotateSeeds 按 BTSeedRotateMin 的节拍触发做种上传名额的加权轮换。
// 轮换关闭(<=0)或没有种子时直接返回。
func (s *Scheduler) maybeRotateSeeds() {
	interval := s.seedRotationInterval()
	if interval <= 0 {
		return
	}
	now := seedClock()
	s.seedsMu.Lock()
	if len(s.btSeeds) == 0 {
		s.seedsMu.Unlock()
		return
	}
	if s.btSeedRotatedAt.IsZero() {
		// 首次只记录起点:等一个完整间隔后再轮换,避免启动后立刻重排。
		s.btSeedRotatedAt = now
		s.seedsMu.Unlock()
		return
	}
	if now.Sub(s.btSeedRotatedAt) < interval {
		s.seedsMu.Unlock()
		return
	}
	s.seedsMu.Unlock()
	s.rotateSeedsAt(now)
}

// rotateSeedsAt 执行一次加权轮换:在尊重最短驻留保护的前提下,按权重从
// 全部做种中重新选出不超过 BTMaxUploading 个上传名额(自动做种另受
// BTMaxSeeding 约束)。只切换 AllowUpload/DisallowUpload 与两个集合,
// 不动 btSeeds 里的句柄。
func (s *Scheduler) rotateSeedsAt(now time.Time) {
	autoCap, totalCap, _, _ := s.seedCaps()
	dwell := s.seedMinDwell()

	type seedCandidate struct {
		taskID string
		entry  *seedEntry
		key    float64
	}
	type seedSnapshot struct {
		taskID string
		entry  *seedEntry
	}

	// 1. 第一段:持锁只做纯内存操作,确定锁定集合与候选条目快照。读取
	//    Torrent.Stats() 会进入客户端内部锁,统一挪到锁外再做。
	s.seedsMu.Lock()
	s.btSeedRotatedAt = now
	if len(s.btSeeds) == 0 {
		s.seedsMu.Unlock()
		return
	}
	locked, _, _ := s.lockSeedSlotsLocked(now, dwell, autoCap, totalCap)
	snapshots := make([]seedSnapshot, 0, len(s.btSeeds))
	for id, e := range s.btSeeds {
		if e == nil || e.handle == nil || e.handle.Closed() {
			continue
		}
		if _, ok := locked[id]; ok {
			continue
		}
		snapshots = append(snapshots, seedSnapshot{taskID: id, entry: e})
	}
	s.seedsMu.Unlock()

	// 2. 锁外计算权重与 Efraimidis–Spirakis 抽样键:
	//    key = u^(1/w),u 为 (0,1] 的均匀随机数,权重越大 key 越接近 1。
	candidates := make([]seedCandidate, 0, len(snapshots))
	for _, snap := range snapshots {
		w := seedWeight(snap.entry)
		u := seedRandFloat()
		if u <= 0 {
			u = 1e-12
		}
		candidates = append(candidates, seedCandidate{
			taskID: snap.taskID, entry: snap.entry, key: math.Pow(u, 1/w),
		})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].key > candidates[j].key })

	// 3. 第二段:重新持锁,状态可能在锁外变化(晋升、登记、删除),
	//    重新计算锁定集合并剔除已失效的候选,再按 key 选名额。
	s.seedsMu.Lock()
	if len(s.btSeeds) == 0 {
		s.seedsMu.Unlock()
		return
	}
	locked, lockedAuto, lockedTotal := s.lockSeedSlotsLocked(now, dwell, autoCap, totalCap)
	valid := candidates[:0]
	for _, c := range candidates {
		e := s.btSeeds[c.taskID]
		if e == nil || e != c.entry || e.handle == nil || e.handle.Closed() {
			continue
		}
		if _, ok := locked[c.taskID]; ok {
			continue
		}
		valid = append(valid, c)
	}
	candidates = valid

	selected := make(map[string]struct{}, totalCap)
	for id := range locked {
		selected[id] = struct{}{}
	}
	autoCount, totalCount := lockedAuto, lockedTotal
	for _, c := range candidates {
		if totalCount >= totalCap {
			break
		}
		if !c.entry.force && autoCount >= autoCap {
			continue
		}
		selected[c.taskID] = struct{}{}
		totalCount++
		if !c.entry.force {
			autoCount++
		}
	}

	// 4. 对比新旧集合并生效:切换上传许可、更新轮空计数与入选时间。
	oldOrder := append([]string(nil), s.btSeedOrder...)
	newOrder := make([]string, 0, len(selected))
	inNewOrder := make(map[string]struct{}, len(selected))
	for _, id := range s.btSeedOrder {
		if _, ok := selected[id]; !ok {
			continue
		}
		if _, dup := inNewOrder[id]; dup {
			continue
		}
		newOrder = append(newOrder, id)
		inNewOrder[id] = struct{}{}
	}
	for _, c := range candidates {
		if _, ok := selected[c.taskID]; !ok {
			continue
		}
		if _, dup := inNewOrder[c.taskID]; dup {
			continue
		}
		newOrder = append(newOrder, c.taskID)
		inNewOrder[c.taskID] = struct{}{}
	}
	// 顺序变更会改变活跃集合的先后;只有集合本身变化才需要通知与重算预算。
	changed := !sameStringSet(oldOrder, newOrder)
	oldSet := stringSet(oldOrder)
	for id, e := range s.btSeeds {
		if e == nil || e.handle == nil || e.handle.Closed() {
			continue
		}
		_, wasActive := oldSet[id]
		_, nowActive := selected[id]
		if nowActive {
			if _, isLocked := locked[id]; !isLocked {
				e.lastSelected = now
			}
			e.skips = 0
			if !wasActive {
				e.handle.AllowUpload()
			}
		} else {
			e.skips++
			if wasActive {
				e.handle.DisallowUpload()
			}
		}
	}
	s.btSeedOrder = newOrder
	s.btSeedQueue = buildSeedQueue(s.btSeeds, s.btSeedQueue, oldOrder, selected)
	s.seedsMu.Unlock()
	if changed {
		s.notifySeedingChanged()
	}
}

// lockSeedSlotsLocked 计算最短驻留保护的锁定集合:当前在活动集合、且距
// 上次入选不足 dwell 的种子视为锁定,本拍不参与候选竞争。锁定同样受
// 名额约束,超额的不再锁定。调用方需持有 seedsMu。
func (s *Scheduler) lockSeedSlotsLocked(now time.Time, dwell time.Duration, autoCap, totalCap int) (locked map[string]struct{}, lockedAuto, lockedTotal int) {
	locked = make(map[string]struct{}, len(s.btSeedOrder))
	if dwell <= 0 {
		return locked, 0, 0
	}
	for _, id := range s.btSeedOrder {
		e := s.btSeeds[id]
		if e == nil || e.handle == nil || e.handle.Closed() || e.lastSelected.IsZero() {
			continue
		}
		if now.Sub(e.lastSelected) >= dwell {
			continue
		}
		if lockedTotal >= totalCap {
			break
		}
		if !e.force && lockedAuto >= autoCap {
			continue
		}
		locked[id] = struct{}{}
		lockedTotal++
		if !e.force {
			lockedAuto++
		}
	}
	return locked, lockedAuto, lockedTotal
}

// seedWeight 收集种子的实时指标并计算轮换权重。
func seedWeight(e *seedEntry) float64 {
	if e == nil {
		return 1
	}
	var stats bittorrent.SwarmStats
	var uploaded int64
	if e.handle != nil {
		stats = e.handle.SwarmStats()
		uploaded = e.baseUploaded + e.handle.UploadedData()
	} else {
		uploaded = e.baseUploaded
	}
	return seedWeightFrom(uploaded, e.total, stats, e.skips, e.force)
}

// seedWeightFrom 是权重计算的纯函数部分(便于单测覆盖各因子方向):
//
//	w = coldFactor × ratioFactor × agingFactor × demandFactor × forceBonus
//
// 各因子都夹到 [min,max],保证权重为正且不会因为单一因子被压到 0。
func seedWeightFrom(uploaded, total int64, stats bittorrent.SwarmStats, skips int, force bool) float64 {
	// coldFactor: swarm 中其它做种者越少越优先(我们是稀缺源时优先上传)。
	others := stats.ConnectedSeeders
	if others < 0 {
		others = 0
	}
	cold := clampSeedFloat(1+seedColdMax/(1+float64(others)), 1, 1+seedColdMax)

	// ratioFactor: 累计上传/总大小越低越优先。
	ratio := 0.0
	if total > 0 {
		ratio = float64(uploaded) / float64(total)
		if ratio < 0 {
			ratio = 0
		}
	}
	ratioF := clampSeedFloat(1+seedRatioMax/(1+ratio), 1, 1+seedRatioMax)

	// agingFactor: 连续轮空越多越优先(防饿死,计数值与结果都设上限)。
	if skips < 0 {
		skips = 0
	}
	if skips > seedSkipCap {
		skips = seedSkipCap
	}
	aging := clampSeedFloat(1+float64(skips)*seedSkipStep, 1, seedAgingMax)

	// demandFactor: 没有下载者时降权,但保留下限避免冷门种子被彻底饿死。
	leechers := stats.ActivePeers - stats.ConnectedSeeders
	if leechers < 0 {
		leechers = 0
	}
	demand := float64(leechers)
	if demand > seedDemandFull {
		demand = seedDemandFull
	}
	demandF := clampSeedFloat(seedDemandMin+(1-seedDemandMin)*demand/seedDemandFull, seedDemandMin, 1)

	w := cold * ratioF * aging * demandF
	if force {
		w *= seedForceBonus
	}
	if w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) {
		return 1
	}
	return w
}

// clampSeedFloat 把 v 夹到 [lo, hi]。
func clampSeedFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// stringSet 把切片转成集合,便于 O(1) 判断成员与比较。
func stringSet(ids []string) map[string]struct{} {
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out
}

// sameStringSet 判断两个切片包含的元素集合是否一致(忽略顺序与重复)。
func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := stringSet(a)
	if len(set) != len(b) {
		return false
	}
	for _, id := range b {
		if _, ok := set[id]; !ok {
			return false
		}
	}
	return true
}

// buildSeedQueue 构造落选种子的等待队列:优先保留原队列顺序,再补上
// 原活动集合里落选的,最后兜底纳入其余未入选种子,保证队列不丢不重。
func buildSeedQueue(seeds map[string]*seedEntry, oldQueue, oldOrder []string, selected map[string]struct{}) []string {
	queue := make([]string, 0, len(seeds))
	seen := make(map[string]struct{}, len(seeds))
	for _, list := range [][]string{oldQueue, oldOrder} {
		for _, id := range list {
			if _, ok := selected[id]; ok {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			if seeds[id] == nil {
				continue
			}
			seen[id] = struct{}{}
			queue = append(queue, id)
		}
	}
	for id := range seeds {
		if _, ok := selected[id]; ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		queue = append(queue, id)
	}
	return queue
}

// ---- 任务启动 ----

// startBittorrent 接管一个 BT 任务的启动并返回 true(会话由新 goroutine
// 负责关闭)。startAsync 在识别出 BT 协议后调用它。
//
// 与 HTTP 分片路径的差别:没有「探测 → 预分配 → 分片下载」三段,而是
// 「添加种子 → 等元数据 → 轮询进度 → 完成/失败」。
func (s *Scheduler) startBittorrent(taskID string, tk *store.Task, rj *runningJob, prepareCtx context.Context) bool {
	ctx, cancel := context.WithCancel(context.Background())
	// 准备阶段的取消(用户点了暂停)必须能立刻中断尚未建好的 BT 客户端。
	stopPrepare := context.AfterFunc(prepareCtx, cancel)
	s.refreshEditableSnapshot(tk)

	s.mu.Lock()
	if _, alive := s.jobs[taskID]; !alive {
		// 已被 Pause/Cancel/Delete 摘掉槽位:不要启动。
		s.mu.Unlock()
		stopPrepare()
		cancel()
		return false
	}
	rj.task = tk
	rj.cancel = cancel
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer stopPrepare()
		defer cancel()

		rjRef := rj
		var (
			handle      *bittorrent.Handle
			seedingKept bool
		)
		// BT 下载期间也会向其他 peer 上传已有分片，关闭句柄前要把这段
		// 上传量累加持久化，避免暂停/失败/完成时丢失。
		uploadBase := tk.BTUploaded
		// 会话基数:本次会话开始前任务已累计的上传量(可能是续传时
		// 之前几次会话留下的)。展示与分享率都要用它做基数。
		s.setBTUploadBase(taskID, uploadBase)
		defer func() {
			s.mu.Lock()
			delete(s.jobs, taskID)
			s.mu.Unlock()
			// 未转交给做种簿记的句柄在这里摘除种子(下载中/暂停/失败)。
			if handle != nil && !seedingKept {
				if !handle.Closed() {
					s.persistBTUploaded(taskID, uploadBase+handle.UploadedData())
				}
				s.unregisterBTHandle(taskID, handle)
				handle.Close()
			}
			rjRef.sess.finish()
			s.promotePending()
			// BT 任务结束/暂停/失败后立即回收其带宽配额。
			s.rebalanceBandwidth()
		}()

		if s.prepareCancelled(taskID) {
			s.abortPrepare(taskID, tk)
			return
		}
		client, err := s.bittorrentClient()
		if err != nil {
			s.fail(tk, err)
			s.releaseSlot(taskID)
			return
		}
		handle, err = s.addBittorrentTorrent(ctx, client, tk)
		if err != nil {
			if ctx.Err() != nil {
				// 用户已经暂停/删除:按「准备阶段被取消」收尾。
				s.abortPrepare(taskID, tk)
				return
			}
			s.fail(tk, err)
			s.releaseSlot(taskID)
			return
		}
		// 透传任务级 BT 选项，再开始下载：元数据可能还没到（磁力链接），
		// Handle 会先记录选项，等 info 就绪后统一生效。
		if tk.BTSequential {
			handle.SetSequential(true)
		}
		if len(tk.BTFiles) > 0 {
			if err := handle.SetFilePriority(tk.BTFiles); err != nil {
				logging.Printf("scheduler: bt set file selection: %v", err)
			}
		}
		// 磁盘空间预检：元数据已在（.torrent / 缓存 info）时立即检查；
		// 磁力链接要等 runBittorrent 拿到元数据后再补一次。
		diskChecked := false
		if snap := handle.Snapshot(); snap.Total > 0 {
			if err := s.preflightBittorrentDisk(tk, snap); err != nil {
				// 先关闭句柄再释放 slot，避免同 infohash 的等待任务立即启动
				// 时撞上 ErrAlreadyAdded，或短暂超过 BT 并发上限。
				s.persistBTUploaded(taskID, uploadBase+handle.UploadedData())
				handle.Close()
				s.fail(tk, err)
				s.releaseSlot(taskID)
				return
			}
			diskChecked = true
		}
		// 请求下载全部内容。磁力链接的元数据可能还没到,这一步会在
		// 元数据就绪后再标记分片(见 bittorrent.Handle.StartDownloading)。
		handle.StartDownloading()
		// 登记句柄:「任务详情」窗口靠它查实时 BT 状态(peer 数、上下行
		// 速度、做种情况)——这些数据不进 store.Task,那是落库的静态快照。
		s.registerBTHandle(taskID, handle)

		rjRef.dirtyMu.Lock()
		rjRef.status = store.TaskStatus.Downloading
		tk.Status = store.TaskStatus.Downloading
		started := tk.Clone()
		rjRef.dirtyMu.Unlock()
		if werr := s.st.UpdateTaskProgress(tk.ID, tk.Downloaded, tk.ChunkProgress, store.TaskStatus.Downloading, ""); werr != nil {
			logging.Printf("scheduler: bt mark downloading: %v", werr)
		}
		s.publish(Event{Why: "started", Task: started})
		// BT 任务开始时立即按预算分配一次，不等首个刷盘节拍。
		s.rebalanceBandwidth()

		s.runBittorrent(ctx, taskID, tk, rjRef, handle, &seedingKept, uploadBase, diskChecked)
	}()
	return true
}

// preflightBittorrentDisk 在 BT 数据写入前检查任务目录所在磁盘的剩余
// 空间，与 HTTP 路径的 checkAvailableDiskSpace 对齐。required 取
// 「种子总大小 - 已落盘字节」：已完成的片段不需要重新占用空间。
func (s *Scheduler) preflightBittorrentDisk(tk *store.Task, snap bittorrent.Snapshot) error {
	required := snap.Total - snap.Downloaded
	if required <= 0 {
		return nil
	}
	// checkAvailableDiskSpace 取 filepath.Dir(path) 作为检查目录；传入
	// 任务目录下的占位路径，正好检查任务目录自身（不存在时向上找父目录）。
	return checkAvailableDiskSpace(filepath.Join(tk.SavePath, ".bt-disk-check"), required)
}

// runBittorrent 是 BT 任务的进度循环:缓存元数据 → 周期采样 → 完成/暂停。
func (s *Scheduler) runBittorrent(
	ctx context.Context,
	taskID string,
	tk *store.Task,
	rj *runningJob,
	handle *bittorrent.Handle,
	seedingKept *bool,
	uploadBase int64,
	diskChecked bool,
) {
	metaSaved := false
	ticker := time.NewTicker(btProgressEvery)
	defer ticker.Stop()
	// 磁力链接在找不到持有元数据的 peer 时会长时间停在「等待元数据」,
	// 周期性记一条日志便于排障(说明这是网络/DHT 问题,不是卡死)。
	nextMetaLog := time.Now().Add(btMetadataLogEvery)
	// 下载期间的上传量定期落库:进程被杀/崩溃时这段上传量不会丢,
	// 之后恢复做种的分享率能从这里继续(而不是从头算)。
	lastUploadPersist := time.Now()

	for {
		select {
		case <-ctx.Done():
			// 暂停/取消:与引擎路径语义一致——落盘最新进度并标记 Paused,
			// 数据留在磁盘上供续传;种子由 goroutine 的 defer 摘除。
			s.markStatusFromJob(taskID, store.TaskStatus.Paused, rj)
			return
		case <-ticker.C:
		}

		snap := handle.Snapshot()
		// 磁力链接在元数据到达前不知道总大小；拿到后补一次磁盘空间预检，
		// 不足时立即失败，避免下载到一半才因磁盘写满反复报错。
		if !diskChecked && snap.Total > 0 {
			if err := s.preflightBittorrentDisk(tk, snap); err != nil {
				s.persistBTUploaded(taskID, uploadBase+handle.UploadedData())
				handle.Close()
				s.fail(tk, err)
				s.releaseSlot(taskID)
				return
			}
			diskChecked = true
		}
		if !metaSaved && len(snap.Files) == 0 && time.Now().After(nextMetaLog) {
			logging.Printf("scheduler: bt task %s waiting for metadata (peers=%d)", taskID, snap.Peers)
			nextMetaLog = time.Now().Add(btMetadataLogEvery)
		}
		// 元数据到手后缓存 info 字典:后续恢复不必再依赖 DHT/tracker
		// (离线、tracker 全挂也能续传)。顺带记下单文件种子的文件名,
		// 让 UI 的「打开文件」按钮能直接定位到完成后的文件。
		if !metaSaved && len(snap.Files) > 0 {
			if info := handle.InfoBytes(); len(info) > 0 {
				meta := handle.MetainfoBytes()
				if err := s.st.SaveTorrentMeta(taskID, info, meta); err != nil {
					logging.Printf("scheduler: cache torrent metainfo: %v", err)
				}
				// 首次拿到元数据即落盘总大小与分块布局：暂停/退出后重新
				// 打开任务列表或恢复时，进度条与分块热力图才有可用的区间。
				if snap.Total > 0 {
					if err := s.st.UpdateTaskMeta(taskID, snap.Total, false, tk.IsAllocated, len(snap.Files)); err != nil {
						logging.Printf("scheduler: bt update meta: %v", err)
					}
					ranges := btChunkRanges(snap.Files)
					if err := s.st.UpdateTaskChunkRanges(taskID, ranges); err != nil {
						logging.Printf("scheduler: bt update chunk ranges: %v", err)
					}
					rj.dirtyMu.Lock()
					if rj.task != nil {
						rj.task.TotalSize = snap.Total
						rj.task.ChunkRanges = ranges
					}
					rj.dirtyMu.Unlock()
				}
				rel := ""
				if len(snap.Files) == 1 {
					rel = snap.Files[0].Path
				}
				if err := s.st.UpdateTaskBTFile(taskID, rel); err != nil {
					logging.Printf("scheduler: record bt file: %v", err)
				}
				rj.dirtyMu.Lock()
				if rj.task != nil {
					rj.task.BTFile = rel
				}
				rj.dirtyMu.Unlock()
				metaSaved = true
			}
		}
		if snap.Total > 0 && snap.Complete {
			s.completeBittorrent(taskID, tk, rj, handle, snap, seedingKept, uploadBase)
			return
		}
		if time.Since(lastUploadPersist) >= btUploadPersistEvery {
			lastUploadPersist = time.Now()
			s.persistBTUploaded(taskID, uploadBase+handle.UploadedData())
		}
		s.markBittorrentProgress(taskID, rj, snap)
	}
}

// markBittorrentProgress 把一次 BT 采样写入任务快照并广播进度事件。
// 与 markProgress 一样只更新内存快照(dirty 标记),落库交给 2s 的 flushAll。
func (s *Scheduler) markBittorrentProgress(taskID string, rj *runningJob, snap bittorrent.Snapshot) {
	if rj == nil {
		return
	}
	progress := btChunkProgress(snap.Files)
	ranges := btChunkRanges(snap.Files)
	notify := s.hasSubscribers()
	rj.dirtyMu.Lock()
	rj.dirty.Store(true)
	rj.status = store.TaskStatus.Downloading
	rj.lastSnapshot = engine.Progress{
		TaskID:          taskID,
		TotalSize:       snap.Total,
		DownloadedBytes: snap.Downloaded,
		SpeedBPS:        snap.SpeedBPS,
	}
	if rj.task == nil {
		rj.dirty.Store(false)
		rj.dirtyMu.Unlock()
		return
	}
	if snap.Total > 0 {
		rj.task.TotalSize = snap.Total
	}
	rj.task.Downloaded = snap.Downloaded
	rj.task.Status = store.TaskStatus.Downloading
	rj.task.ChunkRanges = ranges
	rj.task.ChunkProgress = progress
	var clone *store.Task
	if notify {
		clone = rj.task.Clone()
	}
	rj.dirtyMu.Unlock()
	if clone != nil {
		s.publish(Event{Why: "progress", Task: clone, SpeedBPS: snap.SpeedBPS})
	}
}

// completeBittorrent 收尾一个下载完成的 BT 任务:落盘终态、发布完成事件,
// 并按设置决定是否继续做种。
func (s *Scheduler) completeBittorrent(
	taskID string,
	tk *store.Task,
	rj *runningJob,
	handle *bittorrent.Handle,
	snap bittorrent.Snapshot,
	seedingKept *bool,
	uploadBase int64,
) {
	progress := btChunkProgress(snap.Files)
	ranges := btChunkRanges(snap.Files)
	if err := s.st.UpdateTaskMeta(taskID, snap.Total, false, tk.IsAllocated, len(snap.Files)); err != nil {
		logging.Printf("scheduler: bt update meta: %v", err)
	}
	if err := s.st.UpdateTaskChunkRanges(taskID, ranges); err != nil {
		logging.Printf("scheduler: bt update chunk ranges: %v", err)
	}
	// 下载期间已经上传的字节要计入累计上传量：持久化 uploadBase + 当前
	// 句柄上传量，并把它作为做种周期的基数传给 keepSeedingFrom，使初始
	// 分享率判断和后续监控都不会丢失或重复计算下载期上传。
	uploaded := uploadBase + handle.UploadedData()
	s.persistBTUploaded(taskID, uploaded)
	// 分享率未达标时任务进入 Seeding,直到分享率达标或关闭做种才转为
	// Completed;未开启做种或已达标的直接 Completed。
	s.btMu.Lock()
	ratio := s.btCfg.SeedRatio
	s.btMu.Unlock()
	finalStatus := store.TaskStatus.Completed
	if ratio > 0 && snap.Total > 0 && !seedRatioReached(uploaded, snap.Total, ratio) {
		finalStatus = store.TaskStatus.Seeding
	}
	if err := s.st.UpdateTaskProgress(taskID, snap.Downloaded, progress, finalStatus, ""); err != nil {
		logging.Printf("scheduler: bt mark completed (%s): %v", finalStatus, err)
	}
	if rj != nil {
		rj.dirtyMu.Lock()
		if rj.task != nil {
			rj.task.Downloaded = snap.Downloaded
			rj.task.TotalSize = snap.Total
			rj.task.ChunkProgress = progress
			rj.task.ChunkRanges = ranges
			rj.task.Status = finalStatus
		}
		rj.dirtyMu.Unlock()
	}
	if tk2, err := s.st.GetTask(taskID); err == nil {
		s.publish(Event{Why: "completed", Task: tk2})
	}
	// 保存一份最终详情:即使随后因不做种/分享率达标而关闭句柄,详情面板
	// 仍能显示完整的种子信息。
	s.rememberLiveBTDetail(taskID, handle)
	// 做种:任务状态为 Seeding、槽位即将释放,客户端继续保持该种子上传。
	// 句柄因此不在 defer 里摘除,而是登记到 btSeeds,等分享率达标、删除
	// 任务或退出时停止。是否做种由设置里的分享率决定(keepSeedingFrom
	// 内部判断),不能用上游 Seeding() 代替——它只表示「愿意上传」。
	if s.keepSeedingFrom(taskID, handle, snap.Total, uploadBase) {
		*seedingKept = true
		if finalStatus != store.TaskStatus.Seeding {
			// 判定与登记之间设置刚好打开做种:补写 Seeding 状态。
			if err := s.st.UpdateTaskProgress(taskID, snap.Downloaded, progress, store.TaskStatus.Seeding, ""); err == nil {
				if tk2, gerr := s.st.GetTask(taskID); gerr == nil && tk2 != nil {
					s.publish(Event{Why: "seeding", Task: tk2})
				}
			}
		}
		logging.Printf("scheduler: bt task %s completed, seeding registered", taskID)
	} else {
		if finalStatus == store.TaskStatus.Seeding {
			// 判定与登记之间关闭了做种:保持状态与实际一致。
			s.finishSeeding(taskID)
		}
		logging.Printf("scheduler: bt task %s completed, seeding disabled", taskID)
	}
}

// PreviewBTFiles 在真正创建任务前预览 BT 源里的文件列表，供新建任务
// 弹窗勾选要下载的文件。
//
//   - .torrent（HTTP/HTTPS/本地路径）直接抓取并解析种子文件，不碰客户端；
//   - 磁力链接临时加入共享 BT 客户端等待元数据（不开始下载），拿到文件
//     表后立即关闭句柄并清理临时目录。期间不会创建任务、不写任务库。
//
// 调用方用 ctx 控制等待元数据的最长时间；失败（网络/DHT 无结果）由调用方
// 当作「无法预览」降级，不影响任务添加本身。
func (s *Scheduler) PreviewBTFiles(ctx context.Context, raw string) (string, []bittorrent.TorrentFileEntry, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil, fmt.Errorf("scheduler: empty bt source")
	}
	if !strings.HasPrefix(strings.ToLower(raw), "magnet:") {
		data, err := bittorrent.FetchTorrentFile(ctx, raw, protocol.HTTPProxyFunc())
		if err != nil {
			return "", nil, err
		}
		name, files, _, err := bittorrent.TorrentFileList(data)
		return name, files, err
	}
	client, err := s.bittorrentClient()
	if err != nil {
		return "", nil, err
	}
	tmp, err := os.MkdirTemp("", "lgdm-bt-preview-*")
	if err != nil {
		return "", nil, fmt.Errorf("scheduler: create bt preview dir: %w", err)
	}
	defer os.RemoveAll(tmp)
	h, err := client.AddMagnet(ctx, raw, tmp)
	if err != nil {
		return "", nil, err
	}
	defer h.Close()
	if err := h.WaitInfo(ctx); err != nil {
		return "", nil, err
	}
	name, files := h.TorrentFiles()
	return name, files, nil
}

// ResumeCompletedSeeds 在引擎启动时恢复已完成 BT 任务的做种上传。
// 自动做种受当前分享率与同时做种上限约束:分享率已达标、种子数据文件
// 缺失或元数据不可解析的任务会被跳过；手动恢复做种的任务忽略分享率与
// 做种开关，按同一同时做种上限参与排队。
func (s *Scheduler) ResumeCompletedSeeds() {
	if s == nil || s.st == nil {
		return
	}
	s.btMu.Lock()
	ratio := s.btCfg.SeedRatio
	timeLimit := s.btCfg.SeedTimeLimit
	s.btMu.Unlock()
	seeding, err := s.st.ListTasks(store.FilterSeeding, store.SortCreatedAsc)
	if err != nil {
		logging.Printf("scheduler: list seeding tasks for resume: %v", err)
		return
	}
	// 兼容旧版本:做种中的任务此前在库里仍是 Completed,也纳入恢复扫描。
	// 已明确结束过做种（手动停止、分享率达标或关闭做种）的 Completed
	// 任务不再自动恢复；手动恢复做种的任务除外。
	completed, cerr := s.st.ListTasks(store.FilterCompleted, store.SortCreatedAsc)
	if cerr != nil {
		logging.Printf("scheduler: list completed tasks for seeding resume: %v", cerr)
		completed = nil
	}
	tasks := append([]*store.Task{}, seeding...)
	for _, tk := range completed {
		if tk.BTForceSeeding || (ratio > 0 && !tk.BTSeedStopped) {
			tasks = append(tasks, tk)
		}
	}
	sort.SliceStable(tasks, func(i, j int) bool {
		ai, aj := tasks[i].CompletedAt, tasks[j].CompletedAt
		if !ai.Equal(aj) {
			if ai.IsZero() {
				return false
			}
			if aj.IsZero() {
				return true
			}
			return ai.Before(aj)
		}
		return tasks[i].CreatedAt.Before(tasks[j].CreatedAt)
	})
	skipTask := func(tk *store.Task) {
		if tk.Status == store.TaskStatus.Seeding {
			s.finishSeeding(tk.ID)
			return
		}
		if tk.BTForceSeeding || tk.BTSeedStopped {
			_ = s.st.UpdateTaskBTSeedingState(tk.ID, false, true)
		}
	}
	var client *bittorrent.Manager
	for _, tk := range tasks {
		forced := tk.BTForceSeeding
		if !forced {
			if ratio <= 0 || tk.BTSeedStopped {
				skipTask(tk)
				continue
			}
		}
		if !IsBittorrentTask(tk) || tk.TotalSize <= 0 {
			skipTask(tk)
			continue
		}
		if !forced && seedRatioReached(tk.BTUploaded, tk.TotalSize, ratio) {
			skipTask(tk)
			continue
		}
		if !forced && seedTimeLimitReached(tk.CompletedAt, timeLimit) {
			skipTask(tk)
			continue
		}
		if s.running(tk.ID) {
			continue
		}
		s.seedsMu.Lock()
		existing := s.btSeeds[tk.ID]
		alreadySeeding := existing != nil
		upgraded := false
		if alreadySeeding && forced && !existing.force {
			existing.force = true
			upgraded = true
		}
		s.seedsMu.Unlock()
		if alreadySeeding {
			if upgraded {
				_ = s.st.UpdateTaskBTSeedingState(tk.ID, true, false)
				s.promoteSeedQueue()
				s.notifySeedingChanged()
			}
			continue
		}
		if !s.completedBTFilesPresent(tk) {
			logging.Printf("scheduler: skip bt seed %s: downloaded files missing or changed", tk.ID)
			skipTask(tk)
			continue
		}
		if client == nil {
			var cerr error
			client, cerr = s.bittorrentClient()
			if cerr != nil {
				logging.Printf("scheduler: resume completed seeds: %v", cerr)
				return
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		h, aerr := s.addBittorrentTorrent(ctx, client, tk)
		cancel()
		if aerr != nil {
			logging.Printf("scheduler: resume bt seed %s: %v", tk.ID, aerr)
			skipTask(tk)
			continue
		}
		if len(tk.BTFiles) > 0 {
			if perr := h.SetFilePriority(tk.BTFiles); perr != nil {
				logging.Printf("scheduler: bt resume set file selection: %v", perr)
			}
		}
		snap := h.Snapshot()
		if !snap.Complete || snap.Total <= 0 {
			logging.Printf("scheduler: skip bt seed %s: data not complete on disk", tk.ID)
			h.Close()
			skipTask(tk)
			continue
		}
		s.registerBTHandle(tk.ID, h)
		if !s.keepSeedingMode(tk.ID, h, snap.Total, tk.BTUploaded, forced) {
			s.unregisterBTHandle(tk.ID, h)
			h.Close()
			skipTask(tk)
			continue
		}
		if forced {
			if err := s.st.UpdateTaskBTSeedingState(tk.ID, true, false); err != nil {
				logging.Printf("scheduler: persist bt forced seeding %s: %v", tk.ID, err)
			}
		}
		if tk.Status != store.TaskStatus.Seeding {
			s.markTaskSeeding(tk)
		}
		logging.Printf("scheduler: resumed bt seed %s (uploaded=%d total=%d forced=%v)", tk.ID, tk.BTUploaded, snap.Total, forced)
	}
}

// ResumeSeeding 手动恢复一个已完成或做种中的 BT 任务做种。恢复后的任务
// 忽略设置里的分享率与做种开关，一直上传直到用户手动停止做种。
func (s *Scheduler) ResumeSeeding(taskID string) error {
	if s == nil || s.st == nil {
		return errors.New("scheduler: unavailable")
	}
	tk, err := s.st.GetTask(taskID)
	if err != nil {
		return fmt.Errorf("scheduler: %w", err)
	}
	if !IsBittorrentTask(tk) {
		return fmt.Errorf("scheduler: task %s is not a bittorrent task", taskID)
	}
	if s.running(taskID) {
		return fmt.Errorf("scheduler: task %s is running", taskID)
	}
	if tk.Status != store.TaskStatus.Completed && tk.Status != store.TaskStatus.Seeding {
		return fmt.Errorf("scheduler: task %s status %s cannot resume seeding", taskID, tk.Status)
	}
	if tk.Status == store.TaskStatus.Seeding {
		s.seedsMu.Lock()
		e := s.btSeeds[taskID]
		active := e != nil && e.handle != nil && !e.handle.Closed()
		if active && !e.force {
			e.force = true
		}
		s.seedsMu.Unlock()
		if active {
			if err := s.st.UpdateTaskBTSeedingState(taskID, true, false); err != nil {
				return fmt.Errorf("scheduler: persist bt forced seeding %s: %w", taskID, err)
			}
			s.promoteSeedQueue()
			s.notifySeedingChanged()
			if tk2, gerr := s.st.GetTask(taskID); gerr == nil && tk2 != nil {
				s.publish(Event{Why: "seeding", Task: tk2})
			}
			return nil
		}
	}
	if !s.completedBTFilesPresent(tk) {
		return fmt.Errorf("scheduler: bt task %s data files missing or incomplete", taskID)
	}
	s.dropSeed(taskID)
	// dropSeed 会把旧句柄最后的上传量落库,重新读一次任务拿到最新的累计
	// 上传量:沿用旧快照会把计数拉低,恢复做种后的分享率就从头算了。
	if fresh, ferr := s.st.GetTask(taskID); ferr == nil && fresh != nil {
		tk = fresh
	}
	client, err := s.bittorrentClient()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	h, err := s.addBittorrentTorrent(ctx, client, tk)
	cancel()
	if err != nil {
		return fmt.Errorf("scheduler: resume bt seeding %s: %w", taskID, err)
	}
	if len(tk.BTFiles) > 0 {
		if perr := h.SetFilePriority(tk.BTFiles); perr != nil {
			logging.Printf("scheduler: bt resume set file selection: %v", perr)
		}
	}
	snap := h.Snapshot()
	if !snap.Complete || snap.Total <= 0 {
		h.Close()
		return fmt.Errorf("scheduler: bt task %s data not complete on disk", taskID)
	}
	// 会话基数 = 库里已持久化的累计上传量。新句柄自己的上传量会在
	// 基数之上累加,不能混进来,否则恢复做种后上传量会翻倍。
	uploaded := tk.BTUploaded
	s.registerBTHandle(taskID, h)
	if !s.keepSeedingMode(taskID, h, snap.Total, uploaded, true) {
		s.unregisterBTHandle(taskID, h)
		h.Close()
		return fmt.Errorf("scheduler: register bt seeding %s", taskID)
	}
	if err := s.st.UpdateTaskBTSeedingState(taskID, true, false); err != nil {
		s.dropSeed(taskID)
		return fmt.Errorf("scheduler: persist bt forced seeding %s: %w", taskID, err)
	}
	if tk.Status != store.TaskStatus.Seeding {
		if err := s.st.UpdateTaskProgress(taskID, tk.Downloaded, tk.ChunkProgress, store.TaskStatus.Seeding, ""); err != nil {
			s.dropSeed(taskID)
			_ = s.st.UpdateTaskBTSeedingState(taskID, false, tk.BTSeedStopped)
			return fmt.Errorf("scheduler: mark bt seeding %s: %w", taskID, err)
		}
	}
	s.notifySeedingChanged()
	if tk2, gerr := s.st.GetTask(taskID); gerr == nil && tk2 != nil {
		s.publish(Event{Why: "seeding", Task: tk2})
	}
	return nil
}

// StopSeeding 手动停止任务做种并把做种中的任务转为 Completed。
func (s *Scheduler) StopSeeding(taskID string) error {
	if s == nil || s.st == nil {
		return errors.New("scheduler: unavailable")
	}
	tk, err := s.st.GetTask(taskID)
	if err != nil {
		return fmt.Errorf("scheduler: %w", err)
	}
	if !IsBittorrentTask(tk) {
		return fmt.Errorf("scheduler: task %s is not a bittorrent task", taskID)
	}
	if tk.Status != store.TaskStatus.Seeding && tk.Status != store.TaskStatus.Completed {
		return fmt.Errorf("scheduler: task %s status %s cannot stop seeding", taskID, tk.Status)
	}
	s.dropSeed(taskID)
	if err := s.st.UpdateTaskBTSeedingState(taskID, false, true); err != nil {
		return fmt.Errorf("scheduler: persist bt stop seeding %s: %w", taskID, err)
	}
	if tk.Status == store.TaskStatus.Seeding {
		s.finishSeeding(taskID)
	}
	s.notifySeedingChanged()
	if tk2, gerr := s.st.GetTask(taskID); gerr == nil && tk2 != nil {
		s.publish(Event{Why: "updated", Task: tk2})
	}
	return nil
}

// completedBTFilesPresent 校验已完成 BT 任务选中的文件仍完整存在于
// SavePath 下(存在且大小与落库元数据一致),避免种子数据被删除或截断后
// 仍把它当作可做种任务。缺少元数据时保守返回 false。
func (s *Scheduler) completedBTFilesPresent(tk *store.Task) bool {
	if tk == nil || tk.SavePath == "" {
		return false
	}
	info, fullMeta, err := s.st.LoadTorrentMeta(tk.ID)
	if err != nil {
		logging.Printf("scheduler: load bt meta for %s: %v", tk.ID, err)
	}
	sum, err := bittorrent.ParseStoredMeta(fullMeta, info)
	if err != nil || len(sum.Files) == 0 {
		return false
	}
	allow := make(map[string]struct{}, len(tk.BTFiles))
	for _, f := range tk.BTFiles {
		rel := strings.TrimPrefix(strings.ReplaceAll(f, "\\", "/"), "./")
		allow[rel] = struct{}{}
	}
	checked := 0
	for _, f := range sum.Files {
		rel := f.Path
		if sum.Name != "" {
			rel = strings.TrimPrefix(f.Path, strings.TrimSuffix(sum.Name, "/")+"/")
		}
		if len(allow) > 0 {
			if _, ok := allow[rel]; !ok {
				if _, ok2 := allow[f.Path]; !ok2 {
					continue
				}
			}
		}
		full := filepath.Join(tk.SavePath, filepath.FromSlash(f.Path))
		st, serr := os.Stat(full)
		if serr != nil || st.IsDir() || st.Size() != f.Length {
			return false
		}
		checked++
	}
	return checked > 0
}

// addBittorrentTorrent 按任务 URL 的形态把种子添加到客户端。
//
// 优先级:本地缓存的 info 字典(磁力链接首次抓到元数据后落库)→ 磁力
// 链接 → 远程 .torrent(http/https) → 本地 .torrent 文件。
func (s *Scheduler) addBittorrentTorrent(ctx context.Context, client *bittorrent.Manager, tk *store.Task) (*bittorrent.Handle, error) {
	dir := tk.SavePath
	raw := strings.TrimSpace(tk.URL)
	finish := func(h *bittorrent.Handle) (*bittorrent.Handle, error) {
		h.AddTrackers(tk.BTTrackers)
		return h, nil
	}

	info, fullMeta, err := s.st.LoadTorrentMeta(tk.ID)
	if err != nil {
		logging.Printf("scheduler: load cached torrent metainfo: %v", err)
	}
	// 优先使用完整 metainfo 缓存（含 tracker / webseed / piece layers）：
	// 恢复时不会丢失 peer 来源，离线或 DHT 不可用时也能继续下载。
	if len(fullMeta) > 0 {
		if h, aerr := client.AddTorrentBytes(ctx, fullMeta, dir); aerr == nil {
			return finish(h)
		} else {
			logging.Printf("scheduler: cached torrent metainfo unusable, falling back: %v", aerr)
		}
	}
	// 旧版只缓存了 info 字典。对非磁力来源先重新读取原始 .torrent 补全
	// tracker / webseed / piece layers；读不到再退回仅 info 的离线恢复。
	if len(info) > 0 && !strings.HasPrefix(strings.ToLower(raw), "magnet:") {
		data, ok, ferr := torrentFileBytes(ctx, raw)
		if ferr != nil {
			logging.Printf("scheduler: refresh torrent source for cached info: %v", ferr)
		} else if ok {
			if h, aerr := client.AddTorrentBytes(ctx, data, dir); aerr == nil {
				return finish(h)
			} else {
				logging.Printf("scheduler: refreshed torrent source unusable: %v", aerr)
			}
		}
	}
	if len(info) > 0 {
		// 缓存不可用(损坏 / 纯 v2 种子)时回退到原始来源,不让任务因为
		// 一条陈旧的缓存而失败。
		if h, aerr := client.AddInfoBytes(ctx, info, magnetTrackers(raw), dir); aerr == nil {
			return finish(h)
		} else {
			logging.Printf("scheduler: cached torrent metainfo unusable, falling back to source: %v", aerr)
		}
	}

	if strings.HasPrefix(strings.ToLower(raw), "magnet:") {
		h, aerr := client.AddMagnet(ctx, raw, dir)
		if aerr != nil {
			return nil, aerr
		}
		return finish(h)
	}
	data, ok, err := torrentFileBytes(ctx, raw)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("scheduler: unsupported bittorrent source: %s", raw)
	}
	h, aerr := client.AddTorrentBytes(ctx, data, dir)
	if aerr != nil {
		return nil, aerr
	}
	return finish(h)
}

// torrentFileBytes 读取 .torrent 内容(HTTP 走代理、file:// 与本地路径
// 直接读;实现见 bittorrent.FetchTorrentFile)。第二个返回值表示该 URL
// 是否是种子文件来源。
func torrentFileBytes(ctx context.Context, raw string) ([]byte, bool, error) {
	if !protocol.IsBitTorrent(raw) {
		return nil, false, nil
	}
	data, err := bittorrent.FetchTorrentFile(ctx, raw, protocol.HTTPProxyFunc())
	return data, true, err
}

// normalizeBTTrackers 校验并规范化任务级 tracker 列表：去空白、去重，
// 要求是带 scheme 与 host 的合法 URL；空列表表示不追加任何任务级 tracker。
func normalizeBTTrackers(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		u, err := url.Parse(item)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return nil, fmt.Errorf("scheduler: invalid tracker url %q", item)
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// normalizeBTFiles 校验并规范化 BT 选择性下载的文件列表。只接受种子内
// 相对路径（统一为 '/' 分隔），去掉首尾空白、前导 "./" 与重复项；拒绝
// 绝对路径与 ".." 段，避免后续与存储根目录拼接时逃逸出任务目录。
func normalizeBTFiles(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
		for strings.HasPrefix(p, "./") {
			p = strings.TrimPrefix(p, "./")
		}
		p = path.Clean(p)
		if p == "" || p == "." {
			continue
		}
		if strings.HasPrefix(p, "/") || p == ".." || strings.HasPrefix(p, "../") || strings.Contains(p, "/../") {
			return nil, fmt.Errorf("scheduler: invalid bt file path %q", p)
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// magnetTrackers 从磁力链接里取出自带的 tracker 列表(从缓存的元数据
// 恢复时仍然能公告到同一批 tracker)。
func magnetTrackers(raw string) [][]string {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "magnet") {
		return nil
	}
	trs := u.Query()["tr"]
	out := make([][]string, 0, len(trs))
	for _, tr := range trs {
		if tr = strings.TrimSpace(tr); tr != "" {
			out = append(out, []string{tr})
		}
	}
	return out
}

// ---- 进度 → 分片布局 ----
//
// BT 任务没有「字节区间分片」的概念,但任务详情页按 [start,end] +
// 已完成字节 渲染马赛克。这里把「每个种子文件」当作一个分片:区间按文件
// 在种子内的偏移依次拼接,进度取该文件的已完成字节。单文件种子因此是
// 一整块,多文件种子则一块一个文件。
func btChunkRanges(files []bittorrent.FileProgress) []int64 {
	if len(files) == 0 {
		return nil
	}
	ranges := make([]int64, 0, 2*len(files))
	var offset int64
	for _, f := range files {
		if f.Length <= 0 {
			// 零长度文件(占位目录):给一个空区间,保持与进度数组一一对应。
			ranges = append(ranges, offset, offset-1)
			continue
		}
		ranges = append(ranges, offset, offset+f.Length-1)
		offset += f.Length
	}
	return ranges
}

// btChunkProgress 把每个文件的已完成字节换算为「相对分片起点的偏移」。
func btChunkProgress(files []bittorrent.FileProgress) []int64 {
	if len(files) == 0 {
		return nil
	}
	out := make([]int64, 0, len(files))
	for _, f := range files {
		done := f.Completed
		if done < 0 {
			done = 0
		}
		if f.Length > 0 && done > f.Length {
			done = f.Length
		}
		out = append(out, done)
	}
	return out
}

// IsBittorrentTask 报告一个任务是否走 BT 下载路径。历史数据里 protocol
// 列为空的任务按 URL 形态兜底判定。
func IsBittorrentTask(tk *store.Task) bool {
	if tk == nil {
		return false
	}
	if protocol.ProtocolKind(tk.Protocol) == protocol.ProtoBT {
		return true
	}
	if tk.Protocol != "" {
		return false
	}
	return protocol.IsBitTorrent(tk.URL)
}

// removeTaskData 删除任务在磁盘上的数据。普通任务的 SavePath 是一个文件;
// BT 任务的 SavePath 是 lgdm 为该任务专建的目录(种子内容与 .part 临时
// 文件都在里面),因此整体删除。
func removeTaskData(tk *store.Task) {
	if tk == nil || tk.SavePath == "" {
		return
	}
	if IsBittorrentTask(tk) {
		_ = os.RemoveAll(tk.SavePath)
		return
	}
	_ = os.Remove(tk.SavePath + ".part")
	_ = os.Remove(tk.SavePath)
}
