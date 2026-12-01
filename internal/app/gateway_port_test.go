package app

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/panel"
	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
	"github.com/chaojimaimi/tradewind/internal/sysproxy"
)

// 批⑨ P1-2 夹具常量：state 记录的是「本会话实际监听」的运行端口，settings 是
// 「重启后才生效」的待生效端口——改端口未重启期间两者必须可分辨且互不相等。
const (
	gwPortState    = 39097
	gwPortSettings = 39099
)

// seedGatewayPortSplit 造「state 记录 39097 / settings 待生效 39099」的分裂态
// （改 gateway_port 后未重启的实况），会话 Form 由调用方指定。
func seedGatewayPortSplit(t *testing.T, form string) paths.Home {
	t.Helper()
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	writeAppliedStateForm(t, home, form)
	st, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	st.GatewayPort = gwPortState
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	settings := store.DefaultSettings()
	settings.GatewayPort = gwPortSettings
	if err := store.SaveSettings(home, settings); err != nil {
		t.Fatal(err)
	}
	return home
}

// TestGatewayPortForPrefersStateRecord T4（批⑨ §2.2）：state 有运行端口记录用记录；
// 0（刚 cleanup 的启动期 / 旧守护写的 state / 未运行 / 夹具）回退 settings——与
// 批⑨前行为逐位一致。gatewayPortFor 与 runningGatewayPort 同款语义各验一遍。
func TestGatewayPortForPrefersStateRecord(t *testing.T) {
	settings := store.Settings{GatewayPort: gwPortSettings}
	if got := gatewayPortFor(store.State{}, settings); got != gwPortSettings {
		t.Fatalf("gatewayPortFor(state 0) = %d, want settings fallback %d", got, gwPortSettings)
	}
	if got := gatewayPortFor(store.State{GatewayPort: gwPortState}, settings); got != gwPortState {
		t.Fatalf("gatewayPortFor(state %d) = %d, want state record", gwPortState, got)
	}

	home := paths.Home(stubSocketDir(t))
	if err := store.SaveState(home, store.DefaultState()); err != nil {
		t.Fatal(err)
	}
	if got := runningGatewayPort(home, settings); got != gwPortSettings {
		t.Fatalf("runningGatewayPort(no record) = %d, want settings fallback %d", got, gwPortSettings)
	}
	st := store.DefaultState()
	st.GatewayPort = gwPortState
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	if got := runningGatewayPort(home, settings); got != gwPortState {
		t.Fatalf("runningGatewayPort(record %d) = %d, want state record", gwPortState, got)
	}
}

// TestPostHandshakeRecordsGatewayPort T4：postHandshake 把「实际监听端口」落 state
// （网关降级 panelURL="" → 记 0）；markStopped 停机清零。
func TestPostHandshakeRecordsGatewayPort(t *testing.T) {
	stubBrokerSockPath(t) // postHandshake 的版本读取按 settings 拨路径，绝不触真锚
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	settings := store.DefaultSettings()
	settings.GatewayPort = gwPortSettings

	if _, err := postHandshake(context.Background(), home, nil, 0, StartOptions{ApplySysProxy: false}, settings, "http://127.0.0.1:39099/ui/t/"); err != nil {
		t.Fatalf("postHandshake: %v", err)
	}
	st, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if st.GatewayPort != gwPortSettings {
		t.Fatalf("state gateway_port = %d, want recorded settings port %d", st.GatewayPort, gwPortSettings)
	}

	if err := markStopped(home); err != nil {
		t.Fatalf("markStopped: %v", err)
	}
	if st, _ = store.LoadState(home); st.GatewayPort != 0 {
		t.Fatalf("gateway_port after markStopped = %d, want 0", st.GatewayPort)
	}

	// 网关降级（panelURL 空 = startGateway 三态降级之一）→ 记 0
	if _, err := postHandshake(context.Background(), home, nil, 0, StartOptions{ApplySysProxy: false}, settings, ""); err != nil {
		t.Fatalf("postHandshake (degraded): %v", err)
	}
	if st, _ = store.LoadState(home); st.GatewayPort != 0 {
		t.Fatalf("gateway_port after degraded start = %d, want 0", st.GatewayPort)
	}
}

