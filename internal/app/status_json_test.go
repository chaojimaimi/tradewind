package app

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
	"github.com/chaojimaimi/tradewind/internal/sysproxy"
)

func TestStatusJSONDegradedPanel(t *testing.T) {
	// 壳降级态（M2-plan §5）：网关不可达 → panel_url=""（空串而非错误），控制面字段仍完整
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads) // 内核可达（core.running=true）
	defer cleanup()
	settings := store.DefaultSettings()
	settings.GatewayPort = freePort(t) // 无网关监听
	if err := store.SaveSettings(home, settings); err != nil {
		t.Fatal(err)
	}
	seedIndex(t, home, nil)
	// pid 报告自 state.json（运行态真相源）；预置 running 态供断言
	st := store.DefaultState()
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: 4242, Generation: 1}
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}

	r, err := Status(home)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	out, err := StatusReport(home, r)
	if err != nil {
		t.Fatalf("StatusReport: %v", err)
	}
	line, err := MarshalStatusJSON(out)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("not valid JSON: %v", err)
	}
	if m["mode"] != store.DefaultMode {
		t.Fatalf("top-level mode = %v, want %q", m["mode"], store.DefaultMode)
	}
	core := m["core"].(map[string]any)
	if core["running"] != true || core["pid"].(float64) <= 0 {
		t.Fatalf("core = %v, want running with pid", core)
	}
	sp := m["sys_proxy"].(map[string]any)
	if sp["applied"] != false {
		t.Fatalf("sys_proxy = %v, want applied=false", sp)
	}
	if out.PanelURL != "" {
		t.Fatalf("panel_url = %q, want empty on unreachable gateway", out.PanelURL)
	}
}

func TestStatusJSONPanelURLWithGateway(t *testing.T) {
	// panel_url 是壳数据面端口/token 的唯一来源（M2-plan §2.5）：含端口 + token 入口
	port := freePort(t)
	home := paths.Home(stubSocketDir(t)) // sock 不存在 → core.running=false（也要正确上报）
	seedUIDir(t, home)
	gw, url, err := startGateway(home, store.Settings{PanelEnabled: true, GatewayPort: port})
	if err != nil {
		t.Fatalf("startGateway: %v", err)
	}
	defer gw.close()
	_ = url

	r, err := Status(home)
	if err != nil {
		t.Fatal(err)
	}
	out, err := StatusReport(home, r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.PanelURL, "http://127.0.0.1:") || !strings.Contains(out.PanelURL, "/ui/") {
		t.Fatalf("panel_url = %q, want entry URL with port and token", out.PanelURL)
	}
	if len(strings.Split(out.PanelURL, "/ui/")) != 2 || len(strings.TrimSuffix(strings.Split(out.PanelURL, "/ui/")[1], "/")) != 64 {
		t.Fatalf("panel_url token segment malformed: %q", out.PanelURL)
	}
	if out.Core.Running {
		t.Fatalf("core.running = true, want false (no sock)")
	}
}

func TestPanelURLOnlyPositive(t *testing.T) {
	// panel --url：网关可达 → 返回入口 URL（不开浏览器；浏览器打开路径由 Panel 覆盖）
	port := freePort(t)
	home := paths.Home(stubSocketDir(t))
	seedUIDir(t, home)
	gw, _, err := startGateway(home, store.Settings{PanelEnabled: true, GatewayPort: port})
	if err != nil {
		t.Fatal(err)
	}
	defer gw.close()
	url, err := PanelEntryURL(home)
	if err != nil {
		t.Fatalf("PanelEntryURL: %v", err)
	}
	if url == "" {
		t.Fatal("reachable gateway must yield URL")
	}
}

