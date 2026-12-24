// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package rpc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/logging"
)

// 重连退避。五次尝试总共约 4.6 秒：UI 侧一次会话断线，用户能接受的实际等待
// 也就这个量级；再长不如直接告诉他「业务进程没了」。
const (
	reconnectAttempts = 5
	reconnectBase     = 150 * time.Millisecond
	reconnectMax      = 2 * time.Second
	// dialTimeout 是建立会话（含握手）时单次建连的上限。
	dialTimeout = 10 * time.Second
)

// Resyncer 是可选能力：连接重建之后通知界面重新拉取一次状态。
//
// 断线期间的事件全部丢失，重连成功并不代表界面上的数据是对的。把它做成
// 可选接口而不是 Client 的必需方法：只有真正会重连的实现（ResilientClient）
// 才有意义，测试里的简单实现不必被迫实现一个空壳。
type Resyncer interface {
	SetOnResync(f func())
}

// TransportReporter 是可选能力：报告当前连接实际使用的传输协议。
//
// 业务进程一次只启动一种传输服务（见 internal/rpc/registry），协议在会话
// 建立时确定、会话期间不会切换；界面用它显示实际连接并提示设置里的新协议
// 尚未生效。
type TransportReporter interface {
	Transport() string
}

// ResilientClient 是 UI 侧持有的客户端：在单条底层传输之上提供 rpc.Client，
// 并负责事件流断开后的自动重连与重连成功后的状态重拉。
//
// 业务进程不再同时启动 gRPC 与 net/http 两套服务，因此这里没有协议兜底与
// 运行中切换：协议在 Dial 时确定，重连也只用同一协议。对界面而言它就是一个
// Client：订阅者拿到的通道在整个会话内不变，钩子注册一次就够，重连由本类型
// 在内部完成。
type ResilientClient struct {
	endpoint  string
	token     string
	transport string

	mu  sync.Mutex
	cur *client
	// gen 是「当前底层客户端」的代号。每次重连自增，回调据此判断自己
	// 属不属于当前连接——旧连接收尾时触发的 onClose 必须被忽略，否则一次
	// 重连会被当成又一次断线，反复触发重连。
	gen            uint64
	closed         bool
	reconnecting   bool // 重连进行中，避免重复进入
	hookMu         sync.Mutex
	onShow         func()
	onAddTask      func(api.ShowAddTaskParams)
	onShowSettings func()
	onLanguage     func()
	onClose        func()
	onResync       func()

	// pendingAdd 缓存「弹出新建任务对话框」的请求，直到界面注册回调。
	//
	// client 那层有同样的机制，但装上「读时取值」的包装之后，那里的队列
	// 在安装时就被排空了：界面还没注册钩子时到达的转发请求会在包装里被
	// 丢掉。所以这一层必须自己再兜一次。
	pendingAdd      []api.ShowAddTaskParams
	pendingSettings bool

	subMu sync.Mutex
	subs  []chan api.Event

	pumpMu     sync.Mutex
	pumpCancel context.CancelFunc
}

// 编译期断言。
var (
	_ Client            = (*ResilientClient)(nil)
	_ Resyncer          = (*ResilientClient)(nil)
	_ TransportReporter = (*ResilientClient)(nil)
)

// DialResilient 按指定协议建立客户端并完成握手。
//
// transport 为空或未知值时按 grpc 处理（与业务进程的默认协议一致）。业务侧
// 只启动了这一种协议服务，因此不再尝试另一种协议兜底；连接失败会直接返回
// 错误，由调用方（UI 子进程）退出并交给 uimgr 提示。
func DialResilient(ctx context.Context, endpoint, token, transport string) (*ResilientClient, error) {
	tr := normalizeTransport(transport)
	attemptCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	lc, err := dialTransport(attemptCtx, tr, endpoint, token)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("rpc: 用 %s 连接失败: %w", tr, err)
	}
	s := &ResilientClient{
		endpoint:  endpoint,
		token:     token,
		transport: tr,
		cur:       lc,
		gen:       1,
	}
	s.install(lc, s.gen)
	return s, nil
}

// normalizeTransport 把协议名归一为 grpc / http，其余（含空值）落到 grpc。
func normalizeTransport(name string) string {
	if name == TransportHTTP {
		return TransportHTTP
	}
	return TransportGRPC
}

