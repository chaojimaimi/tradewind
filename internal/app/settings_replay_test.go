package app

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/store"
	"github.com/chaojimaimi/tradewind/internal/sysproxy"
)

// countBypassCalls 统计 -setproxybypassdomains 写入组数（bypass 重放口径的关键断言）。
func countBypassCalls(calls [][]string) int {
	n := 0
	for _, c := range calls {
		if len(c) > 0 && c[0] == "-setproxybypassdomains" {
			n++
		}
	}
	return n
}

// TestSettingsSetBypassOnlyReplaysBypassNoReload T3（批⑩ P2-6）：applied 会话下
// bypass_domains 单独变更 → 恰一组 -setproxybypassdomains（新生效值）、零内核 PUT、
// 零劫持事件、三项代理与备份不动。旧实现：不重放 + 白跑 PUT（watcher 误报根因）。
func TestSettingsSetBypassOnlyReplaysBypassNoReload(t *testing.T) {
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRuntimeInputs(t, home)
	writeAppliedStateForm(t, home, sysproxy.FormManual)

	var fake fakeNetRunner
	err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		s.BypassDomains = []string{"*.corp.example"}
		return nil
	}, &fake)
	if err != nil {
		t.Fatalf("bypass-only change: %v", err)
	}
	if len(reloads) != 0 {
		t.Fatalf("bypass-only change must not PUT /configs; calls = %v", reloads)
	}
	if n := countBypassCalls(fake.calls); n != 1 {
		t.Fatalf("bypass replay = %d groups, want exactly 1; calls %v", n, fake.calls)
	}
	var bypassCmd []string
	for _, c := range fake.calls {
		if c[0] == "-setproxybypassdomains" {
			bypassCmd = c
		}
	}
	if !reflect.DeepEqual(bypassCmd, []string{"-setproxybypassdomains", "Wi-Fi", "*.corp.example"}) {
		t.Fatalf("bypass cmd = %v, want new effective value for Wi-Fi", bypassCmd)
	}
	// 不动三项代理（零 -setwebproxy 族）、备份不变、零劫持事件
	for _, c := range fake.calls {
		if c[0] == "-setwebproxy" || c[0] == "-setsecurewebproxy" || c[0] == "-setsocksfirewallproxy" {
			t.Fatalf("bypass replay must not touch the three proxies: %v", c)
		}
	}
	st := appliedState(t, home)
	if st.HijackEvents != 0 || !st.Applied || st.Form != sysproxy.FormManual {
		t.Fatalf("state after bypass replay = %+v", st)
	}
	if len(st.Services) != 1 || st.Services[0].Web.Server != "10.0.0.1" {
		t.Fatalf("backup changed after bypass replay: %+v", st.Services)
	}
}

// TestSettingsResetMixedAndBypassWritesBypassOnce T3 侧二（v1.2 互斥条件）：
// SettingsReset 使 mixed_port+bypass 同变 → bypass 只经 retarget 写一组（retarget 的
// Apply 内部已带 EffectiveBypass；replayBypass 被互斥条件跳过，绝不双重写）。
func TestSettingsResetMixedAndBypassWritesBypassOnce(t *testing.T) {
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRuntimeInputs(t, home)
	cur := store.DefaultSettings()
	cur.MixedPort = 17890
	cur.BypassDomains = []string{"*.corp.example"}
	if err := store.SaveSettings(home, cur); err != nil {
		t.Fatal(err)
	}
	writeAppliedStateForm(t, home, sysproxy.FormManual)

	var fake fakeNetRunner
	if err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		*s = store.DefaultSettings()
		return nil
	}, &fake); err != nil {
		t.Fatalf("SettingsReset: %v", err)
	}
	if n := countBypassCalls(fake.calls); n != 1 {
		t.Fatalf("reset must write bypass exactly once (via retarget), got %d; calls %v", n, fake.calls)
	}
	if len(reloads) != 1 || reloads[0] != http.MethodPut {
		t.Fatalf("reloads = %v, want exactly one PUT (mixed_port is a synth key)", reloads)
	}
	var hasNewPort bool
	for _, c := range fake.calls {
		if c[0] == "-setwebproxy" && c[2] == "127.0.0.1" && c[3] == "7897" {
			hasNewPort = true
		}
	}
	if !hasNewPort {
		t.Fatalf("retarget must apply default port 7897; calls %v", fake.calls)
	}
}

