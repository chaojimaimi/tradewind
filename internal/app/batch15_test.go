package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// 批⑮ G1 测试：reinstall 提权失败后的 TUN 会话兜底（tun_install.go）与
// `tun status` 漂移指引（tun_run.go）。全部用例不用 t.Parallel——包级 var 测试缝
// （tunNewClient/tunServiceConfigPath/tunReadyWindow）非并发安全，现状全包串行。

// errReinstallElevateCanceled T1/T2/T2b/T4/T5/T5b 共用的提权失败哨兵（用户取消弹窗
// ——2026-12-03 真机事故形态）；errors.Is 断言钉死 cause 的 %w 包裹契约。
var errReinstallElevateCanceled = errors.New("app: 已取消管理员授权弹窗，未执行任何更改")

// arrangeReinstallFail reinstall 失败臂的公共布置：TUN 开启 + 假内核 + 带记录的编排
// 环境（pre-stop 经 env.serviceClient 触达 svc，reconverge 走记录缝隙）。
func arrangeReinstallFail(t *testing.T) (paths.Home, tunEnv, *fakeTunService, *tunCallLog, *int) {
	t.Helper()
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	seedFakeCore(t, home) // 生成脚本要算内核摘要（批⑥b §4.5）
	env, svc, log, spawns, _ := newLoggedTunEnv(t)
	return home, env, svc, log, spawns
}

// TestTunReinstallElevationFailRecoversSession T1：提权失败（哨兵）→ 兜底恰一次
// 重收敛（stopStart,spawnStart,waitServiceCore）；pre-stop 仍执行；err 以 %w 携带
// 提权 cause、带自动恢复与重试指引、不带 `tun on` 指引（恢复已成功，G1-d 成功
// 路径契约）；stdout 有恢复留痕。
func TestTunReinstallElevationFailRecoversSession(t *testing.T) {
	home, env, svc, log, spawns := arrangeReinstallFail(t)
	env.elevate = func(string) error { return errReinstallElevateCanceled }

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	if !errors.Is(err, errReinstallElevateCanceled) {
		t.Fatalf("err = %v, want errors.Is the elevation cause (%v)", err, errReinstallElevateCanceled)
	}
	if seq := log.sequence(); seq != "stopStart,spawnStart,waitServiceCore" {
		t.Fatalf("call sequence = %q, want the fallback re-convergence exactly once", seq)
	}
	if *spawns != 1 {
		t.Fatalf("spawn count = %d, want 1 (fallback respawn)", *spawns)
	}
	if svc.stopCount() != 1 {
		t.Fatalf("service stops = %d, want exactly 1 (pre-stop still runs)", svc.stopCount())
	}
	for _, want := range []string{"TUN 会话已自动恢复", "可重试 `tradewind tun reinstall`"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want it to carry %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "请执行 `tradewind tun on`") {
		t.Fatalf("recovered path must not carry the tun-on guidance (re-convergence already succeeded): %v", err)
	}
	if !strings.Contains(trace, "正在恢复 TUN 会话") {
		t.Fatalf("stdout = %q, want the recovery trace line", trace)
	}
}

// TestTunReinstallVerifyFailRecoversSession T2：安装验证失败 → 与提权失败同一兜底
// （两点接入之一）。
func TestTunReinstallVerifyFailRecoversSession(t *testing.T) {
	home, env, svc, log, spawns := arrangeReinstallFail(t)
	sentinel := errors.New("app: 特权服务安装后 12s 内不可达")
	env.waitForServiceReady = func() error { return sentinel }

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want errors.Is the verify cause (%v)", err, sentinel)
	}
	if seq := log.sequence(); seq != "stopStart,spawnStart,waitServiceCore" {
		t.Fatalf("call sequence = %q, want the fallback re-convergence exactly once", seq)
	}
	if *spawns != 1 {
		t.Fatalf("spawn count = %d, want 1 (fallback respawn)", *spawns)
	}
	if svc.stopCount() != 1 {
		t.Fatalf("service stops = %d, want exactly 1 (pre-stop still runs)", svc.stopCount())
	}
	for _, want := range []string{"TUN 会话已自动恢复", "可重试 `tradewind tun reinstall`"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want it to carry %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "请执行 `tradewind tun on`") {
		t.Fatalf("recovered path must not carry the tun-on guidance: %v", err)
	}
	if !strings.Contains(trace, "正在恢复 TUN 会话") {
		t.Fatalf("stdout = %q, want the recovery trace line", trace)
	}
}

