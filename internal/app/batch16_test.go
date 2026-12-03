package app

// batch16_test.go：批⑯ G1/G2/G3 测试族（§3.1 R1–R9 + 哨兵契约）。
//
//   - G1 uninstall 侧：R7/R8——用户侧 pre-stop 已删，取消/成功两臂都零服务 stop
//     （停核随 root 脚本第一步的 launchctl bootout 发生在授权之后）。
//   - G2 重收敛意图恢复：R1–R6——快照在 stopStart 前（非阻塞锁）、恢复在
//     waitReady 后（acquireDaemonLockWarn 短锁），锁忙/恢复失败只警告、主线成功。
//   - G3：R9——postHandshake 不再强制写 applied=false，并发编排刚恢复的意图不被
//     覆盖（直调 postHandshake；绝不走 Run/cleanupResidues/StopW 真实路径——
//     restoreSysProxyIfApplied 无注入缝，批④事故先例）。
//
// 批⑯-b（V1 折入）的 R10–R12 在 batch16b_test.go。
//
// 红线：全部桩化——绝不真实提权/真 networksetup/真 launchd/真服务。applied=true
// 只播种在 fake runner 环境或直调 postHandshake 的用例；所有 sysproxy 写入都经
// env.sysproxyRunner 的 fake。TestMain 护栏（testmain_test.go）不动。

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// TestElevatedRunErrorSentinels 批⑯ 哨兵契约：取消臂返回值可被 errors.Is 识别为
// errElevateCanceled、超时臂可识别为 errElevateTimeout，且两者对外文案逐字不变
// （取消臂文案由 errors.New 携带；超时臂经 %w 包裹）。
func TestElevatedRunErrorSentinels(t *testing.T) {
	cancel := elevatedRunError(nil, "", "execution error: 用户已取消。(-128)", errors.New("exit status 1"))
	if !errors.Is(cancel, errElevateCanceled) || !strings.Contains(cancel.Error(), "已取消管理员授权弹窗，未执行任何更改") {
		t.Fatalf("cancel = %v, want errors.Is(errElevateCanceled) with the wording unchanged", cancel)
	}
	timeout := elevatedRunError(context.DeadlineExceeded, "", "", errors.New("signal: killed"))
	if !errors.Is(timeout, errElevateTimeout) || !strings.Contains(timeout.Error(), "提权执行超时") {
		t.Fatalf("timeout = %v, want errors.Is(errElevateTimeout) with the wording unchanged", timeout)
	}
}

// arrangeReinstallSuccess reinstall 成功臂 + 意图恢复的公共布置：TUN 开 + 假内核 +
// applied=true + stopStart 桩仿真旧 start 优雅关停（applied 清 false = 真实 StopW
// 时序，恢复不被 applied 早退拦下、真正拨到 runner）。
func arrangeReinstallSuccess(t *testing.T) (paths.Home, tunEnv, *int, *int, *fakeNetRunner) {
	t.Helper()
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	seedFakeCore(t, home)      // 生成脚本要算内核摘要（批⑥b §4.5）
	writeAppliedState(t, home) // applied=true：重收敛须把旧 start 还原掉的意图补回
	env, _, spawns, stopStarts, fake := newTunTestEnv(t)
	simulateGracefulStop(&env, stopStarts)
	return home, env, spawns, stopStarts, fake
}

// TestTunReinstallReconvergeRestoresSysproxyIntent R1：重收敛尾部按 `tun on` 锁段二
// 同款恢复意图——快照在 stopStart 前取到 true，旧 start 关停把 applied 清 false 后，
// 恢复把它补回 true（拨到 fake runner 的 -setwebproxy）；settings 不被改写。
func TestTunReinstallReconvergeRestoresSysproxyIntent(t *testing.T) {
	home, env, spawns, _, fake := arrangeReinstallSuccess(t)
	settingsBefore, err := os.ReadFile(home.SettingsFile())
	if err != nil {
		t.Fatal(err)
	}

	if err := tunInstallWith(home, env, true); err != nil {
		t.Fatalf("tunInstallWith(reinstall): %v", err)
	}
	if st := appliedState(t, home); !st.Applied {
		t.Fatal("applied must be restored to true — the intent snapshot precedes stopStart, the restore follows waitReady")
	}
	sawSet := false
	for _, args := range fake.calls {
		if len(args) > 0 && args[0] == "-setwebproxy" {
			sawSet = true
		}
	}
	if !sawSet {
		t.Fatalf("networksetup calls = %v, want the intent re-apply (-setwebproxy)", fake.calls)
	}
	settingsAfter, err := os.ReadFile(home.SettingsFile())
	if err != nil || string(settingsAfter) != string(settingsBefore) {
		t.Fatalf("settings.yaml must not be rewritten (err = %v)", err)
	}
	if *spawns != 1 {
		t.Fatalf("spawn count = %d, want 1 (re-convergence respawn)", *spawns)
	}
}

