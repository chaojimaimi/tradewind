package app

// batch14_test.go：批⑭（tun 家族锁序反转死锁修复）测试族。
//
// 锁序不变量（CLI 侧，与 start 侧 T7 分层）：
//   - T1/T2/T3：stopStart 缝内 mutation.lock 必须空闲（TryAcquire 必成功）——
//     CLI 持锁等旧 start 退出、旧 start 关停序列取同一把锁（上限 35s > 30s）
//     = 12-03 真机事故的 H1；变异 M1 据此转红。
//   - T4/T5/T5b：stopStart 失败臂的批⑬ C2 复检三态（必死 pid → 回滚 / 存活
//     pid 不退 → abandon / 存活 pid 窗口内退 → 回滚）；M2/M3 据此转红。
//   - T6：abandon 与回滚失败指引的方向词（c1-d）；M4 据此转红。
//   - T9：setTunEnabledLocked 锁内重读（c1-b）；M5 据此转红。
//   - T10：锁段二取锁失败 → 警告 + 跳过意图恢复、切换成功（c1-f）。
//   - T11：回滚路径意图恢复持锁（c1-h）；M6 据此转红。
//
// 红线：全部桩化——绝不真实提权/真 networksetup/真 launchd/向非自有进程发信号
//（999999 只经 waitForExit 轮询 liveness；os.Getpid() 为测试进程自身）。

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// requireLockFreeInStopStart 覆盖 env.stopStart：计数 + 缝内探测 mutation.lock
// 必须空闲（TryAcquire 成功后立即释放）。这是 T1/T2/T3 的核心断言点——若调用方
// 仍持锁（变异 M1：锁内 stopStart），同进程跨 fd flock 必 EWOULDBLOCK → Fatalf。
func requireLockFreeInStopStart(t *testing.T, env *tunEnv, counter *int) {
	t.Helper()
	env.stopStart = func(home paths.Home) error {
		*counter++
		lock, err := TryAcquireMutationLock(home)
		if err != nil {
			t.Fatalf("mutation lock must be free when stopStart runs (批⑭ 锁序不变量): %v", err)
		}
		lock.Release()
		return nil
	}
}

// TestTunOffReleasesLockBeforeStoppingStart T1（批⑭ c1-a）：tun off 在 stopStart
// （等旧 start 退出的 20s+10s 缝隙）时必须已放 mutation.lock——旧 start 的关停
// 序列要取同一把锁（F5/F6），锁内等待必先超时。变异 M1 据此转红。
func TestTunOffReleasesLockBeforeStoppingStart(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	env, _, spawns, stopStarts, _ := newTunTestEnv(t)
	requireLockFreeInStopStart(t, &env, stopStarts)

	if err := tunOffWith(context.Background(), home, env); err != nil {
		t.Fatalf("tunOffWith: %v", err)
	}
	if *stopStarts != 1 {
		t.Fatalf("stopStart count = %d, want 1 (probe must actually run)", *stopStarts)
	}
	if *spawns != 1 {
		t.Fatalf("spawn count = %d, want 1", *spawns)
	}
	if tunSettings(t, home).TunEnabled {
		t.Fatal("tun_enabled must be flipped off")
	}
}

// TestTunOnReleasesLockBeforeStoppingStart T2：tun on 同款（preflight 在锁段一
// 锁内，stopStart 在锁外）。
func TestTunOnReleasesLockBeforeStoppingStart(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOffHome(t, home)
	env, _, spawns, stopStarts, _ := newTunTestEnv(t)
	requireLockFreeInStopStart(t, &env, stopStarts)

	if err := tunOnWith(context.Background(), home, env); err != nil {
		t.Fatalf("tunOnWith: %v", err)
	}
	if *stopStarts != 1 {
		t.Fatalf("stopStart count = %d, want 1 (probe must actually run)", *stopStarts)
	}
	if *spawns != 1 {
		t.Fatalf("spawn count = %d, want 1", *spawns)
	}
	if !tunSettings(t, home).TunEnabled {
		t.Fatal("tun_enabled must be flipped on")
	}
}

