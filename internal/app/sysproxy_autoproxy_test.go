package app

import (
	"context"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
	"github.com/chaojimaimi/tradewind/internal/sysproxy"
)

// TestManualSessionSuspendsUserPACAndRestores T5（批⑩ P2-5）：manual 会话备份含
// 启用的自备 PAC → Apply 把 autoproxy 关为 off（并存禁用，会话期望态；WPAD 边界：
// 只管 PAC，Auto Proxy Discovery 不在修复面）；off 时按备份精确还原 URL+开关。
// 旧实现：Apply 不碰 autoproxy（自备 PAC 与 127.0.0.1:mixed 并存，流量可能不走
// Tradewind），Restore manual 分支零 autoproxy 命令。
func TestManualSessionSuspendsUserPACAndRestores(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	// 用户机器原本开着自备 PAC：必须被完整备份并在 Apply 时暂停
	fake := &fakeNetRunner{autoURL: "http://old.example/pac", autoEnabled: true}
	if err := sysProxyOnWith(home, 7897, fake, sysproxy.FormManual); err != nil {
		t.Fatalf("on: %v", err)
	}
	var hasOff bool
	for _, c := range fake.calls {
		if c[0] == "-setautoproxystate" && c[2] == "off" {
			hasOff = true
		}
	}
	if !hasOff {
		t.Fatalf("manual apply must suspend user PAC (autoproxy off); calls %v", fake.calls)
	}
	st := appliedState(t, home)
	if len(st.Services) != 1 || st.Services[0].AutoProxy.URL != "http://old.example/pac" || !st.Services[0].AutoProxy.Enabled {
		t.Fatalf("backup autoproxy = %+v, want URL + Enabled preserved", st.Services[0].AutoProxy)
	}

	// off：按备份精确还原（URL 恒写回 + 开关 on）
	var restoreFake fakeNetRunner
	if err := sysProxyOffWith(home, &restoreFake); err != nil {
		t.Fatalf("off: %v", err)
	}
	var urlCmd, stateCmd []string
	for _, c := range restoreFake.calls {
		if c[0] == "-setautoproxyurl" {
			urlCmd = c
		}
		if c[0] == "-setautoproxystate" {
			stateCmd = c
		}
	}
	if urlCmd == nil || len(urlCmd) < 3 || urlCmd[2] != "http://old.example/pac" {
		t.Fatalf("restore must write back backup URL; calls %v", restoreFake.calls)
	}
	if stateCmd == nil || stateCmd[2] != "on" {
		t.Fatalf("restore must re-enable backup autoproxy state on; got %v", stateCmd)
	}
	if s := appliedState(t, home); s.Applied {
		t.Fatal("state must be applied=false after off")
	}
}

// TestWatcherManualDetectsAutoProxyHijackNoLoop T5 detect 期望态矩阵（批⑩ P2-5）：
// manual 会话期望 autoproxy off——off=干净零写入；外部打开（任意 URL）=劫持恰一次；
// 重放无条件追加 off 带回期望态 → 下一 tick 干净（备份 off 的会话无劫持循环；
// v1.2：不再「仅当备份 AutoEnabled=true」才追加 off，否则 detect/restore 不对称）。
func TestWatcherManualDetectsAutoProxyHijackNoLoop(t *testing.T) {
	resetLastApply(t)
	notified := stubWatcherNotifier(t)
	home, fake := watcherHome(t, sysproxy.FormManual) // 备份 AutoProxy 零值（off）
	w := newWatcher(home, fake)

	// case 1：autoproxy off → 干净，零写入
	if err := w.tick(); err != nil {
		t.Fatalf("clean tick: %v", err)
	}
	if writeCalls(fake.calls) != 0 {
		t.Fatalf("clean manual state (autoproxy off) must not write; calls %v", fake.calls)
	}

	// case 2：外部把 autoproxy 打开（任意 URL）→ 劫持恰一次，重放带回 off
	fake.autoURL = "http://evil.example/pac"
	fake.autoEnabled = true
	if err := w.tick(); err != nil {
		t.Fatalf("hijack tick: %v", err)
	}
	st, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if st.SysProxy.HijackEvents != 1 {
		t.Fatalf("HijackEvents = %d, want exactly 1", st.SysProxy.HijackEvents)
	}
	var hasOffReplay bool
	for _, c := range fake.calls {
		if c[0] == "-setautoproxystate" && c[2] == "off" {
			hasOffReplay = true
		}
	}
	if !hasOffReplay {
		t.Fatalf("restore replay must append autoproxy off; calls %v", fake.calls)
	}
	if fake.autoEnabled {
		t.Fatal("replay must bring autoproxy back off (fake system state)")
	}
	if got := notified.List(); len(got) != 1 {
		t.Fatalf("notified = %v, want exactly one", got)
	}

	// case 3：重放后下一 tick 干净（无循环、无通知刷屏）
	before := fake.callCount()
	if err := w.tick(); err != nil {
		t.Fatalf("second clean tick: %v", err)
	}
	if writeCalls(fake.calls[before:]) != 0 {
		t.Fatalf("no loop allowed after replay; writes %v", fake.calls[before:])
	}
	if st2, _ := store.LoadState(home); st2.SysProxy.HijackEvents != 1 {
		t.Fatalf("clean tick must not increment events: %+v", st2.SysProxy)
	}
	if got := notified.List(); len(got) != 1 {
		t.Fatalf("notified = %v, want still exactly one (no loop)", got)
	}
}

