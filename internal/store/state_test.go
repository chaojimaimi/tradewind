package store

import (
	"os"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/paths"
)

func TestLoadStateDefaults(t *testing.T) {
	// 缺省状态即"无残留"：applied=false 是启动清理的唯一判据
	home := paths.Home(t.TempDir())
	st, err := LoadState(home)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	want := DefaultState()
	if st.Core != want.Core || st.SysProxy.Applied != want.SysProxy.Applied || len(st.SysProxy.Services) != 0 {
		t.Fatalf("default state = %+v, want %+v", st, want)
	}
	if st.SysProxy.Applied || st.Core.PID != 0 || st.Core.Desired != DesiredStopped {
		t.Fatalf("default state must mean no residue: %+v", st)
	}
}

func TestStateRoundTripKeepsEmptyBypass(t *testing.T) {
	// bypass 为空时还原须走 "-setproxybypassdomains <svc> Empty"，空列表不能被序列化吞成 nil 语义
	home := paths.Home(t.TempDir())
	st := DefaultState()
	st.Core = CoreState{Desired: DesiredRunning, PID: 12345}
	st.SysProxy = SysProxyState{Applied: true, Services: []ServiceBackup{{
		Service: "Wi-Fi",
		Web:     ProxyState{Enabled: false},
		Secure:  ProxyState{Enabled: true, Server: "corp.proxy", Port: 8080},
		Socks:   ProxyState{Enabled: false},
		Bypass:  []string{},
	}}}
	if err := SaveState(home, st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	got, err := LoadState(home)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if got.Core.PID != 12345 || got.Core.Desired != DesiredRunning {
		t.Fatalf("core state got %+v", got.Core)
	}
	if !got.SysProxy.Applied || len(got.SysProxy.Services) != 1 {
		t.Fatalf("sys_proxy got %+v", got.SysProxy)
	}
	svc := got.SysProxy.Services[0]
	if svc.Service != "Wi-Fi" || !svc.Secure.Enabled || svc.Secure.Server != "corp.proxy" || svc.Secure.Port != 8080 {
		t.Fatalf("service backup got %+v", svc)
	}
	if svc.Bypass == nil || len(svc.Bypass) != 0 {
		t.Fatalf("bypass got %#v, want non-nil empty slice", svc.Bypass)
	}
}

// TestStateUpdatesRoundTrip 批⑧：updates 节往返保存；旧形态（无 updates）落盘
// 不出现该键（指针 + omitempty——status --json 与旧 CLI 兼容基线）。
func TestStateUpdatesRoundTrip(t *testing.T) {
	home := paths.Home(t.TempDir())
	st := DefaultState()
	st.Updates = &UpdatesState{
		CheckedAt: 1737500000,
		CLI:       ComponentUpdate{Current: "v1", Latest: "v2", Available: true, NotifiedTag: "v2"},
		Core:      ComponentUpdate{Current: "v1.19.34", Error: "内核未安装"},
		Panel:     ComponentUpdate{Current: "1.277.1"},
	}
	if err := SaveState(home, st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	got, err := LoadState(home)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if got.Updates == nil || got.Updates.CheckedAt != 1737500000 {
		t.Fatalf("updates = %+v, want round-trip", got.Updates)
	}
	if got.Updates.CLI != st.Updates.CLI || got.Updates.Core != st.Updates.Core || got.Updates.Panel != st.Updates.Panel {
		t.Fatalf("components = %+v, want %+v", got.Updates, st.Updates)
	}

	// 旧形态：nil updates → 文件无 updates 键
	home2 := paths.Home(t.TempDir())
	if err := SaveState(home2, DefaultState()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(home2.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"updates"`) {
		t.Fatalf("nil updates must not be serialized: %s", data)
	}
}

// TestStateGatewayPortOmitEmpty 批⑨ P1-2：gateway_port 是「本会话实际监听端口」的
// 运行时簿记——零值（旧守护写的 state / 未运行 / 夹具）不落盘（omitempty 兼容基线
// 同 updates 键）；非零值往返保存。
func TestStateGatewayPortOmitEmpty(t *testing.T) {
	home := paths.Home(t.TempDir())
	if err := SaveState(home, State{}); err != nil {
		t.Fatalf("SaveState(zero): %v", err)
	}
	data, err := os.ReadFile(home.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "gateway_port") {
		t.Fatalf("zero gateway_port must be omitted from state.json: %s", data)
	}

	st := State{GatewayPort: 39098}
	if err := SaveState(home, st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	got, err := LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if got.GatewayPort != 39098 {
		t.Fatalf("gateway_port round-trip = %d, want 39098", got.GatewayPort)
	}
}

func TestLoadStateCorrupt(t *testing.T) {
	home := paths.Home(t.TempDir())
	if err := os.WriteFile(home.StateFile(), []byte("{broken json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadState(home); err == nil {
		t.Fatal("corrupt state: want error")
	}
}

func TestEnsureSecret(t *testing.T) {
	home := paths.Home(t.TempDir())
	s1, err := EnsureSecret(home)
	if err != nil {
		t.Fatalf("EnsureSecret: %v", err)
	}
	if len(s1) != 64 {
		t.Fatalf("secret len = %d, want 64 hex chars", len(s1))
	}
	// 二次读取必须返回同一 secret（否则每次重启换 secret，热重载握手全挂）
	s2, err := EnsureSecret(home)
	if err != nil {
		t.Fatalf("EnsureSecret again: %v", err)
	}
	if s1 != s2 {
		t.Fatalf("secret changed between calls")
	}
	info, err := os.Stat(home.SecretFile())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("secret perm = %o, want 600", info.Mode().Perm())
	}
}

func TestEnsureSecretKeepsExisting(t *testing.T) {
	home := paths.Home(t.TempDir())
	if err := os.WriteFile(home.SecretFile(), []byte("preset-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := EnsureSecret(home)
	if err != nil {
		t.Fatalf("EnsureSecret: %v", err)
	}
	if s != "preset-secret" {
		t.Fatalf("secret = %q, want existing value", s)
	}
}
