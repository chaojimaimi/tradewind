package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/release"
	"github.com/chaojimaimi/tradewind/internal/store"
	"github.com/chaojimaimi/tradewind/internal/version"
)

// updatesFixture 是统一更新中心的假 API 环境：三仓可控返回（per-repo tag /
// 私有仓 404 / 挂起 / 500），httptest 注入缝，绝不触网。
type updatesFixture struct {
	home      paths.Home
	server    *httptest.Server
	mu        sync.Mutex
	hits      map[string]int // repo 短名 → releases 查询计数
	cliTag    string         // tradewind 仓返回 tag
	coreTag   string         // mihomo 仓返回 tag
	panelTag  string         // metacubexd 仓返回 tag
	panelSize int
	// tradewindPrivate 模拟私有仓语义：无 Authorization 头的查询恒 404
	tradewindPrivate bool
	// failRepo 置非空 repo 短名 → 该仓 releases 恒 500（单组件失败注入）
	failRepo string
	// failAll → 三仓 releases 恒 500（全组件失败注入）
	failAll bool
	// hangRepo 置非空 repo 短名 → 该仓 releases 挂起 2s（超时注入）
	hangRepo string
}

// repoShort 把 API 路径折为 repo 短名（hit 计数与 fail/hang 注入键）。
func repoShort(path string) string {
	switch {
	case strings.HasSuffix(path, "/chaojimaimi/tradewind/releases"):
		return "tradewind"
	case strings.HasSuffix(path, "/MetaCubeX/mihomo/releases"):
		return "mihomo"
	case strings.HasSuffix(path, "/MetaCubeX/metacubexd/releases"):
		return "metacubexd"
	}
	return ""
}

func newUpdatesFixture(t *testing.T) *updatesFixture {
	t.Helper()
	f := &updatesFixture{
		home:      paths.Home(t.TempDir()),
		hits:      map[string]int{},
		cliTag:    "v0.5.0-m3f4",
		coreTag:   "v1.19.99",
		panelTag:  "v1.278.0",
		panelSize: 1048576,
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		short := repoShort(r.URL.Path)
		if short == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f.mu.Lock()
		f.hits[short]++
		fail, hang := f.failRepo == short || f.failAll, f.hangRepo == short
		f.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if hang {
			time.Sleep(2 * time.Second)
		}
		if short == "tradewind" && f.tradewindPrivate && r.Header.Get("Authorization") == "" {
			// GitHub 私有仓匿名查询隐藏存在性（恒 404，release.go statusError 同语义）
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var tag string
		switch short {
		case "tradewind":
			tag = f.cliTag
		case "mihomo":
			tag = f.coreTag
		case "metacubexd":
			tag = f.panelTag
		}
		asset := ``
		if short == "metacubexd" {
			asset = fmt.Sprintf(`{"id":7,"name":%q,"size":%d,"digest":"sha256:%064d"}`,
				panelAssetName, f.panelSize, 3)
		} else if short == "tradewind" {
			asset = fmt.Sprintf(`{"id":1,"name":%q,"size":1024}`,
				AssetNameFor(tag))
		}
		// 列表端点形态与真仓一致（draft 打头，两级过滤取尾条）
		_, _ = w.Write([]byte(fmt.Sprintf(
			`[{"tag_name":"v0.0.0-draft","draft":true},{"tag_name":%q,"draft":false,"prerelease":true,"assets":[%s]}]`,
			tag, asset)))
	}))
	t.Cleanup(f.server.Close)
	// 两个客户端缝隙全部指向假 API（tradewind 走 token 路径缝，上游走无 token 缝）
	oldRel, oldUp := newReleaseClient, newUpstreamReleaseClient
	newReleaseClient = func(token string, egress func() *http.Client) *release.Client {
		c := release.NewClient(token, egress)
		c.APIBase = f.server.URL
		c.HTTP = f.server.Client()
		return c
	}
	newUpstreamReleaseClient = func(egress func() *http.Client) *release.Client {
		c := release.NewClient("", egress)
		c.APIBase = f.server.URL
		c.HTTP = f.server.Client()
		return c
	}
	t.Cleanup(func() { newReleaseClient, newUpstreamReleaseClient = oldRel, oldUp })
	return f
}

