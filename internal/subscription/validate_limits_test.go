package subscription

// validate_limits_test.go：批⑩ P2-12 输入闸门（batch10-plan §2.8，F11）——Validate
// 首行 32MiB 体积上限 + proxies 4096 上限；病态输入显式拒绝（报错带明确数值），
// 边界值放行（R12 宽松档：超现行机场数倍）。T13。

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// bigProxiesBody 生成 n 个节点的最小合法 clash yaml。
func bigProxiesBody(n int) []byte {
	var b strings.Builder
	b.WriteString("proxies:\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "  - {name: n%d, type: socks5, server: 127.0.0.1, port: %d}\n", i, 1000+i%60000)
	}
	return []byte(b.String())
}

func TestValidateRejectsOversizedBody(t *testing.T) {
	body := bytes.Repeat([]byte("a"), 32<<20+1) // 32MiB+1（体积闸门先于 yaml 解析）
	err := Validate(body)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want explicit size rejection", err)
	}
}

func TestValidateRejectsTooManyProxies(t *testing.T) {
	err := Validate(bigProxiesBody(4097))
	if err == nil || !strings.Contains(err.Error(), "too many proxies") {
		t.Fatalf("err = %v, want explicit proxies-count rejection", err)
	}
}

func TestValidateAcceptsBoundaryProxies(t *testing.T) {
	// 4096 恰好通过（R12：上限宽松，边界不误伤）
	if err := Validate(bigProxiesBody(4096)); err != nil {
		t.Fatalf("4096 proxies must pass; got %v", err)
	}
}
