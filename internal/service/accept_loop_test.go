// accept_loop_test.go：acceptLoop 错误三分类（批⑨ P1-4，T8）与 Run 致命退出（T9）。
// 全部用假监听器直接驱动 acceptLoop / Run，不起真服务——R7 纪律：不在有服务协程
// 存活时换 os.Stderr（-json/-race 下会红）；本包测试不用 t.Parallel（换包级
// acceptRetryBase 才安全）。
package service

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// scriptedListener 脚本化假监听器：按序消费 steps；耗尽后恒返回 io.EOF（对
// acceptLoop 是致命错误——用例若多走一步会经 fatal chan 暴露，不会静默挂死）。
// Close 置位 closed，之后 Accept 恒返回 net.ErrClosed（镜像真监听器的 Close 语义）。
type scriptedListener struct {
	mu     sync.Mutex
	steps  []acceptStep // 顺序消费；耗尽见上
	closed atomic.Bool
}

// acceptStep 是一次 Accept 的脚本化结果（conn 与 err 互斥——零值 conn + err 组合）。
type acceptStep struct {
	conn net.Conn
	err  error
}

func (l *scriptedListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed.Load() {
		return nil, net.ErrClosed
	}
	if len(l.steps) == 0 {
		return nil, io.EOF
	}
	step := l.steps[0]
	l.steps = l.steps[1:]
	return step.conn, step.err
}

func (l *scriptedListener) Close() error {
	l.closed.Store(true)
	return nil
}

func (l *scriptedListener) Addr() net.Addr {
	return &net.UnixAddr{Name: "stub", Net: "unix"}
}

// closeSignalConn 在 Close 时关闭 done：给测试一个真正的 happens-before 边
// （handleConn 以 defer Close 收尾——它发生在最后一笔 stderr 写之后）。
type closeSignalConn struct {
	net.Conn
	done chan struct{}
}

func (c *closeSignalConn) Close() error {
	select {
	case <-c.done:
	default:
		close(c.done)
	}
	return c.Conn.Close()
}

// remaining 返回尚未消费的脚本步数（验证循环恰好走到预期那一步）。
func (l *scriptedListener) remaining() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.steps)
}

// waitAcceptDone 起 acceptLoop 并等待其结束（5s 超时；卡死直接 Fatal 而非挂测试）。
func waitAcceptDone(t *testing.T, s *Server, ln *scriptedListener, fatal chan error) chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.acceptLoop(ln, fatal)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("acceptLoop did not return within 5s")
	}
	return done
}

// readServiceLog 读 captureServiceLog 截获的服务日志全文。
func readServiceLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read captured service log: %v", err)
	}
	return string(data)
}

// T8a 临时错误退避重试：[EMFILE, ECONNABORTED, pipeConn, ErrClosed] → 循环继续、
// fatal 空、stderr 恰两条 transient 日志、走到 ErrClosed 才静默返回。旧代码在首个
// 错误即 return（控制面聋死），本用例正是防回归。
func TestAcceptLoopRetriesTransientErrors(t *testing.T) {
	dir := shortTempDir(t)
	logPath := filepath.Join(dir, "svc.log")
	// 换 os.Stderr 必须在起 acceptLoop 协程之前（R7）；Cleanup 还原时协程已结束
	//（测试体内等 done + 等 handleConn 的 Close 信号，见下）。
	captureServiceLog(t, logPath)
	// 生产退避 50ms 起——压到 1ms 免等 150ms+；Cleanup 还原（LIFO 先于 stderr 还原）
	acceptRetryBase = 1 * time.Millisecond
	t.Cleanup(func() { acceptRetryBase = 50 * time.Millisecond })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewServer(DefaultServerConfig()) // T8 不调 Run：cfg 路径不被触碰
	s.rootCtx = ctx
	allowTrust(s)

	pipe, _ := net.Pipe() // handleConn 对 pipe 连接：peerUID 不支持 → 记错误行并 Close，不 panic
	c1 := &closeSignalConn{Conn: pipe, done: make(chan struct{})}
	ln := &scriptedListener{steps: []acceptStep{
		{err: syscall.EMFILE},
		{err: syscall.ECONNABORTED},
		{conn: c1},
		{err: net.ErrClosed}, // 模拟 Run 收尾关 listener → 静默返回
	}}
	fatal := make(chan error, 1)
	waitAcceptDone(t, s, ln, fatal)
	// handleConn 的收尾信号是 Close（defer）——等到它即保证 Cleanup 还原 os.Stderr 时不再
	// 有任何服务协程在读它（-race 干净）。WHY 用 channel 而非「日志行落盘」：日志行落盘
	// 后 handleConn 仍可能活着（code-reviewer P3-1），缺 happens-before 边。
	select {
	case <-c1.done:
	case <-time.After(2 * time.Second):
		t.Fatal("handleConn never closed the accepted conn")
	}
	select {
	case err := <-fatal:
		t.Fatalf("fatal channel must stay empty on transient+shutdown sequence, got %v", err)
	default:
	}
	if n := ln.remaining(); n != 0 {
		t.Fatalf("acceptLoop returned with %d unconsumed steps (must run to the ErrClosed step)", n)
	}
	if got := strings.Count(readServiceLog(t, logPath), "accept transient error"); got != 2 {
		t.Fatalf("transient error log lines = %d, want 2; log = %q", got, readServiceLog(t, logPath))
	}
}

