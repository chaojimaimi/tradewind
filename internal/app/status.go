package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/chaojimaimi/tradewind/internal/core"
	"github.com/chaojimaimi/tradewind/internal/panel"
	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// healthProbeTimeout 是 status 探测内核 /version 的超时。
const healthProbeTimeout = 2 * time.Second

// statusInputs 是单次 status 的盘面快照（批⑪ P9）：Status 一次读齐 state/settings/
// index，StatusReport 与 --json 投影全程复用——消灭同一命令内的重复 LoadState/
// LoadSettings/LoadIndex（原实现单次 status --json 最多读盘 8 次）。
type statusInputs struct {
	st       store.State
	settings store.Settings
	idx      store.Index
	hasSet   bool // settings 读成功（Status 读失败时 StatusReport 降级自读）
	hasIdx   bool // index 读成功
}

// Report 是 status 概览。Zero 值安全。
type Report struct {
	Desired     string
	PID         int
	CoreVersion string
	CoreHealthy bool
	SysProxy    string
	// SysProxyApplied/Services 供 --json 结构化输出（人读版见 SysProxy 字符串）
	SysProxyApplied  bool
	SysProxyServices int
	// 会话形态与守护事件（批④ §2.1）：Form 空=legacy manual；HijackEvents/LastRestore
	// 是代理守护的抢改事件计数与最近还原时间戳（壳 toast 数据源）
	SysProxyForm         string
	SysProxyHijackEvents int
	SysProxyLastRestore  int64
	Profile              string
	Traffic              string
	// inputs 是 Status 注入的盘面快照（批⑪ P9，未导出：不影响 JSON 与命名字面量
	// 构造）。nil=直构 Report（外部调用方/测试）→ StatusReport 降级自读盘。
	inputs *statusInputs
}

// ExitCode 供脚本判断（M0-plan §4）：0 正常 / 1 内核异常（desired=running 但不可达）。
func (r Report) ExitCode() int {
	if r.Desired == store.DesiredRunning && !r.CoreHealthy {
		return 1
	}
	return 0
}

// Status 汇总内核 / 系统代理 / 当前订阅概览。只读，不改任何状态。
func Status(home paths.Home) (Report, error) {
	st, err := store.LoadState(home)
	if err != nil {
		return Report{}, err
	}
	r := Report{
		Desired:              st.Core.Desired,
		PID:                  st.Core.PID,
		SysProxy:             map[bool]string{true: "applied", false: "not applied"}[st.SysProxy.Applied],
		SysProxyApplied:      st.SysProxy.Applied,
		SysProxyServices:     len(st.SysProxy.Services),
		SysProxyForm:         st.SysProxy.Form,
		SysProxyHijackEvents: st.SysProxy.HijackEvents,
		SysProxyLastRestore:  st.SysProxy.LastRestore,
	}
	// 批⑪ P9：state/settings/index 各读一次注入快照，--json 链路全程复用
	in := &statusInputs{st: st}
	if idx, err := store.LoadIndex(home); err == nil {
		in.idx, in.hasIdx = idx, true
	}
	if settings, err := store.LoadSettings(home); err == nil {
		in.settings, in.hasSet = settings, true
	}
	r.inputs = in
	if st.SysProxy.Applied {
		r.SysProxy = fmt.Sprintf("applied (%d services backed up)", len(st.SysProxy.Services))
	}
	r.CoreVersion, r.CoreHealthy = probeCoreWith(home, st)
	if in.hasIdx {
		r.Profile, r.Traffic = currentProfileFrom(in.idx)
	} else {
		r.Profile = "(index unreadable)"
	}
	return r, nil
}

// --- status --json（壳控制面唯一状态源，M2-plan §2.5）---

// statusCoreJSON 是 JSON 输出的 core 段。
type statusCoreJSON struct {
	Running bool   `json:"running"`
	PID     int    `json:"pid"`
	Version string `json:"version"`
}

// statusSysProxyJSON 是 JSON 输出的 sys_proxy 段。
// Form/HijackEvents/LastRestore 为批④新增（omitempty 对旧 state.json 零值缺键——
// 壳侧解码模型按可选处理，版本偏斜兼容）。
type statusSysProxyJSON struct {
	Applied      bool   `json:"applied"`
	Services     int    `json:"services"`
	Form         string `json:"form,omitempty"`
	HijackEvents int    `json:"hijack_events,omitempty"`
	LastRestore  int64  `json:"last_restore,omitempty"`
}