// pointVersion 注入构建版本号（CLI 组件 current 基线）。
func pointVersion(t *testing.T, ver string) {
	t.Helper()
	old := version.Version
	version.Version = ver
	t.Cleanup(func() { version.Version = old })
}

// pointNotifier 注入记录式通知缝（返回指针供断言）。
func pointNotifier(t *testing.T) *[]string {
	t.Helper()
	calls := &[]string{}
	old := runNotifier
	runNotifier = func(title, body string) error {
		*calls = append(*calls, title+"|"+body)
		return nil
	}
	t.Cleanup(func() { runNotifier = old })
	return calls
}

// seedCoreBin 在临时 home 写入假内核脚本（bin/mihomo -v 回读真实执行，无需缝隙）。
func seedCoreBin(t *testing.T, home paths.Home, tag string) {
	t.Helper()
	if err := os.MkdirAll(home.BinDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(home.Bin(), []byte(fakeCoreScript(tag)), 0o755); err != nil {
		t.Fatal(err)
	}
}

// seedPanelInstall 预装 ui/（index.html 携带 dist appVersion）+ 可选 sidecar。
func seedPanelInstall(t *testing.T, home paths.Home, indexHTML string, sc *panelSidecar) {
	t.Helper()
	if err := os.MkdirAll(home.UIDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home.UIDir(), "index.html"), []byte(indexHTML), 0o644); err != nil {
		t.Fatal(err)
	}
	if sc != nil {
		if err := writePanelSidecar(home, *sc); err != nil {
			t.Fatal(err)
		}
	}
}

const fakePanelIndexHTML = `<html><script>appVersion:"1.277.1"</script></html>`

// TestCheckAllUpdatesComponentMatrix 测试 1：三组件「最新/可更新」判定矩阵
// （tag 相等/不等，不猜 semver——F18）。
func TestCheckAllUpdatesComponentMatrix(t *testing.T) {
	f := newUpdatesFixture(t)
	pointVersion(t, f.cliTag) // CLI == tradewind tag → 最新
	seedCoreBin(t, f.home, "v1.19.34")
	seedPanelInstall(t, f.home, fakePanelIndexHTML, &panelSidecar{Tag: "v1.277.0", AppVersion: "1.276.0"})
	writeTokenFile(t, f.home, "ghs_probe_ok_token")

	st, err := CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("CheckAllUpdates: %v", err)
	}
	if st.CLI.Available || st.CLI.Latest != f.cliTag || st.CLI.Current != f.cliTag {
		t.Fatalf("cli = %+v, want up-to-date at %s", st.CLI, f.cliTag)
	}
	if !st.Core.Available || st.Core.Latest != "v1.19.99" || st.Core.Current != "v1.19.34" {
		t.Fatalf("core = %+v, want available (disk binary is the baseline)", st.Core)
	}
	// 面板判定用 sidecar tag（v1.277.0 != v1.278.0 → 可更新）；current 展示用 app_version
	if !st.Panel.Available || st.Panel.Latest != f.panelTag || st.Panel.Current != "1.276.0" {
		t.Fatalf("panel = %+v, want available judged by sidecar tag, current=app_version", st.Panel)
	}
	if st.CheckedAt == 0 {
		t.Fatal("checked_at must be stamped")
	}

	// 翻转：CLI 有新版；面板 sidecar 追平 → 最新
	f.cliTag = "v0.5.0-m3f5"
	seedPanelInstall(t, f.home, fakePanelIndexHTML, &panelSidecar{Tag: f.panelTag, AppVersion: "1.277.1"})
	st, err = CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("CheckAllUpdates round2: %v", err)
	}
	if !st.CLI.Available || st.CLI.Latest != "v0.5.0-m3f5" {
		t.Fatalf("cli = %+v, want available", st.CLI)
	}
	if st.Panel.Available {
		t.Fatalf("panel = %+v, want up-to-date (sidecar tag == release tag)", st.Panel)
	}
}

