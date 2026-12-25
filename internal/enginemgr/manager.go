// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

// Package enginemgr 管理独立下载引擎子进程（lgdm-engine）的生命周期与连接。
//
// 托盘主进程持有本管理器：它负责按需拉起同目录的 lgdm-engine、用
// internal/rpc 的客户端契约连上引擎、转发 UI 的调用与事件流，并在没有
// UI 会话且没有活动任务（Pending/Downloading/Seeding）时释放引擎进程。
//
// 引擎进程只通过本包暴露的 rpc.Handler（Call/Events/Controls）与托盘
// 交互；托盘侧不链接 store / scheduler / engine / protocol / bittorrent /
// appservice，因此空闲释放引擎后托盘常驻内存只有 UI 通道与托盘运行时。
package enginemgr

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/engineinfo"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/rpc"
	addrpkg "lgo_download_manager/internal/rpc/addr"
)

const (
	// defaultIdleTimeout 是「没有 UI 且没有活动任务」后释放引擎的等待时间。
	defaultIdleTimeout = 30 * time.Second
	// defaultIdleInterval 是空闲巡检的默认周期。
	defaultIdleInterval = 5 * time.Second
	// listenTimeout 是等待引擎传输层监听就绪的上限。
	listenTimeout = 5 * time.Second
	// dialTimeout 是连接与握手（get_settings）的超时上限。
	dialTimeout = 5 * time.Second
	// stopGrace 是关闭引擎子进程时等待其自行优雅退出的上限。
	stopGrace = 8 * time.Second
	// killWait 是强杀后等待进程回收的上限。
	killWait = 2 * time.Second
	// socketSuffixLen 是 unix socket 文件名里随机后缀的长度（hex 字符）。
	socketSuffixLen = 16
	// controlBuffer 是控制消息通道的缓冲容量，与 appservice 对齐。
	controlBuffer = 16
	// eventBuffer 是单个事件订阅者的缓冲容量。
	eventBuffer = 64
)

// Config 是创建 Manager 的参数。
type Config struct {
	// ConfigDir 是 --config 指定的运行目录（SQLite 与日志所在）。
	ConfigDir string
	// Light 对应 --light：强制引擎使用轻量模式（关闭即退出 UI）。
	Light bool
	// RemoteTrustProxy 对应 --remote-trust-proxy：仅在可信反代之后开启，
	// 让远程服务采信 X-Forwarded-For/Proto（客户端 IP 与回调协议）。
	RemoteTrustProxy bool
	// Executable 可覆盖同目录 lgdm-engine 的默认查找；主要供测试使用。
	Executable string
	// Transport 可覆盖托盘与引擎之间的传输协议；缺省 http（JSON 契约
	// 能完整携带 Settings.RpcTransport）。
	Transport string
	// IdleTimeout 是空闲释放的宽限期；<=0 使用默认值。
	IdleTimeout time.Duration
	// IdleInterval 是空闲巡检周期；<=0 按 IdleTimeout 推导。
	IdleInterval time.Duration
}

// Manager 管理一个（至多一个）下载引擎子进程会话，并作为 UI 侧 RPC 的
// 后端 Handler 做调用与事件转发。
type Manager struct {
	configDir        string
	light            bool
	remoteTrustProxy bool
	exe              string
	transport        string
	idleTimeout      time.Duration
	idleEvery        time.Duration

	// startMu 串行化引擎的启动与停止（Ensure/Stop/空闲回收）。
	startMu sync.Mutex

	mu         sync.Mutex
	session    *session
	settings   api.Settings
	onSettings func(api.Settings)
	onExit     func()

	// controls 是托盘侧推给 UI 的控制消息通道（show / show_add_task /
	// language / close）。由 uimgr.Manager 经 PushControl 写入。
	controls chan api.Message

	// 事件扇出：引擎客户端订阅到的事件再转发给 UI 消息流。
	subMu sync.Mutex
	subs  []chan api.Event

	// inFlight 是正在进行的引擎 RPC 调用数，用于阻止空闲回收打断请求。
	inFlight atomic.Int64
}