// TestTunReinstallReconvergeHoldsNoLock T3（批⑭ c1-e）：reinstall 重收敛的
// stopStart 内 TryAcquire 必成功——重收敛整体去锁（无持久化写点 + 45s 就绪轮询
// 不该持锁）；批⑬ 版本此处持锁 = H1 第三处同型。变异 M1（恢复重收敛锁）据此转红。
func TestTunReinstallReconvergeHoldsNoLock(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	seedFakeCore(t, home) // 生成脚本要算内核摘要（批⑥b §4.5）
	env, _, _, stopStarts, _ := newTunTestEnv(t)
	requireLockFreeInStopStart(t, &env, stopStarts)

	if err := tunInstallWith(home, env, true); err != nil {
		t.Fatalf("tunInstallWith(reinstall): %v", err)
	}
	if *stopStarts != 1 {
		t.Fatalf("stopStart count = %d, want 1 (re-convergence must run)", *stopStarts)
	}
	if !tunSettings(t, home).TunEnabled {
		t.Fatal("re-convergence must not rewrite tun_enabled")
	}
}

// runTunSwitch 按方向驱动编排（T4/T5 双臂共用）。
func runTunSwitch(t *testing.T, home paths.Home, env tunEnv, on bool) error {
	t.Helper()
	if on {
		return tunOnWith(context.Background(), home, env)
	}
	return tunOffWith(context.Background(), home, env)
}

// seedTunSwitchBase 按方向造基线：tun on 用例从 off 起步、tun off 用例从 on 起步
// （否则幂等判定直接 no-op，收敛臂不可达）。
func seedTunSwitchBase(t *testing.T, home paths.Home, on bool) {
	t.Helper()
	if on {
		seedTunOffHome(t, home)
		return
	}
	seedTunOnHome(t, home)
}

