package app

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/core"
	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
	"github.com/chaojimaimi/tradewind/internal/sysproxy"
)

// TestSettingsSetWhitelist 全部白名单键可写（未运行场景：仅落盘 + 重合成）。
func TestSettingsSetWhitelist(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	cases := []struct {
		key, value string
		check      func(store.Settings)
	}{
		{"mixed_port", "17897", func(s store.Settings) {
			if s.MixedPort != 17897 {
				t.Fatalf("mixed_port = %d, want 17897", s.MixedPort)
			}
		}},
		{"gateway_port", "19097", func(s store.Settings) {
			if s.GatewayPort != 19097 {
				t.Fatalf("gateway_port = %d, want 19097", s.GatewayPort)
			}
		}},
		{"panel_enabled", "off", func(s store.Settings) {
			if s.PanelEnabled {
				t.Fatal("panel_enabled = true, want false")
			}
		}},
		{"allow_lan", "on", func(s store.Settings) {
			if !s.AllowLan {
				t.Fatal("allow_lan = false, want true")
			}
		}},
		{"log_retention_days", "30", func(s store.Settings) {
			if s.LogRetentionDays != 30 {
				t.Fatalf("log_retention_days = %d, want 30", s.LogRetentionDays)
			}
		}},
	}
	for _, tc := range cases {
		if err := SettingsSet(context.Background(), home, tc.key, tc.value); err != nil {
			t.Fatalf("set %s=%s: %v", tc.key, tc.value, err)
		}
		s, err := store.LoadSettings(home)
		if err != nil {
			t.Fatal(err)
		}
		tc.check(s)
	}
	// runtime.yaml 与最后一次落盘一致（写编排含 Synthesize）
	data, err := os.ReadFile(home.RuntimeFile())
	if err != nil || !strings.Contains(string(data), "mixed-port: 17897") {
		t.Fatalf("runtime.yaml not resynthesized: %v", err)
	}
}

// TestSettingsSetInvalidKey 非法 key 显式报错且零写入（含 settings 字段）。
func TestSettingsSetInvalidKey(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	if err := SettingsSet(context.Background(), home, "dns", "on"); err == nil {
		t.Fatal("unknown key: want error")
	} else if !strings.Contains(err.Error(), "unknown key") {
		t.Fatalf("err = %v, want unknown key hint", err)
	}
	if _, err := os.Stat(home.SettingsFile()); !os.IsNotExist(err) {
		t.Fatal("settings.yaml must not be written on invalid key")
	}
}

// TestSettingsSetInvalidValue 非法值显式报错（非整数 / 非开关 / 越界端口走 Validate）。
func TestSettingsSetInvalidValue(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	for _, tc := range []struct{ key, value string }{
		{"mixed_port", "abc"},
		{"panel_enabled", "maybe"},
		{"mixed_port", "70000"}, // 越界：Atoi 通过，SaveSettings 内 Validate 拒绝
	} {
		if err := SettingsSet(context.Background(), home, tc.key, tc.value); err == nil {
			t.Fatalf("set %s=%s: want error", tc.key, tc.value)
		}
	}
	s, err := store.LoadSettings(home)
	if err != nil || s.MixedPort != store.DefaultMixedPort {
		t.Fatalf("invalid values must not touch settings; got %+v err %v", s, err)
	}
}

// TestSettingsSetMutexRejected 跨字段互斥落位 Validate（M3-plan §11.2-5）：mixed_port == gateway_port 拒绝。
func TestSettingsSetMutexRejected(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	err := SettingsSet(context.Background(), home, "mixed_port", "39097")
	if err == nil || !strings.Contains(err.Error(), "must differ") {
		t.Fatalf("err = %v, want mutual-exclusion error", err)
	}
	s, _ := store.LoadSettings(home)
	if s.MixedPort != store.DefaultMixedPort {
		t.Fatalf("mixed_port = %d, want untouched default", s.MixedPort)
	}
}

