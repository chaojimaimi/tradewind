package app

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/chaojimaimi/tradewind/internal/core"
	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
	"github.com/chaojimaimi/tradewind/internal/synth"
	"github.com/chaojimaimi/tradewind/internal/sysproxy"
)

// synthesizeBytes 合成 runtime.yaml 的字节（不落盘、不打印告警）。tun 决定合成形态
// （TUN 形态在链末注入 tun/dns 块）——`tun on` 的归一化预检传 true（此刻
// settings.tun_enabled 还是 false，照它合成得到的是非 TUN 形态，会对合并槽 dns 下
// 的键假拒绝）。
func synthesizeBytes(home paths.Home, secret string, tun bool) (out []byte, warnings []string, err error) {
	settings, err := store.LoadSettings(home)
	if err != nil {
		return nil, nil, err
	}
	// 形态由调用方钉死
	settings.TunEnabled = tun
	return synthesizeWith(home, secret, settings)
}

// synthesizeWith 用调用方给的 settings 合成字节。WHY 收 settings 而不是自己读：
// Synthesize 只读一次 settings——形态与合成取值必须出自同一次读盘（读两次之间用户
// 改了 tun_enabled，就会按旧形态合成新设置）。
func synthesizeWith(home paths.Home, secret string, settings store.Settings) (out []byte, warnings []string, err error) {
	idx, err := store.LoadIndex(home)
	if err != nil {
		return nil, nil, err
	}
	// 无 current 订阅时合成纯模板（裸内核也可启动，便于先 add 后 start）
	var sub []byte
	if item, ok := idx.CurrentItem(); ok {
		sub, err = os.ReadFile(home.ProfileFile(item.File))
		if err != nil {
			return nil, nil, fmt.Errorf("app: read current profile %s: %w", item.File, err)
		}
	}
	enh, err := loadEnhanceLayers(home, idx.Current)
	if err != nil {
		return nil, nil, err
	}
	var warns []string
	out, err = synth.Synth(sub, synth.Injection{Settings: settings, Secret: secret, Warnings: &warns}, enh)
	if err != nil {
		return nil, nil, err
	}
	return out, warns, nil
}

// Synthesize 合成 runtime.yaml（模板 embed + 订阅 current + 增强链 + settings + secret 注入）。
// 增强链槽文件缺失=空转（零开销）；未命中/撞名告警经 stderr 输出（不进 runtime，
// batch3 §3.2）。synth.Synth 保持纯函数——文件读取与告警打印都收口在本编排。
func Synthesize(home paths.Home, secret string) error {
	settings, err := store.LoadSettings(home)
	if err != nil {
		return err
	}
	out, warnings, err := synthesizeWith(home, secret, settings)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	return store.WriteFileRaw(home.RuntimeFile(), out)
}

// startCore 合成 + spawn + 握手（M0-plan §5.1 步骤 4-6）。
func startCore(home paths.Home, secret string) (*core.Manager, error) {
	if err := Synthesize(home, secret); err != nil {
		return nil, err
	}
	mgr := core.NewManager(core.Config{
		BinPath:     home.Bin(),
		SidecarPath: home.Sidecar(),
		DataDir:     home.String(),
		RuntimePath: home.RuntimeFile(),
		SockPath:    home.SockFile(),
		Secret:      secret,
		LogPath:     home.LogFile(),
		// 批⑩ P2-8（F8）：自愈 respawn（Monitor 内部）此前不回写 state.Core.PID——
		// stale PID 会破坏 degradeRestartW 的 kill 判据（reload.go）与 cleanupResidues
		// 的孤儿判定。TUN 形态不走此路（root pid 由服务记 core.pid）。
		OnSpawned: func(pid int) { onCoreSpawned(home, pid) },
	})
	if err := mgr.Spawn(); err != nil {
		return nil, err
	}
	fmt.Printf("core spawned (pid %d), handshaking...\n", mgr.PID())
	if err := mgr.WaitReady(context.Background()); err != nil {
		_ = mgr.Stop() // 握手失败也必须回收进程并清理 sock
		return nil, err
	}
	// 跨形态接力（批⑥b §4.8）：必须在 postHandshake 写 last_form 之前判定（要读的
	// 是上一会话的形态）；socket 显式给用户态路径——此刻 state 仍是上一会话的形态，
	// coreClient（照 state 取）会拨到另一形态的路径。
	replayIfFormChanged(context.Background(), home, core.NewClient(home.SockFile(), secret), formNameUser)
	return mgr, nil
}

