package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/release"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// panelAssetName 是 metacubexd 发布资产正名（评审确认的发布形态；名字不符中止）。
const panelAssetName = "compressed-dist.tgz"

// panelSidecar 是 <home>/ui.version 的落盘形态。Tag 为判定/去重的唯一基线
// （F17：metacubexd 发布 tag ≠ dist 包内 appVersion）；AppVersion 仅供展示与 sanity。
type panelSidecar struct {
	Tag        string `json:"tag"`
	AppVersion string `json:"app_version,omitempty"`
	UpdatedAt  int64  `json:"updated_at,omitempty"`
}

// readPanelSidecar 读面板版本 sidecar；文件缺失/损坏统一按"无 sidecar"处理
// （判定无法证明同源 → 走完整升级路径自愈，Caller 以 err 判分支）。
func readPanelSidecar(home paths.Home) (panelSidecar, error) {
	var sc panelSidecar
	if err := store.ReadJSON(home.UIVersionFile(), &sc); err != nil {
		return panelSidecar{}, err
	}
	return sc, nil
}

// writePanelSidecar 原子落盘 sidecar（store.WriteJSON：temp+rename+0600）。
func writePanelSidecar(home paths.Home, sc panelSidecar) error {
	return store.WriteJSON(home.UIVersionFile(), sc)
}

// osRename 是 rename 缝隙（测试注入第二段 rename 失败以验证 ui.old 回滚路径）。
var osRename = os.Rename

// SelfUpdatePanel 编排 `tradewind self-update --panel`（批⑧ §2.5 七步）：
// 0 清残留 → 1 定位（早返回须 sidecar.tag 相等且 uiDirReady）→ 2 下载 → 3 digest
// 校验 → 4 解包 ui.new（路径穿越防御）→ 5 sanity（不做 tag==appVersion 判等，F17）
// → 6 两段 rename 换目录（失败回滚）→ 7 落 sidecar。返回 (tag, appVersion)。
func SelfUpdatePanel(ctx context.Context, home paths.Home, env selfUpdateEnv) (string, string, error) {
	// 步 0：清理残留（SIGTERM 中断的 defer 不执行——CoreBridge waitForExitOrKill
	// 会杀进程；ui.new/tgz 原设计靠下次运行清理，tgz 补同款）
	if err := cleanupPanelResidues(home); err != nil {
		return "", "", err
	}
	// 步 1：定位上游 latest + 资产
	client := env.newUpstreamClient()
	rel, err := client.RepoLatestRelease(ctx, release.PanelDistRepo)
	if err != nil {
		return "", "", err
	}
	asset, ok := rel.AssetByName(panelAssetName)
	if !ok {
		return "", "", fmt.Errorf("app: 上游 %s 缺资产 %s（名字不符中止）", rel.Tag, panelAssetName)
	}
	// 早返回「已是最新」= sidecar.tag 相等 且 ui/index.html 在——sidecar 在而 ui/
	// 被删的存量态不得误报已最新（不满足则继续完整升级，顺带自愈残缺态）
	if sc, scErr := readPanelSidecar(home); scErr == nil && sc.Tag == rel.Tag && uiDirReady(home) {
		fmt.Fprintf(env.progress, "面板已是最新（%s），nothing to do\n", rel.Tag)
		// 批⑱根因修复②：UpdatesState Panel 槽就地刷新（展示口径同检查侧：app_version
		// 优先，缺则 tag）
		refreshUpdatesSlotWarn(home, env.progress, updateSlotPanel, panelDisplayVersion(sc.AppVersion, rel.Tag), rel.Tag)
		return rel.Tag, sc.AppVersion, nil
	}
	// 步 2：下载到 <home>/ui-update.tgz（0600，defer 删除）
	tgz := home.Join("ui-update.tgz")
	defer os.Remove(tgz)
	fmt.Fprintf(env.progress, "downloading %s ...\n", panelAssetName)
	if err := downloadRepoAssetToFile(ctx, client, release.PanelDistRepo, asset, tgz); err != nil {
		return "", "", err
	}
	// 步 3：digest 校验（上游 assets[].digest 内联 sha256；缺失降级 TLS-only，F3 同源）
	if err := verifyUpstreamDigest(asset, tgz); err != nil {
		return "", "", err
	}
	// 步 4：解包到 ui.new（扁平布局 F17，兼容带顶层目录条目；穿越防御）
	newDir := home.Join("ui.new")
	if err := os.RemoveAll(newDir); err != nil {
		return "", "", fmt.Errorf("app: clean %s: %w", newDir, err)
	}
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		return "", "", fmt.Errorf("app: create %s: %w", newDir, err)
	}
	if err := extractPanelTarball(tgz, newDir); err != nil {
		_ = os.RemoveAll(newDir)
		return "", "", err
	}
	// 步 5：完整性 sanity（失败 → 清 ui.new 中止，零副作用）
	appVersion, err := panelSanity(newDir)
	if err != nil {
		_ = os.RemoveAll(newDir)
		return "", "", err
	}
	// 步 6-7：原子换目录 + 落 sidecar。锁段=swap+sidecar 落盘（批⑩ P2-3：防目录/
	// sidecar 瞬态错配，acquireDaemonLock 有界 35s）。WHY 收窄：锁只包秒级纯换盘
	// 文件操作——含 stop/拉回会与 start 侧关停锁构成跨进程锁序反转（R3，同
	// selfupdate_core.go 注）；段内失败分支先显式 Release 再返回（锁只在调用层加）。
	lock, err := acquireDaemonLock(home)
	if err != nil {
		return "", "", err
	}
	if err := swapPanelUIDir(home, newDir); err != nil {
		lock.Release()
		return "", "", err
	}
	sc := panelSidecar{Tag: rel.Tag, AppVersion: appVersion, UpdatedAt: time.Now().Unix()}
	if err := writePanelSidecar(home, sc); err != nil {
		lock.Release()
		return "", "", err
	}
	lock.Release()
	fmt.Fprintf(env.progress, "panel self-updated -> %s（sidecar 落 %s）\n", rel.Tag, home.UIVersionFile())
	// 批⑱根因修复②：UpdatesState Panel 槽就地刷新（app_version 为空则回退 tag）
	refreshUpdatesSlotWarn(home, env.progress, updateSlotPanel, panelDisplayVersion(appVersion, rel.Tag), rel.Tag)
	return rel.Tag, appVersion, nil
}

