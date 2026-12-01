package app

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/chaojimaimi/tradewind/internal/panel"
	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
	"github.com/chaojimaimi/tradewind/internal/sysproxy"
)

// panelServer 持有网关的 http.Server 与监听器，供 start 生命周期管理。
type panelServer struct {
	srv *http.Server
	ln  net.Listener
}

// startGateway 启动面板网关（仅绑定 127.0.0.1），返回入口 URL。
// 降级哲学（M1-plan §5.2）：panel_enabled=false / ui/ 缺失 / 端口被占 → 打印警告
// 返回 (nil, "", nil)，start 继续运行；token 生成失败等数据目录错误 → 显式失败。
func startGateway(home paths.Home, settings store.Settings) (*panelServer, string, error) {
	if !settings.PanelEnabled {
		fmt.Println("panel: disabled (panel_enabled=false)")
		return nil, "", nil
	}
	if !uiDirReady(home) {
		fmt.Printf("panel: ui/ missing at %s, gateway disabled\n", home.UIDir())
		return nil, "", nil
	}
	token, err := panel.EnsurePanelToken(home)
	if err != nil {
		return nil, "", err
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", settings.GatewayPort))
	if err != nil {
		fmt.Printf("panel: port %d unavailable (%v), gateway disabled\n", settings.GatewayPort, err)
		return nil, "", nil
	}
	gw := panel.NewGateway(panel.Config{
		Port:  settings.GatewayPort,
		UIDir: home.UIDir(),
		Token: token,
		// 上游按本会话形态分流（批⑥b §4.3 F22）：TUN → 服务代理入口；用户态 →
		// <data_dir>/core.sock。WHY 看 settings 不看 state：网关在 postHandshake
		// 写状态之前就起来了，照 state 取会拿到上一会话的形态
		SockPath: startFormSockPath(home, settings),
		Secret:   store.ReadSecret(home),
		// /pac 实时合成源（批④ §3.2）：每请求重读 settings——mixed_port/bypass
		// 变更即反映；LoadSettings/Validate 失败 → 网关 503（不兜底输出）
		PACSource: func() (int, []string, error) {
			s, err := store.LoadSettings(home)
			if err != nil {
				return 0, nil, err
			}
			return s.MixedPort, sysproxy.EffectiveBypass(s.BypassDomains), nil
		},
	})
	ps := &panelServer{srv: &http.Server{Handler: gw}, ln: ln}
	go func() {
		// Serve 在 Close 时返回 ErrServerClosed——网关停止路径不视为错误
		_ = ps.srv.Serve(ps.ln)
	}()
	return ps, fmt.Sprintf("http://127.0.0.1:%d/ui/%s/", settings.GatewayPort, token), nil
}

// close 停止网关。WHY Close 而非 Shutdown：浏览器 WS 长连接会让 Shutdown 一直等待
// （需 ctx 超时兜底）；此刻内核即将停止，长连接已无意义，立即断开是正确语义。
func (p *panelServer) close() {
	_ = p.srv.Close()
}

// uiDirReady 校验 metacubexd 落位形态：index.html 位于 ui/ 直下（M1-plan §1.3）。
func uiDirReady(home paths.Home) bool {
	info, err := os.Stat(filepath.Join(home.UIDir(), "index.html"))
	return err == nil && !info.IsDir()
}

// PanelEntryURL 前置校验并返回凭据入口 URL（`panel` 与 `panel --url` 共用）。
// 网关降级场景（panel_enabled=false / ui 缺失 / 未运行）明确 fatal（M1-plan §5.2）。
// WHY ensure：网关可达时 token 必已存在，正常走只读路径；异常缺失时补齐以自愈。
// 入口端口用运行端口（批⑨ P1-2 runningGatewayPort）：改 gateway_port 未重启期间
// 仍在监听的是旧端口，给新端口 URL = 死链。
func PanelEntryURL(home paths.Home) (string, error) {
	settings, err := store.LoadSettings(home)
	if err != nil {
		return "", err
	}
	if !settings.PanelEnabled {
		return "", errors.New("app: panel disabled by settings (panel_enabled=false)")
	}
	if !uiDirReady(home) {
		return "", fmt.Errorf("app: panel ui missing at %s (install metacubexd dist there)", home.UIDir())
	}
	gwPort := runningGatewayPort(home, settings)
	if !gatewayReachable(gwPort) {
		return "", errors.New("app: panel gateway not reachable; run `tradewind start` first")
	}
	token := panel.ReadPanelToken(home)
	if token == "" {
		token, err = panel.EnsurePanelToken(home)
		if err != nil {
			return "", err
		}
	}
	// WHY nonce（v0.4.14，Safari 白屏 7 轮排查终章）：Safari 对「与本机既有页面完全
	// 同 URL」的新导航会直接复用 page cache 快照——2026-11-19 实测入口流 25s 网关
	// 零请求而 Safari 已持有旧 index 文档（冻结的白屏坏页被原样端出）。nonce 使每次
	// "网页面板"点击都是全新 URL，强制真实网络导航。服务端 302 语义不受影响
	// （isTokenEntry 只消费 Path）；nonce 非凭据，token 语义不变。
	return fmt.Sprintf("http://127.0.0.1:%d/ui/%s/?nonce=%d", gwPort, token, time.Now().UnixNano()), nil
}

// Panel 编排 `tradewind panel`：前置校验 → 打印凭据入口 URL → open 打开浏览器。
func Panel(home paths.Home) error {
	url, err := PanelEntryURL(home)
	if err != nil {
		return err
	}
	fmt.Println(url)
	if err := exec.Command("open", url).Run(); err != nil {
		return fmt.Errorf("app: open browser: %w", err)
	}
	return nil
}

// PanelURLOnly 编排 `tradewind panel --url`：仅打印入口 URL 不开浏览器
// （壳"网页面板"按钮复用，M2-plan §2.5）。
func PanelURLOnly(home paths.Home) error {
	url, err := PanelEntryURL(home)
	if err != nil {
		return err
	}
	fmt.Println(url)
	return nil
}

// gatewayReachable 探测网关端口是否有监听者（1s 超时）。var 缝隙（runMihomoCheck
// 同款）：单测注入——真探测会与本机端口占用环境耦合（守卫分支测试钉死可注入）。
var gatewayReachable = func(port int) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// gatewayPortFor 按已加载的 state 取「当前会话实际监听的网关端口」（批⑨ P1-2）：
// state 有记录用记录；0（刚 cleanup 的启动期 / 旧守护写的 state / 未运行 / 单元夹具）
// 回退 settings.gateway_port——与批⑨前逐位一致。批⑪ P9 起 status 链路持有 state
// 快照直接调本函数（免重复 LoadState）；LoadState 失败的一方传零值 state，0 回退
// 与旧「读失败回退 settings」语义逐位一致。
func gatewayPortFor(st store.State, settings store.Settings) int {
	if st.GatewayPort > 0 {
		return st.GatewayPort
	}
	return settings.GatewayPort
}

// runningGatewayPort 供未持有 state 的调用点（自行 LoadState）。
func runningGatewayPort(home paths.Home, settings store.Settings) int {
	st, err := store.LoadState(home)
	if err != nil {
		return settings.GatewayPort
	}
	return gatewayPortFor(st, settings)
}