// install 把钩子与订阅接到一条新的底层客户端上。
func (s *ResilientClient) install(lc *client, gen uint64) {
	// 钩子都装成「读时取值」的包装：界面后来重新注册钩子时不必再碰底层
	// 客户端，也就不会把这里的 onClose 包装覆盖掉——覆盖掉的后果是断线时
	// 直接当会话结束，重连根本没机会发生。
	lc.SetOnShow(s.fireShow)
	lc.SetOnShowAddTask(s.fireAddTask)
	lc.SetOnShowSettings(s.fireShowSettings)
	lc.SetOnLanguage(s.fireLanguage)
	// onClose 必须带 gen：只有「当前连接」断开才算断线，旧连接被换掉时
	// 触发的那次回调要忽略。
	lc.SetOnClose(func() { s.handleUnderlyingClose(gen) })

	s.startPump(lc)
}

// startPump 把底层客户端的事件流转发到订阅者自己的通道上。
//
// 订阅者拿到的通道由 ResilientClient 创建、整个会话内不变，所以重连时界面
// 不用重新订阅，也不会漏掉「重连那一刻之后」的事件。
func (s *ResilientClient) startPump(lc *client) {
	ch, unsub := lc.Subscribe()
	ctx, cancel := context.WithCancel(context.Background())

	s.pumpMu.Lock()
	old := s.pumpCancel
	s.pumpCancel = func() {
		cancel()
		unsub()
	}
	s.pumpMu.Unlock()
	if old != nil {
		old()
	}

	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-ch:
				if !ok {
					return
				}
				s.broadcast(ev)
			}
		}
	}()
}

// stopPump 停掉当前的事件转发。
func (s *ResilientClient) stopPump() {
	s.pumpMu.Lock()
	cancel := s.pumpCancel
	s.pumpCancel = nil
	s.pumpMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// broadcast 向订阅者非阻塞派发事件。与 client.broadcast 同语义：消费不过
// 来时丢弃，绝不阻塞读循环。
func (s *ResilientClient) broadcast(ev api.Event) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	for _, ch := range s.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// Subscribe 订阅进度事件。返回的通道在整个会话内有效，重连时保持打开。
func (s *ResilientClient) Subscribe() (<-chan api.Event, func()) {
	ch := make(chan api.Event, 64)
	s.subMu.Lock()
	s.subs = append(s.subs, ch)
	s.subMu.Unlock()
	return ch, func() {
		s.subMu.Lock()
		defer s.subMu.Unlock()
		for i, sub := range s.subs {
			if sub == ch {
				s.subs = append(s.subs[:i], s.subs[i+1:]...)
				close(ch)
				return
			}
		}
	}
}

// handleUnderlyingClose 处理一条底层连接的断开。
func (s *ResilientClient) handleUnderlyingClose(gen uint64) {
	s.mu.Lock()
	if s.closed || gen != s.gen || s.reconnecting {
		s.mu.Unlock()
		return
	}
	s.reconnecting = true
	s.mu.Unlock()

	go s.reconnect()
}

// reconnect 用同一传输协议重连；全部失败才把「连接断开」报给界面。
func (s *ResilientClient) reconnect() {
	defer func() {
		s.mu.Lock()
		s.reconnecting = false
		s.mu.Unlock()
	}()

	for attempt := 0; attempt < reconnectAttempts; attempt++ {
		if attempt > 0 {
			backoff(time.Duration(attempt) * reconnectBase)
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		endpoint, token, transport := s.endpoint, s.token, s.transport
		s.mu.Unlock()

		attemptCtx, cancel := context.WithTimeout(context.Background(), dialTimeout)
		lc, err := dialTransport(attemptCtx, transport, endpoint, token)
		cancel()
		if err != nil {
			logging.Printf("rpc: 用 %s 重连失败: %v", transport, err)
			continue
		}
		if !s.swap(lc) {
			return
		}
		logging.Printf("rpc: 事件流已重连（%s）", transport)
		// 断线期间的事件全丢了：让界面重新拉一次状态，而不是停在一份
		// 越放越旧的快照上。
		s.resync()
		return
	}
	logging.Println("rpc: 事件流重连失败，会话结束")
	s.fireClose()
}

// swap 用新连接接管会话，并收掉旧的。返回 false 表示会话已关闭，新连接已被
// 丢弃。
func (s *ResilientClient) swap(lc *client) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = lc.Close()
		return false
	}
	old := s.cur
	s.cur = lc
	s.gen++
	gen := s.gen
	s.mu.Unlock()

	// 先接上新连接再关旧的：中间不留「没有连接」的空窗。
	s.install(lc, gen)
	if old != nil {
		// 旧客户端的 onClose 会带着旧 gen 回来，被 gen 检查挡掉。
		_ = old.Close()
	}
	return true
}

