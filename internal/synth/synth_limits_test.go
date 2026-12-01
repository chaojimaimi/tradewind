package synth

// synth_limits_test.go：批⑩ P2-12 合成产物上限闸门（batch10-plan §2.8）——
// 合成产物 groups ≤512、总 proxies ≤4096（防订阅上限×增强链 append 叠加爆量）。
// 报错带明确数值（R12）。T13。

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/store"
)

func synthLimitsProxiesBody(n int) []byte {
	var b strings.Builder
	b.WriteString("proxies:\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "  - {name: n%d, type: socks5, server: 127.0.0.1, port: %d}\n", i, 1000+i%60000)
	}
	return []byte(b.String())
}

func synthLimitsGroupsBody(n int) []byte {
	var b strings.Builder
	b.WriteString("proxies:\n  - {name: n1, type: socks5, server: 127.0.0.1, port: 1080}\nproxy-groups:\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "  - {name: g%d, type: select, proxies: [n1]}\n", i)
	}
	return []byte(b.String())
}

func synthLimitsInj() Injection {
	return Injection{Settings: store.DefaultSettings(), Secret: "stub"}
}

// TestSynthRejectsProxyOverflow 订阅 4096 节点恰在上限 + 增强链 append 1 → 产物
// 4097 → 显式拒绝（防叠加爆量）。
func TestSynthRejectsProxyOverflow(t *testing.T) {
	enh := &Enhance{Proxies: []byte("  - {name: extra, type: socks5, server: 127.0.0.1, port: 70000}\n")}
	_, err := Synth(synthLimitsProxiesBody(4096), synthLimitsInj(), enh)
	if err == nil || !strings.Contains(err.Error(), "4096") {
		t.Fatalf("err = %v, want explicit product proxies limit rejection (数值 4096)", err)
	}
}

// TestSynthAcceptsBoundaryProxies 4096 恰好通过（无增强叠加）。
func TestSynthAcceptsBoundaryProxies(t *testing.T) {
	if _, err := Synth(synthLimitsProxiesBody(4096), synthLimitsInj(), nil); err != nil {
		t.Fatalf("4096 proxies must synthesize; got %v", err)
	}
}

// TestSynthRejectsGroupOverflow 订阅 512 组（恰在上限）+ 增强链 append 1 → 产物
// 513 → 显式拒绝。
func TestSynthRejectsGroupOverflow(t *testing.T) {
	enh := &Enhance{Groups: []byte("  - {name: g-extra, type: select, proxies: [n1]}\n")}
	_, err := Synth(synthLimitsGroupsBody(512), synthLimitsInj(), enh)
	if err == nil || !strings.Contains(err.Error(), "512") {
		t.Fatalf("err = %v, want explicit product groups limit rejection (数值 512)", err)
	}
}
