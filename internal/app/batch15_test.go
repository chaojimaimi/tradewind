package app

// batch15_test.go：批⑯ G1 重写（原批⑮ G1 的 reinstall 失败兜底测试族）。判据从
// 「preStopped 记账」改为「看状态」（D2）：取消哨兵臂零动作（T1'/T1''）；其余失败
// 单次探针 tunSessionCoreHealthy 分流——绿透传 cause（T2a）、红走既有重收敛
// （T2b/T2c/T2e/T3）；提权超时臂先等孤儿脚本（D9，T2f）。用户侧 pre-stop 已删，
// 全族 svc.stopCount()==0。全部用例不用 t.Parallel——包级 var 测试缝
// （tunNewClient/tunServiceConfigPath/tunReadyWindow）非并发安全，现状全包串行。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// arrangeReinstallFail reinstall 失败臂的公共布置：TUN 开启 + 假内核 + 带记录的编排
// 环境（服务触达走桩，reconverge 走记录缝隙）。默认 waitServiceCore 恒绿——探针
// 分流用例按需覆盖为「首败后绿」或「恒败」。
func arrangeReinstallFail(t *testing.T) (paths.Home, tunEnv, *fakeTunService, *tunCallLog, *int) {
	t.Helper()
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	seedFakeCore(t, home) // 生成脚本要算内核摘要（批⑥b §4.5）
	env, svc, log, spawns, _ := newLoggedTunEnv(t)
	return home, env, svc, log, spawns
}

// stubProbeRedThenReady waitServiceCore 桩：第 1 次（兜底探针）失败 = bootout 已
// 发生、会话欠恢复；其后成功 = 重收敛拉起的新核就绪。逐次记入 log。
func stubProbeRedThenReady(t *testing.T, env *tunEnv, log *tunCallLog, readyPID int) {
	t.Helper()
	probe := 0
	env.waitServiceCore = func(context.Context, paths.Home) (int, error) {
		probe++
		log.record("waitServiceCore")
		if probe == 1 {
			return 0, errors.New("service reports no managed core")
		}
		return readyPID, nil
	}
}

// assertRecoveredErr 恢复成功臂的共用错误断言：以 %w 携带提权 cause、带自动恢复
// 与重试指引、不带 `tun on` 指引（恢复已成功路径契约）。
func assertRecoveredErr(t *testing.T, err error, cause error) {
	t.Helper()
	if !errors.Is(err, cause) {
		t.Fatalf("err = %v, want errors.Is the cause (%v)", err, cause)
	}
	for _, want := range []string{"TUN 会话已自动恢复", "可重试 `tradewind tun reinstall`"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want it to carry %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "请执行 `tradewind tun on`") {
		t.Fatalf("recovered path must not carry the tun-on guidance (re-convergence already succeeded): %v", err)
	}
}

// assertReconvergeSeq 重收敛恰一次的序列与 spawn 计数。
func assertReconvergeSeq(t *testing.T, log *tunCallLog, spawns *int) {
	t.Helper()
	if seq := log.sequence(); seq != "waitServiceCore,stopStart,spawnStart,waitServiceCore" {
		t.Fatalf("call sequence = %q, want probe(red) → re-convergence exactly once", seq)
	}
	if *spawns != 1 {
		t.Fatalf("spawn count = %d, want 1 (fallback respawn)", *spawns)
	}
}

// TestTunReinstallCancelKeepsEverythingUnchanged T1'：取消弹窗（生产哨兵）= 脚本
// 一行未执行 = 零动作：无探针（序列空）、零 spawn、零服务 stop，err 即取消 cause
// （无「恢复」字样）、stdout 无任何恢复留痕。
func TestTunReinstallCancelKeepsEverythingUnchanged(t *testing.T) {
	home, env, svc, log, spawns := arrangeReinstallFail(t)
	env.elevate = func(string) error { return errElevateCanceled }

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	if !errors.Is(err, errElevateCanceled) || strings.Contains(err.Error(), "恢复") {
		t.Fatalf("err = %v, want the bare cancel sentinel without recovery wording", err)
	}
	if seq := log.sequence(); seq != "" || *spawns != 0 {
		t.Fatalf("cancel must not probe or re-converge: sequence = %q spawns = %d", seq, *spawns)
	}
	if svc.stopCount() != 0 {
		t.Fatalf("service stops = %d, want 0 (no user-side pre-stop; the core stays up during the dialog)", svc.stopCount())
	}
	if strings.Contains(trace, "正在恢复") || strings.Contains(trace, "TUN 会话未受影响") {
		t.Fatalf("stdout = %q, want zero probe/recovery output on the cancel arm", trace)
	}
}

