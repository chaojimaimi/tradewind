// tun_reconverge.go：tun reinstall 失败兜底 + 会话重收敛家族（批⑯ G1/G2 自
// tun_install.go 整体平移——原文件加新代码会破 400 行软限；同包平移，各函数的
// 历史注释原样带走）。批⑯ 改动点：
//   - G1（D2）：recoverTunAfterFailedReinstall 的判据从「preStopped 记账」改为
//     「看状态」——pre-stop 已删。取消弹窗（errElevateCanceled）= 脚本一行未执行
//     = 零动作透传；其余失败先单次探针 tunSessionCoreHealthy：绿（失败发生在
//     bootout 之前，会话没被碰）→ 透传 cause；红（欠恢复）→ 既有重收敛。提权
//     超时臂（D9）先等 tunOrphanGrace 让孤儿 root 脚本收敛再探针——否则会读到
//     「脚本尚未走到 bootout」的假健康。
//   - G2（D5）：重收敛尾部按 `tun on` 锁段二同款恢复系统代理意图。意图快照在
//     stopStart 之前（TryAcquireMutationLock 非阻塞——断网窗口里绝不等待）、
//     恢复在 tunWaitReady 之后（acquireDaemonLockWarn 有界等待）。两个短锁段
//     均不嵌套、均不在 stopStart 期间持有——批⑭ T3 不变量（stopStart 缝内
//     TryAcquire 必成功）继续成立。
//   - 调用面约束：失败兜底与成功后的重收敛都只接 force（reinstall）——force=false
//     的调用点在 `tun on` 锁段一内（持 mutation lock），门控见 tunInstallWith。
//
// 批⑯-b：重收敛 stopStart 之后的两失败臂（spawnStart / tunWaitReady）在快照为
// true 时把「系统代理已随旧会话关闭」说出口——旧 start 一旦停掉，其关停序列已按
// 备份还原代理（applied→false），尾部恢复不会再跑，此前用户重试成功后代理仍是关
// 的且全程无一行提示；外层恢复失败臂追加「请重试 `tradewind tun reinstall`」
// （服务不在 launchd 时 `tun on` 的 preflight 走不通，reinstall 两种子场景都有效）。
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// recoverTunAfterFailedReinstall 批⑯ G1 reinstall 失败兜底：停核随 root 脚本的
// bootout 发生在授权之后，用户侧不再有 pre-stop 账本，判据改为「看状态」（D2）。
// reinstall 失败（提权被拒/超时、安装验证失败）→ 取消哨兵直接透传（脚本一行未
// 执行 = 不欠恢复，也不做任何探测/动作）；其余失败单次探针：会话仍健康 = 失败
// 发生在 bootout 之前 → 透传 cause 零动作；探针红 = 欠恢复 → 走既有
// tunReconvergeTunSession。settings 未开 TUN（无会话可恢复）或读失败（不臆测
// 意图）→ 同样透传。恢复走 reconverge（批⑮ D10 理由不变）：不经 `tun on` 的
// 陈旧闸门（helper 陈旧正是 reinstall 主场景）、不嵌套完整编排。恢复成功仍返回
// 非 nil（未完成是事实），失败合并两个错误（reconverge 的错误自带 `tun on` 指引）。
func recoverTunAfterFailedReinstall(home paths.Home, env tunEnv, cause error) error {
	// 取消 = 脚本一行未执行 = 不欠恢复，也不做任何探测/动作（「未执行任何更改」从此字面成立）
	if errors.Is(cause, errElevateCanceled) {
		return cause
	}
	settings, err := store.LoadSettings(home)
	if err != nil || !settings.TunEnabled {
		return cause
	}
	// ★ D9：超时 = osascript 被杀、root 脚本可能还在跑——先给它时间收敛，否则探针会读到
	// 「孤儿脚本尚未走到 bootout」的假健康。等待只在超时臂，且有留痕。
	if errors.Is(cause, errElevateTimeout) && tunOrphanGrace > 0 {
		fmt.Printf("tun: 提权执行超时，等待可能仍在运行的安装脚本结束（最长 %s）…\n", tunOrphanGrace)
		time.Sleep(tunOrphanGrace)
	}
	// 状态判据：会话仍健康 = 失败发生在 bootout 之前，透传 cause 零动作
	if tunSessionCoreHealthy(home, env) {
		fmt.Printf("warning: reinstall 未完成（%v）；TUN 会话未受影响\n", cause)
		return cause
	}
	fmt.Printf("warning: reinstall 未完成（%v）；正在恢复 TUN 会话…\n", cause)
	if err := tunReconvergeTunSession(home, env); err != nil {
		return fmt.Errorf("app: reinstall 未完成，TUN 会话恢复失败（root core 已停，网络可能中断）: %w；%v；请重试 `tradewind tun reinstall`", cause, err)
	}
	return fmt.Errorf("app: reinstall 未完成，TUN 会话已自动恢复（可重试 `tradewind tun reinstall`）: %w", cause)
}

