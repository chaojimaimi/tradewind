package app

// batch16b_test.go：批⑯-b V1 折入的测试族（R10–R12，另见 batch16_test.go 的 R1–R9）。
//
// 真机 V1（2026-12-03）：reinstall 首次安装失败后的兜底停掉旧会话、重收敛超时，
// 系统代理随旧 start 的关停被还原且全程无提示；用户重试成功后代理仍是关的。
//
//   - R10/R11：重收敛在 stopStart 之后的失败臂，快照为 true 才带「系统代理已随旧
//     会话关闭」提示（M-B1/M-B2）+ 外层「请重试 `tradewind tun reinstall`」指引
//     （M-B4）。
//   - R12：阻塞臂（旧 start 未停）不带该提示（M-B3 反例）。
//
// 红线同 batch16_test.go：全部桩化——绝不真实提权/真 networksetup/真 launchd/真
// 服务；applied 的清零由 stopStart 桩仿真，绝不走 StopW/Run 真实路径。

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// arrangeReinstallFailStopped reinstall 失败 × 兜底已停掉旧会话的公共布置（R10/R11），
// arrangeReinstallFail 基础上：applied 为真播种 writeAppliedState；stopStart 包一层（调原
// 记录桩后仿真优雅关停清 applied）；elevate 返回 cause；waitServiceCore 恒红；窗口同 T3。
func arrangeReinstallFailStopped(t *testing.T, applied bool) (paths.Home, tunEnv, *tunCallLog, *int, error) {
	t.Helper()
	home, env, _, log, spawns := arrangeReinstallFail(t)
	if applied {
		writeAppliedState(t, home)
	}
	cause := errors.New("app: 提权脚本执行失败（exit status 1）")
	env.elevate = func(string) error { return cause }
	baseStopStart := env.stopStart
	env.stopStart = func(h paths.Home) error {
		if err := baseStopStart(h); err != nil {
			return err
		}
		// 旧 start 优雅关停尾步：按备份还原系统代理（applied→false），真实 StopW 的时序
		if st, err := store.LoadState(h); err == nil && st.SysProxy.Applied {
			st.SysProxy.Applied = false
			_ = store.SaveState(h, st)
		}
		return nil
	}
	env.waitServiceCore = func(context.Context, paths.Home) (int, error) {
		log.record("waitServiceCore")
		return 0, errors.New("service reports no managed core")
	}
	old := tunReadyWindow
	tunReadyWindow = 100 * time.Millisecond
	t.Cleanup(func() { tunReadyWindow = old })
	return home, env, log, spawns, cause
}

// TestTunReinstallRecoveryFailAfterStopNamesProxyLoss R10（M-B1/M-B4）：兜底已停掉
// 旧会话（applied 被仿真关停清 false）× 就绪轮询失败 → err 同带「系统代理已随旧会话
// 关闭 + `tradewind sysproxy on`」、`tun on` 指引与「请重试 `tradewind tun
// reinstall`」；肯定性：序列恰为 探针红 → 停旧 → 拉起 → 就绪轮询恰一次（窗口 100ms
// 只轮询一次，同 assertReconvergeSeq 形）且 state applied==false（确实停了旧会话）。
func TestTunReinstallRecoveryFailAfterStopNamesProxyLoss(t *testing.T) {
	home, env, log, _, cause := arrangeReinstallFailStopped(t, true)

	err := tunInstallWith(home, env, true)
	if !errors.Is(err, cause) {
		t.Fatalf("err = %v, want errors.Is the elevation cause", err)
	}
	for _, want := range []string{"系统代理已随旧会话关闭", "`tradewind sysproxy on`", "请重试 `tradewind tun reinstall`", "请执行 `tradewind tun on`"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want it to carry %q", err, want)
		}
	}
	if seq := log.sequence(); seq != "waitServiceCore,stopStart,spawnStart,waitServiceCore" {
		t.Fatalf("call sequence = %q, want probe(red) → stop old session → spawn → one ready poll", seq)
	}
	if st := appliedState(t, home); st.Applied {
		t.Fatal("applied must be false — the graceful stop ran, the failure is past the old-session stop")
	}
}

// TestTunReinstallRecoveryFailAfterStopNoProxyNoteWhenNotApplied R11（M-B2）：快照
// false（没有可丢失的意图）→ 失败臂不带代理提示、重试指引仍在；序列同 R10。
func TestTunReinstallRecoveryFailAfterStopNoProxyNoteWhenNotApplied(t *testing.T) {
	home, env, log, _, _ := arrangeReinstallFailStopped(t, false)

	err := tunInstallWith(home, env, true)
	if err == nil || !strings.Contains(err.Error(), "TUN 会话恢复失败") || !strings.Contains(err.Error(), "请重试 `tradewind tun reinstall`") {
		t.Fatalf("err = %v, want the recovery-failure error carrying the retry guidance", err)
	}
	if strings.Contains(err.Error(), "系统代理已随旧会话关闭") {
		t.Fatalf("err = %v, want no proxy-lost note when the intent snapshot is false", err)
	}
	if seq := log.sequence(); seq != "waitServiceCore,stopStart,spawnStart,waitServiceCore" {
		t.Fatalf("call sequence = %q, want probe(red) → stop old session → spawn → one ready poll", seq)
	}
}

// TestTunReinstallRecoveryFailBeforeStopNoProxyNote R12（M-B3 反例；不用公共布置——
// 走不到就绪轮询）：stopStart 失败 × 复检确认旧 start 仍在（pidfile 写本进程 pid +
// waitPidExit 恒 false，同 TestTunReinstallRecheckLivePidStillBlocking 先例）→ 阻塞臂
// 不带代理提示（旧会话未停），err 含「仍未退出」+ `tun on` 指引，applied 仍 true。
func TestTunReinstallRecoveryFailBeforeStopNoProxyNote(t *testing.T) {
	home, env, _, log, _ := arrangeReinstallFail(t)
	writeAppliedState(t, home) // applied=true：提示被误加到阻塞臂时此用例必红
	cause := errors.New("app: 提权脚本执行失败（exit status 1）")
	env.elevate = func(string) error { return cause }
	env.waitServiceCore = func(context.Context, paths.Home) (int, error) {
		log.record("waitServiceCore")
		return 0, errors.New("service reports no managed core")
	}
	env.stopStart = func(paths.Home) error {
		log.record("stopStart")
		return errors.New("app: tradewind (pid 53971) did not exit within 20s; try SIGKILL manually")
	}
	env.waitPidExit = func(int, time.Duration) bool { return false } // 旧 start 仍阻塞
	if err := os.WriteFile(home.PIDFile(), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := tunInstallWith(home, env, true)
	if err == nil || !strings.Contains(err.Error(), "仍未退出") || !strings.Contains(err.Error(), "请执行 `tradewind tun on` 恢复会话") {
		t.Fatalf("err = %v, want the blocking error carrying 仍未退出 + `tradewind tun on` guidance", err)
	}
	if strings.Contains(err.Error(), "系统代理已随旧会话关闭") {
		t.Fatalf("err = %v, want no proxy-lost note before the old session is stopped", err)
	}
	if seq := log.sequence(); seq != "waitServiceCore,stopStart" {
		t.Fatalf("call sequence = %q, want the flow to stop right after stopStart", seq)
	}
	if st := appliedState(t, home); !st.Applied {
		t.Fatal("applied must stay true — the old session was never stopped")
	}
}
