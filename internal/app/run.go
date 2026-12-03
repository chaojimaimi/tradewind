package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/chaojimaimi/tradewind/internal/core"
	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// StartOptions 是 start 子命令的行为开关。
type StartOptions struct {
	// ApplySysProxy 为 false 时不触碰系统代理（冒烟/开发场景的隔离手段）
	ApplySysProxy bool
}

// daemonLockWait 是 start 进程侧持久化段取 mutation.lock 的有界等待上限
// （= AcquireMutationLock 的 mutationWait 35s；变量缝供测试缩短验证取锁失败策略）。
var daemonLockWait = mutationWait

// acquireDaemonLock 是 start 进程侧（postHandshake 持久化段 / cleanupResidues /
// 两条关停序列持久化段）的 mutation.lock 获取 helper，= AcquireMutationLock 的
// 有界等待（daemonLockWait，默认 35s）。
// 禁嵌套规则（批⑩ F2/R1）：flock 嵌套语义 = LOCK_NB + 100ms 轮询 → 35s 自旋后
// 假报 busy（TryAcquireMutationLock 则立即 ErrMutationBusy）。因此锁只在调用层加、
// 被调函数保持无锁：已持锁路径（CLI 编排 subs/use/update/add/settings/enhance、
// watcher tick 的 TryAcquire、调度轮 autoUpdateRound、tunOnWith/tunOffWith 锁区、
// saveUpdatesState）绝不再进本 helper，也不得调用会取锁的函数。
func acquireDaemonLock(home paths.Home) (*MutationLock, error) {
	return acquireMutationLockFor(home, daemonLockWait)
}

// acquireDaemonLockWarn 取锁失败（35s 超时/打开失败）→ 打印警告并返回 nil——调用方
// 无锁继续执行持久化段。硬性策略（batch10-plan §2.1 v1.2）：持久化段的还原/清理
// 绝不因取锁失败而跳过（无锁继续与批⑩前行为等价，不劣化），绝不 return。
func acquireDaemonLockWarn(home paths.Home) *MutationLock {
	lock, err := acquireDaemonLock(home)
	if err != nil {
		fmt.Printf("warning: proceeding without mutation lock: %v\n", err)
		return nil
	}
	return lock
}

// startBackgroundLoops 拉起 start 的两个后台尽力而为环（调度器 + 代理守护）并返回
// 统一收敛闭包（批⑩ c2：watcher+scheduler 双收敛）。闭包先取消调度 ctx 并等待
// 调度轮退出（取消使在途 fetch 的 HTTP 即断、round 快速收尾——R14），再收敛守护；
// 信号 / giveup / ctx.Done 三条关停路径经 waitLoop 既有参数共用本闭包，两条关停
// 序列（shutdownSequence/shutdownSequenceTun）函数体零改动。
func startBackgroundLoops(ctx context.Context, home paths.Home) func() {
	schedulerCtx, cancelScheduler := context.WithCancel(ctx)
	var schedulerWG sync.WaitGroup
	startScheduler(schedulerCtx, home, &schedulerWG)
	watcherCtx, cancelWatcher := context.WithCancel(ctx)
	var watcherWG sync.WaitGroup
	startWatcher(watcherCtx, home, &watcherWG)
	return func() {
		cancelScheduler()
		schedulerWG.Wait()
		cancelWatcher()
		watcherWG.Wait()
	}
}

