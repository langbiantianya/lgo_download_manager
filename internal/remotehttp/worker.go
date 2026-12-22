// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package remotehttp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lgo_download_manager/internal/api"
	"lgo_download_manager/internal/logging"
	"lgo_download_manager/internal/remoteauth"
	"lgo_download_manager/internal/rpc"
	"lgo_download_manager/internal/rpc/addr"
)

// servicePrefix 与 httpx 保持一致：worker 以 HTTP 传输启动，对外暴露的
// 就是这套路径。监督者原样转发，不重新实现任何业务方法。
const servicePrefix = "/lgdm.v1.DownloadService/"

// EnvRemoteWorker 标记「这条 lgdm-engine 是系统用户的降权 worker」。
// worker 只跑 appservice + scheduler，不再开自己的远程监听与认证库，
// 否则它会和主引擎抢同一个对外端口。
const EnvRemoteWorker = "LDM_REMOTE_WORKER"

// WorkerIdentity 描述要拉起的 worker 所属用户。系统用户带 uid/gid/home，
// 启动时据此 setuid 降权；内置用户不走 worker（进程内直连 appservice）。
type WorkerIdentity struct {
	UserID   string
	Username string
	Kind     remoteauth.UserKind
	UID      int
	GID      int
	HomeDir  string
	DataDir  string
}

// WorkerHandle 是一条到用户 worker 的连接，供反向代理使用。
//
// client 走 worker 的 unix socket；token 是 worker httpx 服务的 Bearer
// token，由监督者在转发时注入 Authorization——外部客户端只看到会话 token，
// 永远接触不到 worker 的真实 token。
//
// 每次 Acquire 返回一个独立句柄（各自的 releaseOnce）：一次请求一次 Release，
// 多请求共享同一进程但 refcount 独立，避免长连接被空闲回收打断。
type WorkerHandle struct {
	client  *http.Client
	baseURL string
	token   string

	releaseOnce sync.Once
	release     func()
}

// Release 归还连接（扣减活跃计数、刷新空闲时间）。可重复调用，只生效一次。
func (h *WorkerHandle) Release() {
	if h == nil {
		return
	}
	h.releaseOnce.Do(func() {
		if h.release != nil {
			h.release()
		}
	})
}

// WorkerPool 管理每用户 worker 子进程的生命周期。Acquire 返回连到该用户
// worker 的句柄；worker 懒启动、空闲释放、崩溃由池重拉。
type WorkerPool interface {
	Acquire(ctx context.Context, id WorkerIdentity) (*WorkerHandle, error)
	Close() error
}

// startState 跟踪同一用户正在进行的启动；并发首请求只拉起一个 worker。
type startState struct {
	done chan struct{}
	err  error
}

// pool 是 WorkerPool 的基于子进程的实现。worker 进程复用 lgdm-engine
// 二进制：以独立 config 目录 + unix socket 启动，经 HTTP 传输与监督者通信。
type pool struct {
	mu       sync.Mutex
	workers  map[string]*workerEntry
	starting map[string]*startState
	engine   string
	runtimed string // 存放 unix socket 的运行时目录
	dataRoot string // 用户任务数据根目录（用于逐级设置穿越权限）
	idle     time.Duration
	closed   bool

	// tempRuntime 表示 runtimed 是为规避 unix socket 路径上限而临时创建的
	// 目录，Close 时需要一并清理。
	tempRuntime bool

	// systemAuth 对应 CLI --remote-system-auth。关闭时拒绝为 system 用户
	// 拉起 worker（即便 auth 库里存在该用户）。
	systemAuth bool
}

type workerEntry struct {
	id     WorkerIdentity
	handle *WorkerHandle // 原型句柄（无 release），每次 Acquire 从中派生
	proc   *os.Process
	stdin  io.WriteCloser
	sock   string
	ctx    context.Context
	cancel context.CancelFunc
	last   time.Time
	active int // 活跃请求数：>0 时绝不空闲回收

	// exited 由 Wait goroutine 关闭，表示 worker 进程已退出。
	exited chan struct{}
}