// TestCleanupResiduesClearsStaleGatewayPort T4（评审 P1 回归锁点）：上一会话崩溃
// （markStopped 未跑）残留旧端口 × 期间改端口——postHandshake 内 applySysProxy 先于
// GatewayPort 写入，读到残留死端口会把本次 start 的 PAC 误判网关降级。
// cleanupResidues 每次启动必经、先于 startGateway：残留必须在此清零。
func TestCleanupResiduesClearsStaleGatewayPort(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	st := store.DefaultState() // applied=false、PID=0：只模拟 gateway_port 一个崩溃残留键
	st.GatewayPort = 39090
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	if err := cleanupResidues(home); err != nil {
		t.Fatalf("cleanupResidues: %v", err)
	}
	got, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if got.GatewayPort != 0 {
		t.Fatalf("gateway_port after cleanupResidues = %d, want 0 (stale session record)", got.GatewayPort)
	}
}

// TestWatcherPACUsesRunningPortNotPendingSettings T5：改 gateway_port 未重启期间，
// watcher 的期望 URL 必须钉在「仍在监听」的 state 记录端口——系统 PAC 指旧端口 =
// 干净态零写入；真被抢改时恢复也写旧端口，绝不写待生效的新端口。
func TestWatcherPACUsesRunningPortNotPendingSettings(t *testing.T) {
	resetLastApply(t)
	stubWatcherNotifier(t)
	home, fake := watcherHome(t, sysproxy.FormPAC)
	st, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	st.GatewayPort = gwPortState
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	settings, err := store.LoadSettings(home)
	if err != nil {
		t.Fatal(err)
	}
	settings.GatewayPort = gwPortSettings
	if err := store.SaveSettings(home, settings); err != nil {
		t.Fatal(err)
	}

	// case 1：系统 PAC 与运行端口一致 → 干净态零写入（旧代码按 settings 判劫持必红）
	fake.autoURL = fmt.Sprintf("http://127.0.0.1:%d/pac", gwPortState)
	fake.autoEnabled = true
	w := newWatcher(home, fake)
	if err := w.tick(); err != nil {
		t.Fatalf("clean tick: %v", err)
	}
	if writeCalls(fake.calls) != 0 {
		t.Fatalf("system PAC pointing at running port must stay untouched; calls %v", fake.calls)
	}

	// case 2：真被抢改（系统 PAC 指 9999）→ 恢复写运行端口 39097，绝不出现 39099
	fake2 := &watcherFakeRunner{
		autoURL:     "http://127.0.0.1:9999/pac",
		autoEnabled: true,
	}
	w2 := newWatcher(home, fake2)
	if err := w2.tick(); err != nil {
		t.Fatalf("hijack tick: %v", err)
	}
	var replayURL string
	for _, c := range fake2.calls {
		if c[0] == "-setautoproxyurl" {
			replayURL = c[2]
		}
		if strings.Contains(strings.Join(c, " "), fmt.Sprint(gwPortSettings)) {
			t.Fatalf("pending settings port must never be written: %v", c)
		}
	}
	if replayURL != fmt.Sprintf("http://127.0.0.1:%d/pac", gwPortState) {
		t.Fatalf("restore replay URL = %q, want running port %d", replayURL, gwPortState)
	}
}