// TestTunConvergeStopFailureDeadPidRollsBack T4（批⑭ c1-c）：stopStart 失败 +
// pidfile 记必死 pid（999999 超出 macOS pid 上限 → 真 waitForExit 首轮即真，只
// 轮询 liveness 无信号——红线安全）→ 复检通过 → 保守回滚：errTunRolledBack 哨兵、
// 回滚重拉 1 次、settings 回写 preTun。变异 M2（回退「失败即 abandon」）据此转红。
func TestTunConvergeStopFailureDeadPidRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		on   bool
	}{{"tun on", true}, {"tun off", false}} {
		t.Run(tc.name, func(t *testing.T) {
			home := paths.Home(stubSocketDir(t))
			seedTunSwitchBase(t, home, tc.on)
			env, _, spawns, _, _ := newTunTestEnv(t)
			env.stopStart = func(paths.Home) error {
				return errors.New("did not exit within 20s")
			}
			if err := os.WriteFile(home.PIDFile(), []byte("999999\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			err := runTunSwitch(t, home, env, tc.on)
			if !errors.Is(err, errTunRolledBack) {
				t.Fatalf("err = %v, want errTunRolledBack (dead pid → recheck passes → conservative rollback)", err)
			}
			if *spawns != 1 {
				t.Fatalf("spawn count = %d, want 1 (rollback respawn)", *spawns)
			}
			if tunSettings(t, home).TunEnabled != !tc.on {
				t.Fatalf("tun_enabled = %t, want preTun %t", tunSettings(t, home).TunEnabled, !tc.on)
			}
		})
	}
}

// TestTunConvergeStopFailureAbandonsWhenPidAlive T5（批⑭ c1-c，新契约 D7）：
// stopStart 失败 + pid 存活（写测试进程自身 pid）+ 窗口内不退（桩 waitPidExit=false）
// → abandon：指引带方向词（on 臂 `tradewind tun on` / off 臂 `tradewind tun off`）、
// 零 spawn（旧 start 仍持 flock，spawn 必撞幂等 exit 0）、settings 回写切换前值。
func TestTunConvergeStopFailureAbandonsWhenPidAlive(t *testing.T) {
	for _, tc := range []struct {
		name string
		on   bool
	}{{"tun on", true}, {"tun off", false}} {
		t.Run(tc.name, func(t *testing.T) {
			home := paths.Home(stubSocketDir(t))
			seedTunSwitchBase(t, home, tc.on)
			env, _, spawns, _, _ := newTunTestEnv(t)
			env.stopStart = func(paths.Home) error {
				return errors.New("did not exit within 20s")
			}
			env.waitPidExit = func(int, time.Duration) bool { return false } // 旧 start 仍存活
			if err := os.WriteFile(home.PIDFile(), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			err := runTunSwitch(t, home, env, tc.on)
			want := "tradewind tun " + tunDirection(tc.on)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want abandon guidance carrying %q", err, want)
			}
			if *spawns != 0 {
				t.Fatalf("spawn count = %d, want 0 (abandon while the old start holds the flock)", *spawns)
			}
			if tunSettings(t, home).TunEnabled != !tc.on {
				t.Fatalf("tun_enabled = %t, want preTun %t", tunSettings(t, home).TunEnabled, !tc.on)
			}
		})
	}
}

// TestTunConvergeStopFailurePidAliveButExitsRollsBack T5b（批⑭ c1-c，M3 最直接
// 可证伪点）：pidfile 存在（写测试进程自身 pid——旧 tunDyingWait 的「pidfile 消失」
// 判据据此必等满窗口 → abandon）但桩 waitPidExit=true（窗口内退出）→ 复检通过 →
// 回滚臂。区分「pid 存活判据」与旧判据的关键子臂。
func TestTunConvergeStopFailurePidAliveButExitsRollsBack(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOffHome(t, home)
	env, _, spawns, _, _ := newTunTestEnv(t)
	env.stopStart = func(paths.Home) error {
		return errors.New("did not exit within 20s")
	}
	env.waitPidExit = func(int, time.Duration) bool { return true } // 窗口内退出
	if err := os.WriteFile(home.PIDFile(), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := tunOnWith(context.Background(), home, env); !errors.Is(err, errTunRolledBack) {
		t.Fatalf("err = %v, want errTunRolledBack (pid alive but exits within the window → rollback)", err)
	}
	if *spawns != 1 {
		t.Fatalf("spawn count = %d, want 1 (rollback respawn)", *spawns)
	}
}

// TestTunConvergeAbandonGuidanceDirection T6（批⑭ c1-d/F2/F10）：abandon 与回滚
// 失败两臂的指引都必须带方向词（off 失败 → `tun off`、on 失败 → `tun on`），且
// 绝不指回 `tradewind start`（abandon 后 settings 已按切换前值回写，start 或撞
// 活实例 no-op、或按 TUN 形态起）。变异 M4（指引回退 `tradewind start`）据此转红。
func TestTunConvergeAbandonGuidanceDirection(t *testing.T) {
	// tunRollbackGuidance 单元面（F10）
	onErr := tunRollbackGuidance("cleanup", errors.New("boom"), true)
	if !strings.Contains(onErr.Error(), "tradewind tun on") || strings.Contains(onErr.Error(), "tradewind tun off") {
		t.Fatalf("rollback guidance (on) = %v, want direction `tradewind tun on` only", onErr)
	}
	if strings.Contains(onErr.Error(), "tradewind start") {
		t.Fatalf("rollback guidance (on) = %v, must not point back to `tradewind start` (F10)", onErr)
	}
	offErr := tunRollbackGuidance("respawn", errors.New("boom"), false)
	if !strings.Contains(offErr.Error(), "tradewind tun off") || strings.Contains(offErr.Error(), "tradewind tun on") {
		t.Fatalf("rollback guidance (off) = %v, want direction `tradewind tun off` only", offErr)
	}
	if strings.Contains(offErr.Error(), "tradewind start") {
		t.Fatalf("rollback guidance (off) = %v, must not point back to `tradewind start` (F10)", offErr)
	}

	// 收敛 abandon 臂端到端（off 臂）：方向词 + 不含旧指引
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	env, _, spawns, _, _ := newTunTestEnv(t)
	env.stopStart = func(paths.Home) error {
		return errors.New("did not exit within 20s")
	}
	env.waitPidExit = func(int, time.Duration) bool { return false }
	if err := os.WriteFile(home.PIDFile(), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := tunOffWith(context.Background(), home, env)
	if err == nil ||
		!strings.Contains(err.Error(), "tradewind tun off") ||
		strings.Contains(err.Error(), "tradewind tun on") ||
		strings.Contains(err.Error(), "tradewind start") {
		t.Fatalf("abandon err = %v, want direction `tradewind tun off` and no `tradewind start`", err)
	}
	if *spawns != 0 {
		t.Fatalf("spawn count = %d, want 0", *spawns)
	}
}

// holdSettingsSnapshotFor holdMutationLockFor（daemon_lock_test.go）同款手法，
// 写点在 settings.yaml：持锁者先按旧快照 LoadSettings、持锁 hold、再按旧快照
// SaveSettings——锁外写点在此窗口内落盘的更新会被旧快照覆写（丢失更新）；锁内
// 重读的写点必然等待到锁释放后重读。返回 done 通道（语义同 holdMutationLockFor）。
func holdSettingsSnapshotFor(t *testing.T, home paths.Home, hold time.Duration, loadAck chan<- struct{}, mutate func(*store.Settings)) chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		lock, err := TryAcquireMutationLock(home)
		if err != nil {
			t.Errorf("holder acquire: %v", err)
			return
		}
		st, err := store.LoadSettings(home)
		if err != nil {
			lock.Release()
			t.Errorf("holder load: %v", err)
			return
		}
		if loadAck != nil {
			loadAck <- struct{}{}
		}
		time.Sleep(hold)
		mutate(&st)
		if err := store.SaveSettings(home, st); err != nil {
			lock.Release()
			t.Errorf("holder save: %v", err)
			return
		}
		lock.Release()
	}()
	return done
}

// TestSetTunEnabledLockedRereadsSettings T9（批⑭ c1-b）：setTunEnabledLocked 必须
// 取锁且锁内重读——持锁者按旧快照 LoadSettings 后压锁 400ms，setTunEnabledLocked
// 在该窗口内运行：完成后持锁者落盘的 mixed_port 新值不得被旧快照吞掉。变异 M5
// （Load 挪到取锁前）据此转红：旧快照在持锁者落盘前读得，锁内 Save 覆写 mixed_port。
func TestSetTunEnabledLockedRereadsSettings(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)

	loadAck := make(chan struct{}, 1)
	holderDone := holdSettingsSnapshotFor(t, home, 400*time.Millisecond, loadAck, func(s *store.Settings) {
		s.MixedPort = 8443
	})
	<-loadAck // 持锁者已按旧快照 LoadSettings 并持锁

	if err := setTunEnabledLocked(home, true); err != nil {
		t.Fatalf("setTunEnabledLocked: %v", err)
	}
	<-holderDone // 持锁者旧快照覆写完成后再断言（时序确定）
	s := tunSettings(t, home)
	if !s.TunEnabled {
		t.Fatal("tun_enabled must be flipped on by setTunEnabledLocked")
	}
	if s.MixedPort != 8443 {
		t.Fatalf("mixed_port = %d, want 8443 — 持锁者落盘的新值被旧快照吞掉（锁内重读缺失）", s.MixedPort)
	}
}