// PoolOptions 是 worker 池的构造参数。
type PoolOptions struct {
	EnginePath string
	RuntimeDir string
	DataRoot   string // 可选；为空时从 WorkerIdentity.DataDir 推断
	Idle       time.Duration
	SystemAuth bool
}

// NewWorkerPool 创建 worker 池。
func NewWorkerPool(opts PoolOptions) (WorkerPool, error) {
	if opts.EnginePath == "" {
		return nil, fmt.Errorf("remotehttp: worker 引擎路径为空")
	}
	if opts.Idle <= 0 {
		opts.Idle = 10 * time.Minute
	}
	if opts.RuntimeDir == "" {
		return nil, fmt.Errorf("remotehttp: 运行时目录为空")
	}
	// unix socket 的 sun_path 上限约 108 字节（Linux）。路径组成是
	// <runtimed>/u-<12hex>/r-<8hex>.sock，最长后缀固定 33 字节；默认
	// ~/.config/... 下容易越界，超过预算时退回短临时目录。
	const socketPathBudget = 100
	runtimeDir := opts.RuntimeDir
	tempRuntime := false
	if len(runtimeDir)+len("/u-")+12+len("/r-")+8+len(".sock") > socketPathBudget {
		short, err := os.MkdirTemp("", "lgdmrt-")
		if err != nil {
			return nil, fmt.Errorf("remotehttp: 创建临时运行时目录: %w", err)
		}
		runtimeDir = short
		tempRuntime = true
	}
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		return nil, fmt.Errorf("remotehttp: 创建运行时目录: %w", err)
	}
	return &pool{
		workers:     make(map[string]*workerEntry),
		starting:    make(map[string]*startState),
		engine:      opts.EnginePath,
		runtimed:    runtimeDir,
		dataRoot:    opts.DataRoot,
		idle:        opts.Idle,
		systemAuth:  opts.SystemAuth,
		tempRuntime: tempRuntime,
	}, nil
}