// TestSettingsSetOrchestrationRunning 运行中写编排生效：落盘 + 重合成 + PUT 热重载。
func TestSettingsSetOrchestrationRunning(t *testing.T) {
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRuntimeInputs(t, home)

	if err := SettingsSet(context.Background(), home, "allow_lan", "on"); err != nil {
		t.Fatalf("SettingsSet: %v", err)
	}
	if len(reloads) != 1 || reloads[0] != http.MethodPut {
		t.Fatalf("config calls = %v, want exactly one PUT", reloads)
	}
	data, err := os.ReadFile(home.RuntimeFile())
	if err != nil || !strings.Contains(string(data), "allow-lan: true") {
		t.Fatalf("runtime.yaml missing allow-lan: true: %v", err)
	}
}

// TestSettingsSetMixedPortRetargetWhenApplied 评审 P1-3：applied 态 mixed_port 变更必须
// retarget 新端口（SysProxyOn applied 态 no-op 不可复用），且既有备份态原样保留。
func TestSettingsSetMixedPortRetargetWhenApplied(t *testing.T) {
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRuntimeInputs(t, home)
	backup := writeAppliedState(t, home)

	var fake fakeNetRunner
	err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		return settingsSetKey(s, "mixed_port", "17890")
	}, &fake)
	if err != nil {
		t.Fatalf("applySettingsMutationWith: %v", err)
	}
	var hasNewPort bool
	for _, call := range fake.calls {
		if call[0] == "-setwebproxy" && call[2] == "127.0.0.1" && call[3] == "17890" {
			hasNewPort = true
		}
	}
	if !hasNewPort {
		t.Fatalf("retarget must apply new port 17890; calls: %v", fake.calls)
	}
	// 顺序契约：先 reload 后 retarget（此处 reload 已发生）
	if len(reloads) != 1 {
		t.Fatalf("reloads = %v, want exactly one", reloads)
	}
	// 备份态不变（还原语义仍指向用户原始网络配置）
	now := appliedState(t, home)
	if len(now.Services) != 1 || now.Services[0].Web != backup[0].Web {
		t.Fatalf("backup changed after retarget: %+v", now.Services)
	}
}

// TestSettingsSetRetargetApplyFailureExplicitError 审查 P3：retarget 的 networksetup
// 写命令失败（模拟权限失败）→ 显式报错含中文提示、不静默不回滚；settings 已落盘。
func TestSettingsSetRetargetApplyFailureExplicitError(t *testing.T) {
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRuntimeInputs(t, home)
	writeAppliedState(t, home)

	fake := fakeNetRunner{applyFailure: "simulated permission failure"}
	err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		return settingsSetKey(s, "mixed_port", "17890")
	}, &fake)
	if err == nil {
		t.Fatal("retarget apply failure: want explicit error")
	}
	if !strings.Contains(err.Error(), "系统代理迁移失败") {
		t.Fatalf("error missing guidance text: %v", err)
	}
	s, _ := store.LoadSettings(home)
	if s.MixedPort != 17890 {
		t.Fatalf("mixed_port = %d, want 17890 persisted (crash-safe)", s.MixedPort)
	}
}

