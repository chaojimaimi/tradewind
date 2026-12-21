package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/release"
	"github.com/chaojimaimi/tradewind/internal/store"
	"github.com/chaojimaimi/tradewind/internal/version"
)

// updateCheckComponentTimeout 是单组件检查的独立 context 超时（批⑧ §2.2）。
// WHY 30s：单请求 60s × 直连失败代理重试最坏 ~120s，30s 闸门保证三组件串行
// 最坏 ~90s < 壳 120s 超时，且调度环不被网络黑洞拖死数分钟。var 缝隙：测试注入
// 短时限验证超时路径，不必等真实 30s。
var updateCheckComponentTimeout = 30 * time.Second

// appVersionRe 从 metacubexd dist 的 index.html 提取包内版本（F17 实测形态
// appVersion:"1.277.1"；仅展示与 sanity 用，判定一律 release tag）。
var appVersionRe = regexp.MustCompile(`appVersion:"([^"]+)"`)

// newUpstreamReleaseClient 构造无 token 上游客户端（mihomo/metacubexd 查询共用；
// WHY 无 token：避免把 tradewind release_token 发往第三方 repo 端点）。var 缝隙：
// 测试指向 httptest 假 API，生产为默认基址。
var newUpstreamReleaseClient = func(egress func() *http.Client) *release.Client {
	return release.NewClient("", egress)
}

// componentUpdateView 是展示投影（status --json updates 节与 update check --json）：
// 剥离 notified_tag——簿记属调度通道内部状态，不外泄（批⑧ §2.2）。
type componentUpdateView struct {
	Current   string `json:"current"`
	Latest    string `json:"latest,omitempty"`
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
}

// updatesCheckJSON 是 `update check --json` 的顶层结构（恒退出 0 契约：错误折进
// 组件 error 字段而非顶层 error——部分成功也要展示）。
type updatesCheckJSON struct {
	CheckedAt int64               `json:"checked_at"`
	CLI       componentUpdateView `json:"cli"`
	Core      componentUpdateView `json:"core"`
	Panel     componentUpdateView `json:"panel"`
}

// componentView 是 ComponentUpdate → 展示投影的剥离变换。
func componentView(c store.ComponentUpdate) componentUpdateView {
	return componentUpdateView{
		Current: c.Current, Latest: c.Latest,
		Available: c.Available, Error: c.Error,
	}
}

// projectUpdates 是 UpdatesState → JSON 投影（status --json updates 节共用）。
func projectUpdates(u *store.UpdatesState) updatesCheckJSON {
	return updatesCheckJSON{
		CheckedAt: u.CheckedAt,
		CLI:       componentView(u.CLI),
		Core:      componentView(u.Core),
		Panel:     componentView(u.Panel),
	}
}

// CheckAllUpdates 统一检查三组件（命令行/内核/面板，批⑧ §2.2）：
//   - 三组件各自独立 30s 超时，单组件失败记入该组件 error 不拦其余；全部失败才返回 error；
//   - notify=true（调度路径）：available 且 latest 与旧 notified_tag 不同 → 收集通知，
//     完成后该组件 notified_tag=latest（一次/版本去重）；
//   - notify=false（手动路径）：逐组件保留旧 notified_tag 原值——绝不置位也绝不清空
//     （通知专属调度通道，手动检查不能吞掉也不能触发通知）；
//   - 网络阶段不持锁；写结果时 AcquireMutationLock 内重 Load → 只覆盖 Updates 节 →
//     Save（与既有全量写点共存安全，F22）。
func CheckAllUpdates(ctx context.Context, home paths.Home, notify bool) (store.UpdatesState, error) {
	// 旧 state 只为 notified_tag 簿记与调度闸门服务；读失败按无簿记继续（检查仍执行）
	old, _ := store.LoadState(home)
	next := store.UpdatesState{CheckedAt: time.Now().Unix()}
	for i, check := range []func(context.Context, paths.Home) (store.ComponentUpdate, error){
		checkCLIUpdate, checkCoreUpdate, checkPanelUpdate,
	} {
		// 每组件独立 30s 超时（批⑧ §2.2）：单组件网络黑洞不拖死整轮
		//（三组件串行最坏 ~90s < 壳 120s 超时）
		cctx, cancel := context.WithTimeout(ctx, updateCheckComponentTimeout)
		comp, err := check(cctx, home)
		cancel()
		if err != nil {
			// 组件级失败折进该组件 error 字段（恒有结果，不拦其余组件）
			comp.Error = err.Error()
		}
		switch i {
		case 0:
			next.CLI = comp
		case 1:
			next.Core = comp
		case 2:
			next.Panel = comp
		}
	}
	applyNotifiedBookkeeping(&next, old.Updates, notify)
	// 全组件失败：组件 error 仍落盘（供展示），但 CheckedAt 置 0——调度闸门见 0
	// 即下个 30min tick 重试，网络瞬断不被 24h 压制（评审 P3）
	if allComponentsFailed(&next) {
		next.CheckedAt = 0
	}
	err := saveUpdatesState(home, &next)
	if err != nil {
		return next, err
	}
	if allComponentsFailed(&next) {
		return next, errors.New("app: 更新检查全部组件失败（见 state updates 节各组件 error）")
	}
	return next, nil
}