// TestTunReinstallCancelNeverRecoversEvenIfSessionUnhealthy T1”：取消臂不做任何
// 探测/动作——哪怕会话本就不健康（探针恒败）也不触发恢复（取消 = 未执行任何更改
// = 不动任何东西）。探针桩带记录：任何探测尝试都会在序列里现形。
func TestTunReinstallCancelNeverRecoversEvenIfSessionUnhealthy(t *testing.T) {
	home, env, svc, log, spawns := arrangeReinstallFail(t)
	env.elevate = func(string) error { return errElevateCanceled }
	env.waitServiceCore = func(context.Context, paths.Home) (int, error) {
		log.record("waitServiceCore")
		return 0, errors.New("service reports no managed core")
	}

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	if !errors.Is(err, errElevateCanceled) || strings.Contains(err.Error(), "恢复") {
		t.Fatalf("err = %v, want the bare cancel sentinel even with an unhealthy session", err)
	}
	if seq := log.sequence(); seq != "" || *spawns != 0 || svc.stopCount() != 0 {
		t.Fatalf("cancel = zero action even if the session was already unhealthy: sequence=%q spawns=%d stops=%d",
			seq, *spawns, svc.stopCount())
	}
	if strings.Contains(trace, "恢复") || strings.Contains(trace, "未受影响") {
		t.Fatalf("stdout = %q, want no probe/recovery trace on the cancel arm", trace)
	}
}

// TestTunReinstallElevationFailHealthyCoreNoRecovery T2a：非取消的提权失败，探针绿
// （失败发生在 bootout 之前，会话没被碰）→ 恰一次探针、透传 cause 零动作：零
// stopStart/spawn/服务 stop，stdout 有「TUN 会话未受影响」留痕。
func TestTunReinstallElevationFailHealthyCoreNoRecovery(t *testing.T) {
	home, env, svc, log, spawns := arrangeReinstallFail(t)
	cause := errors.New("app: 提权脚本执行失败（exit status 1）")
	env.elevate = func(string) error { return cause }

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	if !errors.Is(err, cause) || strings.Contains(err.Error(), "恢复") {
		t.Fatalf("err = %v, want the bare cause passthrough (healthy session, nothing owed)", err)
	}
	if seq := log.sequence(); seq != "waitServiceCore" {
		t.Fatalf("call sequence = %q, want exactly one health probe and no re-convergence", seq)
	}
	if *spawns != 0 || svc.stopCount() != 0 {
		t.Fatalf("healthy-session fallback must be zero-action: spawns=%d stops=%d", *spawns, svc.stopCount())
	}
	if !strings.Contains(trace, "TUN 会话未受影响") {
		t.Fatalf("stdout = %q, want the healthy-session notice", trace)
	}
}

// TestTunReinstallElevationFailUnhealthyCoreRecovers T2b：非取消的提权失败，探针红
// （bootout 已发生、欠恢复）→ 既有重收敛恰一次；用户侧零服务 stop（停核随 bootout
// 发生在授权之后）；err 带自动恢复与重试指引、不带 `tun on` 指引；stdout 有恢复留痕。
func TestTunReinstallElevationFailUnhealthyCoreRecovers(t *testing.T) {
	home, env, svc, log, spawns := arrangeReinstallFail(t)
	cause := errors.New("app: 提权脚本执行失败（exit status 1）")
	env.elevate = func(string) error { return cause }
	stubProbeRedThenReady(t, &env, log, svc.startPID)

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	assertRecoveredErr(t, err, cause)
	assertReconvergeSeq(t, log, spawns)
	if svc.stopCount() != 0 {
		t.Fatalf("service stops = %d, want 0 (the core is stopped by bootout after authorization)", svc.stopCount())
	}
	if !strings.Contains(trace, "正在恢复 TUN 会话") {
		t.Fatalf("stdout = %q, want the recovery trace line", trace)
	}
}

