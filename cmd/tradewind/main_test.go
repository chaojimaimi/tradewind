package main

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/app"
	"github.com/chaojimaimi/tradewind/internal/paths"
)

// TestUpdateCheckSegmentParsing 批⑧ 测试 9（分段解析回归）：`update check --json`
// 形态下 --json 必须生效——Go flag 在首个非 flag 参数处停止，单段 fs.Parse 会把
// --json 吞为位置参数；分段解析（先取首位置参数判 "check"，余参另建 FlagSet）修复。
func TestUpdateCheckSegmentParsing(t *testing.T) {
	var asJSON []bool
	old := updateCheckRunner
	updateCheckRunner = func(_ context.Context, _ paths.Home, asJSONFlag bool) error {
		asJSON = append(asJSON, asJSONFlag)
		return nil
	}
	t.Cleanup(func() { updateCheckRunner = old })
	home := paths.Home(t.TempDir())

	// check --json → 分段解析命中，--json 生效（true）
	if err := cmdUpdate(home, []string{"check", "--json"}); err != nil {
		t.Fatalf("cmdUpdate check --json: %v", err)
	}
	// check（无 flag）→ false
	if err := cmdUpdate(home, []string{"check"}); err != nil {
		t.Fatalf("cmdUpdate check: %v", err)
	}
	if len(asJSON) != 2 || !asJSON[0] || asJSON[1] {
		t.Fatalf("runner calls = %v, want [true false]", asJSON)
	}

	// 非 check 形态绝不进 check 分支：`update deadbeef` 走订阅更新语义
	//（空 home → "no profiles yet" 错误，不出网）
	if err := cmdUpdate(home, []string{"deadbeef"}); err == nil ||
		!strings.Contains(err.Error(), "no profiles yet") {
		t.Fatalf("non-check args must keep the subscription-update path; err = %v", err)
	}
	if len(asJSON) != 2 {
		t.Fatalf("subscription-update path must not route to check; calls = %v", asJSON)
	}

	// check 后多余位置参数 → usage 错误
	if err := cmdUpdate(home, []string{"check", "extra"}); err == nil ||
		!strings.Contains(err.Error(), "usage") {
		t.Fatalf("trailing arg after check must error with usage; err = %v", err)
	}
}

// TestSelfUpdateCorePanelMutex --core 与 --panel 互斥（参数错误退出非 0 路径，
// 在编排构造前快失败）。
func TestSelfUpdateCorePanelMutex(t *testing.T) {
	home := paths.Home(t.TempDir())
	err := cmdSelfUpdate(home, []string{"--core", "--panel"})
	if err == nil || !strings.Contains(err.Error(), "互斥") {
		t.Fatalf("err = %v, want mutual-exclusion error", err)
	}
}

// TestUsageListsEverySettingsKey usage 的键列表与白名单同源（批⑰ G3）：运行时取自
// app.SettingsKeys()——白名单增删键而 usage 未同步时在此转红。键字面量是有意的锁；
// tun install|reinstall 行说明与批⑰ G1 的「拒绝陈旧 / reinstall 刷新」语义一致。
func TestUsageListsEverySettingsKey(t *testing.T) {
	wantKeys := []string{"mixed_port", "gateway_port", "panel_enabled", "allow_lan", "log_retention_days", "pac_mode", "bypass_domains", "update_check_enabled"}
	if got := app.SettingsKeys(); !reflect.DeepEqual(got, wantKeys) {
		t.Fatalf("app.SettingsKeys() = %v, want %v (whitelist drift must fail here)", got, wantKeys)
	}
	text := usageText()
	wantLine := "tradewind settings set <key> <value>                set " + strings.Join(wantKeys, "/") + "\n"
	if !strings.Contains(text, wantLine) {
		t.Fatalf("usage missing the full settings-set line %q", wantLine)
	}
	for _, want := range []string{"tradewind tun install|reinstall", "reinstall refreshes a stale service"} {
		if !strings.Contains(text, want) {
			t.Fatalf("usage missing %q", want)
		}
	}
}