// TestRetargetReplayAppendsAutoProxyOff T5：retarget（mixed_port 变更）的 manual
// 重放同样无条件追加 autoproxy off（与 detect 期望态对称，v1.2）。
func TestRetargetReplayAppendsAutoProxyOff(t *testing.T) {
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRuntimeInputs(t, home)
	writeAppliedStateForm(t, home, sysproxy.FormManual)

	var fake fakeNetRunner
	if err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		s.MixedPort = 17890
		return nil
	}, &fake); err != nil {
		t.Fatalf("retarget: %v", err)
	}
	var hasOff bool
	for _, c := range fake.calls {
		if c[0] == "-setautoproxystate" && c[2] == "off" {
			hasOff = true
		}
	}
	if !hasOff {
		t.Fatalf("retarget replay must append autoproxy off; calls %v", fake.calls)
	}
}

// TestApplySysProxyRestoreFailureKeepsApplied T6（批⑩ P2-4）：Apply 失败且 Restore
// 也失败 → 保持 applied=true（备份仍在盘上，watcher 下一 tick 按劫持恢复收敛、
// 下次启动 cleanupResidues 兜底），错误文案注明残留与收敛路径。旧实现无条件
// applied=false = 死残留（cleanupResidues 只认 applied、watcher applied=false 早退）。
func TestApplySysProxyRestoreFailureKeepsApplied(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	// -setproxybypassdomains 在 Apply 与 Restore 两段都出现 → 注入一次失败即可命中双败
	fake := &fakeNetRunner{failSets: map[string]bool{"-setproxybypassdomains": true}}
	if _, err := applySysProxyRunner(home, 7897, fake, sysproxy.FormManual); err == nil {
		t.Fatal("apply+restore failure: want error")
	} else if !strings.Contains(err.Error(), "残留") {
		t.Fatalf("error must mention residue and convergence path: %v", err)
	}
	if st := appliedState(t, home); !st.Applied {
		t.Fatal("state must stay applied=true when restore also fails (residue must stay convergable)")
	}
}

// TestApplySysProxyRestoreSuccessClearsApplied T6 侧二：Apply 失败但 Restore 成功
// → applied=false（回滚干净，现状语义保留）。
func TestApplySysProxyRestoreSuccessClearsApplied(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	// 只挂 -setwebproxy：Apply 首条写入即败；备份三项均禁用（还原段无 -setwebproxy）
	// → Restore 全部成功
	fake := &fakeNetRunner{failSets: map[string]bool{"-setwebproxy": true}}
	if _, err := applySysProxyRunner(home, 7897, fake, sysproxy.FormManual); err == nil {
		t.Fatal("apply failure: want error")
	}
	if st := appliedState(t, home); st.Applied {
		t.Fatal("state must be applied=false after clean rollback")
	}
}