// TestTunReinstallVerifyFailRecoversSession T2c：安装验证失败 → 与提权失败同一
// 兜底（两点接入之一，按状态判据分流：探针红 → 重收敛）。
func TestTunReinstallVerifyFailRecoversSession(t *testing.T) {
	home, env, svc, log, spawns := arrangeReinstallFail(t)
	sentinel := errors.New("app: 特权服务安装后 12s 内不可达")
	env.waitForServiceReady = func() error { return sentinel }
	stubProbeRedThenReady(t, &env, log, svc.startPID)

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	assertRecoveredErr(t, err, sentinel)
	assertReconvergeSeq(t, log, spawns)
	if svc.stopCount() != 0 {
		t.Fatalf("service stops = %d, want 0 (no user-side stop after batch⑯ G1)", svc.stopCount())
	}
	if !strings.Contains(trace, "正在恢复 TUN 会话") {
		t.Fatalf("stdout = %q, want the recovery trace line", trace)
	}
}

// TestTunReinstallReadOnlyFailuresPrecedeElevation T2d：候选过滤失败与内核摘要缺失
// 两个只读失败点 → 返回各自错误，且零提权、零 stopStart/spawn、零服务 stop——root
// core 未被动过（文案不变；任何提权前置的动作下移在此变红）。
func TestTunReinstallReadOnlyFailuresPrecedeElevation(t *testing.T) {
	t.Run("candidates filter fails", func(t *testing.T) {
		home, env, svc, log, spawns := arrangeReinstallFail(t)
		env.safeExecDirCandidates = func() ([]string, error) {
			return nil, errors.New("app: 候选执行目录均不安全")
		}
		elevated := 0
		env.elevate = func(string) error { elevated++; return nil }

		err := tunInstallWith(home, env, true)
		if err == nil || !strings.Contains(err.Error(), "候选") {
			t.Fatalf("err = %v, want the candidates failure", err)
		}
		if seq := log.sequence(); seq != "" || *spawns != 0 || svc.stopCount() != 0 || elevated != 0 {
			t.Fatalf("read-only failure must precede elevation: sequence=%q spawns=%d stops=%d elevated=%d",
				seq, *spawns, svc.stopCount(), elevated)
		}
	})
	t.Run("core digest unavailable", func(t *testing.T) {
		home := paths.Home(stubSocketDir(t))
		seedTunOnHome(t, home)
		// 不播 seedFakeCore：home.Bin() 不存在 → 内核摘要算不出（只读失败点之一）
		env, svc, log, spawns, _ := newLoggedTunEnv(t)
		elevated := 0
		env.elevate = func(string) error { elevated++; return nil }

		err := tunInstallWith(home, env, true)
		if err == nil || !strings.Contains(err.Error(), "摘要") {
			t.Fatalf("err = %v, want the digest failure", err)
		}
		if seq := log.sequence(); seq != "" || *spawns != 0 || svc.stopCount() != 0 || elevated != 0 {
			t.Fatalf("read-only failure must precede elevation: sequence=%q spawns=%d stops=%d elevated=%d",
				seq, *spawns, svc.stopCount(), elevated)
		}
	})
}

// TestTunReinstallRecoversWithStaleHelper T2e（批⑮ F21 主场景延续）：CLI 已更新、
// helper 陈旧（helperMatchesCurrent 恒 false）× reinstall × 非取消失败 × 探针红 →
// 兜底仍走重收敛——恢复不经 `tun on` 的陈旧闸门（F21），陈旧闸门不拦恢复。
func TestTunReinstallRecoversWithStaleHelper(t *testing.T) {
	home, env, svc, log, spawns := arrangeReinstallFail(t)
	env.helperMatchesCurrent = func() bool { return false }
	cause := errors.New("app: 提权脚本执行失败（exit status 1）")
	env.elevate = func(string) error { return cause }
	stubProbeRedThenReady(t, &env, log, svc.startPID)

	err := tunInstallWith(home, env, true)
	assertReconvergeSeq(t, log, spawns)
	assertRecoveredErr(t, err, cause)
	if svc.stopCount() != 0 {
		t.Fatalf("service stops = %d, want 0", svc.stopCount())
	}
}