// TestCheckAllUpdatesSingleFailureIsolated 测试 1：单组件失败不拦其余（错误折进该组件）。
func TestCheckAllUpdatesSingleFailureIsolated(t *testing.T) {
	f := newUpdatesFixture(t)
	pointVersion(t, "v0.5.0-m3f4")
	seedCoreBin(t, f.home, "v1.19.34")
	writeTokenFile(t, f.home, "ghs_probe_ok_token")
	f.failRepo = "metacubexd"

	st, err := CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("partial failure must not bubble: %v", err)
	}
	if st.Panel.Error == "" {
		t.Fatalf("panel = %+v, want component error", st.Panel)
	}
	// cli（== tag → 最新）与 core（盘上旧版）两组件照常完成，只是无可用更新
	if st.CLI.Error != "" {
		t.Fatalf("cli = %+v, want healthy up-to-date", st.CLI)
	}
	if st.Core.Error != "" || !st.Core.Available {
		t.Fatalf("core = %+v, want healthy available", st.Core)
	}
}

// TestCheckAllUpdatesCoreNotInstalled bin/mihomo 缺失 → 内核组件 error「内核未安装」。
func TestCheckAllUpdatesCoreNotInstalled(t *testing.T) {
	f := newUpdatesFixture(t)
	pointVersion(t, "v0.5.0-m3f4")
	seedPanelInstall(t, f.home, fakePanelIndexHTML, &panelSidecar{Tag: f.panelTag}) // 面板健康，聚焦内核组件
	writeTokenFile(t, f.home, "ghs_probe_ok_token")

	st, err := CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("CheckAllUpdates: %v", err)
	}
	if !strings.Contains(st.Core.Error, "内核未安装") {
		t.Fatalf("core error = %q, want 内核未安装", st.Core.Error)
	}
	if st.CLI.Error != "" || st.Panel.Error != "" {
		t.Fatalf("other components must be unaffected: cli=%+v panel=%+v", st.CLI, st.Panel)
	}
}

// TestCheckAllUpdatesDevSkipsCLI 测试 2：dev 构建 → CLI 组件跳过记错，不查 tradewind 仓。
func TestCheckAllUpdatesDevSkipsCLI(t *testing.T) {
	f := newUpdatesFixture(t)
	pointVersion(t, "dev")
	seedCoreBin(t, f.home, "v1.19.34")
	writeTokenFile(t, f.home, "ghs_probe_ok_token")

	st, err := CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("CheckAllUpdates: %v", err)
	}
	if !strings.Contains(st.CLI.Error, "dev") {
		t.Fatalf("cli = %+v, want dev-skip error", st.CLI)
	}
	if f.hits["tradewind"] != 0 {
		t.Fatalf("dev build must not query the tradewind repo; hits = %d", f.hits["tradewind"])
	}
	if st.Core.Error != "" {
		t.Fatalf("core must be unaffected: %+v", st.Core)
	}
}

// TestCheckAllUpdatesMissingTokenOnlyHitsTradewind 测试 2：release_token 缺失 +
// 私有仓 → tradewind 组件 error（404 归因文案），上游两组件照常。
func TestCheckAllUpdatesMissingTokenOnlyHitsTradewind(t *testing.T) {
	f := newUpdatesFixture(t)
	f.tradewindPrivate = true
	pointVersion(t, "v0.5.0-m3f4")
	seedCoreBin(t, f.home, "v1.19.34")
	seedPanelInstall(t, f.home, fakePanelIndexHTML, &panelSidecar{Tag: f.panelTag})

	st, err := CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("CheckAllUpdates: %v", err)
	}
	if st.CLI.Error == "" || !strings.Contains(st.CLI.Error, "release_token") {
		t.Fatalf("cli = %+v, want anonymous-404 error hinting release_token", st.CLI)
	}
	if st.Core.Error != "" || st.Panel.Error != "" {
		t.Fatalf("upstream components must be unaffected: core=%+v panel=%+v", st.Core, st.Panel)
	}
}

