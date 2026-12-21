// batch18_updatecheck_test.go：批⑱ 根因修复②③的检查侧与刷新侧。
//   - checkCoreUpdate TUN 形态口径：Current 跟随特权服务托管的 root 副本（锚
//     core_bin）；锚缺失回落用户侧 bin；锚在但 root 副本回读失败显式报错。
//   - refreshComponentAfterSelfUpdate：只覆盖目标槽、CheckedAt/notified_tag 簿记
//     原值保留、Error 清零；Updates 为 nil（从未检查过）→ no-op。

package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/service"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// TestCheckCoreUpdateTunFormReadsRootCopy TUN 形态检查口径：root 副本旧版（-v 真实
// 可执行）+ 用户侧新版 → Current 取 root 版本（而非用户侧），Available 相应为真。
func TestCheckCoreUpdateTunFormReadsRootCopy(t *testing.T) {
	f := newUpdatesFixture(t)
	enableTunSettings(t, f.home)
	// 用户侧新版（若误读用户侧会得 Current=coreTag / available=false —— 红）
	seedCoreBin(t, f.home, f.coreTag)
	// 锚夹具：root 副本 = 旧版假内核脚本（真实可执行，-v 输出旧版首行）
	dir := t.TempDir()
	anchorPath := filepath.Join(dir, "service.json")
	rootBin := filepath.Join(dir, "root-core", "mihomo")
	writeTunAnchor(t, anchorPath, func(c *service.ConfigFile) { c.CoreBin = rootBin })
	writeFileT(t, rootBin, fakeCoreScript(upstreamOldTag))
	pointTunAnchorAt(t, anchorPath)

	comp, err := checkCoreUpdate(context.Background(), f.home)
	if err != nil {
		t.Fatalf("checkCoreUpdate: %v", err)
	}
	if comp.Current != upstreamOldTag {
		t.Fatalf("current = %q, want the root copy version %q (not the user-side %q)", comp.Current, upstreamOldTag, f.coreTag)
	}
	if !comp.Available || comp.Latest != f.coreTag {
		t.Fatalf("core = %+v, want available (root copy is stale)", comp)
	}
}

// TestCheckCoreUpdateTunFormAnchorMissingFallsBackToUserBin 漂移态（settings 说
// TUN 开而锚缺失）→ 回落用户侧 bin 口径。
func TestCheckCoreUpdateTunFormAnchorMissingFallsBackToUserBin(t *testing.T) {
	f := newUpdatesFixture(t)
	enableTunSettings(t, f.home)
	seedCoreBin(t, f.home, f.coreTag)
	// 默认护栏：tunServiceConfigPath 指向不存在路径 → 锚缺失

	comp, err := checkCoreUpdate(context.Background(), f.home)
	if err != nil {
		t.Fatalf("checkCoreUpdate: %v", err)
	}
	if comp.Current != f.coreTag || comp.Available {
		t.Fatalf("core = %+v, want fallback to user-side bin (current=%s, up-to-date)", comp, f.coreTag)
	}
}

// TestCheckCoreUpdateTunFormRootCopyUnreadableErrors 锚在但 root 副本路径不存在 →
// 显式报错（不静默回落——TUN 形态下用户侧 bin 不是服务实际运行的那份）。
func TestCheckCoreUpdateTunFormRootCopyUnreadableErrors(t *testing.T) {
	f := newUpdatesFixture(t)
	enableTunSettings(t, f.home)
	seedCoreBin(t, f.home, f.coreTag)
	dir := t.TempDir()
	anchorPath := filepath.Join(dir, "service.json")
	writeTunAnchor(t, anchorPath, func(c *service.ConfigFile) {
		c.CoreBin = filepath.Join(dir, "absent-root", "mihomo") // 指向不存在路径
	})
	pointTunAnchorAt(t, anchorPath)

	_, err := checkCoreUpdate(context.Background(), f.home)
	if err == nil || !strings.Contains(err.Error(), "root 内核副本") {
		t.Fatalf("err = %v, want root-copy readout failure", err)
	}
}

