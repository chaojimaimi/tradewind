package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/service"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// batch17_settings_tun_test.go：TUN × allow_lan 的两道闸（批⑰ G2）——写侧在落盘
// 之前拒绝「翻开」，读侧预检对 allow-lan 拒绝附修复命令。全部经桩 runner / 桩编排
// （TestMain 护栏照旧），不触真实内核 / 系统代理 / launchd。

// snapshotFile 记录文件字节（不存在=absent），返回闭包断言此刻与快照一致：
// 原本不存在 → 现在仍不得存在；原本存在 → 字节不得变化。落盘前拒绝的零副作用断言用。
func snapshotFile(t *testing.T, path string) func() {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	absent := err != nil
	return func() {
		t.Helper()
		now, nerr := os.ReadFile(path)
		if absent {
			if !errors.Is(nerr, os.ErrNotExist) {
				t.Fatalf("%s must still be absent, got %d bytes", path, len(now))
			}
			return
		}
		if nerr != nil {
			t.Fatalf("%s disappeared: %v", path, nerr)
		}
		if !bytes.Equal(data, now) {
			t.Fatalf("%s bytes must be unchanged (the refusal precedes the save)", path)
		}
	}
}

// seedLegacyAllowLanUnderTun 造旧版本留下的半态：TUN 开启 + allow_lan: true（本批
// 写侧守卫之前，CLI 能把 true 留在磁盘上）。
func seedLegacyAllowLanUnderTun(t *testing.T, home paths.Home) {
	t.Helper()
	s := tunSettings(t, home)
	s.AllowLan = true
	if err := store.SaveSettings(home, s); err != nil {
		t.Fatal(err)
	}
}

// TestSettingsSetRefusesAllowLanOnUnderTun TUN 开启时 `settings set allow_lan on`
// → 落盘前拒绝：settings.yaml / runtime.yaml 字节不变，零 reload、零系统代理触碰。
func TestSettingsSetRefusesAllowLanOnUnderTun(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	settingsUnchanged := snapshotFile(t, home.SettingsFile())
	runtimeUnchanged := snapshotFile(t, home.RuntimeFile())

	err := SettingsSet(context.Background(), home, "allow_lan", "on")

	if !errors.Is(err, errSettingsAllowLanUnderTun) {
		t.Fatalf("err = %v, want errSettingsAllowLanUnderTun sentinel", err)
	}
	for _, want := range []string{"allow_lan", "TUN", "`tradewind tun off`", "未改动设置"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want it to carry %q", err, want)
		}
	}
	settingsUnchanged()
	runtimeUnchanged()
	if tunSettings(t, home).AllowLan {
		t.Fatal("allow_lan must stay false on disk")
	}
}

// TestSettingsAllowLanOnStillAllowedWhenTunOff TUN 关闭时 allow_lan on 照常放行
// （守卫只拦 TUN 形态，不得误伤普通写入）。
func TestSettingsAllowLanOnStillAllowedWhenTunOff(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOffHome(t, home)
	if err := SettingsSet(context.Background(), home, "allow_lan", "on"); err != nil {
		t.Fatalf("SettingsSet allow_lan on with TUN off: %v", err)
	}
	if !tunSettings(t, home).AllowLan {
		t.Fatal("allow_lan must persist when TUN is off")
	}
}

// TestSettingsAllowLanOffUnderTunIsTheWayOut 半态（TUN 开 + allow_lan 已 true）下
// `allow_lan off` 是走出半态的路：守卫放行（before 开 → after 关不是「翻开」）。
func TestSettingsAllowLanOffUnderTunIsTheWayOut(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	seedLegacyAllowLanUnderTun(t, home)
	if err := SettingsSet(context.Background(), home, "allow_lan", "off"); err != nil {
		t.Fatalf("settings set allow_lan off (the way out of the half-state): %v", err)
	}
	if tunSettings(t, home).AllowLan {
		t.Fatal("allow_lan must end up false on disk")
	}
}