// session 是一次引擎子进程会话。
type session struct {
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	cli        rpc.Client
	pumpCtx    context.Context
	cancelPump context.CancelFunc
	unsub      func()

	exited     chan struct{} // cmd.Wait 返回后关闭
	done       chan struct{} // 清理结束后关闭
	finishOnce sync.Once
	exitErr    error // 仅在 exited 关闭后读取

	// discoveryDir/discoveryToken 用于本次会话的通道发现文件；清理时只在
	// 文件仍属于本会话 token 的情况下删除，避免误删新会话的文件。
	discoveryDir   string
	discoveryToken string
}

// New 创建引擎管理器。引擎子进程此时尚未拉起，由 Ensure 按需启动。
func New(cfg Config) *Manager {
	idle := cfg.IdleTimeout
	if idle <= 0 {
		idle = defaultIdleTimeout
	}
	every := cfg.IdleInterval
	if every <= 0 {
		every = defaultIdleInterval
		if every > idle {
			every = idle / 2
			if every < 20*time.Millisecond {
				every = 20 * time.Millisecond
			}
		}
	}
	transport := strings.TrimSpace(cfg.Transport)
	if transport == "" {
		transport = rpc.TransportHTTP
	}
	return &Manager{
		configDir:        cfg.ConfigDir,
		light:            cfg.Light,
		remoteTrustProxy: cfg.RemoteTrustProxy,
		exe:              cfg.Executable,
		transport:        transport,
		idleTimeout:      idle,
		idleEvery:        every,
		controls:         make(chan api.Message, controlBuffer),
	}
}

// SetOnSettings 注册「权威设置快照更新」回调。引擎首次握手、重启握手与
// UI 保存设置后触发，供托盘同步 uimgr 的连接协议与语言。
func (m *Manager) SetOnSettings(f func(api.Settings)) {
	m.mu.Lock()
	m.onSettings = f
	m.mu.Unlock()
}

// SetOnExit 注册「引擎会话结束」回调。
func (m *Manager) SetOnExit(f func()) {
	m.mu.Lock()
	m.onExit = f
	m.mu.Unlock()
}

// Settings 返回最近一次从引擎拿到或保存的设置快照。
func (m *Manager) Settings() api.Settings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings
}

// InFlight 返回当前正在进行的引擎调用数。
func (m *Manager) InFlight() int64 { return m.inFlight.Load() }

// Running 报告引擎子进程会话是否存活。
func (m *Manager) Running() bool {
	m.mu.Lock()
	s := m.session
	m.mu.Unlock()
	if s == nil {
		return false
	}
	select {
	case <-s.exited:
		return false
	default:
		return true
	}
}

// Ensure 确保引擎子进程已启动并完成握手。并发调用会串行化，重复调用在
// 会话存活时不产生副作用。
func (m *Manager) Ensure(ctx context.Context) error {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if m.Running() {
		return nil
	}
	return m.startLocked(ctx)
}

// Stop 优雅关闭引擎子进程：关闭它的 stdin 管道触发 EOF → 引擎完成
// PauseAll 与 CloseBittorrent 后退出；超时再强杀兜底。
func (m *Manager) Stop(ctx context.Context) error {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	return m.stopLocked(ctx)
}

// stopLocked 是 Stop 的持锁实现。
func (m *Manager) stopLocked(ctx context.Context) error {
	m.mu.Lock()
	s := m.session
	m.mu.Unlock()
	if s == nil {
		return nil
	}
	logging.Println("enginemgr: stopping download engine")
	s.closeStdin()

	// 优雅退出最长等 stopGrace；ctx 提前取消或超时则强杀。
	grace := stopGrace
	waitCtx := ctx
	var cancel context.CancelFunc
	if waitCtx == nil {
		waitCtx = context.Background()
	}
	waitCtx, cancel = context.WithTimeout(waitCtx, grace)
	defer cancel()

	select {
	case <-s.done:
		return nil
	case <-waitCtx.Done():
	}

	logging.Printf("enginemgr: engine did not exit in time, killing process")
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	select {
	case <-s.done:
	case <-time.After(killWait):
		logging.Printf("enginemgr: engine process still not reaped after kill")
	}
	if errors.Is(waitCtx.Err(), context.Canceled) {
		return waitCtx.Err()
	}
	return nil
}

