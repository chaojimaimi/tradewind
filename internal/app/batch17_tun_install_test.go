package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/paths"
)

// batch17_tun_install_test.go：非 force `tun install` 遇已装且陈旧 → 拒绝并指引
// reinstall（批⑰ G1）——绝不提权：陈旧重装脚本会 bootout 停核，而收尾的会话重
// 收敛只属于 reinstall。全部走测试桩，不触真服务 / launchd / 提权。

// TestTunInstallRefusesWhenHelperStale helper 陈旧（self-update 后）→ 拒绝哨兵 +
// reinstall 指引，零提权零验证、零编排动作。
func TestTunInstallRefusesWhenHelperStale(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	env, _, log, _, _ := newLoggedTunEnv(t)
	env.helperMatchesCurrent = func() bool { return false }
	elevated, verified := 0, 0
	env.elevate = func(string) error { elevated++; return nil }
	env.waitForServiceReady = func() error { verified++; return nil }

	var err error
	out := captureStdout(t, func() { err = tunInstallWith(home, env, false) })

	if !errors.Is(err, errTunHelperStale) {
		t.Fatalf("err = %v, want errTunHelperStale sentinel", err)
	}
	for _, want := range []string{"服务二进制已陈旧", "`tradewind tun reinstall`"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want it to carry %q", err, want)
		}
	}
	if elevated != 0 || verified != 0 {
		t.Fatalf("stale helper must refuse without elevating: elevated=%d verified=%d", elevated, verified)
	}
	if strings.Contains(out, "privileged service installed") {
		t.Fatalf("stdout = %q, a refusal must not claim an install", out)
	}
	if seq := log.sequence(); seq != "" {
		t.Fatalf("refusal must be zero-action: sequence = %q", seq)
	}
}

// TestTunInstallRefusesWhenCoreCopyStale 仅内核副本陈旧（helper 仍最新）→ 同型拒绝，
// 报的是内核副本那句（两项同时陈旧只报 helper，本用例钉住反向：helper 新就报 core）。
func TestTunInstallRefusesWhenCoreCopyStale(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	env, _, log, _, _ := newLoggedTunEnv(t)
	env.coreMatchesCurrent = func(paths.Home) bool { return false }
	elevated, verified := 0, 0
	env.elevate = func(string) error { elevated++; return nil }
	env.waitForServiceReady = func() error { verified++; return nil }

	var err error
	out := captureStdout(t, func() { err = tunInstallWith(home, env, false) })

	if !errors.Is(err, errTunCoreStale) {
		t.Fatalf("err = %v, want errTunCoreStale sentinel", err)
	}
	if !strings.Contains(err.Error(), "内核副本已陈旧") || !strings.Contains(err.Error(), "`tradewind tun reinstall`") {
		t.Fatalf("err = %v, want the stale-core-copy reinstall guidance", err)
	}
	if elevated != 0 || verified != 0 {
		t.Fatalf("stale core copy must refuse without elevating: elevated=%d verified=%d", elevated, verified)
	}
	if strings.Contains(out, "privileged service installed") {
		t.Fatalf("stdout = %q, a refusal must not claim an install", out)
	}
	if seq := log.sequence(); seq != "" {
		t.Fatalf("refusal must be zero-action: sequence = %q", seq)
	}
}

// TestTunInstallNoOpWhenEverythingIsCurrent 已装且两项皆最新 → 幂等 no-op 原样保留
// （D3：守卫不得误伤 no-op）。
func TestTunInstallNoOpWhenEverythingIsCurrent(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	env, _, _, _, _ := newTunTestEnv(t)
	elevated := 0
	env.elevate = func(string) error { elevated++; return nil }

	var err error
	out := captureStdout(t, func() { err = tunInstallWith(home, env, false) })

	if err != nil {
		t.Fatalf("tunInstallWith: %v", err)
	}
	if out != "tun: service already installed and up to date; nothing to do\n" {
		t.Fatalf("stdout = %q, want the exact idempotent no-op line", out)
	}
	if elevated != 0 {
		t.Fatalf("no-op must not elevate: elevated=%d", elevated)
	}
}

// TestTunReinstallStillReinstallsWhenHelperStale force（reinstall）不受守卫影响：
// helper 陈旧时照常提权重装 + 安装验证。
func TestTunReinstallStillReinstallsWhenHelperStale(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOffHome(t, home)
	seedFakeCore(t, home) // 生成脚本要算内核摘要（批⑥b §4.5）
	env, _, _, _, _ := newTunTestEnv(t)
	env.helperMatchesCurrent = func() bool { return false }
	elevated, verified := 0, 0
	env.elevate = func(string) error { elevated++; return nil }
	env.waitForServiceReady = func() error { verified++; return nil }

	var err error
	out := captureStdout(t, func() { err = tunInstallWith(home, env, true) })

	if err != nil {
		t.Fatalf("tunInstallWith(reinstall): %v", err)
	}
	if elevated != 1 || verified != 1 {
		t.Fatalf("reinstall must elevate and verify exactly once: elevated=%d verified=%d", elevated, verified)
	}
	if !strings.Contains(out, "privileged service installed") {
		t.Fatalf("stdout = %q, want the installed line", out)
	}
}

// TestTunOnStaleGuidanceSharesTheInstallSentinels 文案同源锁点：`tun on` preflight
// 的两条陈旧提示与 `tun install` 的拒绝是同一个哨兵（errors.Is 可识别，改文案只改一处）。
func TestTunOnStaleGuidanceSharesTheInstallSentinels(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOffHome(t, home)
	env, _, _, _, _ := newTunTestEnv(t)
	env.helperMatchesCurrent = func() bool { return false }
	if err := tunOnWith(context.Background(), home, env); !errors.Is(err, errTunHelperStale) {
		t.Fatalf("tun on with stale helper: err = %v, want errTunHelperStale (same sentinel as `tun install`)", err)
	}

	home = paths.Home(stubSocketDir(t))
	seedTunOffHome(t, home)
	env, _, _, _, _ = newTunTestEnv(t)
	env.coreMatchesCurrent = func(paths.Home) bool { return false }
	if err := tunOnWith(context.Background(), home, env); !errors.Is(err, errTunCoreStale) {
		t.Fatalf("tun on with stale core copy: err = %v, want errTunCoreStale (same sentinel as `tun install`)", err)
	}
}