// onCoreSpawned 每次 spawn 后回写 state.Core.PID（批⑩ P2-8，OnSpawned 钩子）：
// LoadState → 仅用户态（TUN root pid 由服务记 core.pid）且 Desired==running 时写
// → SaveState。TryAcquireMutationLock best-effort（R8）：忙（CLI 编排持锁）→ 跳过
// 本次回写并留痕——绝不等待（同进程自旋 35s 的嵌套面不存在：与 CLI 写点无调用
// 交集）；写失败仅留痕（respawn 回写是尽力而为面，postHandshake/start 的正常写点
// 不经此路）。WHY 不用 AcquireMutationLock：钩子在 spawn 关键路径上，阻塞等锁会
// 拖慢自愈。
func onCoreSpawned(home paths.Home, pid int) {
	lock, err := TryAcquireMutationLock(home)
	if err != nil {
		fmt.Printf("core: skip writing respawned pid %d to state (%v)\n", pid, err)
		return
	}
	defer lock.Release()
	st, err := store.LoadState(home)
	if err != nil {
		fmt.Printf("core: skip writing respawned pid %d to state: %v\n", pid, err)
		return
	}
	if st.Core.Tun || st.Core.Desired != store.DesiredRunning {
		return // 非 running 会话（start 早期/已停）无可归属的 PID 记录
	}
	st.Core.PID = pid
	if err := store.SaveState(home, st); err != nil {
		fmt.Printf("core: write respawned pid %d to state: %v\n", pid, err)
	}
}