// WatchIdle 周期检查空闲条件：没有 UI 会话（isUIActive 返回 false）、
// 没有进行中的引擎调用，且引擎里没有 Pending/Downloading/Seeding 任务；
// 连续满足 idleTimeout 后释放引擎子进程。ctx 取消时退出巡检。
func (m *Manager) WatchIdle(ctx context.Context, isUIActive func() bool) {
	t := time.NewTicker(m.idleEvery)
	defer t.Stop()
	var idleSince time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		// 远程服务开着时引擎是对外常驻进程：空闲释放会直接掐断远程口。
		if m.Settings().RemoteEnabled {
			idleSince = time.Time{}
			continue
		}
		if !m.Running() || m.inFlight.Load() > 0 || (isUIActive != nil && isUIActive()) {
			idleSince = time.Time{}
			continue
		}
		active, err := m.HasActiveWork(ctx)
		if err != nil || active {
			idleSince = time.Time{}
			continue
		}
		if idleSince.IsZero() {
			idleSince = time.Now()
			continue
		}
		if time.Since(idleSince) < m.idleTimeout {
			continue
		}
		// 持 startMu 后再确认一次条件，避免与刚到达的请求/打开 UI 竞争。
		m.startMu.Lock()
		if m.Running() && m.inFlight.Load() == 0 && !m.Settings().RemoteEnabled &&
			(isUIActive == nil || !isUIActive()) {
			logging.Printf("enginemgr: engine idle for %s with no UI, releasing subprocess", m.idleTimeout)
			_ = m.stopLocked(ctx)
		}
		m.startMu.Unlock()
		idleSince = time.Time{}
	}
}