// TestSettingsSetReloadFailureNoRetarget reload 失败且降级重启也无着落 → 显式报错、不 retarget。
func TestSettingsSetReloadFailureNoRetarget(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"version":"stub"}`))
	})
	mux.HandleFunc("/configs", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	home, cleanup := newStubCore(t, mux)
	defer cleanup()
	seedRuntimeInputs(t, home)
	writeAppliedState(t, home) // state 无 PID → 降级重启无内核可管

	var fake fakeNetRunner
	err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		return settingsSetKey(s, "mixed_port", "17890")
	}, &fake)
	if err == nil {
		t.Fatal("reload failure with no manageable core: want error")
	}
	if len(fake.calls) != 0 {
		t.Fatalf("failed reload must not retarget; calls: %v", fake.calls)
	}
	// 崩溃安全语义：settings 已落盘（文件先行，运行态由重试收敛）
	s, _ := store.LoadSettings(home)
	if s.MixedPort != 17890 {
		t.Fatalf("mixed_port = %d, want 17890 persisted", s.MixedPort)
	}
}

// TestSettingsSetNotRunningNoRetarget 内核未运行：仅落盘，reload 与 retarget 均不触发
// （系统代理不指向死端口，评审 P2 分支表）。
func TestSettingsSetNotRunningNoRetarget(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	writeAppliedState(t, home)

	var fake fakeNetRunner
	err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		return settingsSetKey(s, "mixed_port", "17890")
	}, &fake)
	if err != nil {
		t.Fatalf("not-running path: %v", err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("not-running must make zero networksetup calls; got %v", fake.calls)
	}
	s, _ := store.LoadSettings(home)
	if s.MixedPort != 17890 {
		t.Fatalf("mixed_port = %d, want 17890", s.MixedPort)
	}
}

// TestSettingsResetPreservesTunEnabled 批⑪ G1（T1）：reset 不得覆盖 TUN 形态标记。
// tun_enabled 只能由 `tun on|off` 编排改写（settings set 直写已封死）；reset 把它
// 清零会制造「settings 说关、root TUN 核在跑」的漂移——特权服务 adoptOrphans 有
// 快照即重拉 root 核，LaunchAgent 又按 TunEnabled=false 起用户态核 → 双核争端口。
// 关闭 TUN 的唯一入口是 `tradewind tun off` 编排。
func TestSettingsResetPreservesTunEnabled(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	s := store.DefaultSettings()
	s.TunEnabled = true
	s.MixedPort = 12345
	if err := store.SaveSettings(home, s); err != nil {
		t.Fatal(err)
	}

	if err := SettingsReset(context.Background(), home); err != nil {
		t.Fatalf("SettingsReset: %v", err)
	}
	got, err := store.LoadSettings(home)
	if err != nil {
		t.Fatal(err)
	}
	if !got.TunEnabled {
		t.Fatal("settings reset must preserve TunEnabled (owned by tun on/off orchestration)")
	}
	if got.MixedPort != store.DefaultMixedPort {
		t.Fatalf("mixed_port = %d, want default %d", got.MixedPort, store.DefaultMixedPort)
	}
}

// TestSettingsResetRestoresDefaults 恢复默认值走同一写编排（含定制 mixed_port 的落盘联动）。
func TestSettingsResetRestoresDefaults(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	s := store.DefaultSettings()
	s.Mode = "global"
	s.MixedPort = 12345
	s.AllowLan = true
	s.LogRetentionDays = 3
	if err := store.SaveSettings(home, s); err != nil {
		t.Fatal(err)
	}

	var fake fakeNetRunner
	if err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		*s = store.DefaultSettings()
		return nil
	}, &fake); err != nil {
		t.Fatalf("SettingsReset: %v", err)
	}
	got, err := store.LoadSettings(home)
	if err != nil || !reflect.DeepEqual(got, store.DefaultSettings()) {
		t.Fatalf("after reset = %+v err %v, want defaults", got, err)
	}
	data, err := os.ReadFile(home.RuntimeFile())
	if err != nil || !strings.Contains(string(data), "mode: rule") || strings.Contains(string(data), "allow-lan: true") {
		t.Fatalf("runtime.yaml not resynthesized to defaults:\n%s", data)
	}
}

// TestSettingsGetJSONDecodable settings get --json 可解码且与默认值一致（壳通用页数据源契约）。
func TestSettingsGetJSONDecodable(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	if err := store.SaveSettings(home, store.DefaultSettings()); err != nil {
		t.Fatal(err)
	}
	s, err := store.LoadSettings(home)
	if err != nil {
		t.Fatal(err)
	}
	line, err := MarshalSettingsJSON(s)
	if err != nil {
		t.Fatal(err)
	}
	var got store.Settings
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("settings --json not decodable: %v (%s)", err, line)
	}
	if !reflect.DeepEqual(got, store.DefaultSettings()) {
		t.Fatalf("decoded = %+v, want defaults", got)
	}
	// 键名与 yaml 一致（snake_case），壳按这些键建 Codable 模型
	for _, key := range []string{"mixed_port", "gateway_port", "panel_enabled", "allow_lan", "mode", "log_retention_days"} {
		if !strings.Contains(line, `"`+key+`"`) {
			t.Fatalf("settings --json missing key %q: %s", key, line)
		}
	}
}

// TestSettingsSetPacModeAndBypass 批④ §3.1：pac_mode 开关与 bypass_domains 逗号
// 分隔写入门（空=恢复缺省），白名单校验拒绝注入形态且不落盘。
func TestSettingsSetPacModeAndBypass(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)

	if err := SettingsSet(context.Background(), home, "pac_mode", "on"); err != nil {
		t.Fatalf("set pac_mode: %v", err)
	}
	s, err := store.LoadSettings(home)
	if err != nil || !s.PacMode {
		t.Fatalf("pac_mode = %v err %v, want true", s.PacMode, err)
	}

	if err := SettingsSet(context.Background(), home, "bypass_domains", "*.local, 169.254/16 ,<local>"); err != nil {
		t.Fatalf("set bypass_domains: %v", err)
	}
	s, _ = store.LoadSettings(home)
	want := []string{"*.local", "169.254/16", "<local>"}
	if !reflect.DeepEqual(s.BypassDomains, want) {
		t.Fatalf("bypass = %#v, want %#v", s.BypassDomains, want)
	}

	// 空=恢复缺省（nil → 生效值取 sysproxy 缺省集）
	if err := SettingsSet(context.Background(), home, "bypass_domains", ""); err != nil {
		t.Fatalf("set bypass_domains empty: %v", err)
	}
	s, _ = store.LoadSettings(home)
	if s.BypassDomains != nil {
		t.Fatalf("empty bypass must reset to nil, got %#v", s.BypassDomains)
	}

	// 非法形态拒绝且不落盘（Validate 下沉）
	if err := SettingsSet(context.Background(), home, "bypass_domains", "evil;x"); err == nil {
		t.Fatal("injected bypass: want error")
	}
	s, _ = store.LoadSettings(home)
	if s.BypassDomains != nil {
		t.Fatalf("rejected bypass must not persist: %#v", s.BypassDomains)
	}
	if err := SettingsSet(context.Background(), home, "pac_mode", "maybe"); err == nil {
		t.Fatal("invalid pac_mode: want error")
	}
}

// TestPostHandshakePACGatewayDowngradedSkips 批④ §3.3 评审二轮 P2-3：start 路径
// pac_mode on + 网关降级 → 跳过系统代理写入 + 显著警告，不 fail start（F4 降级哲学）。
func TestPostHandshakePACGatewayDowngradedSkips(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	stubGatewayReachable(t, false)

	mgr := core.NewManager(core.Config{SockPath: home.SockFile()}) // 未 spawn：仅装配态
	settings := store.DefaultSettings()
	settings.PacMode = true
	opts := StartOptions{ApplySysProxy: true}
	generation, err := postHandshake(context.Background(), home, mgr, 0, opts, settings, "")
	if err != nil {
		t.Fatalf("postHandshake with downgraded gateway = %v, want nil (skip, not fail start)", err)
	}
	if generation != 1 {
		t.Fatalf("generation = %d, want 1", generation)
	}
	st, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if st.SysProxy.Applied {
		t.Fatal("sysproxy must stay unapplied on PAC guard skip")
	}
	if st.Core.Desired != store.DesiredRunning {
		t.Fatalf("desired = %q, want running (start continues)", st.Core.Desired)
	}
}

// captureStdout 劫持 os.Stdout 捕获编排期输出（警告文案断言用）。
func captureStdout(t *testing.T, run func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	done := make(chan string, 1)
	go func() {
		buf := make([]byte, 4096)
		var sb strings.Builder
		for {
			n, err := r.Read(buf)
			sb.Write(buf[:n])
			if err != nil {
				break
			}
		}
		done <- sb.String()
	}()
	run()
	w.Close()
	os.Stdout = old
	return <-done
}

// TestSettingsSetPacFlipReplaysFormSwitch 批④ §3.3：applied 态 pac_mode 翻转 →
// retarget 同款重放：先按备份 Restore 全部（含旧 manual 形态还原段），再按新形态
// Apply（PAC：url+state on+bypass），state Form 换轨。
func TestSettingsSetPacFlipReplaysFormSwitch(t *testing.T) {
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRuntimeInputs(t, home)
	writeAppliedStateForm(t, home, sysproxy.FormManual) // applied、会话 manual

	var fake fakeNetRunner
	err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		s.PacMode = true
		return nil
	}, &fake)
	if err != nil {
		t.Fatalf("pac flip replay: %v", err)
	}
	// 调用序：Restore 段（webproxystate off + bypass）在前，PAC 写入段在后
	joined := make([]string, 0, len(fake.calls))
	for _, c := range fake.calls {
		joined = append(joined, strings.Join(c, " "))
	}
	restoreIdx, pacURLIdx := -1, -1
	for i, c := range joined {
		// 备份 Web{Enabled:true, Server:10.0.0.1:8888} → Restore 段重写 web 代理命令
		if strings.HasPrefix(c, "-setwebproxy Wi-Fi 10.0.0.1 8888") {
			restoreIdx = i
		}
		if strings.HasPrefix(c, "-setautoproxyurl") {
			pacURLIdx = i
		}
	}
	if restoreIdx == -1 || pacURLIdx == -1 || restoreIdx > pacURLIdx {
		t.Fatalf("replay order = restore@%d pac@%d; calls %v", restoreIdx, pacURLIdx, joined)
	}
	hasStateOn := false
	for _, c := range joined {
		if strings.HasPrefix(c, "-setautoproxystate Wi-Fi on") {
			hasStateOn = true
		}
	}
	if !hasStateOn {
		t.Fatalf("PAC apply missing state on: %v", joined)
	}
	st := appliedState(t, home)
	if st.Form != sysproxy.FormPAC {
		t.Fatalf("state form = %q, want pac (switch persisted)", st.Form)
	}
	// 备份态不变（还原语义仍指向用户原始网络配置）
	if len(st.Services) != 1 || st.Services[0].Web.Server != "10.0.0.1" {
		t.Fatalf("backup changed after form switch: %+v", st.Services)
	}
}

// TestSettingsSetPacFlipToManualReplaysRestore 形态回切：pac → manual 重放为
// Restore 全部（按 pac 形态补 autoproxy 还原段）+ 手工三项写入 + state Form 归位。
func TestSettingsSetPacFlipToManualReplaysRestore(t *testing.T) {
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRuntimeInputs(t, home)
	// 会话 pac + settings.pac_mode=true（翻转判定以写前 settings 为基线）
	cur := store.DefaultSettings()
	cur.PacMode = true
	if err := store.SaveSettings(home, cur); err != nil {
		t.Fatal(err)
	}
	backups := writeAppliedStateForm(t, home, sysproxy.FormPAC)
	backups[0].AutoProxy = store.AutoProxyState{URL: "http://old.example/pac", Enabled: false}
	st, _ := store.LoadState(home)
	st.SysProxy.Services = backups
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}

	var fake fakeNetRunner
	if err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		s.PacMode = false
		return nil
	}, &fake); err != nil {
		t.Fatalf("pac->manual replay: %v", err)
	}
	joined := make([]string, 0, len(fake.calls))
	for _, c := range fake.calls {
		joined = append(joined, strings.Join(c, " "))
	}
	restoreURLIdx, manualApplyIdx := -1, -1
	for i, c := range joined {
		if strings.HasPrefix(c, "-setautoproxyurl Wi-Fi http://old.example/pac") {
			restoreURLIdx = i // 旧形态（pac）的 autoproxy 还原段
		}
		if strings.HasPrefix(c, "-setwebproxy Wi-Fi 127.0.0.1") {
			manualApplyIdx = i // 新形态（manual）写入
		}
	}
	if restoreURLIdx == -1 || manualApplyIdx == -1 || restoreURLIdx > manualApplyIdx {
		t.Fatalf("replay order = restore@%d manual@%d; calls %v", restoreURLIdx, manualApplyIdx, joined)
	}
	if s := appliedState(t, home); s.Form != sysproxy.FormManual {
		t.Fatalf("state form = %q, want manual", s.Form)
	}
}

// TestSettingsSetPacFlipGatewayUnreachableSkips 守卫分支（写侧）：applied + 网关
// 不可达 → 跳过重放（零 networksetup 调用）+ 显著警告；设置已落盘。
func TestSettingsSetPacFlipGatewayUnreachableSkips(t *testing.T) {
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRuntimeInputs(t, home)
	writeAppliedStateForm(t, home, sysproxy.FormManual)
	stubGatewayReachable(t, false)

	var out string
	var fake fakeNetRunner
	var err error
	out = captureStdout(t, func() {
		err = applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
			s.PacMode = true
			return nil
		}, &fake)
	})
	if err != nil {
		t.Fatalf("guard skip must not error: %v", err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("guard failure must replay nothing; calls %v", fake.calls)
	}
	if !strings.Contains(out, "PAC 未生效（面板网关不可达）") {
		t.Fatalf("warning missing: %q", out)
	}
	if s := appliedState(t, home); s.Form != sysproxy.FormManual {
		t.Fatalf("form must stay manual on skip: %q", s.Form)
	}
	// 设置已落盘（预配置语义）
	settings, _ := store.LoadSettings(home)
	if !settings.PacMode {
		t.Fatal("pac_mode must persist (crash-safe) despite skipped replay")
	}
}

// TestSettingsSetPacFlipNotAppliedPreconfig 未 applied（内核未运行）：预配置不探测
// 网关、零 networksetup 调用（下次 start 生效）。
func TestSettingsSetPacFlipNotAppliedPreconfig(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	stubGatewayReachable(t, false) // 若被探测会走 skip 分支——预配置路径根本不应探测

	var fake fakeNetRunner
	err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		s.PacMode = true
		return nil
	}, &fake)
	if err != nil {
		t.Fatalf("preconfig: %v", err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("preconfig must make zero networksetup calls; got %v", fake.calls)
	}
	settings, _ := store.LoadSettings(home)
	if !settings.PacMode {
		t.Fatal("pac_mode must persist")
	}
}

// TestSettingsSetGatewayPortWarnsNoReplay 批④ §3.2 评审二轮 P1-3：applied PAC 会话
// 下 gateway_port 变更 → 不重放（零 networksetup 调用）+ 仅警告文案。
func TestSettingsSetGatewayPortWarnsNoReplay(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	writeAppliedStateForm(t, home, sysproxy.FormPAC)

	var out string
	var fake fakeNetRunner
	var err error
	out = captureStdout(t, func() {
		err = applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
			s.GatewayPort = 19097
			return nil
		}, &fake)
	})
	if err != nil {
		t.Fatalf("gateway_port change: %v", err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("gateway_port change must not replay; calls %v", fake.calls)
	}
	if !strings.Contains(out, "面板端口已改，重启后 PAC 自动指向新端口") {
		t.Fatalf("warning missing: %q", out)
	}
}

// TestSettingsSetGatewayPortNoWarnWhenNotPAC 非 PAC 会话（manual/未 applied）下
// gateway_port 变更不附加 PAC 警告（噪音消除）。
func TestSettingsSetGatewayPortNoWarnWhenNotPAC(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	writeAppliedStateForm(t, home, sysproxy.FormManual)

	var out string
	var fake fakeNetRunner
	var err error
	out = captureStdout(t, func() {
		err = applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
			s.GatewayPort = 19097
			return nil
		}, &fake)
	})
	if err != nil {
		t.Fatalf("gateway_port change: %v", err)
	}
	if strings.Contains(out, "PAC") {
		t.Fatalf("manual session must not emit PAC warning: %q", out)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("no replay expected; calls %v", fake.calls)
	}
}

// TestSettingsSetUpdateCheckEnabledForms 批⑧ 测试 9：update_check_enabled set/get
// 往返（on/off/true/false/1/0 全形态经 parseSettingBool），指针落值。
func TestSettingsSetUpdateCheckEnabledForms(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"off", false}, {"false", false}, {"0", false},
		{"on", true}, {"true", true}, {"1", true},
	} {
		if err := SettingsSet(context.Background(), home, "update_check_enabled", tc.value); err != nil {
			t.Fatalf("set update_check_enabled=%s: %v", tc.value, err)
		}
		s, err := store.LoadSettings(home)
		if err != nil {
			t.Fatal(err)
		}
		if s.UpdateCheckEnabled == nil || s.UpdateCheckEnabledOn() != tc.want {
			t.Fatalf("after set %q: UpdateCheckEnabled = %v, want *%t", tc.value, s.UpdateCheckEnabled, tc.want)
		}
	}
	// 非法值显式报错
	if err := SettingsSet(context.Background(), home, "update_check_enabled", "maybe"); err == nil {
		t.Fatal("invalid bool: want error")
	}
}

// TestSettingsSetUpdateCheckEnabledNoHotReload 批⑧ 测试 9（skipKernelReload 白名单
// 断言）：内核运行中 set 本键 → 绝不触发 PUT /configs 热重载（reloadIfRunning 无
// diff 闸门，误入 reload 路径会白断连接，最坏降级重启中断会话）。
func TestSettingsSetUpdateCheckEnabledNoHotReload(t *testing.T) {
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRuntimeInputs(t, home)

	if err := SettingsSet(context.Background(), home, "update_check_enabled", "off"); err != nil {
		t.Fatalf("SettingsSet: %v", err)
	}
	if len(reloads) != 0 {
		t.Fatalf("update_check_enabled must skip kernel reload; config calls = %v", reloads)
	}
	s, _ := store.LoadSettings(home)
	if s.UpdateCheckEnabledOn() {
		t.Fatal("update_check_enabled=false must persist")
	}
}

// TestSettingsSetUpdateCheckEnabledNoteNotMisleading 批⑧ v1.2 注记①：本键不走
// 「restart to apply」误导提示——键专属提示说明即时生效（调度器每 tick 重读）。
func TestSettingsSetUpdateCheckEnabledNoteNotMisleading(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)

	var out string
	var err error
	out = captureStdout(t, func() {
		err = SettingsSet(context.Background(), home, "update_check_enabled", "off")
	})
	if err != nil {
		t.Fatalf("SettingsSet: %v", err)
	}
	// 只查英文误导短语（"无需重启"是合法中文提示，不能一刀切查"重启"字样）
	if strings.Contains(out, "restart") {
		t.Fatalf("update_check_enabled must not print the restart-to-apply note: %q", out)
	}
	if !strings.Contains(out, "即时生效") {
		t.Fatalf("want the key-specific immediate-effect note: %q", out)
	}
}

// TestSettingsSetSkipKernelReloadNoteUnchanged 对照：既有 skipKernelReload 键
// （panel_enabled）的双行 restart 提示原样保留（零回归锚）。
func TestSettingsSetSkipKernelReloadNoteUnchanged(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)

	var out string
	var err error
	out = captureStdout(t, func() {
		err = SettingsSet(context.Background(), home, "panel_enabled", "off")
	})
	if err != nil {
		t.Fatalf("SettingsSet: %v", err)
	}
	if !strings.Contains(out, "settings saved (restart Tradewind to apply this change)") ||
		!strings.Contains(out, "note: restart Tradewind to apply this change") {
		t.Fatalf("existing skip-keys must keep both restart notes: %q", out)
	}
}