// Transport 返回当前连接使用的协议（grpc / http）。
func (s *ResilientClient) Transport() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transport
}

// SetOnShow 注册「显示窗口」回调。
func (s *ResilientClient) SetOnShow(f func()) {
	s.hookMu.Lock()
	s.onShow = f
	s.hookMu.Unlock()
}

// SetOnShowAddTask 注册「弹出新建任务对话框」回调，并补发注册前排队的请求。
func (s *ResilientClient) SetOnShowAddTask(f func(api.ShowAddTaskParams)) {
	s.hookMu.Lock()
	s.onAddTask = f
	pending := s.pendingAdd
	s.pendingAdd = nil
	s.hookMu.Unlock()
	if f != nil {
		for _, p := range pending {
			f(p)
		}
	}
}

// SetOnShowSettings 注册「打开设置页」回调，并补发注册前到达的请求。
func (s *ResilientClient) SetOnShowSettings(f func()) {
	s.hookMu.Lock()
	s.onShowSettings = f
	pending := s.pendingSettings
	s.pendingSettings = false
	s.hookMu.Unlock()
	if pending && f != nil {
		f()
	}
}

// SetOnLanguage 注册「语言变更」回调。
func (s *ResilientClient) SetOnLanguage(f func()) {
	s.hookMu.Lock()
	s.onLanguage = f
	s.hookMu.Unlock()
}

// SetOnClose 注册「会话结束」回调。若会话在注册之前就已经结束，立刻补一次。
//
// 底层客户端的 onClose 永远是本类型自己的断线处理器（见 install），用户
// 回调只在这里登记——否则一次注册就会把重连逻辑顶掉。
func (s *ResilientClient) SetOnClose(f func()) {
	s.hookMu.Lock()
	s.onClose = f
	s.hookMu.Unlock()

	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed && f != nil {
		f()
	}
}

// SetOnResync 注册「连接重建后需要重新拉取状态」回调。
func (s *ResilientClient) SetOnResync(f func()) {
	s.hookMu.Lock()
	s.onResync = f
	s.hookMu.Unlock()
}

// fireShow / fireAddTask / fireLanguage 是装到底层客户端上的包装：调用时
// 才去读当前登记的钩子，所以界面重新注册钩子不需要再碰底层客户端。
func (s *ResilientClient) fireShow() {
	s.hookMu.Lock()
	f := s.onShow
	s.hookMu.Unlock()
	call(f)
}

func (s *ResilientClient) fireAddTask(p api.ShowAddTaskParams) {
	s.hookMu.Lock()
	f := s.onAddTask
	if f == nil {
		// 队列容量 1：同一会话内连续 lgom:// 转发是异常路径，保留最新一条
		// 与 client 内的队列语义一致。
		s.pendingAdd = []api.ShowAddTaskParams{p}
		s.hookMu.Unlock()
		return
	}
	s.hookMu.Unlock()
	f(p)
}

func (s *ResilientClient) fireShowSettings() {
	s.hookMu.Lock()
	f := s.onShowSettings
	if f == nil {
		s.pendingSettings = true
		s.hookMu.Unlock()
		return
	}
	s.hookMu.Unlock()
	f()
}

func (s *ResilientClient) fireLanguage() {
	s.hookMu.Lock()
	f := s.onLanguage
	s.hookMu.Unlock()
	call(f)
}

// resync 触发一次状态重拉。
func (s *ResilientClient) resync() {
	s.hookMu.Lock()
	f := s.onResync
	s.hookMu.Unlock()
	call(f)
}

// fireClose 通知界面会话结束。
func (s *ResilientClient) fireClose() {
	s.hookMu.Lock()
	f := s.onClose
	s.hookMu.Unlock()
	call(f)
}

func (s *ResilientClient) current() *client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

var errResilientClosed = errors.New("rpc: 会话已关闭")

// ---- rpc.Client 实现：全部转发给当前连接 ----

func (s *ResilientClient) List(filter api.StatusFilter, sort api.TaskSort) ([]*api.Task, error) {
	c := s.current()
	if c == nil {
		return nil, errResilientClosed
	}
	return c.List(filter, sort)
}