// HasActiveWork 查询引擎是否还有活动任务（Pending / Downloading / Seeding）。
func (m *Manager) HasActiveWork(ctx context.Context) (bool, error) {
	for _, filter := range []api.StatusFilter{
		api.FilterPending,
		api.FilterDownloading,
		api.FilterSeeding,
	} {
		var tasks []*api.Task
		if err := m.doCall(ctx, func(c rpc.Client) error {
			t, err := c.List(filter, api.SortCreatedDesc)
			if err != nil {
				return err
			}
			tasks = t
			return nil
		}); err != nil {
			return false, err
		}
		if len(tasks) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// AddTask 代理一次「添加任务」调用，供 --no-gui 直下路径使用。
func (m *Manager) AddTask(ctx context.Context, in api.AddTaskInput) (*api.Task, error) {
	out := &api.Task{}
	if err := m.Call(ctx, api.MethodAdd, &in, out); err != nil {
		return nil, err
	}
	return out, nil
}

// StartTask 代理一次「启动任务」调用。
func (m *Manager) StartTask(ctx context.Context, id string) error {
	return m.Call(ctx, api.MethodStart, &api.TaskRef{ID: id}, &api.Empty{})
}

// ---- rpc.Handler 实现（UI 侧后端） ----

// PushControl 往控制消息通道推一条消息。通道满时丢弃，与 appservice 一致。
func (m *Manager) PushControl(msg api.Message) {
	select {
	case m.controls <- msg:
	default:
	}
}

// Controls 返回控制消息通道。
func (m *Manager) Controls() <-chan api.Message { return m.controls }

// Events 订阅引擎事件流。
func (m *Manager) Events() (<-chan api.Event, func()) {
	ch := make(chan api.Event, eventBuffer)
	m.subMu.Lock()
	m.subs = append(m.subs, ch)
	m.subMu.Unlock()
	return ch, func() {
		m.subMu.Lock()
		defer m.subMu.Unlock()
		for i, s := range m.subs {
			if s == ch {
				m.subs = append(m.subs[:i], m.subs[i+1:]...)
				close(ch)
				return
			}
		}
	}
}

// broadcastEvent 向所有事件订阅者非阻塞派发。
func (m *Manager) broadcastEvent(ev api.Event) {
	m.subMu.Lock()
	defer m.subMu.Unlock()
	for _, ch := range m.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// Call 实现 rpc.Handler：把 UI 的业务调用转发给引擎子进程。
func (m *Manager) Call(ctx context.Context, method string, in, out any) error {
	switch method {
	case api.MethodGetSettings:
		res, ok := out.(*api.Settings)
		if !ok {
			return fmt.Errorf("enginemgr: get_settings 结果类型不对")
		}
		// 直接向引擎要最新快照，而不是只回托盘缓存：远程 Web 端保存在
		// 引擎进程里的设置变更不会经过托盘，托盘缓存在那之后可能是旧的。
		var cur api.Settings
		if err := m.doCall(ctx, func(c rpc.Client) error {
			s, err := c.GetSettings()
			if err != nil {
				return err
			}
			cur = s
			return nil
		}); err != nil {
			return err
		}
		if cur != m.Settings() {
			m.updateSettings(cur)
		}
		*res = cur
		return nil

	case api.MethodSaveSettings:
		p, ok := in.(*api.Settings)
		if !ok {
			return fmt.Errorf("enginemgr: save_settings 参数类型不对")
		}
		if _, ok := out.(*api.Empty); !ok {
			return fmt.Errorf("enginemgr: save_settings 结果类型不对")
		}
		var saved api.Settings
		err := m.doCall(ctx, func(c rpc.Client) error {
			if err := c.SaveSettings(*p); err != nil {
				return err
			}
			saved = *p
			return nil
		})
		if err != nil {
			return err
		}
		m.updateSettings(saved)
		return nil

	case api.MethodResetSettings:
		if _, ok := in.(*api.Empty); !ok {
			return fmt.Errorf("enginemgr: reset_settings 参数类型不对")
		}
		res, ok := out.(*api.Settings)
		if !ok {
			return fmt.Errorf("enginemgr: reset_settings 结果类型不对")
		}
		var next api.Settings
		err := m.doCall(ctx, func(c rpc.Client) error {
			n, err := c.ResetSettings()
			if err != nil {
				return err
			}
			next = n
			return nil
		})
		if err != nil {
			return err
		}
		m.updateSettings(next)
		*res = next
		return nil
	}

	return m.doCall(ctx, func(c rpc.Client) error {
		switch method {
		case api.MethodList:
			p, ok := in.(*api.ListParams)
			if !ok {
				return fmt.Errorf("enginemgr: list 参数类型不对")
			}
			res, ok := out.(*api.ListResult)
			if !ok {
				return fmt.Errorf("enginemgr: list 结果类型不对")
			}
			tasks, err := c.List(p.Filter, p.Sort)
			if err != nil {
				return err
			}
			res.Tasks = tasks
			return nil

		case api.MethodAdd:
			p, ok := in.(*api.AddTaskInput)
			if !ok {
				return fmt.Errorf("enginemgr: add 参数类型不对")
			}
			res, ok := out.(*api.Task)
			if !ok {
				return fmt.Errorf("enginemgr: add 结果类型不对")
			}
			t, err := c.AddTask(*p)
			if err != nil {
				return err
			}
			*res = *t
			return nil

		case api.MethodStart:
			p, ok := in.(*api.TaskRef)
			if !ok {
				return fmt.Errorf("enginemgr: start 参数类型不对")
			}
			if _, ok := out.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: start 结果类型不对")
			}
			return c.Start(p.ID)

		case api.MethodPause:
			p, ok := in.(*api.TaskRef)
			if !ok {
				return fmt.Errorf("enginemgr: pause 参数类型不对")
			}
			if _, ok := out.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: pause 结果类型不对")
			}
			return c.Pause(p.ID)

		case api.MethodResetTask:
			p, ok := in.(*api.TaskRef)
			if !ok {
				return fmt.Errorf("enginemgr: reset_task 参数类型不对")
			}
			if _, ok := out.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: reset_task 结果类型不对")
			}
			return c.ResetTask(p.ID)

		case api.MethodDelete:
			p, ok := in.(*api.DeleteParams)
			if !ok {
				return fmt.Errorf("enginemgr: delete 参数类型不对")
			}
			if _, ok := out.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: delete 结果类型不对")
			}
			return c.Delete(p.ID, p.DeleteFiles)

		case api.MethodSetPriority:
			p, ok := in.(*api.SetPriorityParams)
			if !ok {
				return fmt.Errorf("enginemgr: set_priority 参数类型不对")
			}
			if _, ok := out.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: set_priority 结果类型不对")
			}
			return c.SetPriority(p.ID, p.Priority)

		case api.MethodEditTask:
			p, ok := in.(*api.EditTaskParams)
			if !ok {
				return fmt.Errorf("enginemgr: edit_task 参数类型不对")
			}
			if _, ok := out.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: edit_task 结果类型不对")
			}
			return c.EditTask(*p)

		case api.MethodSetBTFiles:
			p, ok := in.(*api.SetBTFilesParams)
			if !ok {
				return fmt.Errorf("enginemgr: set_bt_files 参数类型不对")
			}
			if _, ok := out.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: set_bt_files 结果类型不对")
			}
			return c.SetBTFiles(p.TaskID, p.Files)

		case api.MethodExportTorrent:
			p, ok := in.(*api.ExportTorrentParams)
			if !ok {
				return fmt.Errorf("enginemgr: export_torrent 参数类型不对")
			}
			res, ok := out.(*api.ExportTorrentResult)
			if !ok {
				return fmt.Errorf("enginemgr: export_torrent 结果类型不对")
			}
			data, err := c.ExportTorrent(p.ID)
			if err != nil {
				return err
			}
			res.Data = data
			return nil

		case api.MethodResumeSeeding:
			p, ok := in.(*api.TaskRef)
			if !ok {
				return fmt.Errorf("enginemgr: resume_seeding 参数类型不对")
			}
			if _, ok := out.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: resume_seeding 结果类型不对")
			}
			return c.ResumeSeeding(p.ID)

		case api.MethodStopSeeding:
			p, ok := in.(*api.TaskRef)
			if !ok {
				return fmt.Errorf("enginemgr: stop_seeding 参数类型不对")
			}
			if _, ok := out.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: stop_seeding 结果类型不对")
			}
			return c.StopSeeding(p.ID)

		case api.MethodIsPreparing:
			p, ok := in.(*api.TaskRef)
			if !ok {
				return fmt.Errorf("enginemgr: is_preparing 参数类型不对")
			}
			res, ok := out.(*api.BoolResult)
			if !ok {
				return fmt.Errorf("enginemgr: is_preparing 结果类型不对")
			}
			res.Value = c.IsPreparing(p.ID)
			return nil

		case api.MethodProbe:
			p, ok := in.(*api.ProbeParams)
			if !ok {
				return fmt.Errorf("enginemgr: probe 参数类型不对")
			}
			res, ok := out.(*api.ProbeResult)
			if !ok {
				return fmt.Errorf("enginemgr: probe 结果类型不对")
			}
			pr, err := c.Probe(p.URL)
			if err != nil {
				return err
			}
			*res = *pr
			return nil

		case api.MethodResetSourceProfiles:
			if _, ok := in.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: reset_source_profiles 参数类型不对")
			}
			if _, ok := out.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: reset_source_profiles 结果类型不对")
			}
			return c.ResetSourceProfiles()

		case api.MethodBTInfo:
			p, ok := in.(*api.BTInfoParams)
			if !ok {
				return fmt.Errorf("enginemgr: bt_info 参数类型不对")
			}
			res, ok := out.(*api.BTDetail)
			if !ok {
				return fmt.Errorf("enginemgr: bt_info 结果类型不对")
			}
			d, err := c.BTTaskDetail(p.TaskID)
			if err != nil {
				return err
			}
			*res = *d
			return nil

		case api.MethodRemoteBuiltinGet:
			if _, ok := in.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: remote_builtin_get 参数类型不对")
			}
			res, ok := out.(*api.RemoteBuiltinConfig)
			if !ok {
				return fmt.Errorf("enginemgr: remote_builtin_get 结果类型不对")
			}
			cfg, err := c.RemoteBuiltinGet()
			if err != nil {
				return err
			}
			*res = cfg
			return nil

		case api.MethodRemoteBuiltinConfigure:
			p, ok := in.(*api.RemoteBuiltinConfig)
			if !ok {
				return fmt.Errorf("enginemgr: remote_builtin_configure 参数类型不对")
			}
			if _, ok := out.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: remote_builtin_configure 结果类型不对")
			}
			return c.RemoteBuiltinConfigure(*p)

		case api.MethodOAuthBindingList:
			if _, ok := in.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: oauth_binding_list 参数类型不对")
			}
			res, ok := out.(*api.OAuthBindingList)
			if !ok {
				return fmt.Errorf("enginemgr: oauth_binding_list 结果类型不对")
			}
			list, err := c.OAuthBindingList()
			if err != nil {
				return err
			}
			*res = list
			return nil

		case api.MethodOAuthBindingDelete:
			p, ok := in.(*api.OAuthBindingDelete)
			if !ok {
				return fmt.Errorf("enginemgr: oauth_binding_delete 参数类型不对")
			}
			if _, ok := out.(*api.Empty); !ok {
				return fmt.Errorf("enginemgr: oauth_binding_delete 结果类型不对")
			}
			return c.OAuthBindingDelete(*p)

		case api.MethodStreamMessages:
			return fmt.Errorf("enginemgr: 方法 %q 不走通用分派", method)

		default:
			return fmt.Errorf("enginemgr: 未知方法 %q", method)
		}
	})
}