// Acquire 获取或拉起用户 worker，并返回可用于反向代理的连接句柄。
//
// 同一用户的并发调用由 starting 表串行化：第一个调用者负责启动，其余等待
// 同一个 done 后走「已存在」分支借出自己的句柄。这样避免两个进程抢同一个
// socket 路径、以及清理时互相删掉对方的文件。
func (p *pool) Acquire(ctx context.Context, id WorkerIdentity) (*WorkerHandle, error) {
	if id.Kind == remoteauth.UserSystem && !p.systemAuth {
		return nil, fmt.Errorf("remotehttp: 系统用户认证未启用（需要 --remote-system-auth）")
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, fmt.Errorf("remotehttp: worker 池已关闭")
	}
	if e := p.workers[id.UserID]; e != nil {
		h := p.borrowLocked(id.UserID, e)
		p.mu.Unlock()
		return h, nil
	}
	if st := p.starting[id.UserID]; st != nil {
		p.mu.Unlock()
		select {
		case <-st.done:
			if st.err != nil {
				return nil, st.err
			}
			// worker 已入池，递归走上面的命中分支借一个独立句柄。
			return p.Acquire(ctx, id)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	st := &startState{done: make(chan struct{})}
	p.starting[id.UserID] = st
	p.mu.Unlock()

	e, err := p.start(ctx, id)

	p.mu.Lock()
	delete(p.starting, id.UserID)
	if err != nil {
		st.err = err
		p.mu.Unlock()
		close(st.done)
		return nil, err
	}
	if p.closed {
		p.mu.Unlock()
		p.remove(e, true)
		st.err = fmt.Errorf("remotehttp: worker 池已关闭")
		close(st.done)
		return nil, st.err
	}
	if existing := p.workers[id.UserID]; existing != nil {
		h := p.borrowLocked(id.UserID, existing)
		p.mu.Unlock()
		p.remove(e, true)
		close(st.done)
		return h, nil
	}
	p.workers[id.UserID] = e
	h := p.borrowLocked(id.UserID, e)
	p.mu.Unlock()
	close(st.done)
	go p.watch(e)
	logging.Printf("remotehttp: 拉起 worker user=%s pid=%d", id.Username, e.proc.Pid)
	return h, nil
}

// borrowLocked 为一次请求从 entry 借出独立句柄：每次 Release 都扣减 active、
// 刷新 last；句柄自带的 releaseOnce 只防止同一请求重复归还。调用方须持 p.mu。
func (p *pool) borrowLocked(userID string, e *workerEntry) *WorkerHandle {
	e.last = time.Now()
	e.active++
	h := &WorkerHandle{
		client:  e.handle.client,
		baseURL: e.handle.baseURL,
		token:   e.handle.token,
	}
	h.release = func() {
		p.mu.Lock()
		if cur := p.workers[userID]; cur == e {
			if cur.active > 0 {
				cur.active--
			}
			cur.last = time.Now()
		}
		p.mu.Unlock()
	}
	return h
}

// prepareDataDir 建立隔离的任务数据目录：从数据根到 kind 层只给穿越权限
// （0711），叶子 0700 且系统用户归目标 uid/gid 所有——否则 setuid 后的
// worker 既穿不过父目录、也写不进自己的 config/tasks.sqlite。
func (p *pool) prepareDataDir(id WorkerIdentity) error {
	root := p.dataRoot
	if root == "" {
		// DataDir 形如 <root>/<kind>/<name>；推断出 root 便于逐级授权。
		root = filepath.Dir(filepath.Dir(id.DataDir))
	}
	for _, dir := range []string{root, filepath.Join(root, string(id.Kind))} {
		if err := os.MkdirAll(dir, 0o711); err != nil {
			return fmt.Errorf("remotehttp: 创建数据目录 %s: %w", dir, err)
		}
		// 已存在的目录权限可能更严（如 0700），补上穿越位。
		if err := os.Chmod(dir, 0o711); err != nil {
			return fmt.Errorf("remotehttp: 数据目录穿越权限 %s: %w", dir, err)
		}
	}
	if err := os.MkdirAll(id.DataDir, 0o700); err != nil {
		return fmt.Errorf("remotehttp: 创建用户数据目录: %w", err)
	}
	if err := os.Chmod(id.DataDir, 0o700); err != nil {
		return fmt.Errorf("remotehttp: 用户数据目录权限: %w", err)
	}
	if id.Kind == remoteauth.UserSystem {
		if err := chownPrivateDir(id.DataDir, id.UID, id.GID); err != nil {
			return fmt.Errorf("remotehttp: 用户数据目录归属: %w", err)
		}
	}
	return nil
}

// start 启动一个 worker 子进程并连上它的 httpx 服务。
func (p *pool) start(ctx context.Context, id WorkerIdentity) (*workerEntry, error) {
	if err := p.prepareDataDir(id); err != nil {
		return nil, err
	}

	// socket 放在该用户专属私有目录里，文件名带随机实例后缀：即使两个
	// 实例短暂并存，清理时也不会删掉对方的 socket。
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	userDir := filepath.Join(p.runtimed, "u-"+shortUserDir(id.UserID))
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		return nil, fmt.Errorf("remotehttp: 创建 socket 目录: %w", err)
	}
	// 运行根目录要允许降权 worker 穿过（x），但不能列出他人目录（无 r）。
	if err := os.Chmod(p.runtimed, 0o711); err != nil {
		return nil, fmt.Errorf("remotehttp: 收紧运行根目录权限: %w", err)
	}

	sock := filepath.Join(userDir, fmt.Sprintf("r-%x.sock", nonce[:4]))
	token := base64.RawURLEncoding.EncodeToString(nonce)

	var wantUID, wantGID int // -1 表示不校验属主（内置用户，随服务账号）
	wantUID, wantGID = -1, -1
	cmd := exec.Command(p.engine, "--config", id.DataDir)
	if id.Kind == remoteauth.UserSystem {
		if id.UID <= 0 || id.GID <= 0 {
			return nil, fmt.Errorf("remotehttp: 系统用户 %s 缺少 uid/gid，拒绝以 root 运行 worker", id.Username)
		}
		// socket 目录归目标用户所有，其他用户无法进入；worker setuid 后
		// 正好是该 uid，可以在其中创建 socket。
		if err := chownPrivateDir(userDir, id.UID, id.GID); err != nil {
			return nil, fmt.Errorf("remotehttp: socket 目录归属: %w", err)
		}
		if err := os.Chmod(userDir, 0o700); err != nil {
			return nil, fmt.Errorf("remotehttp: socket 目录权限: %w", err)
		}
		if err := setWorkerCredential(cmd, id.UID, id.GID); err != nil {
			return nil, err
		}
		wantUID, wantGID = id.UID, id.GID
	}
	cmd.Env = workerEnv(id, sock, token)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("remotehttp: worker stdin: %w", err)
	}
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("remotehttp: 启动 worker: %w", err)
	}

	workCtx, cancel := context.WithCancel(context.Background())
	handle, err := dialWorker(workCtx, sock, token, wantUID, wantGID)
	if err != nil {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		cancel()
		_ = os.Remove(sock)
		return nil, err
	}

	e := &workerEntry{
		id: id, handle: handle, proc: cmd.Process, stdin: stdin, sock: sock,
		ctx: workCtx, cancel: cancel, last: time.Now(), exited: make(chan struct{}),
	}
	// Wait goroutine 唯一负责回收子进程并关闭 exited。
	go func() {
		_ = cmd.Wait()
		close(e.exited)
	}()
	return e, nil
}

