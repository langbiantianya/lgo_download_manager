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
	// switchDialTimeout 是热切换/重连时单次建连（含握手）的上限。
	switchDialTimeout = 10 * time.Second
)

// Resyncer 是可选能力：连接重建之后通知界面重新拉取一次状态。
//
// 断线期间的事件全部丢失，重连成功并不代表界面上的数据是对的。把它做成
// 可选接口而不是 Client 的必需方法：只有真正会重连的实现（Switcher）才有
// 意义，测试里的简单实现不必被迫实现一个空壳。
type Resyncer interface {
	SetOnResync(f func())
}

// TransportSwitcher 是可选能力：运行中切换连接协议。
type TransportSwitcher interface {
	// Switch 用 transport 重新连接。两种协议都连不上时返回错误，且**保留
	// 当前连接**——切换失败不该顺手把用户已经能用的界面弄断。
	Switch(ctx context.Context, transport string) error
	// Transport 返回当前实际生效的协议（可能是兜底的结果）。
	Transport() string
	// Fallback 报告当前连接是不是兜底来的（首选协议没连上）。
	Fallback() bool
}

// Switcher 是 UI 侧持有的客户端：在可切换的底层传输之上提供 rpc.Client。
//
// 它解决三件事，三者都要求「连接可以在不重启 UI 子进程的前提下换掉」：
//   - 首选协议失败时自动改用另一种（双向兜底）；
//   - 用户在「设置」里切换协议时立刻生效；
//   - 事件流断开后自动重连，而不是把「界面卡在旧数据上」丢给用户。
//
// 对界面而言它就是一个 Client：订阅者拿到的通道在整个会话内不变，钩子注册
// 一次就够，换连接由本类型在内部完成。
type Switcher struct {
	endpoint  string
	token     string
	preferred string

	mu        sync.Mutex
	cur       *client
	transport string
	fellBack  bool
	// gen 是「当前底层客户端」的代号。每次换连接自增，回调据此判断自己
	// 属不属于当前连接——旧连接收尾时触发的 onClose 必须被忽略，否则一次
	// 主动切换会被当成断线，反过来又触发一次重连。
	gen        uint64
	closed     bool
	switching  bool // 热切换/重连进行中，避免重复进入
	hookMu     sync.Mutex
	onShow     func()
	onAddTask  func(api.ShowAddTaskParams)
	onLanguage func()
	onClose    func()
	onResync   func()

	// pendingAdd 缓存「弹出新建任务对话框」的请求，直到界面注册回调。
	//
	// client 那层有同样的机制，但装上「读时取值」的包装之后，那里的队列
	// 在安装时就被排空了：界面还没注册钩子时到达的转发请求会在包装里被
	// 丢掉。所以这一层必须自己再兜一次。
	pendingAdd []api.ShowAddTaskParams

	subMu sync.Mutex
	subs  []chan api.Event

	pumpMu     sync.Mutex
	pumpCancel context.CancelFunc
}

// 编译期断言。
var (
	_ Client            = (*Switcher)(nil)
	_ Resyncer          = (*Switcher)(nil)
	_ TransportSwitcher = (*Switcher)(nil)
)

// DialSwitcher 建立可切换客户端：先按 preferred 连，失败自动改用另一种。
//
// preferred 为空时按 grpc 处理（与业务进程的默认首选一致）。
func DialSwitcher(ctx context.Context, endpoint, token, preferred string) (*Switcher, error) {
	s := &Switcher{
		endpoint:  endpoint,
		token:     token,
		preferred: normalizeTransport(preferred),
	}
	lc, name, fellBack, err := dialFallback(ctx, endpoint, token, s.preferred)
	if err != nil {
		return nil, err
	}
	s.cur = lc
	s.transport = name
	s.fellBack = fellBack
	s.gen = 1
	s.install(lc, s.gen)
	if fellBack {
		logging.Printf("rpc: 首选传输 %s 连不上，已自动改用 %s", s.preferred, name)
	}
	return s, nil
}

// normalizeTransport 把协议名归一为 grpc / http，其余（含空值）落到 grpc。
func normalizeTransport(name string) string {
	if name == TransportHTTP {
		return TransportHTTP
	}
	return TransportGRPC
}

// otherTransport 返回另一种协议。
func otherTransport(name string) string {
	if name == TransportHTTP {
		return TransportGRPC
	}
	return TransportHTTP
}