// doCall 确保引擎存活并跟踪一次在途调用。
func (m *Manager) doCall(ctx context.Context, fn func(rpc.Client) error) error {
	m.inFlight.Add(1)
	defer m.inFlight.Add(-1)
	if ctx == nil {
		ctx = context.Background()
	}
	c, err := m.client(ctx)
	if err != nil {
		return err
	}
	return fn(c)
}

// client 取出存活会话的客户端；没有则拉起一个新引擎。
func (m *Manager) client(ctx context.Context) (rpc.Client, error) {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if m.Running() {
		m.mu.Lock()
		c := m.session.cli
		m.mu.Unlock()
		return c, nil
	}
	if err := m.startLocked(ctx); err != nil {
		return nil, err
	}
	m.mu.Lock()
	c := m.session.cli
	m.mu.Unlock()
	return c, nil
}

// startLocked 拉起引擎子进程、等待监听、完成 RPC 握手并发布会话。
// 调用方需持有 startMu。
func (m *Manager) startLocked(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	exe := m.exe
	if exe == "" {
		var err error
		exe, err = resolveEngineExecutable()
		if err != nil {
			return err
		}
	}
	addr, err := resolveEngineAddr()
	if err != nil {
		return err
	}
	token, err := randomToken()
	if err != nil {
		return err
	}
	a, err := addrpkg.Parse(addr)
	if err != nil {
		return fmt.Errorf("enginemgr: 解析监听地址 %q: %w", addr, err)
	}

	args := make([]string, 0, 4)
	if m.configDir != "" {
		args = append(args, "-config", m.configDir)
	}
	if m.light {
		args = append(args, "-light")
	}
	if m.remoteTrustProxy {
		args = append(args, "-remote-trust-proxy")
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(),
		rpc.EnvEngineChild+"=1",
		rpc.EnvEngineListen+"="+addr,
		rpc.EnvEngineToken+"="+token,
		rpc.EnvEngineTransport+"="+m.transport,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("enginemgr: 创建引擎 stdin 管道: %w", err)
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("enginemgr: spawn 引擎子进程: %w", err)
	}
	logging.Printf("enginemgr: started engine pid=%d addr=%s transport=%s", cmd.Process.Pid, addr, m.transport)

	s := &session{
		cmd:            cmd,
		stdin:          stdin,
		exited:         make(chan struct{}),
		done:           make(chan struct{}),
		discoveryDir:   m.configDir,
		discoveryToken: token,
	}
	go func() {
		s.exitErr = cmd.Wait()
		close(s.exited)
	}()

	// 等监听就绪，再建立 RPC 连接（含 get_settings 握手）。
	listenCtx, cancelListen := context.WithTimeout(ctx, listenTimeout)
	err = waitListening(listenCtx, a)
	cancelListen()
	if err != nil {
		m.abortStart(s, nil)
		return fmt.Errorf("enginemgr: 引擎监听 %s 未就绪: %w", addr, err)
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, dialTimeout)
	cli, err := rpc.Dial(dialCtx, m.transport, addr, token)
	cancelDial()
	if err != nil {
		m.abortStart(s, nil)
		return fmt.Errorf("enginemgr: 连接下载引擎失败: %w", err)
	}
	s.cli = cli

	// 若子进程在 dial 期间已退出，视为启动失败。
	select {
	case <-s.exited:
		m.abortStart(s, cli)
		return fmt.Errorf("enginemgr: 引擎进程在启动期间退出: %v", s.exitErr)
	default:
	}

	pumpCtx, cancelPump := context.WithCancel(context.Background())
	s.pumpCtx = pumpCtx
	s.cancelPump = cancelPump
	evCh, unsub := cli.Subscribe()
	s.unsub = unsub

	m.mu.Lock()
	m.session = s
	m.mu.Unlock()

	// 写通道发现文件，供 `lgdm config` 连接运行中的引擎实时读写设置。
	// 必须在启动 exit 监视线程之前写：若引擎此刻已退出，随后启动的
	// handleExit → finish 会立即按 token 把它删掉，不会留下过期文件。
	if m.configDir != "" {
		info := engineinfo.Info{
			Version:   engineinfo.Version,
			Addr:      addr,
			Token:     token,
			Transport: m.transport,
			PID:       cmd.Process.Pid,
			ConfigDir: m.configDir,
		}
		if err := engineinfo.Write(m.configDir, info); err != nil {
			logging.Printf("enginemgr: write engine discovery file: %v", err)
		}
	}

	go m.pumpEvents(pumpCtx, evCh)
	go func() {
		<-s.exited
		m.handleExit(s)
	}()

	m.updateSettings(cli.Settings())
	return nil
}

