package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/chaojimaimi/tradewind/internal/core"
	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// reloadProbeTimeout 是 add/update 探测内核是否在跑的单次请求超时。
const reloadProbeTimeout = 2 * time.Second

// putConfigsTimeout 是 reloadIfRunning 热重载 PUT 的预算（20s，与 internal/core/api.go
// 的同名常量同值——core 侧未导出，此处镜像，两处改动须同步）。
// WHY 20s（批⑩ P2-10，F9）：旧值误用 2s 的 reloadProbeTimeout（探测档）——大配置
// 热重载 2s 必超时 → 不必要的降级重启（内核回收+重启）。reloadProbeTimeout 保留给
// 全部探测点（sockpath.go、reload.go 就绪轮询、selfupdate.go）。
const putConfigsTimeout = 20 * time.Second

// reloadCoreClient 是 reloadIfRunning 对内核客户端的最小接口面（仅 PutConfigs）。
type reloadCoreClient interface {
	PutConfigs(ctx context.Context, configPath string) error
}

// reloadNewClient 是 reloadIfRunning 的客户端构造缝（默认生产实现；测试注入记录
// deadline 的桩客户端断言 PUT 预算——批⑩ T12）。
var reloadNewClient = func(sockPath, secret string) reloadCoreClient {
	return core.NewClient(sockPath, secret)
}

// degradeWaitTimeout 降级重启后等待新内核就绪的窗口（覆盖 start 进程的 1s 首次退避）。
const degradeWaitTimeout = 15 * time.Second

// CoreReachable 探测内核是否在跑（sock 存在且 /version 可达）。只读。
// 按当前会话形态选 socket（批⑥b §4.3 F22）：TUN 形态拨服务的代理入口。
func CoreReachable(home paths.Home) bool {
	return coreReachableAt(coreSockPath(home), store.ReadSecret(home))
}

// ReloadIfRunning 内核运行中 → 重新合成 + PUT /configs?force=true 热重载；
// 未运行 → 仅落盘（调用方已完成），返回 nil。
// 热重载失败 → 降级重启：回收内核进程，由 start 进程的崩溃重启逻辑以新配置拉起
// （M0-plan §7.1 降级路径的最简形态）。
func ReloadIfRunning(ctx context.Context, home paths.Home) error {
	return ReloadIfRunningW(ctx, home, os.Stdout)
}

// ReloadIfRunningW 同 ReloadIfRunning，过程输出走注入 writer。WHY（批③ code-reviewer
// P1-1）：enhance set/clear --json 的单行 stdout 契约会被打进 reload.go 的既有
// fmt.Println 破坏（内核运行中 stdout 变两行，壳端解码失败=保存成功却报失败），
// enhance 编排传 progress（stderr）保持 stdout 纯净；其余调用点维持 stdout 不变。
func ReloadIfRunningW(ctx context.Context, home paths.Home, progress io.Writer) error {
	return reloadIfRunning(ctx, home, progress, true)
}

// ReloadIfRunningPreSynthesized 同 ReloadIfRunning，但跳过内部 Synthesize（仅 PUT/
// 降级）——调用方已显式合成（批④ P3-7 方向反转：bareCoreFallback/reloadAfterEnhance
// 的显式 Synthesize 是内核未运行分支唯一的 runtime.yaml 落盘点，F14；删显式合成=
// 未运行时 runtime.yaml 停留旧内容，故保留显式并收敛双实现到本变体）。
func ReloadIfRunningPreSynthesized(ctx context.Context, home paths.Home) error {
	return reloadIfRunning(ctx, home, os.Stdout, false)
}

// ReloadIfRunningPreSynthesizedW 同 ReloadIfRunningPreSynthesized，输出走注入 writer。
func ReloadIfRunningPreSynthesizedW(ctx context.Context, home paths.Home, progress io.Writer) error {
	return reloadIfRunning(ctx, home, progress, false)
}

// reloadIfRunning 内核运行中 → （可选合成）+ PUT /configs?force=true 热重载；
// 未运行 → 返回 nil（落盘由调用方负责）。热重载失败 → 降级重启：回收内核进程，
// 由 start 进程的崩溃重启逻辑以新配置拉起（M0-plan §7.1 降级路径的最简形态）。
func reloadIfRunning(ctx context.Context, home paths.Home, progress io.Writer, synthesize bool) error {
	// TUN 形态分流（批⑥b §4.4）：root 内核的原生 socket 用户域不可达，热重载改走
	// 服务 reload 动作（判据 state.Core.Tun + 锚存在性，与 degrade 分流同源）
	if coreInTunForm(home) && serviceConfigInstalled() {
		return reloadViaService(ctx, home, progress, synthesize)
	}
	if !CoreReachable(home) {
		return nil // 未运行：仅落盘
	}
	secret, err := store.EnsureSecret(home)
	if err != nil {
		return err
	}
	if synthesize {
		if err := Synthesize(home, secret); err != nil {
			return err
		}
	}
	client := reloadNewClient(home.SockFile(), secret)
	reloadCtx, cancel := context.WithTimeout(ctx, putConfigsTimeout)
	err = client.PutConfigs(reloadCtx, home.RuntimeFile())
	cancel()
	if err == nil {
		fmt.Fprintln(progress, "core hot-reloaded")
		return nil
	}
	fmt.Fprintf(progress, "hot reload failed (%v); degrading to core restart\n", err)
	return degradeRestartW(home, secret, progress)
}