// dialFallback 按「先 preferred、再另一种」的顺序建连，返回实际用上的协议
// 以及是否走了兜底。
func dialFallback(ctx context.Context, endpoint, token, preferred string) (*client, string, bool, error) {
	order := []string{normalizeTransport(preferred)}
	order = append(order, otherTransport(order[0]))

	var firstErr error
	for i, name := range order {
		attemptCtx, cancel := context.WithTimeout(ctx, switchDialTimeout)
		c, err := dialTransport(attemptCtx, name, endpoint, token)
		cancel()
		if err == nil {
			return c, name, i > 0, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		logging.Printf("rpc: 用 %s 连接失败: %v", name, err)
	}
	return nil, "", false, fmt.Errorf("rpc: 两种传输都连不上: %w", firstErr)
}

// install 把钩子与订阅接到一条新的底层客户端上。
func (s *Switcher) install(lc *client, gen uint64) {
	// 钩子都装成「读时取值」的包装：界面后来重新注册钩子时不必再碰底层
	// 客户端，也就不会把这里的 onClose 包装覆盖掉——覆盖掉的后果是断线时
	// 直接当会话结束，重连根本没机会发生。
	lc.SetOnShow(s.fireShow)
	lc.SetOnShowAddTask(s.fireAddTask)
	lc.SetOnLanguage(s.fireLanguage)
	// onClose 必须带 gen：只有「当前连接」断开才算断线，旧连接被换掉时
	// 触发的那次回调要忽略。
	lc.SetOnClose(func() { s.handleUnderlyingClose(gen) })

	s.startPump(lc)
}

// startPump 把底层客户端的事件流转发到订阅者自己的通道上。
//
// 订阅者拿到的通道由 Switcher 创建、整个会话内不变，所以换连接时界面不用
// 重新订阅，也不会漏掉「换连接那一刻之后」的事件。
func (s *Switcher) startPump(lc *client) {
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
func (s *Switcher) stopPump() {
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
func (s *Switcher) broadcast(ev api.Event) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	for _, ch := range s.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// Subscribe 订阅进度事件。返回的通道在整个会话内有效，换连接时保持打开。
func (s *Switcher) Subscribe() (<-chan api.Event, func()) {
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
func (s *Switcher) handleUnderlyingClose(gen uint64) {
	s.mu.Lock()
	if s.closed || gen != s.gen || s.switching {
		s.mu.Unlock()
		return
	}
	s.switching = true
	s.mu.Unlock()

	go s.reconnect()
}

// reconnect 依次尝试两种协议，任一成功即接管会话；全部失败才把「连接断开」
// 报给界面。
func (s *Switcher) reconnect() {
	defer func() {
		s.mu.Lock()
		s.switching = false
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
		endpoint, token, want := s.endpoint, s.token, s.preferred
		s.mu.Unlock()

		lc, name, fellBack, err := dialFallback(context.Background(), endpoint, token, want)
		if err != nil {
			continue
		}
		if !s.swap(lc, name, fellBack) {
			return
		}
		logging.Printf("rpc: 事件流已重连（%s）", name)
		// 断线期间的事件全丢了：让界面重新拉一次状态，而不是停在一份
		// 越放越旧的快照上。
		s.resync()
		return
	}
	logging.Println("rpc: 事件流重连失败，会话结束")
	s.fireClose()
}

// Switch 用指定协议重新连接（运行中热切换）。
func (s *Switcher) Switch(ctx context.Context, transport string) error {
	transport = normalizeTransport(transport)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("rpc: 会话已关闭")
	}
	endpoint, token := s.endpoint, s.token
	s.mu.Unlock()

	lc, name, fellBack, err := dialFallback(ctx, endpoint, token, transport)
	if err != nil {
		// 保留旧连接：切换失败不等于原来的连接坏了。
		return err
	}

	s.mu.Lock()
	s.preferred = transport
	s.mu.Unlock()

	if !s.swap(lc, name, fellBack) {
		return errors.New("rpc: 会话已关闭")
	}
	s.resync()
	return nil
}

// swap 用新连接接管会话，并收掉旧的。返回 false 表示会话已关闭，新连接已被
// 丢弃。
func (s *Switcher) swap(lc *client, transport string, fellBack bool) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = lc.Close()
		return false
	}
	old := s.cur
	s.cur = lc
	s.transport = transport
	s.fellBack = fellBack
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

// Transport 返回当前实际生效的协议。
func (s *Switcher) Transport() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transport
}

// Fallback 报告当前连接是否为兜底结果。
func (s *Switcher) Fallback() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fellBack
}