// applyNotifiedBookkeeping 通知去重簿记（批⑧ §2.2 P1 修订语义）：
// 新结果逐组件先携带旧 notified_tag 原值（手动路径到此为止——保留即正确）；
// notify=true 时 available 且 latest != 旧 tag → 收集并发一条系统通知，随后置位。
func applyNotifiedBookkeeping(new *store.UpdatesState, old *store.UpdatesState, notify bool) {
	comps := []*store.ComponentUpdate{&new.CLI, &new.Core, &new.Panel}
	var oldTags [3]string
	if old != nil {
		oldTags = [3]string{old.CLI.NotifiedTag, old.Core.NotifiedTag, old.Panel.NotifiedTag}
	}
	var parts []string
	for i, comp := range comps {
		comp.NotifiedTag = oldTags[i] // 手动路径（notify=false）：原值保留，绝不置位/清空
		if notify && comp.Available && comp.Latest != comp.NotifiedTag {
			parts = append(parts, fmt.Sprintf("%s %s", updateComponentLabel(i), comp.Latest))
			comp.NotifiedTag = comp.Latest // 通知后置位（通知失败也置位：dedup 记"已告知"）
		}
	}
	if len(parts) == 0 {
		return
	}
	if err := runNotifier("Tradewind", "有可用更新："+strings.Join(parts, "、")); err != nil {
		fmt.Printf("updatecheck: notify: %v\n", err) // best-effort，失败仅日志
	}
}

// updateComponentLabel 组件中文名（通知文案与 human 输出共用）。
func updateComponentLabel(i int) string {
	return [3]string{"命令行", "内核", "面板"}[i]
}

// allComponentsFailed 三组件全部失败判据（部分成功也要展示，错误折组件字段）。
func allComponentsFailed(new *store.UpdatesState) bool {
	return new.CLI.Error != "" && new.Core.Error != "" && new.Panel.Error != ""
}

// saveUpdatesState 持久化 updates 节：AcquireMutationLock 内重 Load → 只覆盖
// Updates 字段 → Save（锁内重 Load 防覆盖并发全量写点的其他字段，F22）。
func saveUpdatesState(home paths.Home, new *store.UpdatesState) error {
	lock, err := AcquireMutationLock(home)
	if err != nil {
		return err
	}
	defer lock.Release()
	st, err := store.LoadState(home)
	if err != nil {
		return err
	}
	st.Updates = new
	return store.SaveState(home, st)
}

// 批⑱：updates 快照槽位索引（与 CheckAllUpdates 的写入序 / updateComponentLabel
// 索引同源——self-update 三家族成功后就地刷新对应组件槽）。
const (
	updateSlotCLI   = 0
	updateSlotCore  = 1
	updateSlotPanel = 2
)

// refreshComponentAfterSelfUpdate self-update 成功后就地刷新单个组件的 updates 快照
// （不出网：latest 用本次编排已知的 tag；CheckedAt 与 notified_tag 簿记原值保留——
// 升级不构成一次检查，也绝不吞掉/触发通知。st.Updates 为 nil（从未检查过）→ 跳过。
// 失败由调用方降级为 warning：升级本身已成功。）
func refreshComponentAfterSelfUpdate(home paths.Home, slot int, current, latest string, available bool) error {
	lock, err := AcquireMutationLock(home)
	if err != nil {
		return err
	}
	defer lock.Release()
	st, err := store.LoadState(home)
	if err != nil {
		return err
	}
	if st.Updates == nil {
		return nil // 从未检查过：无快照可刷新（下次 update check 重建整节）
	}
	slots := []*store.ComponentUpdate{&st.Updates.CLI, &st.Updates.Core, &st.Updates.Panel}
	old := slots[slot].NotifiedTag // 簿记原值保留：升级不是一次检查，不得吞掉/触发通知
	// 经指针写回（重新绑定切片槽不会改到 st.Updates 的字段）
	*slots[slot] = store.ComponentUpdate{Current: current, Latest: latest, Available: available, NotifiedTag: old}
	return store.SaveState(home, st)
}