// tunSessionCoreHealthy 单次服务就绪探针（status pid>0 + core.sock /version；生产
// 5s 档）——recoverTunAfterFailedReinstall 的「会话是否被碰过」判据，与
// tunWaitReady 的单步同源。
func tunSessionCoreHealthy(home paths.Home, env tunEnv) bool {
	pid, err := env.waitServiceCore(context.Background(), home)
	return err == nil && pid > 0
}

// tunReconvergeTunSession 重装后的 TUN 会话重收敛（真机 fold-in 2）：helper install
// 会 bootout 旧 daemon，root core 随之停下，而 start 进程的健康轮询只通知不自愈
// ——TUN 开启期间重装后会话就此断掉。settings 说 TUN 开 → 复用既有缝隙
// stopStart → spawnStart → waitServiceCore 把会话拉回来（不写 settings；批⑯ G2
// 之前「不碰 sysproxy」，此后见下方批⑯ 段）；未开启 → 无动作。任一步失败 → 报错
// 并给出恢复指引。
//
// 批⑬ C2：stopStart 失败不再立即放弃。2026-12-02 真机事故里旧 start（pid 53971）
// 被 SIGTERM 后 20s 窗口超时报错，实际数秒后自行退出、单独 `tun on` 即恢复——
// 超时 ≠ 存活，指引 `tun off && tun on` 过重多绕一步。现改为复检（D2：不嗅探
// 错误类型，超时/拒杀/损坏 pidfile 走同一「读 pidfile → 垂死窗口轮询 → 判定」）：
// 已退则留痕继续收敛，仍阻塞才报错。窗口复用 tunDyingWindow（D5）；判据用 pid
// 存活而非 tunDyingWait 的「pidfile 消失」信号（D7：旧 start 被硬杀且 pidfile
// 残留时后者会误判仍存活而放弃收敛）。不自动 fallback `tun on`（批⑬ D1）：失败
// 走显式指引而非嵌套完整编排（原「已持锁嵌套会撞锁」的理由随批⑭ c1-e 去锁失效，
// D1 裁决本身不变）。
//
// 批⑭ c1-e（D4）：整体去锁——本函数无持久化写点（不写 settings/state），spawn+
// waitReady 45s 轮询不该持锁；且批⑬ 版本持锁调 stopStart，与 start 侧关停序列取
// 同一把锁构成锁序反转（同 tun on/off 的 H1，批⑭ F4）。与并发切换编排的交错靠
// 调用方幂等判定兜底（stopStart 失败复检已由批⑬ C2 覆盖）。
//
// 批⑯ G2（D5）：尾部补系统代理意图恢复——旧 start 关停会按备份还原（applied→
// false），此前重收敛只拉会话不补代理，reinstall 后系统代理静默丢失。意图快照在
// stopStart 之前（tunSnapshotApplied，非阻塞取锁，锁忙按 false 处置并留警告），
// 恢复在 tunWaitReady 之后（tunRestoreSysProxyAfterReconverge，`tun on` 锁段二
// 同款短锁）。两个短锁段均在 stopStart 之外，批⑭ T3 不变量继续成立；恢复是
// best-effort——会话已就绪，恢复失败只警告、不推翻主线。
func tunReconvergeTunSession(home paths.Home, env tunEnv) error {
	settings, err := store.LoadSettings(home)
	if err != nil {
		return err
	}
	if !settings.TunEnabled {
		return nil
	}
	// ★ 快照系统代理意图：旧 start 关停会按备份还原（applied→false），恢复只能靠这份快照
	preApplied, snapErr := tunSnapshotApplied(home)
	if snapErr != nil {
		fmt.Printf("warning: 无法读取系统代理意图（%v）；重收敛后不自动重新应用，如需请执行 `tradewind sysproxy on`\n", snapErr)
	}
	const guidance = "请执行 `tradewind tun on` 恢复会话"
	if err := env.stopStart(home); err != nil {
		pid, blocking, readErr := oldStartStillBlocking(home, env)
		switch {
		case readErr != nil:
			// 读错误 fail-safe：不因读失败盲继续，视同旧 start 仍持 flock
			return fmt.Errorf("app: 重装后重收敛 TUN 会话失败（停止旧 start）: %v；pidfile 读取失败（%v），视同旧 start 仍在运行；%s", err, readErr, guidance)
		case blocking:
			return fmt.Errorf("app: 重装后重收敛 TUN 会话失败（停止旧 start）: %v；旧 start（pid %d，或 pid 已被复用）仍未退出；%s", err, pid, guidance)
		}
		// 留痕（自愈/收编路径必须留日志——静默继续会掩盖事故形态）：带上 stopStart
		// 的原始失败原因（超时/拒杀/损坏 pidfile 是事后取证的唯一线索）。
		if pid > 0 {
			fmt.Printf("tun: old-start stop failed (%v); re-check: old start (pid %d) exited, continuing re-convergence\n", err, pid)
		} else {
			fmt.Printf("tun: old-start stop failed (%v); re-check: old start exited (pidfile missing or unparseable), continuing re-convergence\n", err)
		}
	}
	// 旧 start 一旦停掉（stopStart 成功或复检确认已退），它的关停序列已按备份把系统代理
	// 还原（applied→false）；此后重收敛若失败，尾部恢复不会执行。快照为 true 时必须把
	// 「系统代理已关」说出口（2026-12-03 真机：兜底重收敛超时，用户重试成功后代理仍是关的，
	// 全程无一行提示）。快照 false/读失败不加——没有可丢失的意图（读失败已在开头警告）。
	proxyLost := ""
	if preApplied {
		proxyLost = "；系统代理已随旧会话关闭，会话恢复后请执行 `tradewind sysproxy on` 重新开启"
	}
	if err := env.spawnStart(); err != nil {
		return fmt.Errorf("app: 重装后重收敛 TUN 会话失败（拉起 start）: %v；%s%s", err, guidance, proxyLost)
	}
	if _, err := tunWaitReady(context.Background(), home, env, true); err != nil {
		return fmt.Errorf("app: 重装后重收敛 TUN 会话失败（TUN core 未就绪）: %v；%s%s", err, guidance, proxyLost)
	}
	// ★ 意图恢复（best-effort：会话已就绪，恢复失败只警告、不推翻主线）
	if err := tunRestoreSysProxyAfterReconverge(home, env, preApplied); err != nil {
		fmt.Printf("warning: 系统代理意图未能恢复（%v）；TUN 会话已恢复，如需系统代理请执行 `tradewind sysproxy on`\n", err)
	}
	fmt.Println("tun: TUN session re-converged after reinstall")
	return nil
}

