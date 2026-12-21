package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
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

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/release"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// panelFixture 是面板升级链的假上游环境（metacubexd 仓 releases + octet-stream
// 资产端点；tgz 本体真实可解包）。F17 锚定：发布 tag 与 dist appVersion 独立可控。
type panelFixture struct {
	home       paths.Home
	server     *httptest.Server
	env        selfUpdateEnv
	mu         sync.Mutex
	requests   []string
	tag        string // 发布 tag（判定基线）
	appVersion string // dist 包内 appVersion（展示/sanity；默认落后 tag = F17 实测形态）
	withDigest bool
	digestOK   bool
	failRepo   bool
}

func newPanelFixture(t *testing.T) *panelFixture {
	t.Helper()
	f := &panelFixture{
		home:       paths.Home(t.TempDir()),
		tag:        "v1.278.0",
		appVersion: "1.277.1", // F17 实测：dist appVersion 落后发布 tag
		withDigest: true,
		digestOK:   true,
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.URL.Path)
		f.mu.Unlock()
		switch r.URL.Path {
		case "/repos/MetaCubeX/metacubexd/releases":
			if f.failRepo {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			tarball := buildPanelTgz(t, f.indexHTML())
			digest := ""
			if f.withDigest {
				digest = fmt.Sprintf(`,"digest":"sha256:%s"`, sha256Hex(tarball))
				if !f.digestOK {
					digest = fmt.Sprintf(`,"digest":"sha256:%s"`, strings.Repeat("0", 64))
				}
			}
			_, _ = w.Write([]byte(fmt.Sprintf(
				`[{"tag_name":%q,"draft":false,"prerelease":false,"assets":[{"id":7,"name":%q,"size":%d%s}]}]`,
				f.tag, panelAssetName, len(tarball), digest)))
		case "/repos/MetaCubeX/metacubexd/releases/assets/7":
			if r.Header.Get("Accept") != "application/octet-stream" {
				w.WriteHeader(http.StatusNotAcceptable)
				return
			}
			_, _ = w.Write(buildPanelTgz(t, f.indexHTML()))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.server.Close)
	f.env = selfUpdateEnv{
		newUpstreamClient: func() *release.Client {
			c := release.NewClient("", nil)
			c.APIBase = f.server.URL
			c.HTTP = f.server.Client()
			return c
		},
		progress: &strings.Builder{},
	}
	return f
}

// indexHTML 组装 dist index.html（appVersion 可控；"" = 无 appVersion 的残缺形态）。
func (f *panelFixture) indexHTML() string {
	if f.appVersion == "" {
		return "<html>dist without appVersion</html>"
	}
	return `<html><script>appVersion:"` + f.appVersion + `"</script></html>`
}

func (f *panelFixture) downloaded() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Contains(strings.Join(f.requests, ","), "/releases/assets/7")
}