// TestSettingsMutationReplaysPACWithRunningPort T6：applied 会话下 pac_mode 翻转的
// PAC 重放与 gatewayReachable 守卫探测都必须用运行端口（state 记录），而非重启后才
// 生效的 settings 新值。
func TestSettingsMutationReplaysPACWithRunningPort(t *testing.T) {
	home := seedGatewayPortSplit(t, sysproxy.FormManual)
	probed := stubGatewayReachable(t, true)

	var fake fakeNetRunner
	if err := applySettingsMutationWith(context.Background(), home, func(s *store.Settings) error {
		s.PacMode = true
		return nil
	}, &fake, false); err != nil {
		t.Fatalf("pac flip replay: %v", err)
	}
	if len(*probed) == 0 || (*probed)[0] != gwPortState {
		t.Fatalf("guard must probe running port %d; probed %v", gwPortState, *probed)
	}
	var replayURL string
	for _, c := range fake.calls {
		if c[0] == "-setautoproxyurl" {
			replayURL = c[2]
		}
	}
	if !strings.HasSuffix(replayURL, fmt.Sprintf(":%d/pac", gwPortState)) {
		t.Fatalf("PAC replay URL = %q, want running port %d", replayURL, gwPortState)
	}
}

// TestRetargetSysProxyUsesRunningPort T6 侧二：mixed_port 变更触发的 retarget 在
// state Form=PAC 时同样必须以运行端口合成 PAC URL。
func TestRetargetSysProxyUsesRunningPort(t *testing.T) {
	home := seedGatewayPortSplit(t, sysproxy.FormPAC)
	var fake fakeNetRunner
	if err := retargetSysProxy(home, 7898, &fake); err != nil {
		t.Fatalf("retargetSysProxy: %v", err)
	}
	var replayURL string
	for _, c := range fake.calls {
		if c[0] == "-setautoproxyurl" {
			replayURL = c[2]
		}
	}
	if !strings.HasSuffix(replayURL, fmt.Sprintf(":%d/pac", gwPortState)) {
		t.Fatalf("retarget PAC URL = %q, want running port %d", replayURL, gwPortState)
	}
}

// TestPanelEntryURLUsesRunningPort T7：panel 入口（`tradewind panel` / `panel --url`，
// 壳「网页面板」按钮同源）在改端口未重启期间必须给运行端口的 URL、探测运行端口。
func TestPanelEntryURLUsesRunningPort(t *testing.T) {
	home := seedGatewayPortSplit(t, sysproxy.FormManual)
	seedUIDir(t, home)
	if _, err := panel.EnsurePanelToken(home); err != nil {
		t.Fatalf("EnsurePanelToken: %v", err)
	}
	probed := stubGatewayReachable(t, true)
	url, err := PanelEntryURL(home)
	if err != nil {
		t.Fatalf("PanelEntryURL: %v", err)
	}
	if !strings.Contains(url, fmt.Sprintf(":%d/", gwPortState)) {
		t.Fatalf("panel entry url = %q, want running port %d", url, gwPortState)
	}
	if strings.Contains(url, fmt.Sprintf(":%d/", gwPortSettings)) {
		t.Fatalf("panel entry url must not use pending settings port: %q", url)
	}
	if len(*probed) != 1 || (*probed)[0] != gwPortState {
		t.Fatalf("probe = %v, want exactly one probe of running port %d", *probed, gwPortState)
	}
}

// TestPanelURLIfReachableUsesRunningPort T7 侧二：status --json panel_url（壳数据面
// 端口/token 唯一来源）同钉运行端口。
func TestPanelURLIfReachableUsesRunningPort(t *testing.T) {
	home := seedGatewayPortSplit(t, sysproxy.FormManual)
	seedUIDir(t, home)
	if _, err := panel.EnsurePanelToken(home); err != nil {
		t.Fatalf("EnsurePanelToken: %v", err)
	}
	probed := stubGatewayReachable(t, true)
	url := panelURLIfReachable(home)
	if !strings.Contains(url, fmt.Sprintf(":%d/", gwPortState)) {
		t.Fatalf("panel_url = %q, want running port %d", url, gwPortState)
	}
	if len(*probed) != 1 || (*probed)[0] != gwPortState {
		t.Fatalf("probe = %v, want exactly one probe of running port %d", *probed, gwPortState)
	}
}