// abortStart 清理一次尚未发布的启动尝试。
func (m *Manager) abortStart(s *session, cli rpc.Client) {
	s.closeStdin()
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	select {
	case <-s.exited:
	case <-time.After(killWait):
	}
	if cli != nil {
		_ = cli.Close()
	}
	s.finish(nil)
}

// handleExit 在已发布会话的进程退出后收尾并触发回调。
func (m *Manager) handleExit(s *session) {
	logging.Printf("enginemgr: engine pid=%d exited: %v", processPid(s), s.exitErr)
	m.mu.Lock()
	if m.session == s {
		m.session = nil
	}
	onExit := m.onExit
	m.mu.Unlock()
	s.finish(m)
	if onExit != nil {
		onExit()
	}
}

// finish 完成一次会话的资源清理。m 为 nil 表示启动失败路径。
func (s *session) finish(m *Manager) {
	s.finishOnce.Do(func() {
		s.closeStdin()
		if err := engineinfo.RemoveIfToken(s.discoveryDir, s.discoveryToken); err != nil {
			logging.Printf("enginemgr: remove engine discovery file: %v", err)
		}
		if s.cancelPump != nil {
			s.cancelPump()
		}
		if s.unsub != nil {
			s.unsub()
		}
		if s.cli != nil {
			_ = s.cli.Close()
		}
		close(s.done)
	})
}

