// tun.go：TUN 模式切换编排（批⑥ §2.2）——`tradewind tun on|off|status`。
//
// 编排目标=翻转 settings.tun_enabled 且其余意图全部保持：切换前快照（sysproxy
// Applied）→ 杀旧 start（复用 stop 语义）→ detached spawn `start --no-sysproxy`
// （spawn 恒不带 sysproxy 语义，恢复由编排显式执行——两套机制不并存）→ 就绪判定
// → sysproxy 意图恢复。任一步失败 → 回滚四步（评审 P1-1 + 二轮 P1 闭环）。
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/service"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// 切换编排窗口（评审二轮 P2-b）：就绪 45s 覆盖服务端 15s 握手 + spawn/launchd
// 冷启动预算，与壳端 90s 档对齐防假阴性回滚；垂死等待 10s（二轮复核点②）。
// tunReadyWindow 用变量缝——单测缩短窗口（服务探针失败路径的 45s 轮询不可入测）。
var (
	tunReadyWindow         = 45 * time.Second
	tunStatusTimeout       = 5 * time.Second
	tunStopRequestTimeout  = 10 * time.Second // 服务 stop 含 5s StopGrace + SIGKILL
	tunStartRequestTimeout = 30 * time.Second // 服务 start 同步握手 15s + 余量
)

// tunDyingWindow kill 超时后的垂死等待上限（变量缝：测试缩短）。
var tunDyingWindow = 10 * time.Second

// spawnDetachedArgs detached spawn 底座缝隙（测试桩记录 argv——--no-sysproxy
// 契约断言；生产 Setpgid 脱管，父退出不牵连）。
var spawnDetachedArgs = func(exe string, args ...string) error {
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("app: detached start %s %v: %w", exe, args, err)
	}
	go func() { _ = cmd.Wait() }() // 回收子进程（不阻塞编排）
	return nil
}

// spawnTunStartDetached detached spawn `tradewind start --no-sysproxy`（§2.2 步 6，
// on/off 两侧统一——评审二轮 P3）。
func spawnTunStartDetached() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("app: resolve executable: %w", err)
	}
	return spawnDetachedArgs(exe, "start", "--no-sysproxy")
}

// TunOn 编排 `tradewind tun on`：持 mutation lock → 快照/幂等判定 → 前置检查
// （服务安装 + geoip）→ settings 翻转 → 收敛（§2.2 步 5-8）。
func TunOn(ctx context.Context, home paths.Home) error {
	return tunOnWith(ctx, home, productionTunEnv(home))
}

// TunOff 编排 `tradewind tun off`：对称收敛（settings 翻转 → 服务 stop 兜底 →
// 用户态 core 回归 → sysproxy 意图按切换前 Applied 恢复）。收敛手段，永远可用。
func TunOff(ctx context.Context, home paths.Home) error {
	return tunOffWith(ctx, home, productionTunEnv(home))
}

func tunOnWith(ctx context.Context, home paths.Home, env tunEnv) error {
	lock, err := AcquireMutationLock(home)
	if err != nil {
		return err
	}
	defer lock.Release()
	settings, preApplied, err := tunSnapshot(home)
	if err != nil {
		return err
	}
	preTun := settings.TunEnabled // 切换前值（幂等 fall-through 时 == true——回滚不得翻转）
	if settings.TunEnabled {
		// 幂等需实际形态探针（batch6 review P2-2）：仅 settings 说开不算——壳端
		// 90s SIGTERM 恰落在步 4 落盘后步 6 spawn 前的 kill 窗口时，重试会输出
		// "already enabled" 假成功而 TUN 全无。服务双探针（status pid>0 + /version）
		// 确认 root core 在跑才 no-op；探测失败 = 落入 converge 补收敛（绝不假成功）。
		if _, err := env.waitServiceCore(ctx, home); err == nil {
			fmt.Println("tun: already enabled; nothing to do") // 幂等（评审三轮 P3，防双发 bounce）
			return nil
		}
	}
	if err := tunPreflightOn(ctx, home, env); err != nil {
		return err
	}
	if err := saveTunEnabled(home, settings, true); err != nil {
		return err
	}
	return tunConverge(ctx, home, env, settings, preApplied, true, preTun)
}