// TestTunReinstallPreStopFailSkipsRecovery T2b：pre-stop 失败（服务客户端构造失败
// ——照 TestTunOffToleratesUnreachableService 的 arrange）→ 未成功停核就不欠恢复
// ：序列空、零 spawn，err 仅含提权 cause（无「恢复」字样）。
func TestTunReinstallPreStopFailSkipsRecovery(t *testing.T) {
	home, env, _, log, spawns := arrangeReinstallFail(t)
	env.serviceClient = func(time.Duration) (tunServiceClientT, error) {
		return nil, errors.New("service: dial /var/run/x.sock: no such file or directory")
	}
	env.elevate = func(string) error { return errReinstallElevateCanceled }

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	if seq := log.sequence(); seq != "" || *spawns != 0 {
		t.Fatalf("no recovery without a successful pre-stop: sequence = %q spawns = %d", seq, *spawns)
	}
	if !strings.Contains(trace, "pre-reinstall service stop skipped") {
		t.Fatalf("stdout = %q, want the skipped pre-stop warning", trace)
	}
	if !errors.Is(err, errReinstallElevateCanceled) || strings.Contains(err.Error(), "恢复") {
		t.Fatalf("err = %v, want the bare elevation cause without recovery wording", err)
	}
}

// TestTunReinstallReadOnlyFailuresPrecedePreStop T2c（钉 G1-b 下移）：候选过滤失败
// 与内核摘要缺失两个只读失败点 → 返回各自错误，且零服务 stop、零提权——root core
// 未被动过（pre-stop 移回 exe 解析之后的变异在此变红）。
func TestTunReinstallReadOnlyFailuresPrecedePreStop(t *testing.T) {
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
			t.Fatalf("read-only failure must precede pre-stop: sequence=%q spawns=%d stops=%d elevated=%d",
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
			t.Fatalf("read-only failure must precede pre-stop: sequence=%q spawns=%d stops=%d elevated=%d",
				seq, *spawns, svc.stopCount(), elevated)
		}
	})
}

// TestTunReinstallRecoversWithStaleHelper T2d（F21 主场景）：CLI 已更新、helper 陈旧
// （helperMatchesCurrent 恒 false）× reinstall × 提权失败 → 兜底仍拉回会话——
// 恢复走 reconverge，不经 `tun on` 的陈旧闸门（F21）。
func TestTunReinstallRecoversWithStaleHelper(t *testing.T) {
	home, env, _, log, _ := arrangeReinstallFail(t)
	env.helperMatchesCurrent = func() bool { return false }
	env.elevate = func(string) error { return errReinstallElevateCanceled }

	err := tunInstallWith(home, env, true)
	if seq := log.sequence(); seq != "stopStart,spawnStart,waitServiceCore" {
		t.Fatalf("call sequence = %q, want the fallback re-convergence (stale helper must not gate recovery)", seq)
	}
	if !errors.Is(err, errReinstallElevateCanceled) {
		t.Fatalf("err = %v, want errors.Is the elevation cause", err)
	}
}

// TestTunReinstallRecoveryFailReportsBoth T3：兜底恢复也失败（waitServiceCore 恒败
// ——窗口缩到 100ms，45s 轮询不可入测）→ err 同时携带提权 cause、恢复失败警示与
// reconverge 自带的 `tun on` 指引（合并双错契约，G1-d）。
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
	for _, want := range []string{"提权脚本执行失败", "网络可能中断", "请执行 `tradewind tun on`"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want it to carry %q (cause + recovery failure + guidance)", err, want)
		}
	}
}