// TestTunConvergeRestoreSkippedWhenLockBusy T10（批⑭ c1-f）：锁段二取锁失败
// （daemonLockWait 缩短 + 外部持锁者自 stopStart 缝起压锁——此刻锁段一已释放，
// 恰是 T1 钉的不变量）→ 警告 + 跳过意图恢复，核心切换成功返回 nil。无锁执行
// restore 恰是 c1-h 要封的丢更新对，绝不降级。
func TestTunConvergeRestoreSkippedWhenLockBusy(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)     // tun off 流（preTun=true）
	writeAppliedState(t, home) // 切换前 applied=true → 锁段二确有意图要恢复
	env, _, spawns, stopStarts, fake := newTunTestEnv(t)

	old := daemonLockWait
	daemonLockWait = 300 * time.Millisecond
	t.Cleanup(func() { daemonLockWait = old })

	// 外部持锁者：在 stopStart 缝内抢锁并持有到用例结束（顺带仿真旧 start 优雅
	// 关停把 applied 清 false——真实 StopW 时序，restore 若执行会走 apply 臂）
	var holder *MutationLock
	t.Cleanup(func() {
		if holder != nil {
			holder.Release()
		}
	})
	env.stopStart = func(home paths.Home) error {
		*stopStarts++
		if st, err := store.LoadState(home); err == nil && st.SysProxy.Applied {
			st.SysProxy.Applied = false
			_ = store.SaveState(home, st)
		}
		lock, err := TryAcquireMutationLock(home)
		if err != nil {
			t.Fatalf("external holder acquire (lock segment 1 must already be released): %v", err)
		}
		holder = lock
		return nil
	}

	var out string
	var err error
	out = captureStdout(t, func() {
		err = tunOffWith(context.Background(), home, env)
	})
	if err != nil {
		t.Fatalf("tunOffWith must succeed when only the intent restore is skipped: %v", err)
	}
	if !strings.Contains(out, "warning: proceeding without mutation lock") {
		t.Fatalf("stdout = %q, want the lock-busy warning from acquireDaemonLockWarn", out)
	}
	if strings.Contains(out, "system proxy applied") {
		t.Fatalf("stdout = %q, intent restore must be skipped (no apply) when the lock is busy", out)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("networksetup calls = %v, want zero (restore skipped)", fake.calls)
	}
	if tunSettings(t, home).TunEnabled {
		t.Fatal("tun_enabled must be flipped off (the switch itself succeeded)")
	}
	if st := appliedState(t, home); st.Applied {
		t.Fatal("applied must stay false (restore skipped, not run unlocked)")
	}
	if *spawns != 1 {
		t.Fatalf("spawn count = %d, want 1 (forward convergence completed)", *spawns)
	}
}