// TestSettingsOtherKeysPassTheGuardUnderLegacyAllowLan 半态下改别的键（mixed_port）
// → 守卫放行（D5：用户应看到他自己那个键的后果，不是一句无关的 allow_lan 报错），
// 遗留的 allow_lan: true 原样保留。
func TestSettingsOtherKeysPassTheGuardUnderLegacyAllowLan(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	seedLegacyAllowLanUnderTun(t, home)
	var fake fakeNetRunner
	err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		return settingsSetKey(s, "mixed_port", "17897")
	}, &fake)
	if err != nil {
		t.Fatalf("mixed_port write under the legacy half-state must pass the guard: %v", err)
	}
	s := tunSettings(t, home)
	if !s.AllowLan {
		t.Fatal("the guard only blocks turning allow_lan on; the legacy true must stay")
	}
	if s.MixedPort != 17897 {
		t.Fatalf("mixed_port = %d, want 17897", s.MixedPort)
	}
}

// TestRefuseAllowLanUnderTunDoesNotTouchRunnerOrReload 拒绝发生在落盘之前：runner
// 零调用、settings.yaml / runtime.yaml 字节不变（守卫挪到 SaveSettings 之后的变异在此转红）。
func TestRefuseAllowLanUnderTunDoesNotTouchRunnerOrReload(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	settingsUnchanged := snapshotFile(t, home.SettingsFile())
	runtimeUnchanged := snapshotFile(t, home.RuntimeFile())
	runner := &fakeNetRunner{}

	err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		return settingsSetKey(s, "allow_lan", "on")
	}, runner)

	if !errors.Is(err, errSettingsAllowLanUnderTun) {
		t.Fatalf("err = %v, want errSettingsAllowLanUnderTun sentinel", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("networksetup calls = %v, want zero (the refusal precedes the replay)", runner.calls)
	}
	settingsUnchanged()
	runtimeUnchanged()
}

// TestTunOnPrecheckNamesTheFixForAllowLan `tun on` 预检对遗留半态（allow_lan: true）
// 的拒绝带修复命令；settings 不翻转、零动作（TestTunOnPrecheckRejectsBeforeAnyChange
// 同款零动作断言）。
func TestTunOnPrecheckNamesTheFixForAllowLan(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOffHome(t, home)
	seedLegacyAllowLanUnderTun(t, home)
	env, svc, spawns, stopStarts, _ := newTunTestEnv(t)
	elevates := 0
	env.elevate = func(string) error { elevates++; return nil }

	err := tunOnWith(context.Background(), home, env)

	if err == nil {
		t.Fatal("tun on under the legacy half-state must be rejected by the precheck")
	}
	for _, want := range []string{"allow-lan is not allowed in TUN mode", "；请执行 `tradewind settings set allow_lan off`"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want it to carry %q", err, want)
		}
	}
	if tunSettings(t, home).TunEnabled {
		t.Fatal("tun_enabled must stay false (precheck precedes any state change)")
	}
	if *spawns != 0 || *stopStarts != 0 || elevates != 0 || svc.stopCount() != 0 {
		t.Fatalf("precheck rejection must be zero-action: spawns=%d stopStarts=%d elevates=%d stops=%d",
			*spawns, *stopStarts, elevates, svc.stopCount())
	}
}

// TestTunPrecheckHintOnlyForAllowLan 纯函数锁点：只有 allow-lan 拒绝附修复命令，
// 其余键与 nil 一律无提示（其余键的拒绝文案逐字不变）。
func TestTunPrecheckHintOnlyForAllowLan(t *testing.T) {
	const want = "；请执行 `tradewind settings set allow_lan off`"
	if got := tunPrecheckHint(&service.Rejection{Key: "allow-lan"}); got != want {
		t.Fatalf("hint(allow-lan) = %q, want %q", got, want)
	}
	if got := tunPrecheckHint(&service.Rejection{Key: "external-ui"}); got != "" {
		t.Fatalf("hint(external-ui) = %q, want no hint", got)
	}
	if got := tunPrecheckHint(nil); got != "" {
		t.Fatalf("hint(nil) = %q, want no hint", got)
	}
}