// TestCheckAllUpdatesNotifyDedup 测试 3（调度路径 notify=true）：同 latest 二次检查
// 不再通知；新 latest 才通知（runNotifier 记录式断言）。
func TestCheckAllUpdatesNotifyDedup(t *testing.T) {
	f := newUpdatesFixture(t)
	notified := pointNotifier(t)
	pointVersion(t, "v0.5.0-m3f3") // 落后 cliTag v0.5.0-m3f4 → CLI 可更新
	seedCoreBin(t, f.home, "v1.19.34")
	writeTokenFile(t, f.home, "ghs_probe_ok_token")

	// 首查：CLI 可更新 → 通知一次
	if _, err := CheckAllUpdates(context.Background(), f.home, true); err != nil {
		t.Fatalf("check1: %v", err)
	}
	if len(*notified) != 1 {
		t.Fatalf("first check must notify once; got %v", *notified)
	}
	st, _ := store.LoadState(f.home)
	if st.Updates.CLI.NotifiedTag != "v0.5.0-m3f4" || st.Updates.CLI.Latest != "v0.5.0-m3f4" {
		t.Fatalf("cli notified_tag = %+v, want latest stamped", st.Updates.CLI)
	}
	if !strings.Contains((*notified)[0], "命令行 v0.5.0-m3f4") {
		t.Fatalf("notification body = %q, want component+latest", (*notified)[0])
	}

	// 二查（同 latest）：不再通知
	if _, err := CheckAllUpdates(context.Background(), f.home, true); err != nil {
		t.Fatalf("check2: %v", err)
	}
	if len(*notified) != 1 {
		t.Fatalf("same latest must not re-notify; got %v", *notified)
	}

	// 三查（新 latest）：再通知一次
	f.cliTag = "v0.5.0-m3f5"
	if _, err := CheckAllUpdates(context.Background(), f.home, true); err != nil {
		t.Fatalf("check3: %v", err)
	}
	if len(*notified) != 2 || !strings.Contains((*notified)[1], "v0.5.0-m3f5") {
		t.Fatalf("new latest must notify again; got %v", *notified)
	}
}

// TestCheckAllUpdatesManualKeepsNotifiedTag 测试 3（手动路径锚，P1 修订回归）：
// notify=false 逐组件保留旧 notified_tag 原值——绝不置位也绝不清空。
func TestCheckAllUpdatesManualKeepsNotifiedTag(t *testing.T) {
	f := newUpdatesFixture(t)
	notified := pointNotifier(t)
	pointVersion(t, "v0.5.0-m3f4")
	seedCoreBin(t, f.home, "v1.19.34")
	seedPanelInstall(t, f.home, fakePanelIndexHTML, &panelSidecar{Tag: "v1.270.0"})
	writeTokenFile(t, f.home, "ghs_probe_ok_token")
	// 预置旧簿记：面板已通知过 v1.270.0（而上游已是 v1.278.0 → 可更新）
	st0 := store.DefaultState()
	st0.Updates = &store.UpdatesState{
		CheckedAt: time.Now().Add(-48 * time.Hour).Unix(),
		Panel:     store.ComponentUpdate{NotifiedTag: "v1.270.0"},
	}
	if err := store.SaveState(f.home, st0); err != nil {
		t.Fatal(err)
	}

	st, err := CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("manual check: %v", err)
	}
	if len(*notified) != 0 {
		t.Fatalf("manual check must never notify; got %v", *notified)
	}
	panel := st.Panel
	if !panel.Available || panel.Latest != f.panelTag {
		t.Fatalf("panel = %+v, want available", panel)
	}
	if panel.NotifiedTag != "v1.270.0" {
		t.Fatalf("manual path must keep old notified_tag intact; got %q", panel.NotifiedTag)
	}
	// 全组件（含无簿记的 cli/core）都不被置位
	if st.CLI.NotifiedTag != "" || st.Core.NotifiedTag != "" {
		t.Fatalf("manual path must not stamp notified_tag: cli=%q core=%q", st.CLI.NotifiedTag, st.Core.NotifiedTag)
	}
}