// lockProbeRunner T11 探测 runner：透传 fakeNetRunner，并在每次 networksetup 调用
// 处 TryAcquireMutationLock——回滚 restore 段持锁（c1-h）则必 busy（同进程跨 fd
// flock = EWOULDBLOCK；TestShutdownSequenceTunPersistenceHoldsLock 同款探测手法）。
type lockProbeRunner struct {
	inner *fakeNetRunner
	home  paths.Home
	mu    *sync.Mutex
	busy  *bool
}

func (p *lockProbeRunner) Run(args ...string) (string, error) {
	if lock, err := TryAcquireMutationLock(p.home); err != nil {
		p.mu.Lock()
		*p.busy = true
		p.mu.Unlock()
	} else {
		lock.Release()
	}
	return p.inner.Run(args...)
}

// TestTunRollbackRestoreHoldsLock T11（批⑭ c1-h）：回滚路径的 sysproxy 意图恢复
// 必须持锁——fake runner 内 TryAcquire 必 busy。arrange = spawned 回滚路径 + 切换
// 前 applied=true：正向就绪失败 → 回滚（stop 重拉产物 + 重拉 + 意图恢复）；旧 start
// 优雅关停仿真把 applied 清 false，restore 不走 applied 早退、真正拨到 runner
// （探测点可达）。变异 M6（回滚 restore 去锁）据此转红。
func TestTunRollbackRestoreHoldsLock(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOffHome(t, home)
	writeAppliedState(t, home) // 切换前 applied=true（fake runner 环境，红线安全）
	env, _, spawns, stopStarts, _ := newTunTestEnv(t)
	env.waitServiceCore = func(context.Context, paths.Home) (int, error) {
		return 0, errors.New("not ready") // 正向就绪失败 → readiness 回滚（spawned=true）
	}
	old := tunReadyWindow
	tunReadyWindow = 200 * time.Millisecond
	t.Cleanup(func() { tunReadyWindow = old })
	// 旧 start 优雅关停时序仿真（restore 的 applied 早退依赖该前置：applied 已清）
	simulateGracefulStop(&env, stopStarts)

	var mu sync.Mutex
	busy := false
	env.sysproxyRunner = &lockProbeRunner{
		inner: &fakeNetRunner{},
		home:  home,
		mu:    &mu,
		busy:  &busy,
	}

	err := tunOnWith(context.Background(), home, env)
	if !errors.Is(err, errTunRolledBack) {
		t.Fatalf("err = %v, want errTunRolledBack (rollback closed loop)", err)
	}
	if *spawns != 2 {
		t.Fatalf("spawn count = %d, want 2 (forward + rollback respawn)", *spawns)
	}
	mu.Lock()
	defer mu.Unlock()
	if !busy {
		t.Fatal("mutation lock was free during the rollback restore — 回滚意图恢复未持锁（c1-h）")
	}
}