// TestSettingsSetPacModeFlipSkipsKernelReload T4（批⑩ P2-6）：applied 会话 pac_mode
// 翻转 → 表单重放照走（form 换轨），但零内核 PUT（pac_mode 不进 runtime.yaml，
// 旧实现白跑一次 PUT /configs?force=true）。
func TestSettingsSetPacModeFlipSkipsKernelReload(t *testing.T) {
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRuntimeInputs(t, home)
	writeAppliedStateForm(t, home, sysproxy.FormManual)
	stubGatewayReachable(t, true)

	var fake fakeNetRunner
	if err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		s.PacMode = true
		return nil
	}, &fake); err != nil {
		t.Fatalf("pac flip: %v", err)
	}
	if len(reloads) != 0 {
		t.Fatalf("pac_mode flip must not PUT /configs; calls = %v", reloads)
	}
	if s := appliedState(t, home); s.Form != sysproxy.FormPAC {
		t.Fatalf("form = %q, want pac (form replay must still happen)", s.Form)
	}
	var hasURL bool
	for _, c := range fake.calls {
		if c[0] == "-setautoproxyurl" {
			hasURL = true
		}
	}
	if !hasURL {
		t.Fatalf("pac replay missing; calls %v", fake.calls)
	}
}

// TestSettingsSetLogRetentionDaysNoReloadNoSysproxy T4 侧二：log_retention_days
// 变更 → 零内核 PUT、零 networksetup 调用、仅落盘（旧实现空跑 PUT）。
func TestSettingsSetLogRetentionDaysNoReloadNoSysproxy(t *testing.T) {
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRuntimeInputs(t, home)

	var fake fakeNetRunner
	if err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		s.LogRetentionDays = 30
		return nil
	}, &fake); err != nil {
		t.Fatalf("log_retention_days change: %v", err)
	}
	if len(reloads) != 0 {
		t.Fatalf("log_retention_days must not PUT /configs; calls = %v", reloads)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("log_retention_days must make zero networksetup calls; got %v", fake.calls)
	}
	s, err := store.LoadSettings(home)
	if err != nil || s.LogRetentionDays != 30 {
		t.Fatalf("log_retention_days = %v err %v, want 30 persisted", s.LogRetentionDays, err)
	}
}

// TestNeedsKernelReloadKeyMatrix 批⑩ P2-6 谓词矩阵：PUT 面=synth 消费键
// （mixed_port/allow_lan/mode/log_level/tun_enabled）；免 PUT 键=gateway_port/
// panel_enabled/update_check_enabled/log_retention_days/pac_mode/bypass_domains。
func TestNeedsKernelReloadKeyMatrix(t *testing.T) {
	base := store.DefaultSettings()
	for _, key := range []string{"mixed_port", "allow_lan", "mode", "log_level", "tun_enabled"} {
		after := base
		switch key {
		case "mixed_port":
			after.MixedPort++
		case "allow_lan":
			after.AllowLan = !after.AllowLan
		case "mode":
			after.Mode = "global"
		case "log_level":
			after.LogLevel = "debug"
		case "tun_enabled":
			after.TunEnabled = !after.TunEnabled
		}
		if !needsKernelReload(base, after) {
			t.Fatalf("%s change must need kernel reload (synth consumed key)", key)
		}
	}
	for _, key := range []string{"gateway_port", "panel_enabled", "log_retention_days", "pac_mode", "bypass_domains"} {
		after := base
		switch key {
		case "gateway_port":
			after.GatewayPort++
		case "panel_enabled":
			after.PanelEnabled = !after.PanelEnabled
		case "log_retention_days":
			after.LogRetentionDays++
		case "pac_mode":
			after.PacMode = !after.PacMode
		case "bypass_domains":
			after.BypassDomains = []string{"*.x.example"}
		}
		if needsKernelReload(base, after) {
			t.Fatalf("%s change must NOT need kernel reload (never enters runtime.yaml)", key)
		}
	}
	// update_check_enabled 同为免 PUT 键（指针形态单独构造）
	on := true
	after := base
	after.UpdateCheckEnabled = &on
	if needsKernelReload(base, after) {
		t.Fatal("update_check_enabled change must NOT need kernel reload")
	}
}