// TestCheckAllUpdatesWritesState 测试 4：state 写入（CheckedAt/组件结果），锁内
// 重 Load → 只覆盖 Updates 节，既有字段（core/sys_proxy）原样存活。
func TestCheckAllUpdatesWritesState(t *testing.T) {
	f := newUpdatesFixture(t)
	pointVersion(t, "v0.5.0-m3f4")
	seedCoreBin(t, f.home, "v1.19.34")
	writeTokenFile(t, f.home, "ghs_probe_ok_token")
	st0 := store.DefaultState()
	st0.Core = store.CoreState{Desired: store.DesiredRunning, PID: 4242, Generation: 3}
	if err := store.SaveState(f.home, st0); err != nil {
		t.Fatal(err)
	}

	st, err := CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("CheckAllUpdates: %v", err)
	}
	persisted, err := store.LoadState(f.home)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Updates == nil || persisted.Updates.CheckedAt == 0 {
		t.Fatalf("updates section missing: %+v", persisted.Updates)
	}
	if persisted.Updates.CLI.Latest != st.CLI.Latest || persisted.Updates.Core.Available != st.Core.Available {
		t.Fatalf("persisted updates = %+v, want round-trip of %+v", persisted.Updates, st)
	}
	if persisted.Core.PID != 4242 || persisted.Core.Generation != 3 {
		t.Fatalf("pre-existing core state clobbered: %+v", persisted.Core)
	}
}

// TestCheckAllUpdatesComponentTimeout 测试 4：单组件 30s 独立超时（注入短时限 +
// 挂起 fake server）——挂起组件记 error，其余组件照常完成。
func TestCheckAllUpdatesComponentTimeout(t *testing.T) {
	f := newUpdatesFixture(t)
	f.hangRepo = "mihomo"
	pointVersion(t, "v0.5.0-m3f4")
	seedCoreBin(t, f.home, "v1.19.34")
	seedPanelInstall(t, f.home, fakePanelIndexHTML, &panelSidecar{Tag: f.panelTag})
	writeTokenFile(t, f.home, "ghs_probe_ok_token")
	old := updateCheckComponentTimeout
	updateCheckComponentTimeout = 150 * time.Millisecond
	t.Cleanup(func() { updateCheckComponentTimeout = old })

	st, err := CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("one hung component must not fail the round: %v", err)
	}
	if !strings.Contains(st.Core.Error, "deadline") && !strings.Contains(st.Core.Error, "timeout") {
		t.Fatalf("core error = %q, want context deadline exceeded", st.Core.Error)
	}
	if st.CLI.Error != "" || st.Panel.Error != "" {
		t.Fatalf("other components must complete: cli=%+v panel=%+v", st.CLI, st.Panel)
	}
}

// TestUpdateCheckRoundSettingsGate 测试 4：settings 关闭时调度闸门短路（零 API 查询）。
func TestUpdateCheckRoundSettingsGate(t *testing.T) {
	f := newUpdatesFixture(t)
	pointVersion(t, "v0.5.0-m3f4")
	seedCoreBin(t, f.home, "v1.19.34")
	seedPanelInstall(t, f.home, fakePanelIndexHTML, &panelSidecar{Tag: f.panelTag}) // 三仓都会被查询
	notified := pointNotifier(t)
	off := false
	settings := store.DefaultSettings()
	settings.UpdateCheckEnabled = &off
	if err := store.SaveSettings(f.home, settings); err != nil {
		t.Fatal(err)
	}

	if err := updateCheckRound(context.Background(), f.home); err != nil {
		t.Fatalf("updateCheckRound disabled: %v", err)
	}
	if f.hits["tradewind"]+f.hits["mihomo"]+f.hits["metacubexd"] != 0 {
		t.Fatalf("disabled gate must not query; hits = %v", f.hits)
	}

	// 开启 + 到期 → 查询发生且走通知路径（内核可更新 → 一条通知）
	if err := store.SaveSettings(f.home, store.DefaultSettings()); err != nil {
		t.Fatal(err)
	}
	if err := updateCheckRound(context.Background(), f.home); err != nil {
		t.Fatalf("updateCheckRound enabled: %v", err)
	}
	if f.hits["tradewind"] == 0 || f.hits["mihomo"] == 0 || f.hits["metacubexd"] == 0 {
		t.Fatalf("enabled round must query all three repos; hits = %v", f.hits)
	}
	if len(*notified) != 1 || !strings.Contains((*notified)[0], "内核 v1.19.99") {
		t.Fatalf("scheduled round must notify once for the core update; got %v", *notified)
	}
}