// TestTunRestoreRereadsPortInsideLock T13（批⑭ 复验折入）：意图恢复写入系统代理的
// 端口必须取**锁内重读**的 settings——入参快照取自锁段一开头，preflight 可达分钟级；
// 用例让 stopStart 桩（锁外段，即快照之后）把磁盘上的 mixed_port 改掉，restore 若
// 仍按快照端口写 -setwebproxy 即红。preApplied 仍按快照（D5），fake runner 红线安全。
func TestTunRestoreRereadsPortInsideLock(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOffHome(t, home)
	writeAppliedState(t, home) // 切换前 applied=true（fake runner 环境，红线安全）
	env, _, _, _, _ := newTunTestEnv(t)
	fake := &fakeNetRunner{}
	env.sysproxyRunner = fake
	const freshPort = 8443
	env.stopStart = func(home paths.Home) error {
		// 旧 start 优雅关停尾步仿真（同 simulateGracefulStop 语义，内联以免它覆盖本桩）：
		// applied 清零 → 锁段二 restore 不被 applied 早退
		if st, err := store.LoadState(home); err == nil && st.SysProxy.Applied {
			st.SysProxy.Applied = false
			if err := store.SaveState(home, st); err != nil {
				return err
			}
		}
		st, err := store.LoadSettings(home)
		if err != nil {
			return err
		}
		st.MixedPort = freshPort // 快照之后、restore 之前的并发 settings set
		return store.SaveSettings(home, st)
	}

	if err := tunOnWith(context.Background(), home, env); err != nil {
		t.Fatalf("tunOnWith: %v", err)
	}
	var sawFresh, sawStale bool
	for _, args := range fake.calls {
		if len(args) >= 4 && args[0] == "-setwebproxy" {
			switch args[3] {
			case "7897":
				sawStale = true // 默认端口 = 锁段一快照值
			case strconv.Itoa(freshPort):
				sawFresh = true
			}
		}
	}
	if sawStale || !sawFresh {
		t.Fatalf("-setwebproxy calls: stale(7897)=%v fresh(%d)=%v — restore 必须用锁内重读的端口", sawStale, freshPort, sawFresh)
	}
}