func (s *session) closeStdin() {
	if s.stdin == nil {
		return
	}
	_ = s.stdin.Close()
}

// pumpEvents 把引擎客户端的进度事件转发给 UI 订阅者。
func (m *Manager) pumpEvents(ctx context.Context, ch <-chan api.Event) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			m.broadcastEvent(ev)
		}
	}
}

func (m *Manager) updateSettings(s api.Settings) {
	m.mu.Lock()
	m.settings = s
	cb := m.onSettings
	m.mu.Unlock()
	if cb != nil {
		cb(s)
	}
}

// ResolveExecutable 返回与托盘程序同目录的独立引擎可执行文件路径。
// 导出给 `lgdm config` 子命令转交配置 CLI 使用。
func ResolveExecutable() (string, error) {
	return resolveEngineExecutable()
}

// resolveEngineExecutable 返回与托盘程序同目录的独立引擎可执行文件路径。
func resolveEngineExecutable() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("enginemgr: resolve self executable: %w", err)
	}
	return resolveEngineExecutableIn(filepath.Dir(self))
}

// resolveEngineExecutableIn 在 dir 里找 lgdm-engine。拆出目录参数供测试使用。
func resolveEngineExecutableIn(dir string) (string, error) {
	name := "lgdm-engine"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	candidate := filepath.Join(dir, name)
	info, err := os.Stat(candidate)
	if err != nil {
		return "", fmt.Errorf("enginemgr: 找不到独立下载引擎程序 %s: %w", candidate, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("enginemgr: %s 不是普通文件", candidate)
	}
	return candidate, nil
}

// resolveEngineAddr 生成引擎通道的 unix socket 路径。
func resolveEngineAddr() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		dir = os.TempDir()
	}
	sub := filepath.Join(dir, "lgo_download_manager")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return "", fmt.Errorf("enginemgr: mkdir %s: %w", sub, err)
	}
	suffix, err := randomToken()
	if err != nil {
		return "", err
	}
	return "unix:" + filepath.Join(sub, "engine-"+suffix[:socketSuffixLen]+".sock"), nil
}

// waitListening 反复尝试连接监听地址，直到连上或超时。
func waitListening(ctx context.Context, a addrpkg.Addr) error {
	var last error
	for {
		conn, err := addrpkg.DialContext(ctx, a)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		last = err
		select {
		case <-ctx.Done():
			if last != nil {
				return last
			}
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// randomToken 生成 32 字节随机 hex 串。
func randomToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("enginemgr: random token: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func processPid(s *session) int {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}