// TestTunReinstallRecoveryFailReportsBoth T3：兜底恢复也失败（探针红后
// waitServiceCore 恒败——窗口缩到 100ms，45s 轮询不可入测）→ err 同时携带提权
// cause、恢复失败警示与 reconverge 自带的 `tun on` 指引（合并双错契约）。批⑯-b：
// 外层失败臂追加的「请重试 `tradewind tun reinstall`」（服务不在 launchd 时 `tun on`
// 走不通，两种子场景都有效的是 reinstall）也在此钉住。
func TestTunReinstallRecoveryFailReportsBoth(t *testing.T) {
	home, env, _, log, _ := arrangeReinstallFail(t)
	elevateCause := errors.New("app: 提权脚本执行失败（exit status 1）")
	env.elevate = func(string) error { return elevateCause }
	env.waitServiceCore = func(context.Context, paths.Home) (int, error) {
		log.record("waitServiceCore")
		return 0, errors.New("service reports no managed core")
	}
	old := tunReadyWindow
	tunReadyWindow = 100 * time.Millisecond
	t.Cleanup(func() { tunReadyWindow = old })

	err := tunInstallWith(home, env, true)
	if !errors.Is(err, elevateCause) {
		t.Fatalf("err = %v, want errors.Is the elevation cause", err)
	}
	for _, want := range []string{"提权脚本执行失败", "网络可能中断", "请执行 `tradewind tun on`", "请重试 `tradewind tun reinstall`"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want it to carry %q (cause + recovery failure + guidance)", err, want)
		}
	}
}

// TestTunReinstallElevationTimeoutWaitsForOrphanScript T2f（D9）：提权超时（哨兵）
// → 先等 tunOrphanGrace 让孤儿 root 脚本收敛、再探针：首次探针距进入兜底 ≥ 等待窗；
// 留痕含「等待可能仍在运行的安装脚本结束」；探针红（脚本已走到 bootout）→ 其后
// 同 T2b（重收敛、双错带恢复指引、零服务 stop）。
func TestTunReinstallElevationTimeoutWaitsForOrphanScript(t *testing.T) {
	home, env, svc, log, spawns := arrangeReinstallFail(t)
	old := tunOrphanGrace
	tunOrphanGrace = 80 * time.Millisecond
	t.Cleanup(func() { tunOrphanGrace = old })
	var elevateReturnedAt, firstProbeAt time.Time
	var timeoutCause error
	probe := 0
	env.elevate = func(string) error {
		elevateReturnedAt = time.Now()
		timeoutCause = fmt.Errorf("app: %w（%s 内弹窗未响应或脚本未结束）", errElevateTimeout, tunElevateTimeout)
		return timeoutCause
	}
	env.waitServiceCore = func(context.Context, paths.Home) (int, error) {
		probe++
		log.record("waitServiceCore")
		if firstProbeAt.IsZero() {
			firstProbeAt = time.Now()
		}
		if probe == 1 {
			return 0, errors.New("service reports no managed core") // 孤儿脚本已 bootout：欠恢复
		}
		return svc.startPID, nil
	}

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	if !errors.Is(err, errElevateTimeout) {
		t.Fatalf("err = %v, want errors.Is the timeout sentinel", err)
	}
	if waited := firstProbeAt.Sub(elevateReturnedAt); waited < tunOrphanGrace {
		t.Fatalf("first probe ran %v after the fallback entry, want >= %v (grace wait must precede the probe)", waited, tunOrphanGrace)
	}
	if !strings.Contains(trace, "等待可能仍在运行的安装脚本结束") {
		t.Fatalf("stdout = %q, want the orphan-script grace trace line", trace)
	}
	assertReconvergeSeq(t, log, spawns)
	assertRecoveredErr(t, err, timeoutCause)
	if svc.stopCount() != 0 {
		t.Fatalf("service stops = %d, want 0", svc.stopCount())
	}
	if !strings.Contains(trace, "正在恢复 TUN 会话") {
		t.Fatalf("stdout = %q, want the recovery trace line", trace)
	}
}