// panelDisplayVersion Panel 槽的展示口径（与 checkPanelUpdate 同源：app_version
// 优先——人类可读；dist 无 appVersion 时回退 release tag）。
func panelDisplayVersion(appVersion, tag string) string {
	if appVersion == "" {
		return tag
	}
	return appVersion
}

// cleanupPanelResidues 删除 stale tgz 与 ui.new（文件/目录形态均安全）。
func cleanupPanelResidues(home paths.Home) error {
	for _, path := range []string{home.Join("ui-update.tgz"), home.Join("ui.new")} {
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("app: clean residue %s: %w", path, err)
		}
	}
	return nil
}

// extractPanelTarball 解包 tgz 到 dest（批⑧ §2.5 步 4）：Clean 后相对 dest——拒绝
// 绝对路径与 `..`（路径穿越防御）；TypeReg 才写、TypeDir 建目录、其余（symlink/
// hardlink）跳过即排除；总字节上限复用包级 maxPayload。
func extractPanelTarball(tarball, dest string) error {
	f, err := os.Open(tarball)
	if err != nil {
		return fmt.Errorf("app: open %s: %w", tarball, err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("app: gunzip %s: %w", tarball, err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("app: read tar: %w", err)
		}
		name := filepath.Clean(hdr.Name)
		if filepath.IsAbs(hdr.Name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			continue // 拒绝逃逸条目（不解包也不中止：防御性排除）
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(filepath.Join(dest, name), 0o755); err != nil {
				return fmt.Errorf("app: mkdir %s: %w", hdr.Name, err)
			}
		case tar.TypeReg:
			if total+hdr.Size > maxPayload {
				return fmt.Errorf("app: tarball %s exceeds payload limit (%d bytes)", tarball, maxPayload)
			}
			if err := extractPanelFile(tr, hdr, filepath.Join(dest, name)); err != nil {
				return err
			}
			total += hdr.Size
		default:
			continue // symlink/hardlink 等一律排除（不落盘）
		}
	}
}

// extractPanelFile 写单个普通文件条目（0o644；短写校验）。OpenFile 前 MkdirAll
// 父目录（评审 P3）：tarball 省略显式目录条目时（如 _nuxt/entry.js）不再 ENOENT。
func extractPanelFile(tr *tar.Reader, hdr *tar.Header, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("app: mkdir %s: %w", filepath.Dir(dest), err)
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("app: create %s: %w", dest, err)
	}
	n, copyErr := io.Copy(out, io.LimitReader(tr, hdr.Size+1))
	closeErr := out.Close()
	if copyErr != nil {
		return fmt.Errorf("app: extract %s: %w", hdr.Name, copyErr)
	}
	if closeErr != nil {
		return closeErr
	}
	if n != hdr.Size {
		return fmt.Errorf("app: extract %s: short write", hdr.Name)
	}
	return nil
}