// T8b 致命错误直达 fatal chan：[EBADF] → 循环返回、fatal 收到包装 EBADF 的错误、
// stderr 含 accept fatal error。
func TestAcceptLoopFatalErrorReachesFatalChan(t *testing.T) {
	dir := shortTempDir(t)
	logPath := filepath.Join(dir, "svc.log")
	captureServiceLog(t, logPath)

	s := NewServer(DefaultServerConfig())
	s.rootCtx = context.Background() // 无关停竞态：纯致命路径
	allowTrust(s)

	ln := &scriptedListener{steps: []acceptStep{{err: syscall.EBADF}}}
	fatal := make(chan error, 1)
	waitAcceptDone(t, s, ln, fatal)

	select {
	case err := <-fatal:
		if !errors.Is(err, syscall.EBADF) {
			t.Fatalf("fatal err = %v, want wrapping EBADF", err)
		}
	default:
		t.Fatal("fatal channel empty; want wrapped EBADF error")
	}
	if !strings.Contains(readServiceLog(t, logPath), "accept fatal error") {
		t.Fatalf("log missing %q; log = %q", "accept fatal error", readServiceLog(t, logPath))
	}
}

// T8c 退避睡眠中 ctx 取消 → 静默返回：fatal 空、1s 内结束（select 的 Done 分支）。
// 等 log 里出现第一条 transient 再取消——确定性命中退避窗口而非 Accept 前的竞态。
func TestAcceptLoopStopsSilentlyWhenContextCancelledDuringBackoff(t *testing.T) {
	dir := shortTempDir(t)
	logPath := filepath.Join(dir, "svc.log")
	captureServiceLog(t, logPath)
	// 保持生产默认 50ms 起倍增——取消要落在退避睡眠窗口内
	ctx, cancel := context.WithCancel(context.Background())
	s := NewServer(DefaultServerConfig())
	s.rootCtx = ctx
	allowTrust(s)

	ln := &scriptedListener{steps: []acceptStep{
		{err: syscall.EMFILE}, {err: syscall.EMFILE}, {err: syscall.EMFILE},
		{err: syscall.EMFILE}, {err: syscall.EMFILE}, {err: syscall.EMFILE},
		{err: syscall.EMFILE}, {err: syscall.EMFILE},
	}}
	fatal := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.acceptLoop(ln, fatal)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(readServiceLog(t, logPath), "accept transient error") {
		if time.Now().After(deadline) {
			t.Fatal("first transient error never logged; loop may not be in backoff")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("acceptLoop did not stop within 1s of ctx cancel during backoff")
	}
	select {
	case err := <-fatal:
		t.Fatalf("fatal channel must stay empty on ctx-cancel stop, got %v", err)
	default:
	}
}

// T9 Run 致命退出（崩溃语义，方案 R6）：netListen 缝注入脚本监听器，首错 EBADF →
// Run 5s 内返回非 nil 且包装 EBADF 的错误（→ RunCLI → exit 1 → launchd 拉起）。
// 夹具走 LoadConfigFile/seedSnapshot/adoptOrphans 全真实路径：PIDPath 缺失 →
// adoptOrphans 无副作用返回 nil（F14 stub 夹具纪律）。
func TestRunReturnsAcceptFatalError(t *testing.T) {
	dir := shortTempDir(t)
	cfg, _ := writeServiceFixture(t, dir)
	srv := NewServer(cfg)
	allowTrust(srv)
	srv.netListen = func(network, addr string) (net.Listener, error) {
		// 镜像 net.Listen 的副作用：真监听会在 sun_path 落一个 sock 文件，listen()
		// 随后的 chmod 0666 要求它在位（脚本监听器不建文件会让 chmod ENOENT 先于
		// accept 失败）——chmod 对普通文件同样成立；本用例只关心 accept 致命退出。
		if err := os.WriteFile(cfg.SockPath, nil, 0o666); err != nil {
			return nil, err
		}
		return &scriptedListener{steps: []acceptStep{{err: syscall.EBADF}}}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	t.Cleanup(cancel) // 兜底：Run 已在断言中返回；超时分支靠它收敛（幂等）

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Run returned nil on fatal accept error; want EBADF-wrapped error")
		}
		if !errors.Is(err, syscall.EBADF) {
			t.Fatalf("Run err = %v, want wrapping EBADF", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return within 5s on fatal accept error (old code hangs here forever)")
	}
}

// TestIsTemporaryAcceptErrorClassification 分类锁点（code-reviewer P3-2）：生产路径的
// Accept 错误是 *net.OpError → *os.SyscallError → syscall.Errno 三层包装——必须经
// errors.Is 解包命中；改回类型断言/== 比较会在此红。
func TestIsTemporaryAcceptErrorClassification(t *testing.T) {
	wrapped := func(errno syscall.Errno) error {
		return &net.OpError{Op: "accept", Net: "unix", Err: os.NewSyscallError("accept", errno)}
	}
	for _, errno := range []syscall.Errno{
		syscall.EINTR, syscall.EMFILE, syscall.ENFILE, syscall.EAGAIN, syscall.EWOULDBLOCK,
		syscall.ETIMEDOUT, syscall.ECONNABORTED, syscall.ECONNRESET,
	} {
		if !isTemporaryAcceptError(wrapped(errno)) {
			t.Errorf("wrapped %v must be classified transient", errno)
		}
	}
	for _, errno := range []syscall.Errno{syscall.EBADF, syscall.EINVAL, syscall.ENOTSOCK, syscall.EPERM} {
		if isTemporaryAcceptError(wrapped(errno)) {
			t.Errorf("wrapped %v must stay fatal", errno)
		}
	}
	if !isTemporaryAcceptError(syscall.EMFILE) {
		t.Error("bare errno must be classified transient too")
	}
	if isTemporaryAcceptError(net.ErrClosed) {
		t.Error("net.ErrClosed is the shutdown signal, not a transient accept error")
	}
}