// TestTunReinstallNoRecoveryWhenTunOff T4：TUN 未开启 → 无会话可恢复，不兜底：
// err 即提权 cause（errors.Is 真、无「恢复」字样）、序列空、零 spawn、无恢复留痕。
func TestTunReinstallNoRecoveryWhenTunOff(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOffHome(t, home) // TunEnabled=false
	seedFakeCore(t, home)
	env, _, log, spawns, _ := newLoggedTunEnv(t)
	env.elevate = func(string) error { return errElevateCanceled }

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	if !errors.Is(err, errElevateCanceled) || strings.Contains(err.Error(), "恢复") {
		t.Fatalf("err = %v, want the bare elevation cause (no session to recover with TUN off)", err)
	}
	if seq := log.sequence(); seq != "" || *spawns != 0 {
		t.Fatalf("no recovery with TUN off: sequence = %q spawns = %d", seq, *spawns)
	}
	if strings.Contains(trace, "正在恢复") {
		t.Fatalf("stdout = %q, want no recovery trace with TUN off", trace)
	}
}

// TestTunInstallNonForceNeverRecovers T5：force=false（`tun install`，以及 `tun on`
// 锁段一内锚缺失时的 preflight 安装）失败一律不兜底——批⑯ 域审 P1：批⑮ 的
// preStopped 门对 force=false 恒 false；换成 TunEnabled 判据后，TUN 开 × 非取消失败
// 会在 `tun on` 持 mutation lock 时走重收敛（stopStart 等旧 start 退出、旧 start 关停
// 又等同一把锁 = 批⑭ H1 锁序反转复发）。三臂全覆盖：取消、提权失败、验证失败；探针
// 桩恒红且带记录（会话本就不健康也不触发恢复，任何探测/恢复尝试都会在序列里现形）。
// helperMatchesCurrent 置 false 破除 no-op 早退（默认 env 三项全真时 force=false
// 根本走不到提权——只断言序列空会空转假绿，复审 P2），故故障注入点恰触发一次是
// 每臂的有效性前提。
func TestTunInstallNonForceNeverRecovers(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(env *tunEnv, hits *int) error // 注入故障，返回期望透传的 cause
	}{
		{"elevation canceled", func(env *tunEnv, hits *int) error {
			env.elevate = func(string) error { *hits++; return errElevateCanceled }
			return errElevateCanceled
		}},
		{"elevation failed", func(env *tunEnv, hits *int) error {
			cause := errors.New("app: 提权脚本执行失败（exit status 1）")
			env.elevate = func(string) error { *hits++; return cause }
			return cause
		}},
		{"install verification failed", func(env *tunEnv, hits *int) error {
			cause := errors.New("app: 特权服务安装后 12s 内不可达")
			env.waitForServiceReady = func() error { *hits++; return cause }
			return cause
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home, env, svc, log, spawns := arrangeReinstallFail(t)
			env.helperMatchesCurrent = func() bool { return false }
			env.waitServiceCore = func(context.Context, paths.Home) (int, error) {
				log.record("waitServiceCore")
				return 0, errors.New("service reports no managed core")
			}
			hits := 0
			want := tc.arrange(&env, &hits)

			var err error
			trace := captureStdout(t, func() { err = tunInstallWith(home, env, false) })

			if hits != 1 {
				t.Fatalf("failure point hits = %d, want exactly 1 (must actually reach it)", hits)
			}
			if !errors.Is(err, want) || strings.Contains(err.Error(), "恢复") {
				t.Fatalf("err = %v, want the bare cause passthrough (force=false never recovers)", err)
			}
			if seq := log.sequence(); seq != "" || *spawns != 0 || svc.stopCount() != 0 {
				t.Fatalf("non-force install must not probe, stop or recover: sequence=%q spawns=%d stops=%d",
					seq, *spawns, svc.stopCount())
			}
			if strings.Contains(trace, "恢复") || strings.Contains(trace, "未受影响") {
				t.Fatalf("stdout = %q, want no probe/recovery trace", trace)
			}
		})
	}
}

// TestTunReinstallNoAnchorNoRecovery T5b：锚不存在 → 提权取消（生产哨兵）走零动作
// 臂：序列空、零服务 stop、零 spawn，err 即 cause。
func TestTunReinstallNoAnchorNoRecovery(t *testing.T) {
	home, env, svc, log, spawns := arrangeReinstallFail(t)
	env.serviceAnchorExists = func() bool { return false }
	env.elevate = func(string) error { return errElevateCanceled }

	err := tunInstallWith(home, env, true)
	if !errors.Is(err, errElevateCanceled) || strings.Contains(err.Error(), "恢复") {
		t.Fatalf("err = %v, want the bare elevation cause (nothing attempted, nothing owed)", err)
	}
	if seq := log.sequence(); seq != "" || *spawns != 0 || svc.stopCount() != 0 {
		t.Fatalf("no-anchor reinstall must not stop or recover: sequence=%q spawns=%d stops=%d",
			seq, *spawns, svc.stopCount())
	}
}