// panelSanity 完整性 sanity（批⑧ §2.5 步 5）：index.html 存在非空、appVersion 可
// 解析、_nuxt/ 目录存在。WHY 不做 tag==appVersion 判等：实测 dist appVersion 落后
// 发布 tag（F17），判等会永久性误杀升级。
func panelSanity(newDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(newDir, "index.html"))
	if err != nil {
		return "", fmt.Errorf("app: sanity: ui.new/index.html 缺失: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return "", errors.New("app: sanity: ui.new/index.html 为空，中止")
	}
	m := appVersionRe.FindSubmatch(data)
	if m == nil {
		return "", errors.New("app: sanity: index.html 无 appVersion，中止零副作用")
	}
	if info, err := os.Stat(filepath.Join(newDir, "_nuxt")); err != nil || !info.IsDir() {
		return "", errors.New("app: sanity: _nuxt/ 目录缺失，中止零副作用")
	}
	return string(m[1]), nil
}

// swapPanelUIDir 原子换目录（批⑧ §2.5 步 6）：ui 在 → ui.old（先清旧 ui.old，
// 恒只留一份）→ rename(ui, ui.old) → rename(ui.new, ui)；第二段失败 → rename
// (ui.old, ui) 回滚后报错。ui 原本不存在 → 直接 rename。
// WHY 容忍两 rename 间亚毫秒 404 窗口：网关每请求读盘（F9），浏览器重试即得。
func swapPanelUIDir(home paths.Home, newDir string) error {
	uiDir := home.UIDir()
	_, err := os.Stat(uiDir)
	switch {
	case err == nil:
		oldDir := home.Join("ui.old")
		if err := os.RemoveAll(oldDir); err != nil {
			return fmt.Errorf("app: clean %s: %w", oldDir, err)
		}
		if err := osRename(uiDir, oldDir); err != nil {
			return fmt.Errorf("app: stash old ui: %w", err)
		}
		if err := osRename(newDir, uiDir); err != nil {
			if rollErr := osRename(oldDir, uiDir); rollErr != nil {
				return fmt.Errorf("app: swap ui failed (%v) AND rollback failed (%v)", err, rollErr)
			}
			return fmt.Errorf("app: swap ui: %w（已回滚旧 ui）", err)
		}
	case errors.Is(err, os.ErrNotExist):
		if err := osRename(newDir, uiDir); err != nil {
			return fmt.Errorf("app: install ui: %w", err)
		}
	default:
		return fmt.Errorf("app: stat %s: %w", uiDir, err)
	}
	return nil
}

// --- --json 契约（红线 2：恒退出 0，stdout 仅最终一行；进度一律 stderr）---

// selfUpdatePanelOKJSON 是 `self-update --panel --json` 的成功输出。
type selfUpdatePanelOKJSON struct {
	OK           bool   `json:"ok"`
	UpdatedTo    string `json:"updated_to"`
	PanelVersion string `json:"panel_version"`
}

// SelfUpdatePanelJSONLine 是 `self-update --panel --json` 的最终输出行（生产编排：
// 进度走 stderr 不污染 stdout）。
func SelfUpdatePanelJSONLine(ctx context.Context, home paths.Home) string {
	return selfUpdatePanelJSONLine(ctx, home, ProductionEnv(ctx, home, os.Stderr))
}

// selfUpdatePanelJSONLine 是 --panel 流 JSON 行的可注入编排形态（测试以假 env 构造
// ——面板升级是破坏性编排，测试绝不可经 ProductionEnv 触碰真实上游）。
func selfUpdatePanelJSONLine(ctx context.Context, home paths.Home, env selfUpdateEnv) string {
	tag, appVersion, err := SelfUpdatePanel(ctx, home, env)
	if err != nil {
		return jsonErrorLine(err)
	}
	data, merr := json.Marshal(selfUpdatePanelOKJSON{OK: true, UpdatedTo: tag, PanelVersion: appVersion})
	if merr != nil {
		return jsonErrorLine(merr)
	}
	return string(data)
}