// shortUserDir 把用户 ID 压成 12 位 hex 目录名，控制 unix socket 路径长度，
// 同时保持按用户隔离（48 位哈希足以避免冲突）。
func shortUserDir(userID string) string {
	sum := sha256.Sum256([]byte(userID))
	return fmt.Sprintf("%x", sum[:6])
}

// workerEnv 构造 worker 子进程环境。抽成独立函数便于断言两件事：
//   - LDM_REMOTE_WORKER=1（worker 不再开自己的远程监听/认证库）；
//   - 系统用户的 HOME/XDG_* 指向目标用户，而不是监督者的 root 家目录。
//
// 先从父进程环境里剔除所有会被下面覆盖的键再追加：父进程（托盘/监督者）
// 往往以 root 运行，LGDM_LOG_DIR 指向 root-only 的日志目录，LGDM_DEBUG
// 让日志走 stderr（worker 的 stderr 是 /dev/null）；降权后的系统用户既打不开
// 父进程日志文件也会因此直接启动失败。剔除后 worker 主程序回退用 --config
// 数据目录作为日志目录（该目录属于目标用户，可写）。
func workerEnv(id WorkerIdentity, sock, token string) []string {
	overwrite := map[string]bool{
		EnvRemoteWorker:        true,
		rpc.EnvEngineChild:     true,
		rpc.EnvEngineListen:    true,
		rpc.EnvEngineToken:     true,
		rpc.EnvEngineTransport: true,
		logging.EnvLogDir:      true,
		logging.EnvDebug:       true,
	}
	if id.Kind == remoteauth.UserSystem {
		overwrite["HOME"] = true
		overwrite["USER"] = true
		overwrite["LOGNAME"] = true
		overwrite["XDG_DATA_HOME"] = true
		overwrite["XDG_CACHE_HOME"] = true
		overwrite["XDG_CONFIG_HOME"] = true
	}
	env := make([]string, 0, len(os.Environ())+16)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if overwrite[key] {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		EnvRemoteWorker+"=1",
		rpc.EnvEngineChild+"=1",
		rpc.EnvEngineListen+"=unix:"+sock,
		rpc.EnvEngineToken+"="+token,
		rpc.EnvEngineTransport+"="+rpc.TransportHTTP,
	)
	if id.Kind == remoteauth.UserSystem {
		home := id.HomeDir
		if home == "" {
			home = id.DataDir
		}
		env = append(env,
			"HOME="+home,
			"USER="+id.Username,
			"LOGNAME="+id.Username,
			"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
			"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
			"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		)
	}
	return env
}

// dialWorker 连到 worker 的 httpx，带短重试等待进程就绪。
// wantUID/wantGID 为 -1 时不校验 socket 属主（内置用户随服务账号运行）。
func dialWorker(ctx context.Context, sock, token string, wantUID, wantGID int) (*WorkerHandle, error) {
	a := addr.Addr{Network: "unix", Address: sock}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return addr.DialContext(ctx, a)
		},
		DisableCompression: true,
		ForceAttemptHTTP2:  false,
	}
	client := &http.Client{Transport: tr}
	base := "http://lgdm" + servicePrefix

	var lastErr error
	for i := 0; i < 40; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				tr.CloseIdleConnections()
				return nil, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
		// 用 get_settings 做一次真实往返：socket 可连不等于服务已就绪。
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+api.MethodGetSettings, http.NoBody)
		if err != nil {
			tr.CloseIdleConnections()
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				// 握手成功后校验 socket 文件的权限与属主：确保只有该 worker
				// 的运行身份能读这个 socket，其他用户进程无法访问。
				if verifyErr := verifySocketPrivate(sock, wantUID, wantGID); verifyErr != nil {
					tr.CloseIdleConnections()
					return nil, verifyErr
				}
				return &WorkerHandle{client: client, baseURL: base, token: token}, nil
			}
			lastErr = fmt.Errorf("worker 握手返回 HTTP %d", resp.StatusCode)
			continue
		}
		lastErr = err
	}
	tr.CloseIdleConnections()
	return nil, fmt.Errorf("remotehttp: 连接 worker 超时: %w", lastErr)
}