// degradeRestart SIGTERM 内核并等待新内核就绪。
// 内核由持锁的 start 进程守护：它监测到退出后会以已更新的 runtime.yaml 重启。
// 若没有 start 进程（孤儿内核场景），等待会超时并明确报错建议手动 start。
func degradeRestart(home paths.Home, secret string) error {
	return degradeRestartW(home, secret, os.Stdout)
}

func degradeRestartW(home paths.Home, secret string, progress io.Writer) error {
	st, err := store.LoadState(home)
	if err != nil {
		return err
	}
	if st.Core.Tun {
		// TUN 形态降级分流（批⑥ §2.4）：root 内核用户态 SIGTERM 无效（F9）→
		// 服务 stop + 服务 start（generation+1），killProcessGracefully 仅用户态保留
		return degradeRestartTun(home, st, secret, progress)
	}
	if st.Core.PID <= 0 || !pidCommandIsCore(st.Core.PID, home) {
		return fmt.Errorf("app: no manageable core process; run `tradewind start` to apply")
	}
	if err := killProcessGracefully(st.Core.PID); err != nil {
		return fmt.Errorf("app: degrade restart: %w", err)
	}
	if waitCoreReady(home.SockFile(), secret, degradeWaitTimeout) {
		fmt.Fprintln(progress, "core restarted with new config")
		return nil
	}
	return errors.New("app: core did not come back after degrade restart; run `tradewind start`")
}

// degradeRestartTun TUN 形态降级重启：服务 stop → 服务 start（同代际——批⑫ B1）→
// /version 轮询就绪。服务不可达 → 显式报错指引（不静默半重启）。
//
// WHY 用同代际而不是 +1（批⑫ B1）：handleStop 已把服务 curGen 归零（server.go:401），
// 同代际可准入；而 +1 会让服务侧 curGen 超前 state 一代——此后正常 `tradewind start`
// 用 state.G+1 撞上 `<= curGen` 被拒（server.go:292-294），报错指引恰好是 start 本身，
// 形成「start 让你 start」的死循环。state 是代际唯一持久来源，必须与服务侧一致。
func degradeRestartTun(home paths.Home, st store.State, secret string, progress io.Writer) error {
	if !serviceConfigInstalled() {
		return errors.New("app: TUN core degrade needs the privileged service; run `tradewind tun status` or `tradewind tun reinstall`")
	}
	cl, err := tunNewClient(tunStartRequestTimeout)
	if err != nil {
		return err
	}
	if resp, err := cl.Stop(); err != nil {
		return fmt.Errorf("app: tun degrade stop: %w; run `tradewind tun status`", err)
	} else if !resp.OK {
		return fmt.Errorf("app: tun degrade stop refused: %s", resp.Error)
	}
	// 防御：running 会话的 state 代际至少为 1（postHandshake 写 st.G+1）；旧盘异常
	// 出现 0 时按 1 准入（start 要求 > curGen=0）。
	generation := st.Core.Generation
	if generation <= 0 {
		generation = 1
	}
	resp, err := cl.Start(generation)
	if err != nil {
		return fmt.Errorf("app: tun degrade start: %w; run `tradewind tun status`", err)
	}
	if !resp.OK {
		return fmt.Errorf("app: tun degrade start refused: %s", resp.Error)
	}
	if !waitCoreReady(formSockPath(true, home), secret, degradeWaitTimeout) {
		return errors.New("app: core did not come back after degrade restart; run `tradewind start`")
	}
	// best-effort 回写 PID（批⑫ B1）：调用方可能已持 mutation.lock（add/update/subs/
	// settings）→ TryAcquire 失败就跳过，与 onCoreSpawned 同款；代际已一致，PID 漂移
	// 不再构成死锁面，跳过只影响 cleanupResidues 的旧 pid 判活（旧 pid 已死，无碍）。
	if resp.PID > 0 {
		if lock, lerr := TryAcquireMutationLock(home); lerr == nil {
			if cur, serr := store.LoadState(home); serr == nil {
				cur.Core.PID = resp.PID
				if serr := store.SaveState(home, cur); serr != nil {
					fmt.Fprintf(progress, "warning: write degraded core pid: %v\n", serr)
				}
			}
			lock.Release()
		}
	}
	fmt.Fprintln(progress, "core restarted with new config")
	return nil
}

// waitCoreReady 轮询给定 socket 上的 /version 直到就绪或超时（批⑥b §4.3：路径由
// 调用方按会话形态给出——start 进程内按 settings、CLI 按 state）。
func waitCoreReady(sockPath, secret string, timeout time.Duration) bool {
	client := core.NewClient(sockPath, secret)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), reloadProbeTimeout)
		_, err := client.Version(ctx)
		cancel()
		if err == nil {
			return true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}