func (s *ResilientClient) AddTask(in api.AddTaskInput) (*api.Task, error) {
	c := s.current()
	if c == nil {
		return nil, errResilientClosed
	}
	return c.AddTask(in)
}

func (s *ResilientClient) Start(taskID string) error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.Start(taskID)
}

func (s *ResilientClient) Pause(taskID string) error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.Pause(taskID)
}

func (s *ResilientClient) Delete(taskID string, deleteFiles bool) error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.Delete(taskID, deleteFiles)
}

func (s *ResilientClient) SetPriority(taskID string, priority int) error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.SetPriority(taskID, priority)
}

func (s *ResilientClient) EditTask(params api.EditTaskParams) error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.EditTask(params)
}

func (s *ResilientClient) SetBTFiles(taskID string, files []string) error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.SetBTFiles(taskID, files)
}

func (s *ResilientClient) ExportTorrent(taskID string) ([]byte, error) {
	c := s.current()
	if c == nil {
		return nil, errResilientClosed
	}
	return c.ExportTorrent(taskID)
}

func (s *ResilientClient) ResumeSeeding(taskID string) error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.ResumeSeeding(taskID)
}

func (s *ResilientClient) StopSeeding(taskID string) error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.StopSeeding(taskID)
}

func (s *ResilientClient) IsPreparing(taskID string) bool {
	c := s.current()
	if c == nil {
		return false
	}
	return c.IsPreparing(taskID)
}

func (s *ResilientClient) Probe(url string) (*api.ProbeResult, error) {
	c := s.current()
	if c == nil {
		return nil, errResilientClosed
	}
	return c.Probe(url)
}

func (s *ResilientClient) ResetTask(taskID string) error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.ResetTask(taskID)
}

func (s *ResilientClient) BTTaskDetail(taskID string) (*api.BTDetail, error) {
	c := s.current()
	if c == nil {
		return nil, errResilientClosed
	}
	return c.BTTaskDetail(taskID)
}

func (s *ResilientClient) Settings() api.Settings {
	c := s.current()
	if c == nil {
		return api.Settings{}
	}
	return c.Settings()
}

func (s *ResilientClient) GetSettings() (api.Settings, error) {
	c := s.current()
	if c == nil {
		return api.Settings{}, errResilientClosed
	}
	return c.GetSettings()
}

func (s *ResilientClient) SaveSettings(v api.Settings) error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.SaveSettings(v)
}

func (s *ResilientClient) ResetSettings() (api.Settings, error) {
	c := s.current()
	if c == nil {
		return api.Settings{}, errResilientClosed
	}
	return c.ResetSettings()
}

func (s *ResilientClient) ResetSourceProfiles() error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.ResetSourceProfiles()
}

func (s *ResilientClient) RemoteBuiltinGet() (api.RemoteBuiltinConfig, error) {
	c := s.current()
	if c == nil {
		return api.RemoteBuiltinConfig{}, errResilientClosed
	}
	return c.RemoteBuiltinGet()
}

func (s *ResilientClient) RemoteBuiltinConfigure(in api.RemoteBuiltinConfig) error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.RemoteBuiltinConfigure(in)
}

func (s *ResilientClient) OAuthBindingList() (api.OAuthBindingList, error) {
	c := s.current()
	if c == nil {
		return api.OAuthBindingList{}, errResilientClosed
	}
	return c.OAuthBindingList()
}

func (s *ResilientClient) OAuthBindingDelete(in api.OAuthBindingDelete) error {
	c := s.current()
	if c == nil {
		return errResilientClosed
	}
	return c.OAuthBindingDelete(in)
}

// Close 结束会话：停掉读循环与事件转发，并通知一次 onClose。
func (s *ResilientClient) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	c := s.cur
	s.mu.Unlock()

	s.stopPump()
	if c != nil {
		_ = c.Close()
	}
	s.fireClose()
	return nil
}

// call 是钩子调用的小包装：钩子为 nil 时什么都不做。钩子里的 panic 由
// client 的读循环兜底（见 client.readLoop），这里不加额外的 recover。
func call(f func()) {
	if f != nil {
		f()
	}
}

// backoff 等待一段退避时间。
//
// 用一个朴素的 Sleep：调用方在每次循环开头都会重新检查会话是否已关闭，
// 而一次会话的退避窗口总共不到 5 秒，为此引入可取消的定时器只会让这段
// 逻辑更难读。
func backoff(d time.Duration) {
	if d > reconnectMax {
		d = reconnectMax
	}
	time.Sleep(d)
}