// TestTunReinstallNoRecoveryWhenTunOff T4：TUN 未开启 → 无会话可恢复，不兜底：
// err 即提权 cause（errors.Is 真、无「恢复」字样）、序列空、零 spawn、无恢复留痕。
func TestTunReinstallNoRecoveryWhenTunOff(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOffHome(t, home) // TunEnabled=false
	seedFakeCore(t, home)
	env, _, log, spawns, _ := newLoggedTunEnv(t)
	env.elevate = func(string) error { return errReinstallElevateCanceled }

	var err error
	trace := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	if !errors.Is(err, errReinstallElevateCanceled) || strings.Contains(err.Error(), "恢复") {
		t.Fatalf("err = %v, want the bare elevation cause (no session to recover with TUN off)", err)
	}
	if seq := log.sequence(); seq != "" || *spawns != 0 {
		t.Fatalf("no recovery with TUN off: sequence = %q spawns = %d", seq, *spawns)
	}
	if strings.Contains(trace, "正在恢复") {
		t.Fatalf("stdout = %q, want no recovery trace with TUN off", trace)
	}
}

// TestTunReinstallNonForceNoRecovery T5：`tun install`（force=false）不触发 pre-stop
// 也不兜底。helperMatchesCurrent 置 false 破除 no-op 早退（默认 env 三项全真时
// force=false 根本走不到提权——只断言序列空会空转假绿，复审 P2），故提权恰一次
// 是本用例的有效性前提。
func TestTunReinstallNonForceNoRecovery(t *testing.T) {
	home, env, svc, log, spawns := arrangeReinstallFail(t)
	env.helperMatchesCurrent = func() bool { return false }
	elevated := 0
	env.elevate = func(string) error { elevated++; return errReinstallElevateCanceled }

	err := tunInstallWith(home, env, false)
	if elevated != 1 {
		t.Fatalf("elevate runs = %d, want exactly 1 (must actually reach elevation)", elevated)
	}
	if !errors.Is(err, errReinstallElevateCanceled) {
		t.Fatalf("err = %v, want the bare elevation cause", err)
	}
	if seq := log.sequence(); seq != "" || *spawns != 0 || svc.stopCount() != 0 {
		t.Fatalf("non-force install must not stop or recover: sequence=%q spawns=%d stops=%d",
			seq, *spawns, svc.stopCount())
	}
}

// TestTunReinstallNoAnchorNoRecovery T5b：锚不存在 → pre-stop 未尝试（preStopped 的
// attempted 半边），即便 reconverge 各缝隙可用也不欠恢复：序列空、零服务 stop。
func TestTunReinstallNoAnchorNoRecovery(t *testing.T) {
	home, env, svc, log, spawns := arrangeReinstallFail(t)
	env.serviceAnchorExists = func() bool { return false }
	env.elevate = func(string) error { return errReinstallElevateCanceled }

	err := tunInstallWith(home, env, true)
	if !errors.Is(err, errReinstallElevateCanceled) || strings.Contains(err.Error(), "恢复") {
		t.Fatalf("err = %v, want the bare elevation cause (nothing attempted, nothing owed)", err)
	}
	if seq := log.sequence(); seq != "" || *spawns != 0 || svc.stopCount() != 0 {
		t.Fatalf("no-anchor reinstall must not stop or recover: sequence=%q spawns=%d stops=%d",
			seq, *spawns, svc.stopCount())
	}
}

// TestTunStatusDriftGuidance T6（G1-e）：服务「no managed core」且 state 判 TUN 会话
// 漂移 → status 追加恢复指引；主动停止/未开 TUN/PID>0/读失败均不追加。直调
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