func tunOffWith(ctx context.Context, home paths.Home, env tunEnv) error {
	lock, err := AcquireMutationLock(home)
	if err != nil {
		return err
	}
	defer lock.Release()
	settings, preApplied, err := tunSnapshot(home)
	if err != nil {
		return err
	}
	preTun := settings.TunEnabled // 切换前值（显式传参——同 P2-2 次生修正）
	if !settings.TunEnabled {
		// 幂等需实际形态探针（batch6 review P2-2，对称侧）：core 仍可达 = 漂移态
		// （kill 窗口/旧会话残留——配置说关但 core 在跑）→ 落入 converge 收敛；
		// 不可达才是目标态，no-op 返回（绝不无谓 spawn）。
		// 批⑥b §4.3：两条 socket 都探——settings 说关而核还在跑的漂移态，用户态
		// 与代理入口两种形态都可能是残留，任一可达都要落入收敛。
		secret := store.ReadSecret(home)
		if !coreReachableAt(home.SockFile(), secret) &&
			!coreReachableAt(formSockPath(true, home), secret) {
			fmt.Println("tun: already disabled; nothing to do") // 幂等（评审三轮 P3，防双发 bounce）
			return nil
		}
	}
	if err := saveTunEnabled(home, settings, false); err != nil {
		return err
	}
	return tunConverge(ctx, home, env, settings, preApplied, false, preTun)
}

// tunSnapshot 读取切换前形态（settings.tun_enabled + state.SysProxy.Applied）——
// 编排目标="翻转 tun_enabled 且其余意图全部保持"的判定基线。
func tunSnapshot(home paths.Home) (store.Settings, bool, error) {
	settings, err := store.LoadSettings(home)
	if err != nil {
		return store.Settings{}, false, err
	}
	st, err := store.LoadState(home)
	if err != nil {
		return store.Settings{}, false, err
	}
	return settings, st.SysProxy.Applied, nil
}

// saveTunEnabled 翻转 tun_enabled 落盘（Validate 经 SaveSettings；这是唯一写入
// 入口——settings set 白名单封死此键，防漂移态）。
func saveTunEnabled(home paths.Home, settings store.Settings, on bool) error {
	settings.TunEnabled = on
	return store.SaveSettings(home, settings)
}

// tunPrecheckConfig `tun on` 的归一化预检（批⑥b §4.4）：对"此刻按 TUN 形态合成
// 出来的配置"跑一次与服务端同一个纯函数。WHY 必须 tun=true：此刻 settings.tun_enabled
// 还是 false，照它合成得到的是非 TUN 形态；TUN 形态的合成器会在链末把 tun、dns 两
// 个块整体替换，合并槽里写在 dns 下的键根本到不了服务端——用非 TUN 形态预检会对
// 这些键假拒绝，并误导用户去删一个本不必删的合并槽。WHY 要预检：收敛流程里新 start
// 是 detached 进程，它被服务拒绝的原因用户看不到，只会等满 45s 看到一句 "TUN core
// not ready" 再回滚。预检与稍后服务端的真判定是同一个函数、同一份输入；两者之间
// 用户又改了配置的竞态由服务端兜底。
func tunPrecheckConfig(home paths.Home) error {
	secret, err := store.EnsureSecret(home)
	if err != nil {
		return err
	}
	out, warnings, err := synthesizeBytes(home, secret, true)
	if err != nil {
		// 合成本身失败：后面 start 也会失败，早失败省一次折腾
		return tunPrecheckError(err)
	}
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "warning:", w) // 与 Synthesize 同款告警行
	}
	if _, rej := service.NormalizeRuntime(out); rej != nil {
		var rejErr error = rej // *Rejection → error 才能被 %w 包裹
		return tunPrecheckError(rejErr)
	}
	return nil
}

// tunPrecheckError 预检失败的统一包装（合成本身失败与归一化拒绝同一个口径）。WHY
// 说"设置与状态"而不说"任何状态"：EnsureSecret 在全新安装上会顺手建好 secret 文件
// （引导产物，start 同样会建）——除此之外此刻什么都还没动。
func tunPrecheckError(err error) error {
	return fmt.Errorf("app: 当前配置不能用于 TUN 模式（TUN 未开启，未改动设置与状态），请修正后重试：%w", err)
}