// TestTunReinstallReconvergeNoRestoreWhenNotApplied R2：applied=false → 快照 false →
// 恢复零动作（绝不触碰 networksetup）。
func TestTunReinstallReconvergeNoRestoreWhenNotApplied(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	seedFakeCore(t, home) // 不写 applied state：默认 applied=false
	env, _, _, _, fake := newTunTestEnv(t)

	if err := tunInstallWith(home, env, true); err != nil {
		t.Fatalf("tunInstallWith(reinstall): %v", err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("networksetup calls = %v, want zero (preApplied=false → restore no-ops)", fake.calls)
	}
}

// TestTunReinstallReconvergeRestoreHoldsLock R3：意图恢复必须持锁——fake runner 内
// TryAcquire 必 busy（同进程跨 fd flock = EWOULDBLOCK；batch14 lockProbeRunner
// 探测手法）。变异 M5（尾部恢复去锁）据此转红。
func TestTunReinstallReconvergeRestoreHoldsLock(t *testing.T) {
	home, env, _, _, _ := arrangeReinstallSuccess(t)

	var mu sync.Mutex
	busy := false
	env.sysproxyRunner = &lockProbeRunner{inner: &fakeNetRunner{}, home: home, mu: &mu, busy: &busy}

	if err := tunInstallWith(home, env, true); err != nil {
		t.Fatalf("tunInstallWith(reinstall): %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !busy {
		t.Fatal("mutation lock was free during the intent restore — 重收敛尾部恢复未持锁（批⑯ D5）")
	}
}

// TestTunReinstallReconvergeRestoreSkippedWhenLockBusy R4：恢复段取锁失败（外部
// 持锁者自 stopStart 缝起压锁到用例结束——此刻快照已取完释放）→ 警告 + 跳过意图
// 恢复，重收敛主线成功（c1-f 同款语义，绝不降级为无锁执行）。
func TestTunReinstallReconvergeRestoreSkippedWhenLockBusy(t *testing.T) {
	home, env, spawns, _, fake := arrangeReinstallSuccess(t)

	old := daemonLockWait
	daemonLockWait = 300 * time.Millisecond
	t.Cleanup(func() { daemonLockWait = old })

	var holder *MutationLock
	t.Cleanup(func() {
		if holder != nil {
			holder.Release()
		}
	})
	baseStopStart := env.stopStart
	env.stopStart = func(home paths.Home) error {
		if err := baseStopStart(home); err != nil {
			return err
		}
		lock, err := TryAcquireMutationLock(home)
		if err != nil {
			t.Fatalf("holder acquire inside stopStart (snapshot lock must already be released): %v", err)
		}
		holder = lock
		return nil
	}

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	if err != nil {
		t.Fatalf("tunInstallWith must succeed when only the intent restore is skipped: %v", err)
	}
	if !strings.Contains(trace, "系统代理意图未能恢复") {
		t.Fatalf("stdout = %q, want the restore-skipped warning", trace)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("networksetup calls = %v, want zero (restore skipped while the lock was busy)", fake.calls)
	}
	if st := appliedState(t, home); st.Applied {
		t.Fatal("applied must stay false (restore skipped, not run unlocked)")
	}
	if *spawns != 1 {
		t.Fatalf("spawn count = %d, want 1 (forward convergence completed)", *spawns)
	}
}

// TestTunReinstallReconvergeSnapshotSkippedWhenLockBusy R5：快照取锁失败（调用前
// 外部持锁）→ 按「不恢复 + 警告」处置，重收敛主线成功；stopStart 桩内释放持锁者
// （stopStart 缝内锁必须空闲——批⑭ T3 不变量的纪律）并仿真 applied 清零：若快照
// 未被跳过、意图真被恢复，fake.calls 必非空。
func TestTunReinstallReconvergeSnapshotSkippedWhenLockBusy(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	seedFakeCore(t, home)
	writeAppliedState(t, home)
	holder, err := TryAcquireMutationLock(home)
	if err != nil {
		t.Fatalf("external holder acquire: %v", err)
	}
	env, _, _, _, fake := newTunTestEnv(t)
	env.stopStart = func(home paths.Home) error {
		// 释放持锁者（T3 不变量）+ 旧 start 优雅关停尾步仿真（applied 清零）
		holder.Release()
		holder = nil
		if st, err := store.LoadState(home); err == nil && st.SysProxy.Applied {
			st.SysProxy.Applied = false
			_ = store.SaveState(home, st)
		}
		return nil
	}

	var installErr error
	trace := captureStdout(t, func() { installErr = tunInstallWith(home, env, true) })

	if installErr != nil {
		t.Fatalf("tunInstallWith must succeed when only the intent snapshot is skipped: %v", installErr)
	}
	if !strings.Contains(trace, "无法读取系统代理意图") {
		t.Fatalf("stdout = %q, want the snapshot-skipped warning", trace)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("networksetup calls = %v, want zero (no intent snapshot → no restore)", fake.calls)
	}
}

// TestTunReinstallReconvergeRestoreFailureOnlyWarns R6：恢复写入失败（fake runner
// 注入 -set* 失败）→ 只警告、不推翻主线：reinstall 整体 err==nil，警告带
// `tradewind sysproxy on` 指引。
func TestTunReinstallReconvergeRestoreFailureOnlyWarns(t *testing.T) {
	home, env, _, _, fake := arrangeReinstallSuccess(t)
	fake.applyFailure = "simulated networksetup permission failure"

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	if err != nil {
		t.Fatalf("restore failure must not fail the re-convergence: %v", err)
	}
	for _, want := range []string{"系统代理意图未能恢复", "tradewind sysproxy on"} {
		if !strings.Contains(trace, want) {
			t.Fatalf("stdout = %q, want it to carry %q (best-effort restore warning)", trace, want)
		}
	}
}

// TestTunUninstallCancelKeepsCoreRunning R7：uninstall × 取消弹窗 = 零动作——用户
// 侧 pre-stop 已删，核 pid 不动，err 即取消 cause（替代被删除的
// TestTunUninstallStopsServiceFirst，其断言与 D3 正相反）。
func TestTunUninstallCancelKeepsCoreRunning(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	env, svc, _, _, _ := newTunTestEnv(t) // serviceAnchorExists 默认 true
	env.elevate = func(string) error { return errElevateCanceled }

	err := tunUninstallWith(home, env)

	if !errors.Is(err, errElevateCanceled) || strings.Contains(err.Error(), "恢复") {
		t.Fatalf("err = %v, want the bare cancel sentinel", err)
	}
	if svc.stopCount() != 0 {
		t.Fatalf("service stops = %d, want 0 (cancel before authorization = zero action)", svc.stopCount())
	}
}

// TestTunUninstallNoUserSideStop R8：uninstall 成功路径同样零用户侧服务 stop——
// 停核随脚本第一步的 launchctl bootout 发生在授权之后（D3）。
func TestTunUninstallNoUserSideStop(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	env, svc, _, _, _ := newTunTestEnv(t)

	if err := tunUninstallWith(home, env); err != nil {
		t.Fatalf("tunUninstallWith: %v", err)
	}
	if svc.stopCount() != 0 {
		t.Fatalf("service stops = %d, want 0 (the root core is stopped by bootout inside the elevated script)", svc.stopCount())
	}
}

// TestPostHandshakePreservesSysProxyIntent R9（G3）：postHandshake 在 !ApplySysProxy
// 时保留 applied 现值——并发编排（CLI 重收敛尾部恢复）刚置回的 true 不被强制清零。
// 直调 postHandshake（与 TestPostHandshakeRecordsGatewayPort 同缝），绝不走
// Run/cleanupResidues/StopW 真实路径。变异 M6（恢复强制 applied=false）据此转红。
func TestPostHandshakePreservesSysProxyIntent(t *testing.T) {
	stubBrokerSockPath(t) // postHandshake 的版本读取按 settings 拨路径，绝不触真锚
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	writeAppliedState(t, home) // 并发编排刚恢复的意图（applied=true）
	settings := store.DefaultSettings()

	if _, err := postHandshake(context.Background(), home, nil, 4242, StartOptions{ApplySysProxy: false}, settings, ""); err != nil {
		t.Fatalf("postHandshake: %v", err)
	}
	if st := appliedState(t, home); !st.Applied {
		t.Fatal("applied must be preserved — postHandshake must not force applied=false when it did not apply (G3/D4)")
	}
}