// buildPanelTgz 打包面板 dist 假资产（显式 ./_nuxt/ 目录条目 + 扁平文件，F17 布局）。
func buildPanelTgz(t *testing.T, indexHTML string) []byte {
	t.Helper()
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	writeEntry := func(name string, typeflag byte, content string) {
		hdr := &tar.Header{Name: name, Typeflag: typeflag, Mode: 0o644, Size: int64(len(content))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if content != "" {
			if _, err := tw.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeEntry("./_nuxt/", tar.TypeDir, "")
	writeEntry("./index.html", tar.TypeReg, indexHTML)
	writeEntry("./_nuxt/entry.js", tar.TypeReg, "console.log(1)")
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

// readSidecarFor 断言辅助：读 sidecar。
func readSidecarFor(t *testing.T, home paths.Home) panelSidecar {
	t.Helper()
	sc, err := readPanelSidecar(home)
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	return sc
}

// TestSelfUpdatePanelFullFlowInstalls 测试 6 + 测试 7（ui 本不存在路径）：
// 下载→digest→解包→sanity→换目录→sidecar 全链；步 0/收尾清理 tgz 与 ui.new；
// 二次运行 sidecar.tag 相等且 uiDirReady → 早返回不再下载。
func TestSelfUpdatePanelFullFlowInstalls(t *testing.T) {
	f := newPanelFixture(t)
	// 预置 updates 快照（批⑱）：Panel 槽可更新 + 旧簿记 → 全链成功后就地刷新
	st0 := store.DefaultState()
	st0.Updates = &store.UpdatesState{
		CheckedAt: 1737500000,
		Panel:     store.ComponentUpdate{Current: "1.270.0", Latest: "v1.270.0", Available: true, NotifiedTag: "v1.270.0"},
	}
	if err := store.SaveState(f.home, st0); err != nil {
		t.Fatal(err)
	}
	tag, appVersion, err := SelfUpdatePanel(context.Background(), f.home, f.env)
	if err != nil {
		t.Fatalf("SelfUpdatePanel: %v", err)
	}
	if tag != f.tag || appVersion != f.appVersion {
		t.Fatalf("got (%s, %s), want (%s, %s)", tag, appVersion, f.tag, f.appVersion)
	}
	// 批⑱：Panel 槽就地刷新（Available=false、Current=app_version），簿记保留
	st, lerr := store.LoadState(f.home)
	if lerr != nil {
		t.Fatal(lerr)
	}
	if st.Updates == nil || st.Updates.Panel.Available || st.Updates.Panel.Current != f.appVersion {
		t.Fatalf("panel updates slot = %+v, want refreshed (available=false, current=%s)", st.Updates.Panel, f.appVersion)
	}
	if st.Updates.Panel.Latest != f.tag || st.Updates.Panel.Error != "" {
		t.Fatalf("panel updates slot = %+v, want latest=%s error cleared", st.Updates.Panel, f.tag)
	}
	if st.Updates.Panel.NotifiedTag != "v1.270.0" || st.Updates.CheckedAt != 1737500000 {
		t.Fatalf("bookkeeping must be preserved: %+v", st.Updates)
	}
	// ui/ 落位且内容是新版
	data, err := os.ReadFile(filepath.Join(f.home.UIDir(), "index.html"))
	if err != nil || string(data) != f.indexHTML() {
		t.Fatalf("ui/index.html = %q, err = %v", data, err)
	}
	if info, err := os.Stat(filepath.Join(f.home.UIDir(), "_nuxt")); err != nil || !info.IsDir() {
		t.Fatalf("_nuxt missing after install: %v", err)
	}
	// sidecar 落 home 层（<home>/ui.version），tag 与 app_version 分记（F17）
	sc := readSidecarFor(t, f.home)
	if sc.Tag != f.tag || sc.AppVersion != f.appVersion || sc.UpdatedAt == 0 {
		t.Fatalf("sidecar = %+v, want tag/app_version/updated_at", sc)
	}
	// 残留收敛：tgz 与 ui.new 必须消失
	for _, p := range []string{f.home.Join("ui-update.tgz"), f.home.Join("ui.new")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("residue %s must be cleaned: %v", p, err)
		}
	}

	// 二次运行：已是最新早返回（sidecar.tag 相等 且 uiDirReady）→ 零下载
	f.mu.Lock()
	f.requests = nil
	f.mu.Unlock()
	tag2, appVersion2, err := SelfUpdatePanel(context.Background(), f.home, f.env)
	if err != nil || tag2 != f.tag || appVersion2 != f.appVersion {
		t.Fatalf("early return: (%s, %s) err = %v", tag2, appVersion2, err)
	}
	if f.downloaded() {
		t.Fatal("up-to-date early return must not download the asset")
	}
	// 早退臂同样刷新 Panel 槽（幂等）
	st2, lerr := store.LoadState(f.home)
	if lerr != nil {
		t.Fatal(lerr)
	}
	if st2.Updates.Panel.Available || st2.Updates.Panel.Current != f.appVersion {
		t.Fatalf("early return must keep the slot refreshed: %+v", st2.Updates.Panel)
	}
}

// TestSelfUpdatePanelSwapsExistingKeepsUIOld ui 已存在 → 两段 rename 换目录，
// ui.old 保留旧版（恒一份）。
func TestSelfUpdatePanelSwapsExistingKeepsUIOld(t *testing.T) {
	f := newPanelFixture(t)
	oldIndex := "<html>old ui</html>"
	seedPanelInstall(t, f.home, oldIndex, &panelSidecar{Tag: "v1.270.0"})

	if _, _, err := SelfUpdatePanel(context.Background(), f.home, f.env); err != nil {
		t.Fatalf("SelfUpdatePanel: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(f.home.UIDir(), "index.html"))
	if err != nil || string(data) != f.indexHTML() {
		t.Fatalf("ui not swapped: %q, err = %v", data, err)
	}
	oldData, err := os.ReadFile(filepath.Join(f.home.Join("ui.old"), "index.html"))
	if err != nil || string(oldData) != oldIndex {
		t.Fatalf("ui.old = %q, err = %v, want previous ui preserved", oldData, err)
	}
	sc := readSidecarFor(t, f.home)
	if sc.Tag != f.tag {
		t.Fatalf("sidecar tag = %q, want %q", sc.Tag, f.tag)
	}
}

// TestSelfUpdatePanelRollbackWhenSecondRenameFails 测试 6（回滚注入）：第二段
// rename（ui.new → ui）失败 → ui.old 回滚回位，报错含「已回滚」，旧 ui 完好。
func TestSelfUpdatePanelRollbackWhenSecondRenameFails(t *testing.T) {
	f := newPanelFixture(t)
	oldIndex := "<html>old ui</html>"
	seedPanelInstall(t, f.home, oldIndex, nil)

	oldRename := osRename
	newDir := f.home.Join("ui.new")
	osRename = func(src, dst string) error {
		if src == newDir { // 仅第二段失败（第一段 ui → ui.old 放行）
			return fmt.Errorf("injected rename failure")
		}
		return oldRename(src, dst)
	}
	t.Cleanup(func() { osRename = oldRename })

	_, _, err := SelfUpdatePanel(context.Background(), f.home, f.env)
	if err == nil || !strings.Contains(err.Error(), "已回滚") {
		t.Fatalf("err = %v, want rollback error", err)
	}
	data, err := os.ReadFile(filepath.Join(f.home.UIDir(), "index.html"))
	if err != nil || string(data) != oldIndex {
		t.Fatalf("ui must be rolled back to previous content: %q, err = %v", data, err)
	}
	if _, err := os.Stat(f.home.Join("ui.old")); !os.IsNotExist(err) {
		t.Fatalf("ui.old must be consumed by rollback: %v", err)
	}
}

// TestSelfUpdatePanelStepZeroCleansResidues 测试 6（步 0）：stale ui-update.tgz 与
// ui.new 在上游定位失败中止时已被清理。
func TestSelfUpdatePanelStepZeroCleansResidues(t *testing.T) {
	f := newPanelFixture(t)
	f.failRepo = true
	if err := os.WriteFile(f.home.Join("ui-update.tgz"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.home.Join("ui.new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.home.Join("ui.new", "junk.html"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, _, err := SelfUpdatePanel(context.Background(), f.home, f.env); err == nil {
		t.Fatal("failing upstream must abort")
	}
	for _, p := range []string{f.home.Join("ui-update.tgz"), f.home.Join("ui.new")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("step 0 must clean residue %s: %v", p, err)
		}
	}
}

// TestSelfUpdatePanelDigestMismatchAborts digest 不符 → 中止零副作用（F3 同源语义）。
func TestSelfUpdatePanelDigestMismatchAborts(t *testing.T) {
	f := newPanelFixture(t)
	f.digestOK = false
	oldIndex := "<html>old ui</html>"
	seedPanelInstall(t, f.home, oldIndex, nil)

	_, _, err := SelfUpdatePanel(context.Background(), f.home, f.env)
	if err == nil || !strings.Contains(err.Error(), "digest 不符") {
		t.Fatalf("err = %v, want digest mismatch abort", err)
	}
	data, err := os.ReadFile(filepath.Join(f.home.UIDir(), "index.html"))
	if err != nil || string(data) != oldIndex {
		t.Fatal("digest abort must not touch the installed ui")
	}
	if _, err := os.Stat(f.home.UIVersionFile()); !os.IsNotExist(err) {
		t.Fatalf("digest abort must not write the sidecar: %v", err)
	}
}

// TestSelfUpdatePanelTagDiffersFromAppVersion 测试 7（F17 回归锚）：发布 tag ≠
// dist appVersion 场景照常成功，sidecar 记 tag（判定基线）与 app_version（展示）。
func TestSelfUpdatePanelTagDiffersFromAppVersion(t *testing.T) {
	f := newPanelFixture(t) // 默认即 tag v1.278.0 vs appVersion 1.277.1
	tag, appVersion, err := SelfUpdatePanel(context.Background(), f.home, f.env)
	if err != nil {
		t.Fatalf("tag≠appVersion must succeed: %v", err)
	}
	if tag != "v1.278.0" || appVersion != "1.277.1" {
		t.Fatalf("got (%s, %s), want (v1.278.0, 1.277.1)", tag, appVersion)
	}
	sc := readSidecarFor(t, f.home)
	if sc.Tag != "v1.278.0" {
		t.Fatalf("sidecar must record the release tag (not appVersion): %+v", sc)
	}
}

// TestSelfUpdatePanelSanityAbortZeroSideEffects 测试 7（升级侧独立断言）：下载解包
// 出的 ui.new/index.html 缺 appVersion → sanity 中止零副作用（与检查侧行为相反）。
func TestSelfUpdatePanelSanityAbortZeroSideEffects(t *testing.T) {
	f := newPanelFixture(t)
	f.appVersion = "" // 资产 index.html 无 appVersion
	oldIndex := "<html>old ui</html>"
	seedPanelInstall(t, f.home, oldIndex, nil)

	_, _, err := SelfUpdatePanel(context.Background(), f.home, f.env)
	if err == nil || !strings.Contains(err.Error(), "appVersion") {
		t.Fatalf("err = %v, want sanity abort", err)
	}
	data, err := os.ReadFile(filepath.Join(f.home.UIDir(), "index.html"))
	if err != nil || string(data) != oldIndex {
		t.Fatal("sanity abort must leave the installed ui untouched")
	}
	if _, err := os.Stat(f.home.UIVersionFile()); !os.IsNotExist(err) {
		t.Fatalf("sanity abort must not write the sidecar: %v", err)
	}
	// ui.new 与 tgz 收敛（零副作用）
	for _, p := range []string{f.home.Join("ui.new"), f.home.Join("ui-update.tgz")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("sanity abort must clean %s: %v", p, err)
		}
	}
}

// TestSelfUpdatePanelEarlyReturnRequiresUIDir 测试 7（早返回双条件）：sidecar.tag
// 相等但 ui/ 被删（存量残态）→ 不得早返回，走完整升级自愈。
func TestSelfUpdatePanelEarlyReturnRequiresUIDir(t *testing.T) {
	f := newPanelFixture(t)
	seedPanelInstall(t, f.home, f.indexHTML(), &panelSidecar{Tag: f.tag, AppVersion: f.appVersion})
	// ui/index.html 被删（目录仍在的残态同语义）：uiDirReady=false
	if err := os.Remove(filepath.Join(f.home.UIDir(), "index.html")); err != nil {
		t.Fatal(err)
	}

	tag, appVersion, err := SelfUpdatePanel(context.Background(), f.home, f.env)
	if err != nil {
		t.Fatalf("SelfUpdatePanel: %v", err)
	}
	if tag != f.tag || appVersion != f.appVersion {
		t.Fatalf("got (%s, %s)", tag, appVersion)
	}
	if !f.downloaded() {
		t.Fatal("sidecar-equal-but-ui-missing must NOT early-return; full upgrade expected")
	}
	if _, err := os.Stat(filepath.Join(f.home.UIDir(), "index.html")); err != nil {
		t.Fatalf("ui must be self-healed: %v", err)
	}
}

// TestPanelUpgradeNotBlockedByUnparseableIndex 检查侧配套（测试 7 独立断言一的
// 升级半边）：当前安装的 index.html 无 appVersion → checkPanelUpdate 记 error，
// 但 self-update --panel 不受阻（完整升级成功、sidecar 落地）。
func TestPanelUpgradeNotBlockedByUnparseableIndex(t *testing.T) {
	f := newPanelFixture(t)
	seedPanelInstall(t, f.home, "<html>broken dist</html>", nil)

	// 检查侧：残缺安装 → 组件 error（CheckAllUpdates 将其折进 panel.Error 字段）
	_, checkErr := checkPanelUpdate(context.Background(), f.home)
	if checkErr == nil || !strings.Contains(checkErr.Error(), "面板版本不可识别") {
		t.Fatalf("check err = %v, want unrecognizable-version error", checkErr)
	}
	// 升级侧：不受阻（sidecar 缺失 → 判定 latest != "" → 完整升级链全走通）
	tag, appVersion, err := SelfUpdatePanel(context.Background(), f.home, f.env)
	if err != nil {
		t.Fatalf("upgrade must not be blocked by broken install: %v", err)
	}
	if tag != f.tag || appVersion != f.appVersion {
		t.Fatalf("got (%s, %s)", tag, appVersion)
	}
	sc := readSidecarFor(t, f.home)
	if sc.Tag != f.tag {
		t.Fatalf("sidecar = %+v, want tag %q", sc, f.tag)
	}
}

// TestSelfUpdatePanelJSONLineErrorAndSuccess --json 契约（经注入 env 真正执行，
// 对齐 TestSelfUpdateJSONLineErrorAndSuccess 形态）：失败 → {"error":...} 单行；
// 成功 → {"ok":true,"updated_to":tag,"panel_version":appVersion} 单行；进度只进
// env.progress（生产为 stderr），不污染 stdout 单行契约。
func TestSelfUpdatePanelJSONLineErrorAndSuccess(t *testing.T) {
	// 失败：上游定位即败 → {"error":...} 单行（恒退出 0 契约）
	f := newPanelFixture(t)
	f.failRepo = true
	line := selfUpdatePanelJSONLine(context.Background(), f.home, f.env)
	if !strings.HasPrefix(line, `{"error":`) || strings.ContainsAny(line, "\n") {
		t.Fatalf("error line = %q, want single-line error object", line)
	}

	// 成功：假上游全链 → 单行 ok；进度只落注入 writer（stderr 缝），stdout 行保持纯净
	f2 := newPanelFixture(t)
	f2.home = f.home // 复用同一临时 home（失败轮已由步 0 清理残留，无副作用）
	line = selfUpdatePanelJSONLine(context.Background(), f2.home, f2.env)
	var decoded struct {
		OK           bool   `json:"ok"`
		UpdatedTo    string `json:"updated_to"`
		PanelVersion string `json:"panel_version"`
	}
	if err := json.Unmarshal([]byte(line), &decoded); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	if !decoded.OK || decoded.UpdatedTo != f2.tag || decoded.PanelVersion != f2.appVersion {
		t.Fatalf("decoded = %+v, line = %s", decoded, line)
	}
	if !strings.Contains(line, `"panel_version":"1.277.1"`) {
		t.Fatalf("panel_version field missing: %s", line)
	}
	progress := f2.env.progress.(*strings.Builder).String()
	if progress == "" {
		t.Fatal("progress writer (stderr seam) must carry the step output")
	}
}

// TestExtractPanelTarballRejectsEscapeEntries 路径穿越防御：绝对路径与 .. 条目
// 被拒绝（不落盘不中止），正常扁平/嵌套条目照常解包。
func TestExtractPanelTarballRejectsEscapeEntries(t *testing.T) {
	dest := t.TempDir()
	outDir := filepath.Join(dest, "out")
	// 绝对路径逃逸哨兵：指向 outDir 内的绝对路径条目（封闭可验证，IsAbs 拒绝）
	absEvil := filepath.Join(outDir, "evil-abs.txt")
	// 手工组一个含逃逸条目的 tgz
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	for _, e := range []struct {
		name    string
		typ     byte
		content string
	}{
		{absEvil, tar.TypeReg, "pwned"},
		{"../../evil.txt", tar.TypeReg, "pwned"},
		{"./index.html", tar.TypeReg, "<html>ok</html>"},
	} {
		hdr := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Size: int64(len(e.content))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.content)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	tarball := filepath.Join(dest, "evil.tgz")
	if err := os.WriteFile(tarball, raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractPanelTarball(tarball, outDir); err != nil {
		t.Fatalf("extractPanelTarball: %v", err)
	}
	if _, err := os.Stat(absEvil); !os.IsNotExist(err) {
		t.Fatal("absolute entry must be rejected")
	}
	if _, err := os.Stat(filepath.Join(dest, "evil.txt")); !os.IsNotExist(err) {
		t.Fatal("..-entry must not escape dest")
	}
	data, err := os.ReadFile(filepath.Join(outDir, "index.html"))
	if err != nil || string(data) != "<html>ok</html>" {
		t.Fatalf("benign entry must extract: %q, err = %v", data, err)
	}
}

// TestExtractPanelTarballWithoutDirEntries 评审 P3：tarball 省略显式目录条目
// （只有扁平文件路径）→ 父目录防御 MkdirAll 兜底，嵌套文件照常落位。
func TestExtractPanelTarballWithoutDirEntries(t *testing.T) {
	dest := t.TempDir()
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	for _, e := range []struct {
		name, content string
	}{
		{"./index.html", "<html>flat</html>"},
		{"./_nuxt/entry.js", "console.log(1)"},
		{"./_nuxt/deep/vendor.js", "module.exports=1"},
	} {
		hdr := &tar.Header{Name: e.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(e.content))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.content)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	tarball := filepath.Join(dest, "flat.tgz")
	if err := os.WriteFile(tarball, raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dest, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractPanelTarball(tarball, outDir); err != nil {
		t.Fatalf("extractPanelTarball without dir entries: %v", err)
	}
	for _, p := range []string{"index.html", "_nuxt/entry.js", "_nuxt/deep/vendor.js"} {
		if _, err := os.Stat(filepath.Join(outDir, p)); err != nil {
			t.Fatalf("%s must extract via parent-dir fallback: %v", p, err)
		}
	}
}
