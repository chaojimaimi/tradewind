package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/store"
)

// TestAddPrecheckFailureLeavesIndexAndProfilesUntouched P1-1（批⑨ §2.1 T2）：
// add 在订阅校验通过后、任何落盘前过内核语义预检（同 Use/update 先例，收口导入
// 通道的 -t 绕过窗口）。拒绝=索引条数/current 不变、profiles 无新文件、无候选残留、
// runtime.yaml 不变——零落盘零 reload。
func TestAddPrecheckFailureLeavesIndexAndProfilesUntouched(t *testing.T) {
	home := seedEnhanceHome(t)
	fakeCoreBinary(t, home)
	calls := withMihomoCheckStub(t, true)
	idxBefore, err := store.LoadIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	profilesBefore, err := os.ReadDir(home.ProfilesDir())
	if err != nil {
		t.Fatal(err)
	}
	// 夹具预置哨兵 runtime.yaml（code-reviewer P3-1）：seedEnhanceHome 不种 runtime，
	// 不预置则下方「不变」断言两侧都是「不存在」而空转——预置后比较的是实值。
	if err := store.WriteFileRaw(home.RuntimeFile(), []byte("sentinel: must-survive-rejected-add\n")); err != nil {
		t.Fatal(err)
	}
	runtimeBefore, err := os.ReadFile(home.RuntimeFile())
	if err != nil {
		t.Fatal(err)
	}

	sub := filepath.Join(t.TempDir(), "new.yaml")
	body := []byte("proxies:\n  - name: m\n    type: socks5\n    server: 127.0.0.1\n    port: 1081\n")
	if err := os.WriteFile(sub, body, 0o600); err != nil {
		t.Fatal(err)
	}
	err = Add(context.Background(), home, AddSource{FilePath: sub, Name: "new"})
	if err == nil || !strings.Contains(err.Error(), "合成后未通过 mihomo -t 校验，已保持当前状态不变") {
		t.Fatalf("Add precheck reject err = %v, want mihomo -t rejection with zero-mutation wording", err)
	}
	if len(*calls) == 0 {
		t.Fatal("precheck must run mihomo -t (binary present)")
	}

	idxAfter, err := store.LoadIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(idxAfter.Items) != len(idxBefore.Items) || idxAfter.Current != idxBefore.Current {
		t.Fatalf("index mutated by rejected add: before %d items/current %s, after %d items/current %s",
			len(idxBefore.Items), idxBefore.Current, len(idxAfter.Items), idxAfter.Current)
	}
	profilesAfter, err := os.ReadDir(home.ProfilesDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(profilesAfter) != len(profilesBefore) {
		t.Fatalf("profiles dir changed: before %d entries, after %d entries",
			len(profilesBefore), len(profilesAfter))
	}
	if _, err := os.Stat(home.Join("enhance-candidate.yaml")); !os.IsNotExist(err) {
		t.Fatalf("candidate residue must be cleaned up: %v", err)
	}
	runtimeAfter, err := os.ReadFile(home.RuntimeFile())
	if err != nil || string(runtimeAfter) != string(runtimeBefore) {
		t.Fatalf("runtime.yaml changed by rejected add: before %q after %q err %v", runtimeBefore, runtimeAfter, err)
	}
}

// TestAddPrecheckPassWritesFile P1-1 对照用例：预检通过 → 照常落盘并成为 current。
func TestAddPrecheckPassWritesFile(t *testing.T) {
	home := seedEnhanceHome(t)
	fakeCoreBinary(t, home)
	calls := withMihomoCheckStub(t, false)
	sub := filepath.Join(t.TempDir(), "new.yaml")
	if err := os.WriteFile(sub, []byte("proxies:\n  - name: m\n    type: socks5\n    server: 127.0.0.1\n    port: 1081\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Add(context.Background(), home, AddSource{FilePath: sub, Name: "new"}); err != nil {
		t.Fatalf("Add with passing precheck: %v", err)
	}
	if len(*calls) == 0 {
		t.Fatal("precheck must run mihomo -t (binary present)")
	}
	idx, err := store.LoadIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	item, ok := idx.CurrentItem()
	if len(idx.Items) != 3 || !ok || item.Name != "new" {
		t.Fatalf("index after add = %d items/current %q (ok=%v), want 3 items with %q as current",
			len(idx.Items), idx.Current, ok, "new")
	}
}