// Run 执行 start 全流程（M0-plan §5.1），阻塞至信号或内核彻底失活。
// 返回 nil 表示信号触发的优雅退出或幂等命中"已在运行"（v0.4.12）；返回错误表示失败
// （内核 3 次重启耗尽等），两种路径都已完成完整还原（系统代理/内核/状态文件）。
func Run(ctx context.Context, home paths.Home, opts StartOptions) error {
	if err := home.Ensure(); err != nil {
		return err
	}
	lock, err := LockPIDFile(home)
	if err != nil {
		// v0.4.12 幂等语义：活实例持 flock 锁 = "已在运行"这一目标态已达成，视为成功。
		// WHY launchd agent 是 KeepAlive={SuccessfulExit:false}（crash-restart）语义：壳侧
		// 主开关 detached spawn 抢先持锁后，agent 的重试撞锁 exit(1) 会触发无限 crash-
		// restart 节流循环（autostart.go 注释预言的坑，2026-11-19 真机日志实证：21ms
		// 生命周期每 10s 重试）。幂等 exit 0 让 launchd 视为成功、停止重试；壳侧
		// startCoreDetached 的有界轮询照常拿到 running=true，语义无损。
		// flock 是内核托管锁（进程死锁自动释放），冲突必然意味着活实例，无陈锁误判。
		// 审查 P2（2026-11-19）：仅对冲突类别幂等——pidfile 打开失败等必须照常报错，
		// 否则假报"已运行"会让 launchd 永久停止拉起（静默下线）。
		if errors.Is(err, ErrInstanceRunning) {
			fmt.Println("already running: another tradewind instance holds the lock; nothing to do")
			return nil
		}
		return err
	}
	defer lock.Release()
	if err := cleanupResidues(home); err != nil {
		return err
	}
	secret, err := store.EnsureSecret(home)
	if err != nil {
		return err
	}
	if err := core.VerifyBinary(home.Bin(), home.Sidecar()); err != nil {
		return err
	}
	// settings 前移（批⑥ §2.1 分流 1）：TUN 判据在 startCore 之前——此时无内核
	// 在跑、无系统代理改动，失败直接返回无需还原
	settings, err := store.LoadSettings(home)
	if err != nil {
		return err
	}
	tun := settings.TunEnabled
	var mgr *core.Manager
	rootPID := 0
	if tun {
		// §2.1 sysproxy 语义钉死：TUN 模式 spawn 恒不带 sysproxy（评审二轮 P3，
		// on/off 两侧统一）——postHandshake 不写 sysproxy，恢复由编排显式执行；
		// 手动 start 同样不隐式 apply（两套机制不并存）
		opts.ApplySysProxy = false
		rootPID, err = startCoreViaService(ctx, home, secret)
		if err != nil {
			return err
		}
	} else {
		mgr, err = startCore(home, secret)
		if err != nil {
			return err
		}
	}
	// 网关降级（disabled/ui 缺失/端口被占）→ (nil,"")：start 继续运行（M1-plan §5.2）
	gw, panelURL, err := startGateway(home, settings)
	if err != nil {
		_ = earlyFailureShutdown(home, mgr, tun)
		return err
	}
	generation, err := postHandshake(ctx, home, mgr, rootPID, opts, settings, panelURL)
	if err != nil {
		if gw != nil {
			gw.close()
		}
		return err
	}
	// 日志清理（启动时一次，M2-plan §2.4）+ 后台调度器（30min tick，M2-plan §2.2）
	// + 代理守护（30s tick，批④ §2.1）；三者失败均不阻断 start（尽力而为面）。
	// 收敛闭包（批⑩ c2 扩展为 watcher+scheduler 双收敛）：waitLoop 两条关停路径的
	// fullShutdown 都发生在 waitLoop 返回之前——先收敛调度器与守护（在途调度轮经
	// ctx 取消快速收尾、释放 mutation.lock）再还原，杜绝后台环与关停持久化段交错。
	if err := cleanupLogs(home); err != nil {
		fmt.Printf("log cleanup: %v\n", err)
	}
	converge := startBackgroundLoops(ctx, home)
	err = waitLoop(ctx, home, mgr, generation, tun, converge)
	if gw != nil {
		gw.close()
	}
	return err
}

// earlyFailureShutdown start 早期失败收敛（TUN 分流）：用户态走既有 fullShutdown；
// TUN 形态 mgr 为 nil，追加服务 stop 收敛 root core——start 进程死亡后 root core
// 不能无人托管（无人轮询健康、无人收敛）。
func earlyFailureShutdown(home paths.Home, mgr *core.Manager, tun bool) error {
	if tun {
		if err := tunStopServiceCore(); err != nil {
			fmt.Printf("warning: tun service stop after early failure: %v\n", err)
		}
	}
	return fullShutdown(home, mgr, 0)
}