// tunSnapshotApplied 重收敛前的意图快照。非阻塞取锁（批⑯ D5）：锁忙/读失败 →
// error，调用方按「不恢复 + 警告」处置——绝不按陈旧值写系统代理，也不在断网窗口
// 里等锁。读完即释放，stopStart 必须在锁外（批⑭ H1）。
func tunSnapshotApplied(home paths.Home) (bool, error) {
	lock, err := TryAcquireMutationLock(home)
	if err != nil {
		return false, err
	}
	defer lock.Release()
	st, err := store.LoadState(home)
	if err != nil {
		return false, err
	}
	return st.SysProxy.Applied, nil
}

// tunRestoreSysProxyAfterReconverge 锁段二同款（批⑭ c1-f/c1-h）：preApplied 且取到
// 锁 → 锁内 tunRestoreSysProxy（端口/form 锁内重读，批⑭ T13 语义自动继承）；锁忙
// → error（调用方警告跳过，与锁段二的 c1-f 语义一致：主线已成功，不整体报错）。
func tunRestoreSysProxyAfterReconverge(home paths.Home, env tunEnv, preApplied bool) error {
	if !preApplied {
		return nil
	}
	lock := acquireDaemonLockWarn(home)
	if lock == nil {
		return errors.New("mutation lock busy")
	}
	defer lock.Release() // 单一出口，函数作用域 defer 安全
	return tunRestoreSysProxy(home, env, preApplied)
}

// oldStartStillBlocking 批⑬ C2 重收敛复检（只读）：读 pidfile → 可解析 pid →
// env.waitPidExit 在 tunDyingWindow 内轮询其退出。返回 pid（pidfile 消失/不可解析
// 为 0）、旧 start 是否仍阻塞、pidfile 读错误（非 ErrNotExist 的 IO 错误——
// fail-safe 归阻塞臂，由调用方报出，不因读失败盲继续）。损坏 pidfile 视同无运行
// 实例（与 StopW 同语义）；不删 pidfile、不发信号、不持第二把锁（批⑭ F12）——
// stale pidfile 由 spawnStart 的 LockPIDFile（死进程 flock 必已释放 + truncate 重写）
// 自然收敛（批⑬ D3）。
func oldStartStillBlocking(home paths.Home, env tunEnv) (pid int, stillUp bool, readErr error) {
	data, err := os.ReadFile(home.PIDFile())
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, true, err
	}
	pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, false, nil
	}
	return pid, !env.waitPidExit(pid, tunDyingWindow), nil
}