// refreshUpdatesSlotWarn 是 refreshComponentAfterSelfUpdate 的成功臂封装：失败
// 降级为 progress warning（升级本身已成功，快照刷新失败不推翻主线）。
func refreshUpdatesSlotWarn(home paths.Home, progress io.Writer, slot int, current, latest string) {
	if err := refreshComponentAfterSelfUpdate(home, slot, current, latest, false); err != nil {
		fmt.Fprintf(progress, "warning: 更新快照刷新失败（不影响升级结果）: %v\n", err)
	}
}

// checkCLIUpdate 命令行组件：current=version.Version（dev → 跳过记错，不出网）；
// latest=tradewind 仓 LatestRelease；判定 tag 不等（F1 同款，不猜 semver）。
func checkCLIUpdate(ctx context.Context, home paths.Home) (store.ComponentUpdate, error) {
	comp := store.ComponentUpdate{Current: version.Version}
	if version.Version == "dev" {
		return comp, errors.New("开发构建（dev），跳过命令行更新检查")
	}
	token, err := release.ReadToken(home)
	if err != nil {
		return comp, err
	}
	egress := func() *http.Client { return selfEgressClient(ctx, home) }
	client := newReleaseClient(token, egress)
	rel, err := client.LatestRelease(ctx)
	if err != nil {
		return comp, err
	}
	comp.Latest = rel.Tag
	comp.Available = rel.Tag != version.Version
	return comp, nil
}

// checkCoreUpdate 内核组件：current 看盘上二进制（bin/mihomo -v 首行，下次要跑的），
// 不看运行中；bin 缺失 → error「内核未安装」。latest=mihomo 上游（无 token 客户端）。
// 批⑱ 形态分流：TUN 形态（settings.tun_enabled）的检查口径跟随特权服务实际运行的
// root 内核副本（锚 core_bin）——否则换盘只更新用户侧副本时 available 恒真。锚缺失
// （漂移态）回落用户侧 bin（与 self-update TUN 分支的漂移口径一致）；锚在但回读
// 失败 → 显式报错不静默回落——TUN 形态下用户侧 bin 不是服务实际运行的那份。
func checkCoreUpdate(ctx context.Context, home paths.Home) (store.ComponentUpdate, error) {
	comp := store.ComponentUpdate{}
	if settingsTunEnabled(home) {
		if cfg, ok := loadTunAnchor(); ok {
			out, err := runBinaryVersionOutput(cfg.CoreBin, "-v")
			if err != nil {
				return comp, fmt.Errorf("root 内核副本版本回读失败: %w", err)
			}
			// 评审 P3-1（批⑱折入）：空回读同样显式报错不回落——与 rootCoreCopyVersion
			// 的「未知」口径对齐；静默回落用户侧会让 TUN 检查报最新而服务实跑旧 root 副本
			if comp.Current = extractCoreVersion(out); strings.TrimSpace(comp.Current) == "" {
				return comp, errors.New("root 内核副本版本回读失败: -v 输出无版本 token")
			}
		}
	}
	if comp.Current == "" {
		if _, err := os.Stat(home.Bin()); err != nil {
			return comp, errors.New("内核未安装")
		}
		out, err := runBinaryVersionOutput(home.Bin(), "-v")
		if err != nil {
			return comp, fmt.Errorf("内核版本回读失败: %w", err)
		}
		comp.Current = extractCoreVersion(out)
	}
	egress := func() *http.Client { return selfEgressClient(ctx, home) }
	client := newUpstreamReleaseClient(egress)
	rel, err := client.UpstreamLatestRelease(ctx)
	if err != nil {
		return comp, err
	}
	comp.Latest = rel.Tag
	comp.Available = rel.Tag != comp.Current
	return comp, nil
}