// TestCheckAllUpdatesJSONLineStripsNotifiedTag 测试 9（投影剥离）：update check
// --json 输出 view 投影——错误折进组件 error 字段，notified_tag 簿记不外泄。
func TestCheckAllUpdatesJSONLineStripsNotifiedTag(t *testing.T) {
	f := newUpdatesFixture(t)
	pointVersion(t, "v0.5.0-m3f4")
	seedCoreBin(t, f.home, "v1.19.34")
	seedPanelInstall(t, f.home, fakePanelIndexHTML, &panelSidecar{Tag: "v1.270.0"})
	writeTokenFile(t, f.home, "ghs_probe_ok_token")

	line := CheckAllUpdatesJSONLine(context.Background(), f.home)
	if strings.ContainsAny(line, "\n") {
		t.Fatalf("json line must be single-line: %q", line)
	}
	var decoded updatesCheckJSON
	if err := json.Unmarshal([]byte(line), &decoded); err != nil {
		t.Fatalf("decode: %v (%q)", err, line)
	}
	if strings.Contains(line, "notified_tag") {
		t.Fatalf("view must strip notified_tag bookkeeping: %s", line)
	}
	if !decoded.Panel.Available || decoded.Panel.Latest != f.panelTag {
		t.Fatalf("panel view = %+v, want available", decoded.Panel)
	}
	if decoded.CheckedAt == 0 {
		t.Fatalf("checked_at missing: %s", line)
	}
}

// TestCheckAllUpdatesAllFailuresRetrySoon 评审 P3：全组件失败 → 组件 error 落盘
// （供展示）但 CheckedAt 置 0——闸门见 0 下个 30min tick 即重试（瞬断不被 24h
// 压制）；恢复后 ≥1 组件成功 → CheckedAt 正常落。
func TestCheckAllUpdatesAllFailuresRetrySoon(t *testing.T) {
	f := newUpdatesFixture(t)
	f.failAll = true
	pointVersion(t, "v0.5.0-m3f4")
	seedCoreBin(t, f.home, "v1.19.34")
	seedPanelInstall(t, f.home, fakePanelIndexHTML, &panelSidecar{Tag: f.panelTag})
	writeTokenFile(t, f.home, "ghs_probe_ok_token")

	st, err := CheckAllUpdates(context.Background(), f.home, false)
	if err == nil {
		t.Fatal("all-failed round must return an error")
	}
	persisted, loadErr := store.LoadState(f.home)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if persisted.Updates == nil {
		t.Fatal("all-failed round must still persist the updates section")
	}
	if persisted.Updates.CheckedAt != 0 {
		t.Fatalf("all-failed CheckedAt = %d, want 0 (gate retries next tick)", persisted.Updates.CheckedAt)
	}
	for _, comp := range []store.ComponentUpdate{persisted.Updates.CLI, persisted.Updates.Core, persisted.Updates.Panel} {
		if comp.Error == "" {
			t.Fatalf("component error must persist for display: %+v", persisted.Updates)
		}
	}
	// 闸门语义：CheckedAt=0 → dueForUpdateCheck 立即为真（下个 30min tick 重试）
	if !dueForUpdateCheck(&persisted, time.Now()) {
		t.Fatal("gate must treat CheckedAt=0 as due (transient outage must not suppress 24h)")
	}

	// 恢复：≥1 组件成功 → CheckedAt 正常落（24h 压制恢复）
	f.failAll = false
	st, err = CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("recovered round: %v", err)
	}
	persisted, _ = store.LoadState(f.home)
	if persisted.Updates.CheckedAt == 0 {
		t.Fatal("partial-success round must stamp CheckedAt")
	}
	if persisted.Updates.CheckedAt != st.CheckedAt {
		t.Fatalf("persisted CheckedAt = %d, want %d", persisted.Updates.CheckedAt, st.CheckedAt)
	}
}