// TestStatusJSONGuardKeys 批④ §2.1：status --json 透出 Form/HijackEvents/LastRestore
// 三新键；applied=false 时 Form/事件 omitempty 缺键（旧壳解码兼容）。
func TestStatusJSONGuardKeys(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	st := store.DefaultState()
	st.SysProxy = store.SysProxyState{
		Applied:      true,
		Form:         sysproxy.FormPAC,
		HijackEvents: 2,
		LastRestore:  1737500000,
	}
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	r, err := Status(home)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	out, err := StatusReport(home, r)
	if err != nil {
		t.Fatalf("StatusReport: %v", err)
	}
	line, err := MarshalStatusJSON(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"form":"pac"`, `"hijack_events":2`, `"last_restore":1737500000`} {
		if !strings.Contains(line, want) {
			t.Fatalf("status --json missing %s: %s", want, line)
		}
	}
	// legacy 态（零值）三键缺省
	home2 := paths.Home(stubSocketDir(t))
	if err := store.SaveState(home2, store.DefaultState()); err != nil {
		t.Fatal(err)
	}
	r2, _ := Status(home2)
	out2, err := StatusReport(home2, r2)
	if err != nil {
		t.Fatal(err)
	}
	line2, _ := MarshalStatusJSON(out2)
	if strings.Contains(line2, `"form"`) || strings.Contains(line2, `"hijack_events"`) || strings.Contains(line2, `"last_restore"`) {
		t.Fatalf("legacy state must omit guard keys: %s", line2)
	}
}

// TestStatusJSONMixedPort 批⑪ S7(Go)（T4）：status --json 顶层透出 mixed_port
// （壳系统代理副注数据源）；默认 7897，定制值透传。旧壳对未知键 optional 兼容。
func TestStatusJSONMixedPort(t *testing.T) {
	build := func(t *testing.T, mixedPort int) StatusJSON {
		t.Helper()
		home := paths.Home(stubSocketDir(t))
		settings := store.DefaultSettings()
		settings.MixedPort = mixedPort
		if err := store.SaveSettings(home, settings); err != nil {
			t.Fatal(err)
		}
		r, err := Status(home)
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		out, err := StatusReport(home, r)
		if err != nil {
			t.Fatalf("StatusReport: %v", err)
		}
		return out
	}
	if got := build(t, store.DefaultMixedPort); got.MixedPort != store.DefaultMixedPort {
		t.Fatalf("mixed_port default = %d, want %d", got.MixedPort, store.DefaultMixedPort)
	}
	if got := build(t, 17897); got.MixedPort != 17897 {
		t.Fatalf("mixed_port custom = %d, want 17897", got.MixedPort)
	}
	line, err := MarshalStatusJSON(build(t, 17897))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(line, `"mixed_port":17897`) {
		t.Fatalf("status --json missing mixed_port key: %s", line)
	}
}

// TestStatusReportUsesSnapshotWhenInputsPresent 批⑪ P9（T5）：Status 注入的单次
// 盘面快照（state/settings/index）必须被 StatusReport 全程复用——删掉盘上文件后
// 仍成功且值来自快照；Report{} 无快照时降级读盘（缺文件=零值默认，行为同旧）。
func TestStatusReportUsesSnapshotWhenInputsPresent(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	settings := store.DefaultSettings()
	settings.Mode = "global"
	settings.MixedPort = 17897
	settings.TunEnabled = true
	if err := store.SaveSettings(home, settings); err != nil {
		t.Fatal(err)
	}
	seedIndex(t, home, nil)
	st := store.DefaultState()
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: 4242, Generation: 1}
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}

	r, err := Status(home)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	// 对照：无快照 Report{} 走读盘，值与盘面一致
	out, err := StatusReport(home, Report{})
	if err != nil {
		t.Fatalf("StatusReport(no inputs): %v", err)
	}
	if out.Mode != "global" || out.MixedPort != 17897 || out.Profile.UID != "old01" {
		t.Fatalf("disk path = mode %q mixed_port %d profile %+v, want snapshot-visible values", out.Mode, out.MixedPort, out.Profile)
	}
	if !out.Tun.Enabled {
		t.Fatalf("disk path tun = %+v, want enabled", out.Tun)
	}

	// 删除盘上文件：快照臂必须照常成功且值来自快照（读盘会得到零值默认）
	if err := os.Remove(home.SettingsFile()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(home.IndexFile()); err != nil {
		t.Fatal(err)
	}
	snap, err := StatusReport(home, r)
	if err != nil {
		t.Fatalf("StatusReport(snapshot) after files removed: %v", err)
	}
	if snap.Mode != "global" || snap.MixedPort != 17897 || snap.Profile.UID != "old01" || snap.Profile.Name != "old" {
		t.Fatalf("snapshot = mode %q mixed_port %d profile %+v, want values from injected inputs",
			snap.Mode, snap.MixedPort, snap.Profile)
	}
	if !snap.Tun.Enabled || snap.Tun.Running {
		t.Fatalf("snapshot tun = %+v, want enabled from settings and not running (core deleted)", snap.Tun)
	}
	// 降级臂：无快照 + 文件已删 → 读盘得到零值默认（证明确实在读盘）
	disk, err := StatusReport(home, Report{})
	if err != nil {
		t.Fatalf("StatusReport(no inputs, files removed): %v", err)
	}
	if disk.Mode != store.DefaultMode || disk.MixedPort != store.DefaultMixedPort || disk.Profile.UID != "" {
		t.Fatalf("degraded path = mode %q mixed_port %d profile %+v, want disk defaults (zero values)",
			disk.Mode, disk.MixedPort, disk.Profile)
	}
}

// TestStatusJSONUpdatesProjection 批⑧ 测试 9：updates 节 omitempty 兼容基线
// （无 updates 时输出与旧一致——节整体缺省）；有 updates 时经 view 投影剥离
// notified_tag 簿记（不外泄调度通道内部状态）。
func TestStatusJSONUpdatesProjection(t *testing.T) {
	build := func(t *testing.T, st store.State) string {
		t.Helper()
		home := paths.Home(stubSocketDir(t))
		if err := store.SaveState(home, st); err != nil {
			t.Fatal(err)
		}
		r, err := Status(home)
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		out, err := StatusReport(home, r)
		if err != nil {
			t.Fatalf("StatusReport: %v", err)
		}
		line, err := MarshalStatusJSON(out)
		if err != nil {
			t.Fatal(err)
		}
		return line
	}

	// 基线：从未检查过（Updates=nil）→ updates 节整体缺省（旧输出形态零回归）
	base := build(t, store.DefaultState())
	if strings.Contains(base, `"updates"`) {
		t.Fatalf("nil updates must be omitted (old-CLI output baseline): %s", base)
	}

	// 有 updates → 节出现；notified_tag 剥离；available 保留
	st := store.DefaultState()
	st.Updates = &store.UpdatesState{
		CheckedAt: 1737500000,
		CLI:       store.ComponentUpdate{Current: "v0.5.0-m3f4", Latest: "v0.5.0-m3f5", Available: true, NotifiedTag: "v0.5.0-m3f5"},
		Core:      store.ComponentUpdate{Current: "v1.19.34"},
		Panel:     store.ComponentUpdate{Current: "1.277.1", Error: "面板版本不可识别"},
	}
	line := build(t, st)
	if !strings.Contains(line, `"updates":`) || !strings.Contains(line, `"checked_at":1737500000`) {
		t.Fatalf("updates section missing: %s", line)
	}
	if !strings.Contains(line, `"available":true`) || !strings.Contains(line, `"latest":"v0.5.0-m3f5"`) {
		t.Fatalf("cli view fields missing: %s", line)
	}
	if strings.Contains(line, "notified_tag") {
		t.Fatalf("view must strip notified_tag bookkeeping: %s", line)
	}
	if !strings.Contains(line, `"error":"面板版本不可识别"`) {
		t.Fatalf("component error must survive projection: %s", line)
	}
}