// postHandshake 完成握手后的步骤 7/8：系统代理写入 + desired=running + ready 输出
// （M1：ready 行追加 panel 入口 URL；M2：generation 自增并返回本实例代际，M2-plan §2.3）。
// PAC 形态 + 网关降级（批④ §3.3 评审二轮 P2-3）：跳过系统代理写入并显著警告
// "PAC 未生效"，不 fail start——fail-start 会把网关降级升级为整机失败，违反 F4
// 降级哲学；其余写入失败照旧收敛（写入半途失败不留半应用态）。
// TUN 分流（批⑥ §2.1）：mgr 为 nil，PID 记服务 status 返回的 root pid（tunPID）；
// CoreState.Tun 显式写入（§3.4 写入点钉死——遗漏则分流判据永假）。
func postHandshake(ctx context.Context, home paths.Home, mgr *core.Manager, tunPID int, opts StartOptions, settings store.Settings, panelURL string) (int, error) {
	if opts.ApplySysProxy {
		if _, err := applySysProxy(home, settings.MixedPort, formFromSettings(settings)); err != nil {
			if errors.Is(err, errPACGatewayUnreachable) {
				fmt.Println("warning: PAC 未生效（网关降级）——系统代理未写入；检查 panel_enabled/ui 后重启 Tradewind")
			} else {
				_ = earlyFailureShutdown(home, mgr, settings.TunEnabled)
				return 0, err
			}
		} else {
			noteSysProxyApply() // grace 起点：watcher 30s 内不判抢改（防自家 Apply 误报）
		}
	}
	// 批⑩ P2-7b 锁段（收窄）：applySysProxy 成功返回之后的 Load→改→SaveState 段持
	// mutation.lock（与持锁调度轮 autoUpdateRound 的 SaveState 构成丢更新对）。上方
	// applySysProxy 失败/PAC 降级分支天然在锁段开始之前，无需处置。段内失败分支
	// 分写：先显式 Release 再 earlyFailureShutdown——禁 defer（early-return 路径持锁
	// 进 fullShutdown，其持久化段再取锁 = 同进程嵌套 → LOCK_NB+轮询 35s 自旋假 busy）。
	lock := acquireDaemonLockWarn(home)
	st, err := store.LoadState(home)
	if err != nil {
		if lock != nil {
			lock.Release()
		}
		_ = earlyFailureShutdown(home, mgr, settings.TunEnabled)
		return 0, err
	}
	generation := st.Core.Generation + 1
	pid := tunPID
	if !settings.TunEnabled && mgr != nil {
		pid = mgr.PID()
	}
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: pid, Generation: generation, Tun: settings.TunEnabled}
	// last_form 随同一次 SaveState 落盘（批⑥b §4.8）——跨形态接力的判定键。放顶层
	// 不放 core：markStopped 整体重建 core 会清掉它；顶层跨停机、跨重启都在。
	st.LastForm = formName(settings.TunEnabled)
	// gateway_port 运行时簿记（批⑨ P1-2）：记本会话实际在监听的端口，panelURL 空
	// = startGateway 三态降级之一（run.go :83 已在此之前）→ 记 0。WHY：settings
	// 的 gateway_port 改后要重启才生效，watcher/PAC 重放/面板入口必须用仍在监听
	// 的端口（gatewayPortFor/runningGatewayPort），不能读「下次才生效」的配置值
	gwPort := settings.GatewayPort
	if panelURL == "" {
		gwPort = 0
	}
	st.GatewayPort = gwPort
	// 批⑯ G3：!ApplySysProxy 分支不再强制写 applied=false（D4）。cleanupResidues
	// （:96，先于一切启动步骤）已把 applied=true 的残留还原并清零——无并发恢复时
	// 这里保留现值即空操作；强制清零唯一能改写的是并发编排刚恢复的意图：CLI 的
	// 恢复与新守护的 postHandshake 都要取 mutation lock，CLI 先抢到 → 恢复成功置
	// true → 守护随后取锁、LoadState、强制写回 false → 系统代理实际开着而 state
	// 说关 → 此后关停不再还原（代理指向死端口，M1「最大陷阱」）、下次用户态 start
	// 还会把自身的 127.0.0.1 当原值快照。保留现值：两种次序都收敛（F7）。
	// 边界（评审 P3）：以上「两种次序都收敛」以双方取到锁为前提——本函数经
	// acquireDaemonLockWarn 取锁，取锁失败时按既有硬策略无锁继续 Load→SaveState
	// （run.go 顶部 acquireDaemonLockWarn 注释），仍可能整体写回旧 st 覆盖并发写入
	// ——此为该既有策略的固有面（cleanupResidues/fullShutdown 同理），触发条件是
	// CLI 持锁跑 networksetup 期间守护等锁满 35s；本批不改该策略，仅登记。
	// opts.ApplySysProxy == true 分支不改：applySysProxy 自己管理 applied。
	if err := store.SaveState(home, st); err != nil {
		if lock != nil {
			lock.Release()
		}
		_ = earlyFailureShutdown(home, mgr, settings.TunEnabled)
		return 0, err
	}
	if lock != nil {
		lock.Release() // 持久化段收口：版本读取与 ready 打印无需持锁
	}
	version, _ := core.NewClient(startFormSockPath(home, settings), store.ReadSecret(home)).Version(ctx)
	ready := fmt.Sprintf("ready: core=%s pid=%d mixed=127.0.0.1:%d sysproxy=%v",
		version, pid, settings.MixedPort, opts.ApplySysProxy)
	if settings.TunEnabled {
		ready += " via=service"
	}
	if panelURL != "" {
		ready += " panel=" + panelURL
	}
	fmt.Println(ready)
	return generation, nil
}