// tunPreflightOn `tun on` 前置检查（§2.2 步 3 + §3.2）：归一化预检（批⑥b §4.4，
// 第一件事——别让用户为一个注定被拒的配置去输管理员密码）；服务未安装 → 提权安装；
// helper 或 root 内核副本 sha256 与当前不一致 → 提示走 reinstall（本命令不自动
// 重装，避免提权弹窗叠加）；服务不可达 → 在杀旧 start **之前**报错（真机 fold-in：
// 否则白折腾一次用户态 core 重启后才在服务 stop 处失败回滚）；geoip.metadb 缺失
// → 钉死来源下载，失败报错不半开 TUN。
func tunPreflightOn(ctx context.Context, home paths.Home, env tunEnv) error {
	if err := tunPrecheckConfig(home); err != nil {
		return err
	}
	if !env.serviceAnchorExists() {
		return tunInstallWith(home, env, false)
	}
	if !env.helperMatchesCurrent() {
		return errors.New("app: 服务二进制已陈旧（self-update 后），请先执行 `tradewind tun reinstall`")
	}
	if !env.coreMatchesCurrent(home) {
		return errors.New("app: 服务内核副本已陈旧（self-update --core 后），请先执行 `tradewind tun reinstall`")
	}
	if !env.serviceReachable() {
		return errors.New("app: 特权服务不可达（未启动或已崩溃），未改动任何状态；请执行 `tradewind tun status` 排查")
	}
	return env.ensureGeoip(ctx, home)
}

// tunConverge 切换收敛（§2.2 步 5-8）：杀旧 start（超时 → 垂死等待）→ 服务 stop
// 兜底收敛 root core（kill -9 场景旧 start 未及收敛；已起则停、未起 no-op）→
// detached spawn --no-sysproxy → 就绪判定 → sysproxy 意图恢复。任一步失败 → 回滚。
// off 路径的服务 stop 是尽力而为（逃生口，真机 fold-in 2）：服务不可达时没有可停的
// root core，warning 后继续收敛；on 路径不可达照旧回滚。
func tunConverge(ctx context.Context, home paths.Home, env tunEnv, settings store.Settings, preApplied, on, preTun bool) error {
	// preTun 显式传参（batch6 review P2-2 次生修正）：幂等 fall-through 时 preTun
	// == on（切换前即目标态、仅缺实际形态）——回滚必须按真实切换前值回写，旧的
	// "!on" 推导会把用户已开的 tun_enabled 翻成 false。
	if err := env.stopStart(home); err != nil {
		if !tunDyingWait(home) {
			// 旧 start 仍持 flock，继续 spawn 会撞幂等 exit 0——放弃并指引
			// （settings 回写一致、无漂移，仅缺手动 start 收敛）
			_ = saveTunEnabled(home, settings, preTun)
			return errors.New("app: 旧 start 进程未在超时+垂死窗口内退出，settings 已回写；请手动执行 `tradewind start` 收敛")
		}
		return tunRollback(ctx, home, env, settings, preApplied, preTun, false, "stop old start")
	}
	stopRootCore := tunStopCoreForward
	if !on {
		stopRootCore = tunStopCoreBestEffort
	}
	if err := stopRootCore(env); err != nil {
		return tunRollback(ctx, home, env, settings, preApplied, preTun, false, "service stop")
	}
	if err := env.spawnStart(); err != nil {
		return tunRollback(ctx, home, env, settings, preApplied, preTun, false, "spawn start")
	}
	pid, readyErr := tunWaitReady(ctx, home, env, on)
	if readyErr != nil {
		return tunRollback(ctx, home, env, settings, preApplied, preTun, true, "readiness")
	}
	if err := tunRestoreSysProxy(home, env, settings, preApplied); err != nil {
		// 第 5 处调用点（batch6 review 复评残留）：restore 失败路径同用 preTun——
		// fall-through × restore 失败交集下，"!on" 会让 tun on 把用户已开的 TUN
		// 静默翻关重拉用户态、tun off 重造"settings 说开、零进程"漂移态。
		return tunRollback(ctx, home, env, settings, preApplied, preTun, true, "sysproxy restore")
	}
	tunSuccessPrint(on, pid)
	return nil
}

