package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// stubTunSeams 覆盖 TUN 分流全局缝隙（客户端工厂→假服务；锚→临时文件；TUN 形态
// 的内核 API 入口→短路径桩，绝不触真 /var/run socket / 真锚目录），
// t.Cleanup 还原。
func stubTunSeams(t *testing.T, svc *fakeTunService) string {
	t.Helper()
	old := tunNewClient
	tunNewClient = func(time.Duration) (tunServiceClientT, error) { return svc, nil }
	t.Cleanup(func() { tunNewClient = old })
	anchor := filepath.Join(stubSocketDir(t), "service.json")
	if err := os.WriteFile(anchor, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldCfg := tunServiceConfigPath
	tunServiceConfigPath = anchor
	t.Cleanup(func() { tunServiceConfigPath = oldCfg })
	stubBrokerSockPath(t)
	return anchor
}

// stubBrokerSockPath 把 TUN 形态的内核 API 入口缝隙（tunBrokerSockPath）指向短路径
// 桩并返回该路径（默认无监听=不可达；需要可达的用例自行 listenVersionStubAt）。
// 绝不触真锚目录的 <anchor>/core.sock。
func stubBrokerSockPath(t *testing.T) string {
	t.Helper()
	sock := filepath.Join(stubSocketDir(t), "broker.sock")
	old := tunBrokerSockPath
	tunBrokerSockPath = sock
	t.Cleanup(func() { tunBrokerSockPath = old })
	return sock
}

// versionMux 最小 /version 桩（双确认/探活/就绪轮询共用）。
func versionMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"version":"stub"}`))
	})
	return mux
}

// listenVersionStubAt 在指定 socket 路径上起 /version 桩（用户态 sock 与 TUN 代理
// 入口桩共用）。
func listenVersionStubAt(t *testing.T, sockPath string) {
	t.Helper()
	listenHandlerAt(t, sockPath, versionMux())
}

// listenHandlerAt 在指定 socket 路径上起指定 handler 的桩；t.Cleanup 关停并摘除。
func listenHandlerAt(t *testing.T, sockPath string, handler http.Handler) {
	t.Helper()
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen stub sock: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = os.Remove(sockPath)
	})
}

// listenVersionStub 在指定 home 的 core.sock 上起 /version 桩（startCoreViaService
// 双确认、postHandshake 探活、waitCoreReady 用）。
func listenVersionStub(t *testing.T, home paths.Home) {
	t.Helper()
	listenVersionStubAt(t, home.SockFile())
}

// TestStartCoreViaServiceGenerationCarried startCore 分流（§2.1 分流 1）：服务 start
// 请求携带 state.Generation+1（§3.1 携带方统一=start 进程）；服务拒收 → 显式报错。
func TestStartCoreViaServiceGenerationCarried(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	st := store.DefaultState()
	st.Core.Generation = 7
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	svc := &fakeTunService{startOK: true, startPID: 4242}
	stubTunSeams(t, svc)
	listenVersionStubAt(t, tunBrokerSockPath) // /version 双确认（TUN 形态拨代理入口）

	pid, err := startCoreViaService(context.Background(), home, "stub")
	if err != nil {
		t.Fatalf("startCoreViaService: %v", err)
	}
	if pid != 4242 {
		t.Fatalf("pid = %d, want 4242", pid)
	}
	if len(svc.starts) != 1 || svc.starts[0] != 8 {
		t.Fatalf("service start gens = %v, want [8] (state 7 + 1)", svc.starts)
	}

	// 服务拒收 → 报错带指引
	svc2 := &fakeTunService{startRefused: "stale generation"}
	stubTunSeams(t, svc2)
	_, err = startCoreViaService(context.Background(), home, "stub")
	if err == nil || !strings.Contains(err.Error(), "stale generation") {
		t.Fatalf("err = %v, want refusal surfaced", err)
	}
}

// TestRunTunBranchEndToEnd Run TUN 分流端到端（三处分流联动，桩化全部外效）：
// tun_enabled=true → 不 spawn 用户态（root pid 来自服务 status）、state.Core.Tun=true、
// ApplySysProxy 强制 false；SIGINT → 服务 stop + markStopped（Tun 清零）。
func TestRunTunBranchEndToEnd(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	if err := home.Ensure(); err != nil {
		t.Fatal(err)
	}
	seedRuntimeInputs(t, home)
	settings := store.DefaultSettings()
	settings.TunEnabled = true
	settings.PanelEnabled = false // 跳过网关（避免测试绑真实端口）
	if err := store.SaveSettings(home, settings); err != nil {
		t.Fatal(err)
	}
	writeExecutableCore(t, home) // Run 的 VerifyBinary 前置（TUN 模式下不 spawn，仅校验）

	svc := &fakeTunService{startOK: true, startPID: 424242}
	stubTunSeams(t, svc)
	// startCoreViaService 双确认 + postHandshake 探活：本会话 settings 是 TUN 形态，
	// 两处都按 settings 拨代理入口（批⑥b §4.3）
	listenVersionStubAt(t, tunBrokerSockPath)

	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), home, StartOptions{ApplySysProxy: true})
	}()
	// 轮询 state：TUN 分流已写入（root pid + Tun 标记 + applied 强制 false）
	deadline := time.Now().Add(15 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("Run did not converge state within 15s")
		}
		st, err := store.LoadState(home)
		if err == nil && st.Core.Tun && st.Core.PID == 424242 && !st.SysProxy.Applied {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(svc.starts) != 1 || svc.starts[0] != 1 {
		t.Fatalf("service start gens = %v, want [1]", svc.starts)
	}
	// SIGINT → waitLoopTun 信号分支 → shutdownSequenceTun
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatalf("self sigint: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after SIGINT")
	}
	if svc.stopCount() != 1 {
		t.Fatalf("service stops = %d, want exactly 1 (signal shutdown)", svc.stopCount())
	}
	st, _ := store.LoadState(home)
	if st.Core.Tun || st.Core.Desired != store.DesiredStopped || st.Core.PID != 0 {
		t.Fatalf("state after shutdown = %+v, want stopped + Tun cleared", st.Core)
	}
}

// TestCleanupResiduesTunBranchServiceRequest cleanupResidues TUN 分支（§2.1 分流 3）：
// root 孤儿 → 服务 stop 请求（桩），绝不进用户态 kill（孤儿进程不被触碰）。
func TestCleanupResiduesTunBranchServiceRequest(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	svc := &fakeTunService{startOK: true}
	stubTunSeams(t, svc)
	orphanPID := startCmdlineOrphan(t, home)

	st := store.DefaultState()
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: orphanPID, Generation: 3, Tun: true}
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	if err := cleanupResidues(home); err != nil {
		t.Fatalf("cleanupResidues: %v", err)
	}
	if svc.stopCount() != 1 {
		t.Fatalf("service stops = %d, want exactly 1 (orphan reclaim via service)", svc.stopCount())
	}
	st, _ = store.LoadState(home)
	if st.Core.PID != 0 {
		t.Fatalf("state PID = %d, want cleared", st.Core.PID)
	}
	assertOrphanStubUntouched(t, orphanPID, home, "orphan process must not be touched by user-mode kill")
}

// TestCleanupResiduesTunAnchorMissing 锚缺失（uninstall 半途角态）→ 报错指引，
// 不进注定 EPERM 的 kill（评审三轮 P3）。
func TestCleanupResiduesTunAnchorMissing(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	orphanPID := startCmdlineOrphan(t, home)
	old := tunServiceConfigPath
	tunServiceConfigPath = filepath.Join(stubSocketDir(t), "missing.json")
	t.Cleanup(func() { tunServiceConfigPath = old })

	st := store.DefaultState()
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: orphanPID, Generation: 3, Tun: true}
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	err := cleanupResidues(home)
	if err == nil || !strings.Contains(err.Error(), "tun status") {
		t.Fatalf("err = %v, want anchor-missing guidance", err)
	}
	assertOrphanStubUntouched(t, orphanPID, home, "orphan must NOT be killed (no EPERM kill attempt in corner state)")
}

// TestWaitOrphanStubLiveRejectsDeadStub 守卫自身语义：启动后立即退出、尚未回收的桩
// （僵尸——仍回应 kill(pid, 0)，命令行已不可见）必须被判为「没活着」，不得放行。
func TestWaitOrphanStubLiveRejectsDeadStub(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	argv0 := filepath.Join(home.String(), "bin", "mihomo")
	cmd := exec.Command("/bin/sh", "-c", ":", "tw-orphan", "-d", home.String())
	cmd.Args[0] = argv0
	if err := cmd.Start(); err != nil {
		t.Fatalf("spawn dead stub: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
	pid := cmd.Process.Pid
	// 不 Wait：回收之后 kill(pid, 0) 才会 ESRCH，那就测不到「僵尸」这一半
	deadline := time.Now().Add(3 * time.Second)
	for !strings.HasPrefix(psState(pid), "Z") {
		if time.Now().After(deadline) {
			t.Fatalf("dead stub (pid %d) never became a zombie (ps stat=%q)", pid, psState(pid))
		}
		time.Sleep(20 * time.Millisecond)
	}
	err := waitOrphanStubLive(pid, home, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "not a live mihomo-looking process") {
		t.Fatalf("waitOrphanStubLive on a zombie = %v, want the not-live error", err)
	}
}

// TestOrphanStatLive 钉住状态列判据：僵尸与「退出中」都不算活，停住（T）算活——进程还在、
// 身份完好，生产代码也只会 kill 不会 stop。退出中的真实进程没法稳定造出来（只能靠启动即被
// 杀的桩去撞那段窗口），所以直接对判据列表测。
func TestOrphanStatLive(t *testing.T) {
	cases := []struct {
		stat string
		want bool
	}{
		{"S", true}, {"Ss", true}, {"SN", true}, {"S+", true}, {"U", true}, {"R", true}, {"I", true},
		{"T", true},
		{"UE", false}, {"Z", false}, {"", false},
	}
	for _, c := range cases {
		if got := orphanStatLive(c.stat); got != c.want {
			t.Errorf("orphanStatLive(%q) = %v, want %v", c.stat, got, c.want)
		}
	}
}

// startCmdlineOrphan 起一个「argv0 basename=mihomo 且命令行含 -d <home>」的存活
// 进程（孤儿身份桩；TUN 分支只判身份/存活并走服务请求——桩客户端是 no-op，进程
// 不被触碰）。批⑪ E7 起 pidCommandIsCore 只认 argv0 basename，故直接执行系统 sh 并把
// argv0 换成 <home>/bin/mihomo：ps 命令行 = "<...>/bin/mihomo -c ... -d <home>"。
//
// WHY 不再把 /bin/sh 拷成临时 bin/mihomo 来跑（批⑰ 更正）：macOS 27.2.1 上被拷贝的
// 平台二进制触发 Launch Constraint Violation，启动即 SIGKILL——桩只在「退出中、命令行
// 仍在」的短窗口里像活的，随后变僵尸，而僵尸也回应 kill(pid, 0)。
func startCmdlineOrphan(t *testing.T, home paths.Home) int {
	t.Helper()
	argv0 := filepath.Join(home.String(), "bin", "mihomo")
	cmd := exec.Command("/bin/sh", "-c", "while :; do sleep 5; done", "tw-orphan", "-d", home.String())
	cmd.Args[0] = argv0
	if err := cmd.Start(); err != nil {
		t.Fatalf("spawn orphan stub: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	// 桩必须真的活着：启动即死的桩要在这里就报清楚——放过去的话要到很晚才红，
	// 报出来的多半是「孤儿被碰」，看着像生产 bug
	if err := waitOrphanStubLive(cmd.Process.Pid, home, 3*time.Second); err != nil {
		t.Fatalf("orphan stub: %v", err)
	}
	return cmd.Process.Pid
}

// orphanStubSettle 起桩后的复核等待：先判一次活着，再等这么久复核一次。
const orphanStubSettle = 500 * time.Millisecond

// waitOrphanStubLive 等孤儿桩活过来：先等「活着且命令行构成内核身份」成立，再复核一次
// （总上限 ≈ timeout）。复核是第二道：第一道是 orphanStubLive 连「退出中」都不算活。
func waitOrphanStubLive(pid int, home paths.Home, timeout time.Duration) error {
	settle := orphanStubSettle
	if settle > timeout/2 {
		settle = timeout / 2
	}
	deadline := time.Now().Add(timeout - settle)
	for !orphanStubLive(pid, home) {
		if time.Now().After(deadline) {
			return fmt.Errorf("pid %d is not a live mihomo-looking process (ps stat=%q, command=%q)",
				pid, psState(pid), processCommand(pid))
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(settle)
	if !orphanStubLive(pid, home) {
		return fmt.Errorf("pid %d is not a live mihomo-looking process right after launch (ps stat=%q)",
			pid, psState(pid))
	}
	return nil
}

// orphanStatLive ps 状态列（ps -o stat=）表示「活着」：非空、不是僵尸（Z）、不在退出中
// （macOS ps 的附加标志 E = the process is trying to exit）。
// WHY 连「退出中」也算不活：启动即被杀的桩会先以「U + E、命令行仍在」出现，这段窗口实测
// 84ms～1007ms 不等（macOS 27.2.1），只看 Z 或只等固定时长都会放行它。
func orphanStatLive(stat string) bool {
	return stat != "" && !strings.ContainsAny(stat, "ZE")
}

// orphanStubLive 桩进程此刻活着且命令行构成内核身份。
// WHY 不用 processAlive：它是 kill(pid, 0)，对本测试自己拉起、尚未回收的僵尸子进程同样返回 true。
func orphanStubLive(pid int, home paths.Home) bool {
	if !orphanStatLive(psState(pid)) {
		return false
	}
	return pidCommandIsCore(pid, home)
}

// assertOrphanStubUntouched 收尾断言：盯一小段窗口，桩一旦不活着立即判红。
// WHY 不是单次判定：被杀的进程在 SIGKILL 返回后几毫秒才变成僵尸（实测 3～5ms），
// 单次判定若落在那几毫秒里就漏检；活着的桩在整个窗口里恒为活。
func assertOrphanStubUntouched(t *testing.T, pid int, home paths.Home, msg string) {
	t.Helper()
	deadline := time.Now().Add(300 * time.Millisecond)
	for {
		if !orphanStubLive(pid, home) {
			t.Fatal(msg)
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// psState 进程状态列（ps -o stat=，如 "S" / "UE" / "Z"）；进程不存在返回空串。
func psState(pid int) string {
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// TestDegradeRestartTunBranch degrade 分流（§2.4）：root 内核不能用户态 SIGTERM →
// 服务 stop + 服务 start（同代际，批⑫ B1）→ /version 就绪 → PID 回写。
func TestDegradeRestartTunBranch(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	svc := &fakeTunService{startOK: true, startPID: 4343}
	stubTunSeams(t, svc)
	listenVersionStubAt(t, tunBrokerSockPath) // 降级重启后的 /version 轮询拨代理入口
	st := store.DefaultState()
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: 1111, Generation: 5, Tun: true}
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}

	var progress strings.Builder
	if err := degradeRestartW(home, "stub", &progress); err != nil {
		t.Fatalf("degradeRestartW tun branch: %v", err)
	}
	if svc.stopCount() != 1 {
		t.Fatalf("stops = %d, want 1", svc.stopCount())
	}
	if len(svc.starts) != 1 || svc.starts[0] != 5 {
		t.Fatalf("start gens = %v, want [5] (same generation as state, batch12 B1)", svc.starts)
	}
	after, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if after.Core.PID != 4343 {
		t.Fatalf("state core pid = %d, want 4343 (best-effort write-back)", after.Core.PID)
	}
	if !strings.Contains(progress.String(), "core restarted with new config") {
		t.Fatalf("progress = %q", progress.String())
	}
}

// TestDegradeRestartTunSkipsPIDWriteWhenLockHeld 调用方已持 mutation.lock（add/update
// 等编排路径）→ TryAcquire 失败，PID 回写跳过、其余流程照常成功（批⑫ B1）。
func TestDegradeRestartTunSkipsPIDWriteWhenLockHeld(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	svc := &fakeTunService{startOK: true, startPID: 4343}
	stubTunSeams(t, svc)
	listenVersionStubAt(t, tunBrokerSockPath)
	st := store.DefaultState()
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: 1111, Generation: 5, Tun: true}
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireMutationLock(home)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()

	if err := degradeRestartW(home, "stub", &strings.Builder{}); err != nil {
		t.Fatalf("degrade with lock held: %v", err)
	}
	after, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if after.Core.PID != 1111 {
		t.Fatalf("state core pid = %d, want 1111 (write-back must be skipped when lock is held)", after.Core.PID)
	}
}

// TestDegradeRestartTunUnreachable 服务不可达 → 显式报错指引（不静默半重启）。
func TestDegradeRestartTunUnreachable(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	svc := &fakeTunService{stopErr: errors.New("dial failed")}
	stubTunSeams(t, svc)
	st := store.DefaultState()
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: 99, Generation: 5, Tun: true}
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}

	err := degradeRestartW(home, "stub", os.Stdout)
	if err == nil || !strings.Contains(err.Error(), "tun status") {
		t.Fatalf("err = %v, want guidance", err)
	}
}

// TestWaitLoopTunHealthNotify TUN 健康轮询：失联连续 2 次 → runNotifier 通知一次/
// 失联周期。
func TestWaitLoopTunHealthNotify(t *testing.T) {
	notified := stubWatcherNotifier(t)
	home := paths.Home(stubSocketDir(t)) // 无 sock = 失联
	stubBrokerSockPath(t)                // 健康环恒探代理入口：桩路径无监听 = 失联
	old := tunHealthIntervalMillis.Load()
	tunHealthIntervalMillis.Store(30) // 30ms（原子缝——遗留轮询环与写点的竞争经原子消除）
	t.Cleanup(func() { tunHealthIntervalMillis.Store(old) })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		tunHealthLoop(ctx, home)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(notified.List()) >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	got := notified.List()
	if len(got) != 1 {
		t.Fatalf("notified = %v, want exactly one per outage episode", got)
	}
	if !strings.Contains(got[0], "tun status") {
		t.Fatalf("notification = %q", got[0])
	}
}

// TestWatcherTunBranchBeforeAppliedEarlyReturn watcher TUN 分支挂点（§2.3，F14）：
// applied=false 早退之前——tun_enabled + 失联连续 2 tick → 通知；同周期不重复。
// 批⑫ B2：watcher 的 tunWatch 职责已删除（tunHealthLoop 5s 环独占）——原
// TestWatcherTunBranchBeforeAppliedEarlyReturn / TestWatcherTunReachableResets
// 随职责移除；TUN 健康通知由 TestWaitLoopTunHealthNotify 覆盖。

// TestSettingsSetTunEnabledRejected settings set 双入口封死（§2.2）：报错指引
// `tradewind tun`，settings 不变。
func TestSettingsSetTunEnabledRejected(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	err := SettingsSet(context.Background(), home, "tun_enabled", "on")
	if err == nil || !strings.Contains(err.Error(), "tradewind tun") {
		t.Fatalf("err = %v, want dual-entry guard error", err)
	}
	if tunSettings(t, home).TunEnabled {
		t.Fatal("tun_enabled must stay untouched by settings set")
	}
}

// TestStatusJSONTunTriState status --json tun 段（§4 三态数据源）：
// disabled / enabled+服务异常（sock 不可达）/ enabled+running。
func TestStatusJSONTunTriState(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	r, err := Status(home)
	if err != nil {
		t.Fatal(err)
	}
	out, err := StatusReport(home, r)
	if err != nil {
		t.Fatal(err)
	}
	if out.Tun.Enabled || out.Tun.Running {
		t.Fatalf("tun = %+v, want disabled zero state", out.Tun)
	}
	// enabled + sock 不可达（服务异常态）
	settings := store.DefaultSettings()
	settings.TunEnabled = true
	if err := store.SaveSettings(home, settings); err != nil {
		t.Fatal(err)
	}
	r, _ = Status(home)
	out, _ = StatusReport(home, r)
	if !out.Tun.Enabled || out.Tun.Running {
		t.Fatalf("tun = %+v, want enabled+not-running", out.Tun)
	}
	// enabled + 可达（stub core）
	listenVersionStub(t, home)
	r, _ = Status(home)
	out, _ = StatusReport(home, r)
	if !out.Tun.Enabled || !out.Tun.Running {
		t.Fatalf("tun = %+v, want enabled+running", out.Tun)
	}
}