// fullShutdown 完整还原流程（M0-plan §5.1 步骤 10）：
// 停机快照回写 → 还原系统代理 → 内核 SIGTERM（5s 后 SIGKILL）→ 移除 core.sock → desired=stopped。
// generation 归属校验（M2-plan §2.3）：state 中代际与本实例不符 → 新实例已接管，
// 本进程只停自己的内核子进程，绝不覆写他人 state / 还原他人的系统代理。
// myGen=0 表示本进程尚未写入代际（start 早期失败路径，持 pidfile 锁期间无接管可能）→ 照常还原。
// flock 释放由调用方 defer 完成。任何一步失败都不阻断后续步骤（合并报错）。
func fullShutdown(home paths.Home, mgr *core.Manager, myGen int) error {
	// generation 归属校验留锁外（批⑩ v1.3 钉死：只读；锁只包持久化段，防整段包锁
	// 偏离最小锁段原则）
	if myGen > 0 && !generationIsMine(home, myGen) {
		fmt.Printf("shutdown: state taken over by newer instance (generation %d); skip restore, stop own core only\n",
			stGeneration(home))
		if mgr != nil {
			return mgr.Stop()
		}
		return nil
	}
	// 批⑩ P2-7b（v1.2）：持久化段（快照→还原→停核→markStopped）包 mutation.lock——
	// 此前无锁，与 CLI 编排/调度轮的 state 写点构成丢更新对。调用方契约：进入本函数
	// 前后台环已收敛（Run 构造的双收敛闭包先于两条关停路径），残余竞争者最多让本段
	// 等待秒级；mgr.Stop 的 5s 宽限在锁内可接受（同 tunStopServiceCore 10s 先例）。
	// 取锁失败 → 警告后无锁继续：还原绝不跳过（v1.2 硬性策略）。
	lock := acquireDaemonLockWarn(home)
	if lock != nil {
		defer lock.Release()
	}
	var errs []error
	// 触发二（M1-plan §4.3）：内核仍在跑时快照当前选择；必须先于 mgr.Stop()，
	// 失败不阻断还原流程（内核不可达在 snapshot 内部按跳过语义处理）
	if err := snapshotBeforeStop(home); err != nil {
		errs = append(errs, err)
	}
	if err := restoreSysProxyIfApplied(home); err != nil {
		errs = append(errs, err)
	}
	if mgr != nil {
		if err := mgr.Stop(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := markStopped(home); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("app: shutdown: %w", err)
	}
	return nil
}

// generationIsMine 校验 state 归属：generation 与自身一致（或 state 无代际记录）→ 归我。
func generationIsMine(home paths.Home, myGen int) bool {
	return stGeneration(home) == myGen
}

// stGeneration 读取当前 state 代际（读失败按 0 处理，走兼容路径）。
func stGeneration(home paths.Home) int {
	st, err := store.LoadState(home)
	if err != nil {
		return 0
	}
	return st.Core.Generation
}

// restoreSysProxyIfApplied 按 state.json 备份精确还原系统代理（applied=false 即无操作）。
// autoproxy 还原段按备份记录的会话 Form 分流（Restore 决策表，批④ §3.3）。
func restoreSysProxyIfApplied(home paths.Home) error {
	st, err := store.LoadState(home)
	if err != nil {
		return err
	}
	if !st.SysProxy.Applied {
		return nil
	}
	fmt.Println("restoring system proxy from backup...")
	if err := sysproxy.Restore(sysproxy.SystemRunner(), st.SysProxy.Services, st.SysProxy.Form); err != nil {
		return fmt.Errorf("app: restore sysproxy: %w", err)
	}
	fmt.Println("system proxy restored")
	return nil
}

// markStopped 写回 desired=stopped、applied=false、gateway_port=0（保留 generation
// ——代际单调递增不重置）。gateway_port 清零（批⑨ P1-2）：网关只随守护生命周期
// 起落，停机即无监听端口。
func markStopped(home paths.Home) error {
	st, err := store.LoadState(home)
	if err != nil {
		return err
	}
	st.Core = store.CoreState{Desired: store.DesiredStopped, PID: 0, Generation: st.Core.Generation}
	st.SysProxy.Applied = false
	st.GatewayPort = 0
	return store.SaveState(home, st)
}

// cleanupResidues 启动期双残留清理（M0-plan §5.1 步骤 2，防 kill -9 遗患）：
// a. 系统代理 applied==true → 按备份精确还原；
// b. 孤儿内核 pid 存活且身份匹配 → 回收（TUN 形态分流服务请求，批⑥ §2.1 分流 3
//
//	——root pid 用户态 SIGTERM=EPERM（F21），不分流则 start 崩溃重拉死循环）。
//
// 注：残留 core.sock 无需处理——mihomo 在 listen 前 unlink 自清理。
func cleanupResidues(home paths.Home) error {
	// 批⑩ P2-7b：启动期清理段整段包 mutation.lock（还原/回收进程/SaveState 与 CLI
	// 编排互斥）。启动期无同进程持锁者（调度器/守护尚未起跑，Run 只持 pidfile flock），
	// defer 释放无嵌套面。取锁失败 → 警告后无锁继续（清理绝不跳过，v1.2 硬性策略）。
	lock := acquireDaemonLockWarn(home)
	if lock != nil {
		defer lock.Release()
	}
	st, err := store.LoadState(home)
	if err != nil {
		return err
	}
	if st.SysProxy.Applied {
		fmt.Println("cleanup: restoring system proxy left by previous run")
		if err := restoreSysProxyIfApplied(home); err != nil {
			return err
		}
		st.SysProxy.Applied = false
	}
	if st.Core.PID > 0 && processAlive(st.Core.PID) && pidCommandIsCore(st.Core.PID, home) {
		if st.Core.Tun {
			// TUN 形态：服务 stop 请求收敛（锚缺失 = 角态报错指引，不进 EPERM kill）
			if err := cleanupTunOrphan(st.Core.PID); err != nil {
				return err
			}
			st.Core.PID = 0
		} else {
			fmt.Printf("cleanup: killing orphan core (pid %d)\n", st.Core.PID)
			if err := killProcessGracefully(st.Core.PID); err != nil {
				return err
			}
			st.Core.PID = 0
		}
	}
	if st.Core.Desired != store.DesiredStopped {
		st.Core.Desired = store.DesiredStopped
	}
	// gateway_port 残留清零（批⑨ P1-2 评审 P1）：postHandshake 内 applySysProxy 先于
	// GatewayPort 落盘，此刻读到的还是上一会话的记录——上一会话崩溃（markStopped
	// 未跑）× 期间改端口，残留旧死端口会让本次 start 的 PAC 被误判网关降级
	// （errPACGatewayUnreachable）。cleanupResidues 每次启动必经、先于 startGateway、
	// 末尾无条件 SaveState：清零后 applySysProxy 回退到的 settings 端口恰是 startGateway
	// 刚绑定的端口，postHandshake 随后写入真值。
	st.GatewayPort = 0
	return store.SaveState(home, st)
}

// applySysProxy start 路径的系统代理写入（真实 runner；form 按 settings 推导）。
// 实现已抽到 app/sysproxy.go 的 applySysProxyRunner（sysproxy on 与 start 共用一份语义）。
func applySysProxy(home paths.Home, port int, form string) ([]store.ServiceBackup, error) {
	return applySysProxyRunner(home, port, sysproxy.SystemRunner(), form)
}