// checkPanelUpdate 面板组件（批⑧ §2.1）：判定与去重一律 release tag（F17：dist
// appVersion ≠ 发布 tag，绝不以 appVersion 判等）；current 取人类可读展示值。
//   - sidecar 在：current=app_version（缺则 tag），判定 latest != sidecar.tag；
//   - sidecar 缺 + index.html 可解析：available=true（无法证明同源，先提示一次，
//     升级一次后 sidecar 落地语义即精确）；
//   - ui 目录在但 index.html 缺失/不可解析 → error「面板版本不可识别」（非 available）；
//   - ui 目录不存在 → error「面板未安装」。
func checkPanelUpdate(ctx context.Context, home paths.Home) (store.ComponentUpdate, error) {
	comp := store.ComponentUpdate{}
	sc, scErr := readPanelSidecar(home)
	if scErr == nil {
		comp.Current = sc.Tag
		if sc.AppVersion != "" {
			comp.Current = sc.AppVersion // 展示口径：人类可读 appVersion（判定仍用 tag）
		}
	} else {
		// sidecar 缺失/损坏：读 index.html 供展示；读不出按残缺/未装分流报错
		current, parseErr := parseInstalledPanelVersion(home)
		if parseErr != nil {
			return comp, parseErr
		}
		comp.Current = current
	}
	egress := func() *http.Client { return selfEgressClient(ctx, home) }
	client := newUpstreamReleaseClient(egress)
	rel, err := client.RepoLatestRelease(ctx, release.PanelDistRepo)
	if err != nil {
		return comp, err
	}
	comp.Latest = rel.Tag
	// 判定基线：sidecar.tag（缺失时取不到 → 空串），绝不取 dist appVersion（F17）
	judgeTag := ""
	if scErr == nil {
		judgeTag = sc.Tag
	}
	comp.Available = rel.Tag != judgeTag
	// 对称守卫（评审 P3）：sidecar 说已最新但 uiDirReady=false 的存量残态不得报
	//「已是最新」——与升级链步 1 同款条件，复用 §2.1 残缺语义（ui 整体缺失 →
	//「面板未安装」；index.html 残缺 →「面板版本不可识别」），下轮升级链自愈
	if !comp.Available && !uiDirReady(home) {
		_, err := parseInstalledPanelVersion(home)
		return comp, err
	}
	return comp, nil
}

// parseInstalledPanelVersion 从 ui/index.html 解析包内版本（展示用）。
// ui 目录不存在 → 「面板未安装」；目录在但 index.html 缺失/空/不可解析 →
// 「面板版本不可识别」（残缺态报错而非 available=true，批⑧ §2.1）。
func parseInstalledPanelVersion(home paths.Home) (string, error) {
	if _, err := os.Stat(home.UIDir()); err != nil {
		return "", errors.New("面板未安装")
	}
	data, err := os.ReadFile(home.UIDir() + "/index.html")
	if err != nil || len(strings.TrimSpace(string(data))) == 0 {
		return "", errors.New("面板版本不可识别（ui 目录残缺，缺 index.html）")
	}
	m := appVersionRe.FindSubmatch(data)
	if m == nil {
		return "", errors.New("面板版本不可识别（index.html 无 appVersion）")
	}
	return string(m[1]), nil
}

// --- `update check` 输出面（--json 恒退出 0 契约 + human 逐组件一行）---

// CheckAllUpdatesJSONLine 是 `update check --json` 的最终输出行：投影剥离
// notified_tag，错误折进组件 error 字段（部分成功也要展示）。
func CheckAllUpdatesJSONLine(ctx context.Context, home paths.Home) string {
	st, err := CheckAllUpdates(ctx, home, false)
	if err != nil && st.CheckedAt == 0 {
		// 病理性早退（如锁不可得且无结果可展示）：退回顶层 error 单行
		return jsonErrorLine(err)
	}
	data, merr := json.Marshal(projectUpdates(&st))
	if merr != nil {
		return jsonErrorLine(merr)
	}
	return string(data)
}

// PrintUpdateCheckReport human 模式逐组件一行（`update check`）。
func PrintUpdateCheckReport(w io.Writer, st store.UpdatesState) {
	comps := [3]store.ComponentUpdate{st.CLI, st.Core, st.Panel}
	for i, comp := range comps {
		label := updateComponentLabel(i)
		switch {
		case comp.Error != "":
			fmt.Fprintf(w, "%s：检查失败（%s）\n", label, comp.Error)
		case comp.Available:
			fmt.Fprintf(w, "%s：%s → %s（可更新）\n", label, comp.Current, comp.Latest)
		default:
			fmt.Fprintf(w, "%s：%s（已是最新）\n", label, comp.Current)
		}
	}
	if st.CheckedAt == 0 {
		// 全组件失败轮 CheckedAt 置 0（评审 P3：闸门见 0 下轮重试）——展示层
		// 相应不打 1970 时间戳
		fmt.Fprintln(w, "上次检查：无（本轮全部组件失败，调度器下轮重试）")
		return
	}
	fmt.Fprintf(w, "上次检查：%s\n", time.Unix(st.CheckedAt, 0).Format("2006-01-02 15:04"))
}