// watch 监视 worker 进程退出与空闲超时。任一发生都从池中摘除，下次
// Acquire 重拉（崩溃自愈）。有活跃请求（active>0）时绝不空闲回收，否则
// stream_messages 这类长连接会被拦腰截断。
func (p *pool) watch(e *workerEntry) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-e.ctx.Done():
			return
		case <-e.exited:
			p.remove(e, false)
			return
		case <-ticker.C:
			p.mu.Lock()
			idle := e.active == 0 && time.Since(e.last) > p.idle
			p.mu.Unlock()
			if idle {
				logging.Printf("remotehttp: worker 空闲释放 user=%s", e.id.Username)
				p.remove(e, true)
				return
			}
		}
	}
}

// remove 从池里摘除 worker 并释放资源。kill=true 时强杀进程。
func (p *pool) remove(e *workerEntry, kill bool) {
	p.mu.Lock()
	if p.workers[e.id.UserID] == e {
		delete(p.workers, e.id.UserID)
	}
	p.mu.Unlock()

	e.cancel()
	if h := e.handle; h != nil {
		if tr, ok := h.client.Transport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
	}
	if e.stdin != nil {
		_ = e.stdin.Close() // 触发 engine 优雅退出
	}
	if kill && e.proc != nil {
		_ = e.proc.Kill()
	}
	// 只删自己带 nonce 的 socket；目录里若有新实例的 socket，os.Remove 会
	// 因目录非空而失败（无害），绝不会误删新实例的通道。
	_ = os.Remove(e.sock)
	_ = os.Remove(filepath.Dir(e.sock))
}

// Close 关闭全部 worker。
func (p *pool) Close() error {
	p.mu.Lock()
	p.closed = true
	entries := make([]*workerEntry, 0, len(p.workers))
	for _, e := range p.workers {
		entries = append(entries, e)
	}
	p.workers = make(map[string]*workerEntry)
	p.mu.Unlock()

	for _, e := range entries {
		p.remove(e, true)
	}
	if p.tempRuntime {
		_ = os.RemoveAll(p.runtimed)
	}
	return nil
}