// TestTunStatusDriftGuidance T6（批⑮ G1-e）：服务「no managed core」且 state 判 TUN
// 会话漂移 → status 追加恢复指引；主动停止/未开 TUN/PID>0/读失败均不追加。直调
// tunStatusLines（缝照 TestTunStatusLines：锚指向存在的临时文件 + 桩服务客户端）。
func TestTunStatusDriftGuidance(t *testing.T) {
	// pointAnchor 布置「已安装」分支：settings 就位 + 存在的锚文件 + 桩客户端；
	// 返回 home 供 state 写入。pid=0 即「no managed core」，>0 即 running 行。
	pointAnchor := func(t *testing.T, pid int) paths.Home {
		t.Helper()
		home := paths.Home(stubSocketDir(t))
		seedTunOffHome(t, home)
		anchor := filepath.Join(home.String(), "service.json")
		if err := os.WriteFile(anchor, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		pointTunAnchorAt(t, anchor)
		svc := &fakeTunService{startPID: pid}
		old := tunNewClient
		tunNewClient = func(time.Duration) (tunServiceClientT, error) { return svc, nil }
		t.Cleanup(func() { tunNewClient = old })
		return home
	}
	statusJoined := func(t *testing.T, home paths.Home) string {
		t.Helper()
		lines, err := tunStatusLines(home)
		if err != nil {
			t.Fatalf("tunStatusLines: %v", err)
		}
		return strings.Join(lines, "\n")
	}

	t.Run("drift state warns with tun on guidance", func(t *testing.T) {
		home := pointAnchor(t, 0) // PID 0 = 服务未托管内核
		if err := store.SaveState(home, store.State{Core: store.CoreState{Tun: true, Desired: store.DesiredRunning}}); err != nil {
			t.Fatal(err)
		}
		joined := statusJoined(t, home)
		for _, want := range []string{"TUN 会话不可用", "请执行 `tradewind tun on`"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("status = %q, want drift guidance carrying %q (judged from state, not settings)", joined, want)
			}
		}
	})
	t.Run("no warning when core is managed", func(t *testing.T) {
		home := pointAnchor(t, 4242) // PID>0 = 有核在跑
		if err := store.SaveState(home, store.State{Core: store.CoreState{Tun: true, Desired: store.DesiredRunning}}); err != nil {
			t.Fatal(err)
		}
		if joined := statusJoined(t, home); strings.Contains(joined, "TUN 会话不可用") {
			t.Fatalf("status = %q, want no drift warning while the core is managed", joined)
		}
	})
	t.Run("no warning when desired is stopped", func(t *testing.T) {
		home := pointAnchor(t, 0)
		// 主动停止不算漂移：`tradewind stop` 后 settings 仍开但 desired=stopped
		if err := store.SaveState(home, store.State{Core: store.CoreState{Tun: true, Desired: store.DesiredStopped}}); err != nil {
			t.Fatal(err)
		}
		if joined := statusJoined(t, home); strings.Contains(joined, "TUN 会话不可用") {
			t.Fatalf("status = %q, want no drift warning for a deliberate stop", joined)
		}
	})
	t.Run("no warning when state says non-tun", func(t *testing.T) {
		home := pointAnchor(t, 0)
		if err := store.SaveState(home, store.State{Core: store.CoreState{Tun: false, Desired: store.DesiredRunning}}); err != nil {
			t.Fatal(err)
		}
		if joined := statusJoined(t, home); strings.Contains(joined, "TUN 会话不可用") {
			t.Fatalf("status = %q, want no drift warning when the last session was not TUN", joined)
		}
	})
	t.Run("garbage state degrades silently", func(t *testing.T) {
		home := pointAnchor(t, 0)
		// state 读失败 → false：诊断面降级，不让 status 整体失败
		if err := os.WriteFile(home.StateFile(), []byte("{{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		joined := statusJoined(t, home) // 不报错即通过（err 由 statusJoined 钉）
		if strings.Contains(joined, "TUN 会话不可用") {
			t.Fatalf("status = %q, want no drift warning when state is unreadable", joined)
		}
	})
}