// statusProfileJSON 是 JSON 输出的 profile 段。
type statusProfileJSON struct {
	UID  string `json:"uid"`
	Name string `json:"name"`
}

// statusTunJSON 是 JSON 输出的 tun 段（批⑥ §4 三态数据源：enabled+running /
// enabled+服务异常 / disabled；popover TUN 行与设置页开关初值）。旧 CLI 缺键 →
// 壳侧解码模型按 nil 处理（version 偏斜兼容，Form/HijackEvents 同先例）。
type statusTunJSON struct {
	Enabled bool `json:"enabled"`
	Running bool `json:"running"`
}

// StatusJSON 是 `status --json` 的顶层结构：mode 提顶层，panel_url 是壳
// 数据面端口与 token 的唯一来源（免 YAML 解析）。降级时 panel_url 为空串，
// 壳据此显示"面板数据不可用"（M2-plan §5）。
type StatusJSON struct {
	Core     statusCoreJSON     `json:"core"`
	Mode     string             `json:"mode"`
	SysProxy statusSysProxyJSON `json:"sys_proxy"`
	Tun      statusTunJSON      `json:"tun"`
	Profile  statusProfileJSON  `json:"profile"`
	PanelURL string             `json:"panel_url"`
	// MixedPort 是壳系统代理副注的数据源（批⑪ S7）。旧 CLI 无此键 → 壳按
	// optional 解码（版本偏斜兼容）；0=未知（settings 不可得的极端态），壳侧
	// 必须 p > 0 才渲染地址。
	MixedPort int `json:"mixed_port"`
	// Updates 统一更新中心投影（批⑧）。指针 + omitempty：从未检查过（旧 state）
	// 不输出该节——旧 CLI 输出形态零回归基线；投影剥离 notified_tag 簿记。
	Updates *updatesCheckJSON `json:"updates,omitempty"`
}

// StatusReport 组装机器可读状态。只读：panel 凭据走只读访问器，
// 绝不因 status 而生成 token 文件；panel 不可用 → panel_url=""（非错误）。
// 批⑪ P9：state/settings/index 优先复用 Status 注入的 r.inputs 快照（非 nil 且
// hasSet/hasIdx）；无快照（Report{} 直构）降级自读盘，行为不变。
func StatusReport(home paths.Home, r Report) (StatusJSON, error) {
	var settings store.Settings
	if r.inputs != nil && r.inputs.hasSet {
		settings = r.inputs.settings
	} else {
		var err error
		settings, err = store.LoadSettings(home)
		if err != nil {
			return StatusJSON{}, err
		}
	}
	mode, err := currentModeFrom(settings)
	if err != nil {
		return StatusJSON{}, err
	}
	st := store.State{}
	if r.inputs != nil {
		st = r.inputs.st
	} else if loaded, err := store.LoadState(home); err == nil {
		st = loaded
	}
	out := StatusJSON{
		Core: statusCoreJSON{Running: r.CoreHealthy, PID: r.PID, Version: r.CoreVersion},
		Mode: mode,
		SysProxy: statusSysProxyJSON{
			Applied: r.SysProxyApplied, Services: r.SysProxyServices,
			Form: r.SysProxyForm, HijackEvents: r.SysProxyHijackEvents,
			LastRestore: r.SysProxyLastRestore,
		},
		MixedPort: settings.MixedPort,
	}
	// tun 三态（批⑥ §4）：Running 以 core.sock 健康为据（TUN 形态下即服务托管
	// root core；settings 说开但 sock 不可达 = 服务异常态，壳据此提示）
	out.Tun = statusTunJSON{Enabled: settings.TunEnabled, Running: settings.TunEnabled && r.CoreHealthy}
	// 批⑪ S7：mixed_port 透传（壳系统代理副注 127.0.0.1:<port> 的数据源）
	if r.inputs != nil && r.inputs.hasIdx {
		if item, ok := r.inputs.idx.CurrentItem(); ok {
			out.Profile = statusProfileJSON{UID: item.UID, Name: item.Name}
		}
	} else if idx, err := store.LoadIndex(home); err == nil {
		if item, ok := idx.CurrentItem(); ok {
			out.Profile = statusProfileJSON{UID: item.UID, Name: item.Name}
		}
	}
	// updates 投影（批⑧）：state 从未检查过（Updates=nil）→ 节整体缺省；
	// 读失败静默降级（status 只读如实上报，同 tun/index 先例）
	if st.Updates != nil {
		view := projectUpdates(st.Updates)
		out.Updates = &view
	}
	out.PanelURL = panelURLIfReachableWith(home, settings, st)
	return out, nil
}