// TestCheckCoreUpdateTunFormRootCopyEmptyVersionErrors 锚在且 root 副本可执行但
// -v 回读为空 → 显式报错不回落用户侧（评审 P3-1 折入：与 rootCoreCopyVersion 的
// 「未知」口径对齐——静默回落会让 TUN 检查报最新而服务实跑旧 root 副本）。
func TestCheckCoreUpdateTunFormRootCopyEmptyVersionErrors(t *testing.T) {
	f := newUpdatesFixture(t)
	enableTunSettings(t, f.home)
	seedCoreBin(t, f.home, f.coreTag)
	dir := t.TempDir()
	anchorPath := filepath.Join(dir, "service.json")
	writeTunAnchor(t, anchorPath, func(c *service.ConfigFile) { c.CoreBin = filepath.Join(dir, "root-core", "mihomo") })
	pointTunAnchorAt(t, anchorPath)
	writeFileT(t, filepath.Join(dir, "root-core", "mihomo"), "#!/bin/sh\nexit 0\n") // 退出 0 但无输出

	_, err := checkCoreUpdate(context.Background(), f.home)
	if err == nil || !strings.Contains(err.Error(), "root 内核副本") {
		t.Fatalf("err = %v, want root-copy empty-version failure", err)
	}
}

// TestRefreshComponentAfterSelfUpdatePreservesBookkeeping 只覆盖目标槽：
// CheckedAt 与 notified_tag 簿记原值保留、Error 清零、其余槽零改动。
func TestRefreshComponentAfterSelfUpdatePreservesBookkeeping(t *testing.T) {
	home := paths.Home(t.TempDir())
	st0 := store.DefaultState()
	st0.Updates = &store.UpdatesState{
		CheckedAt: 1737500000,
		CLI:       store.ComponentUpdate{Current: "v1", Latest: "v2", Available: true, NotifiedTag: "v2"},
		Core:      store.ComponentUpdate{Current: "v1.19.34", Latest: "v1.19.99", Available: true, Error: "内核未安装", NotifiedTag: "v1.19.34"},
		Panel:     store.ComponentUpdate{Current: "1.276.0", Available: true, NotifiedTag: "v1.270.0"},
	}
	if err := store.SaveState(home, st0); err != nil {
		t.Fatal(err)
	}

	if err := refreshComponentAfterSelfUpdate(home, updateSlotCore, "v1.19.99", "v1.19.99", false); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	st, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if st.Updates == nil || st.Updates.CheckedAt != 1737500000 {
		t.Fatalf("updates = %+v, want CheckedAt preserved (升级不构成一次检查)", st.Updates)
	}
	// 其余槽零改动
	if !st.Updates.CLI.Available || st.Updates.CLI.NotifiedTag != "v2" {
		t.Fatalf("cli slot must stay untouched: %+v", st.Updates.CLI)
	}
	if !st.Updates.Panel.Available || st.Updates.Panel.NotifiedTag != "v1.270.0" {
		t.Fatalf("panel slot must stay untouched: %+v", st.Updates.Panel)
	}
	// 目标槽：Current/Latest/Available 覆盖、Error 清零、NotifiedTag 保留
	core := st.Updates.Core
	if core.Current != "v1.19.99" || core.Latest != "v1.19.99" || core.Available {
		t.Fatalf("core slot = %+v, want current=latest=tag available=false", core)
	}
	if core.Error != "" {
		t.Fatalf("core error = %q, want cleared", core.Error)
	}
	if core.NotifiedTag != "v1.19.34" {
		t.Fatalf("core notified_tag = %q, want preserved bookkeeping", core.NotifiedTag)
	}
}

// TestRefreshComponentAfterSelfUpdateSkipsWhenNeverChecked Updates 为 nil（从未
// 检查过）→ no-op：不落盘、不报错。
func TestRefreshComponentAfterSelfUpdateSkipsWhenNeverChecked(t *testing.T) {
	home := paths.Home(t.TempDir()) // 目录在、无 state.json → Updates nil
	if err := refreshComponentAfterSelfUpdate(home, updateSlotCore, "v1.19.99", "v1.19.99", false); err != nil {
		t.Fatalf("refresh on never-checked state: %v", err)
	}
	st, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if st.Updates != nil {
		t.Fatalf("updates = %+v, want nil (no-op must not create the section)", st.Updates)
	}
}