// SetOnShow 注册「显示窗口」回调。
func (s *Switcher) SetOnShow(f func()) {
	s.hookMu.Lock()
	s.onShow = f
	s.hookMu.Unlock()
}

// SetOnShowAddTask 注册「弹出新建任务对话框」回调，并补发注册前排队的请求。
func (s *Switcher) SetOnShowAddTask(f func(api.ShowAddTaskParams)) {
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

// SetOnLanguage 注册「语言变更」回调。
func (s *Switcher) SetOnLanguage(f func()) {
	s.hookMu.Lock()
	s.onLanguage = f
	s.hookMu.Unlock()
}

// SetOnClose 注册「会话结束」回调。若会话在注册之前就已经结束，立刻补一次。
//
// 底层客户端的 onClose 永远是本类型自己的断线处理器（见 install），用户
// 回调只在这里登记——否则一次注册就会把重连逻辑顶掉。
func (s *Switcher) SetOnClose(f func()) {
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
func (s *Switcher) SetOnResync(f func()) {
	s.hookMu.Lock()
	s.onResync = f
	s.hookMu.Unlock()
}

// fireShow / fireAddTask / fireLanguage 是装到底层客户端上的包装：调用时
// 才去读当前登记的钩子，所以界面重新注册钩子不需要再碰底层客户端。
func (s *Switcher) fireShow() {
	s.hookMu.Lock()
	f := s.onShow
	s.hookMu.Unlock()
	call(f)
}

func (s *Switcher) fireAddTask(p api.ShowAddTaskParams) {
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

func (s *Switcher) fireLanguage() {
	s.hookMu.Lock()
	f := s.onLanguage
	s.hookMu.Unlock()
	call(f)
}

// resync 触发一次状态重拉。
func (s *Switcher) resync() {
	s.hookMu.Lock()
	f := s.onResync
	s.hookMu.Unlock()
	call(f)
}

// fireClose 通知界面会话结束。
func (s *Switcher) fireClose() {
	s.hookMu.Lock()
	f := s.onClose
	s.hookMu.Unlock()
	call(f)
}

func (s *Switcher) current() *client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

var errSwitcherClosed = errors.New("rpc: 会话已关闭")

// ---- rpc.Client 实现：全部转发给当前连接 ----

func (s *Switcher) List(filter api.StatusFilter, sort api.TaskSort) ([]*api.Task, error) {
	c := s.current()
	if c == nil {
		return nil, errSwitcherClosed
	}
	return c.List(filter, sort)
}

func (s *Switcher) AddTask(in api.AddTaskInput) (*api.Task, error) {
	c := s.current()
	if c == nil {
		return nil, errSwitcherClosed
	}
	return c.AddTask(in)
}

func (s *Switcher) Start(taskID string) error {
	c := s.current()
	if c == nil {
		return errSwitcherClosed
	}
	return c.Start(taskID)
}

func (s *Switcher) Pause(taskID string) error {
	c := s.current()
	if c == nil {
		return errSwitcherClosed
	}
	return c.Pause(taskID)
}

func (s *Switcher) Delete(taskID string) error {
	c := s.current()
	if c == nil {
		return errSwitcherClosed
	}
	return c.Delete(taskID)
}

func (s *Switcher) IsPreparing(taskID string) bool {
	c := s.current()
	if c == nil {
		return false
	}
	return c.IsPreparing(taskID)
}

func (s *Switcher) Probe(url string) (*api.ProbeResult, error) {
	c := s.current()
	if c == nil {
		return nil, errSwitcherClosed
	}
	return c.Probe(url)
}

func (s *Switcher) BTTaskDetail(taskID string) (*api.BTDetail, error) {
	c := s.current()
	if c == nil {
		return nil, errSwitcherClosed
	}
	return c.BTTaskDetail(taskID)
}

func (s *Switcher) Settings() api.Settings {
	c := s.current()
	if c == nil {
		return api.Settings{}
	}
	return c.Settings()
}

func (s *Switcher) SaveSettings(v api.Settings) error {
	c := s.current()
	if c == nil {
		return errSwitcherClosed
	}
	return c.SaveSettings(v)
}

func (s *Switcher) ResetSourceProfiles() error {
	c := s.current()
	if c == nil {
		return errSwitcherClosed
	}
	return c.ResetSourceProfiles()
}

// Close 结束会话：停掉读循环与事件转发，并通知一次 onClose。
func (s *Switcher) Close() error {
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
