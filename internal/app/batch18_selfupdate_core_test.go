// batch18_selfupdate_core_test.go：SelfUpdateCore TUN 形态分支（批⑱根因修复①）。
// 覆盖面：换盘 + 一键链 reinstall（零 stop/kickstart）、链失败不回滚用户盘、用户侧
// 残留快路径跳过下载、服务未安装漂移态仅换盘带 note、--json note 键。TUN 分支测试
// 不注入 reachable/stopCore/waitReady/kickstart 缝（保持 nil 作 tripwire，误调即
// panic 红）；全程桩化，绝不触真实内核/launchd/网络（上游走 loopback httptest）。

package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// enableTunSettings 打开 home 的 settings.tun_enabled（SelfUpdateCore 形态分流判据）。
func enableTunSettings(t *testing.T, home paths.Home) {
	t.Helper()
	s := store.DefaultSettings()
	s.TunEnabled = true
	if err := store.SaveSettings(home, s); err != nil {
		t.Fatal(err)
	}
}

// seedCoreUpdatesSlot 预置 updates 快照 Core 槽（Available=true + 旧 notified_tag
// 簿记）供「刷新/未刷新」断言；返回写入的 notified_tag。
func seedCoreUpdatesSlot(t *testing.T, home paths.Home) string {
	t.Helper()
	st := store.DefaultState()
	st.Updates = &store.UpdatesState{
		CheckedAt: 1737500000,
		Core:      store.ComponentUpdate{Current: upstreamOldTag, Latest: upstreamTag, Available: true, NotifiedTag: upstreamOldTag},
	}
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	return upstreamOldTag
}

// tunCoreEnv 组装 TUN 分支的编排环境：复用 coreFixture 的内容式 -v 回读；user form
// 专用缝（reachable/stopCore/waitReady/kickstart/spawnStart）清零作 tripwire——
// TUN 分支误触停核/拉回管线即 panic 红；chain 缝记录调用次数并返回注入错误。
func tunCoreEnv(t *testing.T, c *coreFixture, chainCalls *int, chainErr *error) selfUpdateEnv {
	t.Helper()
	env := c.env()
	env.reachable, env.stopCore, env.waitReady, env.kickstart, env.spawnStart = nil, nil, nil, nil, nil
	env.chainTunReinstall = func(paths.Home) error {
		*chainCalls++
		return *chainErr
	}
	return env
}

// assertNoStopKickstart f.log 双保险断言（tripwire 缝为 nil 已是结构保证）。
func assertNoStopKickstart(t *testing.T, c *coreFixture) {
	t.Helper()
	for _, step := range c.f.log {
		if step == "stop" || step == "kickstart" {
			t.Fatalf("TUN branch must not touch the stop/kickstart pipeline: %v", c.f.log)
		}
	}
}

// TestSelfUpdateCoreTunFormSwapsAndChainsReinstall TUN 形态全链：换盘用户侧 → 恰一次
// 链 reinstall → Core 槽就地刷新（Available=false、Current=tag、NotifiedTag 簿记保留）。
func TestSelfUpdateCoreTunFormSwapsAndChainsReinstall(t *testing.T) {
	c := newCoreFixture(t)
	enableTunSettings(t, c.f.home)
	pinServiceAnchor(t, true) // "{}"：serviceConfigInstalled()=true；loadTunAnchor 拒旧布局 → root 版本未知
	notified := seedCoreUpdatesSlot(t, c.f.home)
	chainCalls := 0
	var chainErr error
	env := tunCoreEnv(t, c, &chainCalls, &chainErr)

	tag, note, err := SelfUpdateCore(context.Background(), c.f.home, env)
	if err != nil || tag != upstreamTag || note != "" {
		t.Fatalf("tag = %q, note = %q, err = %v", tag, note, err)
	}
	if chainCalls != 1 {
		t.Fatalf("chainTunReinstall calls = %d, want exactly 1", chainCalls)
	}
	assertNoStopKickstart(t, c)
	// 用户盘 = 新 tag
	data, rerr := os.ReadFile(c.coreBin)
	if rerr != nil || string(data) != c.coreScript {
		t.Fatalf("user-side bin = %q, err = %v, want the new tag script", data, rerr)
	}
	// UpdatesState Core 槽就地刷新；簿记原值保留
	st, lerr := store.LoadState(c.f.home)
	if lerr != nil {
		t.Fatal(lerr)
	}
	core := st.Updates.Core
	if core.Available || core.Current != upstreamTag || core.Latest != upstreamTag || core.Error != "" {
		t.Fatalf("core slot = %+v, want refreshed (available=false, current=latest=tag, no error)", core)
	}
	if core.NotifiedTag != notified {
		t.Fatalf("core notified_tag = %q, want preserved %q", core.NotifiedTag, notified)
	}
	if st.Updates.CheckedAt != 1737500000 {
		t.Fatalf("checked_at = %d, want preserved (升级不构成一次检查)", st.Updates.CheckedAt)
	}
}