// tunWaitReady 就绪判定（§2.2 步 7，窗口 45s）：on=轮询服务 status（pid>0 即服务
// 托管 root core——评审 P3：不用 CoreReachable 单判，旧用户态 core 尚存时会假
// 阳性）+ core.sock /version 双确认；off=委派 waitUserCore（root core 已服务 stop
// 收敛，可达即用户态新核）。返回 root pid（on）或 0（off）。
func tunWaitReady(ctx context.Context, home paths.Home, env tunEnv, on bool) (int, error) {
	if !on {
		if !env.waitUserCore(home, tunReadyWindow) {
			return 0, errors.New("app: user-mode core not ready within 45s")
		}
		return 0, nil
	}
	deadline := time.Now().Add(tunReadyWindow)
	for time.Now().Before(deadline) {
		if pid, err := env.waitServiceCore(ctx, home); err == nil && pid > 0 {
			return pid, nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return 0, errors.New("app: TUN core not ready within 45s")
}

// errTunRolledBack 成功回滚哨兵（批⑩ P2-2）：回滚成功 ≠ 切换成功——目标态未达成，
// CLI 必须退出非零（壳端 CoreBridge 显式丢弃 stderr，非零退出呈现为通用失败 toast，
// 不再假成功）。errors.Is(err, errTunRolledBack) 判定。
var errTunRolledBack = errors.New("tun: rolled back")

// tunRollback 回滚四步（评审 P1-1 + 二轮 P1 闭环版）：① settings 回写切换前值；
// ② 清理已产出物（步 6 spawn 的 start 存活 → stop 语义终止；服务 stop 收敛 root
// core——不可达=no-op 继续，三轮 P3）；③ 确认清理后按切换前形态重拉 + sysproxy
// 意图恢复；④ 任一步失败 → 手工指引（不静默）。
// step 是触发回滚的正向失败阶段（文案原因词）。成功回滚返回 errTunRolledBack 包装
// （批⑩ P2-2：绝不 return nil 假成功）。
func tunRollback(ctx context.Context, home paths.Home, env tunEnv, settings store.Settings, preApplied, preTun, spawned bool, step string) error {
	fmt.Println("tun: rolling back to previous state...")
	var errs []error
	if err := saveTunEnabled(home, settings, preTun); err != nil {
		errs = append(errs, err)
	}
	if spawned {
		// 不终止则重拉撞 ErrInstanceRunning 幂等 exit 0 静默失效，留下
		// "settings 说关、core 在跑"的漂移态（正是 §2.2 封死双入口要防的态）
		if err := env.stopStart(home); err != nil {
			errs = append(errs, fmt.Errorf("rollback: stop spawned start: %w", err))
		}
	}
	if err := tunStopCoreNoOp(env); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return tunRollbackGuidance("cleanup", errors.Join(errs...))
	}
	if err := env.spawnStart(); err != nil {
		return tunRollbackGuidance("respawn", err)
	}
	if err := tunWaitRollbackReady(ctx, home, env, preTun); err != nil {
		return tunRollbackGuidance("readiness", err)
	}
	if err := tunRestoreSysProxy(home, env, settings, preApplied); err != nil {
		return tunRollbackGuidance("sysproxy restore", err)
	}
	fmt.Printf("tun: rolled back (tun_enabled=%t)\n", preTun)
	// 批⑩ P2-2：回滚成功也绝不算切换成功——哨兵包装带回滚方向（preTun）与原因阶段
	return fmt.Errorf("app: tun 切换未完成，已回滚到切换前状态（tun_enabled=%t）（%s 阶段失败）: %w", preTun, step, errTunRolledBack)
}

// tunWaitRollbackReady 回滚重拉后的就绪判定：按切换前形态分流（preTun=true 即
// 回滚 tun off → 服务探针；false → 用户态 core.sock 轮询）。
func tunWaitRollbackReady(ctx context.Context, home paths.Home, env tunEnv, preTun bool) error {
	if preTun {
		_, err := tunWaitReady(ctx, home, env, true)
		return err
	}
	if !env.waitUserCore(home, tunReadyWindow) {
		return errors.New("app: user-mode core not ready after rollback respawn")
	}
	return nil
}

func tunRollbackGuidance(step string, cause error) error {
	return fmt.Errorf("app: tun 回滚在 %s 阶段失败: %v；请执行 `tradewind tun status` 或手动 `tradewind start` 收敛", step, cause)
}

// tunRestoreSysProxy sysproxy 意图恢复（§2.2 步 8）：切换前 Applied=true → 既有
// sysProxyOnWith 恢复写入（备份链复用；form 按 settings.PacMode 推导——切换不
// 改变用户意图）；false → 保持 off（无动作，绝不触碰 networksetup）。
func tunRestoreSysProxy(home paths.Home, env tunEnv, settings store.Settings, preApplied bool) error {
	if !preApplied {
		return nil
	}
	return sysProxyOnWith(home, settings.MixedPort, env.sysproxyRunner, formFromSettings(settings))
}

func tunSuccessPrint(on bool, pid int) {
	if on {
		fmt.Printf("tun: enabled, core pid=%d (root, via service)\n", pid)
	} else {
		fmt.Println("tun: disabled, user-mode core restored")
	}
}

// tunDyingWait kill 超时后的垂死等待：旧 start 已收 SIGTERM，有界再等窗口让其
// 退出（pidfile 消失 = graceful 退出尾步已释放 flock）；仍存活 → false（放弃）。
func tunDyingWait(home paths.Home) bool {
	deadline := time.Now().Add(tunDyingWindow)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(home.PIDFile()); errors.Is(err, os.ErrNotExist) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}
