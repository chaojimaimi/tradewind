package app

// inputs_gate_test.go：批⑩ P2-12 合成链输入闸门的 app 侧（batch10-plan §2.8）——
// loadSource 本地文件读入上限（io.LimitReader 33MiB 档，闸门前置到读入内存之前）
// 与 enhance 单槽文件 1MiB 上限。拒绝零落盘（T13）。fetch 路径由 subscription.Fetch
// 内置 16MiB LimitReader 已闸（低于 33MiB 档，见 update.go fetchForUpdate 注释）。

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// TestAddRejectsOversizedFileZeroDisk 33MiB 本地文件 → 读入闸门/Validate 拒绝，
// profiles/ 目录与索引零落盘。
func TestAddRejectsOversizedFileZeroDisk(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	if err := home.Ensure(); err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte("a"), 33<<20) // 33MiB：读入档截断后仍 > 32MiB → Validate 显式拒绝
	src, err := os.CreateTemp(t.TempDir(), "bigsub*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Write(big); err != nil {
		t.Fatal(err)
	}
	src.Close()

	err = Add(context.Background(), home, AddSource{FilePath: src.Name(), Name: "big"})
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want explicit size rejection (闸门拒绝)", err)
	}
	idx, err := store.LoadIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Items) != 0 {
		t.Fatalf("index items = %d, want 0 — 拒绝必须零落盘", len(idx.Items))
	}
	if entries, err := os.ReadDir(home.ProfilesDir()); err == nil && len(entries) != 0 {
		t.Fatalf("profiles dir = %v, want empty — 拒绝必须零落盘", entries)
	}
}

// TestEnhanceSlotSizeCap enhance 单槽文件 1MiB 上限（loadEnhanceLayers 闸门）：
// 直接读取报错；EnhanceSet 全链拒绝且槽零残留（写后校验失败 → 回滚删除）。
func TestEnhanceSlotSizeCap(t *testing.T) {
	home := seedEnhanceHome(t)
	fakeCoreBinary(t, home)
	withMihomoCheckStub(t, false)
	slot := home.EnhanceGlobalMerge()

	// 直接读：loadEnhanceLayers 显式拒绝
	big := append([]byte("a: b\n# "), bytes.Repeat([]byte("x"), 1<<20)...) // 1MiB+1（合法 yaml 形态，命中体积闸门）
	if err := os.MkdirAll(home.Join("enhance"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(slot, big, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := loadEnhanceLayers(home, "")
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want explicit slot-size rejection", err)
	}
	if err := os.Remove(slot); err != nil {
		t.Fatal(err)
	}

	// EnhanceSet 全链：写后校验阶段命中闸门 → 报错 + 槽回滚为零残留
	var progress strings.Builder
	if err := EnhanceSet(context.Background(), home, EnhanceSlotGlobal, "", big, &progress); err == nil {
		t.Fatal("EnhanceSet with 1MiB+1 slot must be rejected")
	}
	if _, err := os.Stat(slot); !os.IsNotExist(err) {
		t.Fatalf("slot file stat err = %v — 拒绝后槽必须零残留（回滚删除）", err)
	}
}