// TestSelfUpdateCoreTunFormChainFailureKeepsUserSideNew 链 reinstall 失败：不回滚
// 用户盘（新副本保留为重试暂存），错误带重试/手动 reinstall 指引，UpdatesState
// Core 槽不被刷新（预置 Available=true 仍真）。
func TestSelfUpdateCoreTunFormChainFailureKeepsUserSideNew(t *testing.T) {
	c := newCoreFixture(t)
	enableTunSettings(t, c.f.home)
	pinServiceAnchor(t, true)
	notified := seedCoreUpdatesSlot(t, c.f.home)
	chainCalls := 0
	chainErr := errors.New("injected reinstall failure")
	env := tunCoreEnv(t, c, &chainCalls, &chainErr)

	tag, note, err := SelfUpdateCore(context.Background(), c.f.home, env)
	if err == nil || !strings.Contains(err.Error(), "tun reinstall") || !strings.Contains(err.Error(), "可重试升级") {
		t.Fatalf("err = %v, want chain-failure guidance", err)
	}
	if tag != "" || note != "" {
		t.Fatalf("failure must return empty tag/note: tag = %q, note = %q", tag, note)
	}
	if chainCalls != 1 {
		t.Fatalf("chain calls = %d, want 1", chainCalls)
	}
	// 用户盘未回滚 = 新 tag
	data, rerr := os.ReadFile(c.coreBin)
	if rerr != nil || string(data) != c.coreScript {
		t.Fatalf("user-side bin must keep the new copy (no rollback): %q, %v", data, rerr)
	}
	// UpdatesState 未刷新（预置 Available=true 仍真、簿记原值）
	st, _ := store.LoadState(c.f.home)
	if !st.Updates.Core.Available || st.Updates.Core.NotifiedTag != notified {
		t.Fatalf("core slot must stay untouched on chain failure: %+v", st.Updates.Core)
	}
}

// TestSelfUpdateCoreTunFormResidueSkipsDownload 快路径：用户侧预写新 tag 假内核 +
// 正确 sidecar（上次换盘后链失败的重试暂存态）→ 跳过下载换盘，直接链 reinstall。
func TestSelfUpdateCoreTunFormResidueSkipsDownload(t *testing.T) {
	c := newCoreFixture(t)
	enableTunSettings(t, c.f.home)
	pinServiceAnchor(t, true)
	if err := os.WriteFile(c.coreBin, []byte(fakeCoreScript(upstreamTag)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.f.home.Sidecar(),
		[]byte(sha256Hex([]byte(fakeCoreScript(upstreamTag)))+"  "+c.coreBin+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	chainCalls := 0
	var chainErr error
	env := tunCoreEnv(t, c, &chainCalls, &chainErr)

	tag, note, err := SelfUpdateCore(context.Background(), c.f.home, env)
	if err != nil || tag != upstreamTag || note != "" {
		t.Fatalf("tag = %q, note = %q, err = %v", tag, note, err)
	}
	for _, path := range c.f.requests {
		if strings.Contains(path, "/assets/") {
			t.Fatalf("fast path must not download assets: %q", path)
		}
	}
	if chainCalls != 1 {
		t.Fatalf("chain calls = %d, want 1", chainCalls)
	}
	if body := env.progress.(*strings.Builder).String(); !strings.Contains(body, "跳过下载") {
		t.Fatalf("progress = %q, want the skip-download notice", body)
	}
}

// TestSelfUpdateCoreTunFormWithoutServiceSwapsOnlyWithNote 漂移态（默认护栏：服务
// 锚不存在）：换盘用户侧后不链 reinstall（缝零调用），note 给出安装/关闭指引。
func TestSelfUpdateCoreTunFormWithoutServiceSwapsOnlyWithNote(t *testing.T) {
	c := newCoreFixture(t)
	enableTunSettings(t, c.f.home)
	seedCoreUpdatesSlot(t, c.f.home)
	chainCalls := 0
	var chainErr error
	env := tunCoreEnv(t, c, &chainCalls, &chainErr)

	tag, note, err := SelfUpdateCore(context.Background(), c.f.home, env)
	if err != nil || tag != upstreamTag {
		t.Fatalf("tag = %q, err = %v", tag, err)
	}
	if !strings.Contains(note, "特权服务未安装") {
		t.Fatalf("note = %q, want the not-installed guidance", note)
	}
	if chainCalls != 0 {
		t.Fatalf("chain calls = %d, want 0 (service not installed)", chainCalls)
	}
	data, rerr := os.ReadFile(c.coreBin)
	if rerr != nil || string(data) != c.coreScript {
		t.Fatalf("user-side bin = %q, err = %v", data, rerr)
	}
	// 漂移态下 Core 槽同样就地刷新（checkCoreUpdate 漂移态回落读用户侧 bin，口径一致）
	st, _ := store.LoadState(c.f.home)
	if st.Updates.Core.Available {
		t.Fatalf("core slot = %+v, want refreshed available=false in drift state", st.Updates.Core)
	}
}

// TestSelfUpdateCoreJSONLineCarriesNote --json 契约：TUN 漂移态的成功行携带 note 键
// （stdout 恒单行）。
func TestSelfUpdateCoreJSONLineCarriesNote(t *testing.T) {
	c := newCoreFixture(t)
	enableTunSettings(t, c.f.home)
	chainCalls := 0
	var chainErr error
	env := tunCoreEnv(t, c, &chainCalls, &chainErr)

	line := selfUpdateCoreJSONLine(context.Background(), c.f.home, env)
	if strings.ContainsAny(line, "\n") {
		t.Fatalf("json line must be single-line: %q", line)
	}
	var decoded struct {
		OK        bool   `json:"ok"`
		UpdatedTo string `json:"updated_to"`
		Note      string `json:"note"`
	}
	if err := json.Unmarshal([]byte(line), &decoded); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	if !decoded.OK || decoded.UpdatedTo != upstreamTag {
		t.Fatalf("decoded = %+v, line = %s", decoded, line)
	}
	if !strings.Contains(line, `"note"`) || !strings.Contains(decoded.Note, "特权服务未安装") {
		t.Fatalf("note key/内容 missing: %s", line)
	}
	if chainCalls != 0 {
		t.Fatalf("chain calls = %d, want 0", chainCalls)
	}
}