// panelURLIfReachableWith 网关可达时返回入口 URL（含端口与 token），否则空串。
// 批⑪ P9：已持有 settings/state 的 status 链路复用本形态，不再各自重复 Load。
// WHY 静默降级：status 的职责是如实上报，panel 关闭不是 status 的错误。
// 端口用运行端口（批⑨ P1-2 runningGatewayPort）：壳数据面在改端口未重启期间
// 仍要拿「实际在监听」的旧端口，新端口要等重启后 postHandshake 记入 state。
func panelURLIfReachableWith(home paths.Home, settings store.Settings, st store.State) string {
	if !settings.PanelEnabled || !uiDirReady(home) {
		return ""
	}
	gwPort := gatewayPortFor(st, settings)
	if !gatewayReachable(gwPort) {
		return ""
	}
	token := panel.ReadPanelToken(home)
	if token == "" {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d/ui/%s/", gwPort, token)
}

// panelURLIfReachable 网关可达时返回入口 URL（无快照调用方的自读形态）。
func panelURLIfReachable(home paths.Home) string {
	settings, err := store.LoadSettings(home)
	if err != nil {
		return ""
	}
	st, err := store.LoadState(home)
	if err != nil {
		st = store.State{}
	}
	return panelURLIfReachableWith(home, settings, st)
}

// MarshalStatusJSON 序列化（缩进关闭，壳按 stdout 单行 JSON 解析）。
func MarshalStatusJSON(out StatusJSON) (string, error) {
	data, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("app: marshal status json: %w", err)
	}
	return string(data), nil
}

// probeCoreWith 按 state 快照的会话形态探测内核健康（批⑪ P9：status 链路复用
// 已读的 state，免 coreSockPath→coreInTunForm 再读一次盘）。
func probeCoreWith(home paths.Home, st store.State) (version string, healthy bool) {
	sock := formSockPath(st.Core.Tun, home)
	if _, err := os.Stat(sock); err != nil {
		return "", false
	}
	client := core.NewClient(sock, store.ReadSecret(home))
	ctx, cancel := context.WithTimeout(context.Background(), healthProbeTimeout)
	defer cancel()
	v, err := client.Version(ctx)
	if err != nil {
		return "", false
	}
	return v, true
}

// probeCore 经 unix socket 探测内核健康；sock 不存在或请求失败即不健康。
// 路径按当前会话形态分流（批⑥b §4.3：TUN 形态拨服务的代理入口）。
// 批⑪ P9：保留为无快照调用方（version.go VersionReport）的兜底形态。
func probeCore(home paths.Home) (version string, healthy bool) {
	st, err := store.LoadState(home)
	if err != nil {
		st = store.State{} // 读失败按非 TUN 形态（coreInTunForm 同口径）
	}
	return probeCoreWith(home, st)
}

// currentProfileFrom 从索引快照返回当前订阅与流量摘要行（批⑪ P9 拆纯函数）。
func currentProfileFrom(idx store.Index) (profile, traffic string) {
	item, ok := idx.CurrentItem()
	if !ok {
		return "(none)", ""
	}
	profile = fmt.Sprintf("%s (uid %s, %s, updated %s)",
		item.Name, item.UID, item.Type, time.Unix(item.Updated, 0).Format("2006-01-02 15:04"))
	if item.Extra.Total > 0 || item.Extra.Expire > 0 {
		traffic = fmt.Sprintf("up %s / down %s / total %s",
			humanBytes(item.Extra.Upload), humanBytes(item.Extra.Download), humanBytes(item.Extra.Total))
		if item.Extra.Expire > 0 {
			traffic += ", expire " + time.Unix(item.Extra.Expire, 0).Format("2006-01-02")
		}
	}
	return profile, traffic
}

// Print 输出 status 概览。
func (r Report) Print() {
	if r.CoreHealthy {
		fmt.Printf("core:      running (pid %d, %s)\n", r.PID, r.CoreVersion)
	} else {
		fmt.Printf("core:      not reachable (desired=%s)\n", r.Desired)
	}
	fmt.Printf("sys_proxy: %s\n", r.SysProxy)
	fmt.Printf("profile:   %s\n", r.Profile)
	if r.Traffic != "" {
		fmt.Printf("traffic:   %s\n", r.Traffic)
	}
}

// humanBytes 人类可读字节数。
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