// waitLoop 阻塞等待：SIGINT/SIGTERM → 优雅退出；内核 3 次重启耗尽 → 返回错误。
// giveup 回调内已完成完整还原（绝不把系统代理留在指向死端口的状态）。
// convergeWatcher（批④评审二轮 P1-2 挂点修正）：两条关停路径的 fullShutdown 都在
// waitLoop 返回之前执行——signal 分支（本 select 内）与 giveup 回调（Monitor 回调，
// 在监控 goroutine 上、waitLoop 仍阻塞、watcher 存活）都先收敛 watcher 再还原，
// 共用 shutdownSequence 同一收敛前置序。
// TUN 分流（批⑥ §2.1 分流 2）：tun=true → waitLoopTun（健康轮询替换 Monitor）。
func waitLoop(ctx context.Context, home paths.Home, mgr *core.Manager, generation int, tun bool, convergeWatcher func()) error {
	if tun {
		return waitLoopTun(ctx, home, generation, convergeWatcher)
	}
	monCh := make(chan error, 1)
	go func() {
		monCh <- mgr.Monitor(ctx, func(error) {
			_ = shutdownSequence(home, mgr, generation, convergeWatcher)
		})
	}()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	select {
	case sig := <-sigCh:
		fmt.Printf("\ncaught %s, shutting down...\n", sig)
		return shutdownSequence(home, mgr, generation, convergeWatcher)
	case err := <-monCh:
		return err
	}
}

// shutdownSequence 关停统一收敛前置序（批④评审二轮 P1-2）：先收敛 watcher
// （cancel+WaitGroup.Wait——在途 tick 完成后退出，此后零 tick）再 fullShutdown。
// 绝不把系统代理留在指向死端口的状态（M1 "最大陷阱"的守护侧收口）。
func shutdownSequence(home paths.Home, mgr *core.Manager, generation int, convergeWatcher func()) error {
	convergeWatcher()
	return fullShutdown(home, mgr, generation)
}