// TestCheckAllUpdatesPanelStaleSidecarRequiresUIDir 评审 P3（对称守卫）：
// sidecar.tag == latest 但 uiDirReady=false 的存量残态不得报「已是最新」——
// ui 整体被删 → error「面板未安装」；index.html 残缺 → error「面板版本不可识别」；
// 仅 uiDirReady 且 tag 相等才 available=false。
func TestCheckAllUpdatesPanelStaleSidecarRequiresUIDir(t *testing.T) {
	f := newUpdatesFixture(t)
	pointVersion(t, f.cliTag)
	seedCoreBin(t, f.home, f.coreTag)
	writeTokenFile(t, f.home, "ghs_probe_ok_token")

	// 基线：sidecar 追平 + ui 完好 → 已最新（无 error）
	seedPanelInstall(t, f.home, fakePanelIndexHTML, &panelSidecar{Tag: f.panelTag, AppVersion: "1.277.1"})
	st, err := CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	if st.Panel.Available || st.Panel.Error != "" {
		t.Fatalf("panel = %+v, want up-to-date with ready ui", st.Panel)
	}

	// ui 目录整体被删 → error「面板未安装」（不再是 available=false）
	if err := os.RemoveAll(f.home.UIDir()); err != nil {
		t.Fatal(err)
	}
	st, err = CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("ui removed: %v", err)
	}
	if !strings.Contains(st.Panel.Error, "面板未安装") {
		t.Fatalf("panel = %+v, want 面板未安装 (stale sidecar, ui gone)", st.Panel)
	}

	// index.html 残缺（目录在）→ error「面板版本不可识别」
	seedPanelInstall(t, f.home, "<html>broken</html>", &panelSidecar{Tag: f.panelTag})
	if err := os.Remove(filepath.Join(f.home.UIDir(), "index.html")); err != nil {
		t.Fatal(err)
	}
	st, err = CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("index removed: %v", err)
	}
	if !strings.Contains(st.Panel.Error, "面板版本不可识别") {
		t.Fatalf("panel = %+v, want 面板版本不可识别 (stale sidecar, index gone)", st.Panel)
	}
	if st.Panel.Available {
		t.Fatal("stale-sidecar broken-install must not report available=true either")
	}
}

// TestCheckAllUpdatesPanelUnparseableIndex 检查侧（测试 7 独立断言一）：
// ui/index.html 在但无 appVersion 且无 sidecar → 组件记「面板版本不可识别」
// 而非 available=true；CLI/内核两组件不受牵连。
func TestCheckAllUpdatesPanelUnparseableIndex(t *testing.T) {
	f := newUpdatesFixture(t)
	pointVersion(t, "v0.5.0-m3f4")
	seedCoreBin(t, f.home, "v1.19.34")
	seedPanelInstall(t, f.home, "<html>broken dist</html>", nil)
	writeTokenFile(t, f.home, "ghs_probe_ok_token")

	st, err := CheckAllUpdates(context.Background(), f.home, false)
	if err != nil {
		t.Fatalf("CheckAllUpdates: %v", err)
	}
	if !strings.Contains(st.Panel.Error, "面板版本不可识别") {
		t.Fatalf("panel = %+v, want unrecognizable-version error", st.Panel)
	}
	if st.Panel.Available {
		t.Fatal("broken install must not report available=true")
	}
	if st.CLI.Error != "" || st.Core.Error != "" {
		t.Fatalf("other components must be unaffected: cli=%+v core=%+v", st.CLI, st.Core)
	}
}
