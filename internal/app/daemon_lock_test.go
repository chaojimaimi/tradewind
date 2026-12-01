package app

// daemon_lock_test.go：批⑩ P2-7b 未持锁写点锁覆盖 + 关停收敛（batch10-plan §2.1 c2 段）。
// 覆盖面：postHandshake 持久化段与并发持锁者交错不丢更新（T2）、SaveState 失败分支
// 显式 Release 再收敛（禁 defer 嵌套）、Select 与模拟调度轮交错不丢选择记录（T2）、
// 取锁失败警告后无锁继续绝不跳过还原（v1.2 硬性策略）、信号关停时调度轮在途 →
// convergeScheduler 先收敛 → 持久化段短等锁（T19）、TUN 关停序列持久化段包锁
// （stub 形态）。全程桩化：绝不触真实数据目录/networksetup/launchd/信号。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// holdMutationLockFor 让并发持锁者先 Load 快照、持锁 hold、再按旧快照 Save——
// 复刻调度轮/CLI 写点的 Load→改→Save 形态。无锁的并发写点在此窗口内落盘的更新
// 会被旧快照覆写（丢失更新），有锁则写点必然等待到锁释放后重读。
// 返回 done 通道：调用方断言前必须等待其闭合（持锁者完全落盘），保证交错时序
// 确定（旧快照覆写发生在断言之前），且绝不出现 goroutine 内 Fatalf 竞态。
func holdMutationLockFor(t *testing.T, home paths.Home, hold time.Duration, loadAck chan<- struct{}, mutate func(*store.State)) chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		lock, err := TryAcquireMutationLock(home)
		if err != nil {
			t.Errorf("holder acquire: %v", err)
			return
		}
		st, err := store.LoadState(home)
		if err != nil {
			lock.Release()
			t.Errorf("holder load: %v", err)
			return
		}
		if loadAck != nil {
			loadAck <- struct{}{}
		}
		time.Sleep(hold)
		mutate(&st)
		if err := store.SaveState(home, st); err != nil {
			lock.Release()
			t.Errorf("holder save: %v", err)
			return
		}
		lock.Release()
	}()
	return done
}

// holdMutationIndexFor 同 holdMutationLockFor，但写点在 profiles.yaml（索引）——
// Select/调度轮的丢失更新对发生在 LoadIndex→SaveIndex。
func holdMutationIndexFor(t *testing.T, home paths.Home, hold time.Duration, loadAck chan<- struct{}, mutate func(*store.Index)) chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		lock, err := TryAcquireMutationLock(home)
		if err != nil {
			t.Errorf("holder acquire: %v", err)
			return
		}
		idx, err := store.LoadIndex(home)
		if err != nil {
			lock.Release()
			t.Errorf("holder load: %v", err)
			return
		}
		if loadAck != nil {
			loadAck <- struct{}{}
		}
		time.Sleep(hold)
		mutate(&idx)
		if err := store.SaveIndex(home, idx); err != nil {
			lock.Release()
			t.Errorf("holder save: %v", err)
			return
		}
		lock.Release()
	}()
	return done
}

// TestPostHandshakeLockSegmentNoLostUpdate T2（批⑩ §2.1）：postHandshake 的
// Load→改→SaveState 段必须持 mutation.lock——持锁者先读旧快照并持锁 400ms，
// postHandshake（ApplySysProxy=false 形态）在此窗口内运行：无锁旧实现即刻读写盘，
// 持锁者 400ms 后按旧快照覆写 → Core 字段丢失（红）；有锁实现等待持锁者释放后
// 重读 → GatewayPort 与 Core 双写并存（绿）。
func TestPostHandshakeLockSegmentNoLostUpdate(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	off := false
	settings := store.DefaultSettings()
	settings.UpdateCheckEnabled = &off

	// 持锁者：t=0 读快照 → 持锁 400ms → 写 HijackEvents（postHandshake 不触碰的字段
	// ——WHY 不用 GatewayPort：postHandshake 对它是合法的整对象覆写，非丢失更新）
	loadAck := make(chan struct{}, 1)
	holderDone := holdMutationLockFor(t, home, 400*time.Millisecond, loadAck, func(st *store.State) {
		st.SysProxy.HijackEvents = 7
	})
	<-loadAck // 持锁者已完成 Load 并持锁

	if _, err := postHandshake(context.Background(), home, nil, 0, StartOptions{ApplySysProxy: false}, settings, ""); err != nil {
		t.Fatalf("postHandshake: %v", err)
	}
	<-holderDone // 持锁者旧快照覆写完成后再断言（时序确定）
	st, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if st.Core.Desired != store.DesiredRunning {
		t.Fatalf("Core.Desired = %q, want running — postHandshake 的 Core 写入被持锁者旧快照覆写（丢失更新）", st.Core.Desired)
	}
	if st.SysProxy.HijackEvents != 7 {
		t.Fatalf("HijackEvents = %d, want 7 — 持锁者写入丢失", st.SysProxy.HijackEvents)
	}
}

// TestPostHandshakeSaveStateFailureReleasesLockBeforeConverge T2 分支处置分写：
// SaveState 失败在锁段内 → 必须先显式 Release 再 earlyFailureShutdown（禁 defer）。
// 嵌套缺陷的表形 = fullShutdown 的取锁自旋 35s（LOCK_NB+轮询语义）→ 以耗时上限
// 锁定该行为（正常 <15s；若回归成嵌套，本用例拖满 35s+ 判红）。
func TestPostHandshakeSaveStateFailureReleasesLockBeforeConverge(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	if err := home.Ensure(); err != nil {
		t.Fatal(err)
	}
	// mutation.lock 预先就位：目录置只读后 OpenFile(O_CREAT) 会失败，取不到锁就
	// 验证不了「显式 Release」；文件已存在则 O_RDWR 打开不受目录写位影响
	if err := os.WriteFile(home.MutationLockFile(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	settings := store.DefaultSettings()
	if err := store.SaveSettings(home, settings); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home.String(), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(home.String(), 0o700); err != nil {
			t.Fatalf("restore dir perms: %v", err)
		}
	})

	start := time.Now()
	_, err := postHandshake(context.Background(), home, nil, 0, StartOptions{ApplySysProxy: false}, settings, "")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("SaveState must fail under read-only data dir; want error")
	}
	if elapsed > 15*time.Second {
		t.Fatalf("postHandshake took %s — SaveState 失败分支未先 Release 再收敛（锁嵌套自旋）", elapsed)
	}
}

// TestSelectInterleavesWithLockHolderNoLostUpdate T2（nodes/mode 无锁写点补列）：
// Select 的 Load→改→SaveIndex 段持 mutation.lock——持锁者先读旧快照再于 400ms 后
// 覆写，无锁旧实现的选择记录被旧快照抹掉（红）；有锁实现等待后重读（绿）。
func TestSelectInterleavesWithLockHolderNoLostUpdate(t *testing.T) {
	getOK := true
	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"version":"stub"}`))
	})
	mux.HandleFunc("/proxies", func(w http.ResponseWriter, _ *http.Request) {
		if !getOK {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.Write([]byte(`{"proxies":{
			"auto":{"name":"auto","type":"URLTest","now":"节点X","fixed":"节点X"},
			"sel":{"name":"sel","type":"Selector","now":"节点S"}
		}}`))
	})
	mux.HandleFunc("/proxies/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	home, cleanup := newStubCore(t, mux)
	defer cleanup()
	seedIndex(t, home, nil)

	loadAck := make(chan struct{}, 1)
	holderDone := holdMutationIndexFor(t, home, 400*time.Millisecond, loadAck, func(idx *store.Index) {
		idx.Items[0].Name = "renamed-by-holder"
	})
	<-loadAck // 持锁者已按旧快照 LoadIndex（不含即将写入的选择记录）

	if err := Select(context.Background(), home, "auto", "节点X"); err != nil {
		t.Fatalf("Select: %v", err)
	}
	<-holderDone // 持锁者旧快照覆写完成后再断言（时序确定）
	idx, err := store.LoadIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	item, _ := idx.CurrentItem()
	if len(item.Selected) == 0 || item.Selected[0].Group != "auto" || item.Selected[0].Node != "节点X" {
		t.Fatalf("selected = %+v — 选择记录被持锁者旧快照覆写（丢失更新）", item.Selected)
	}
	if item.Name != "renamed-by-holder" {
		t.Fatalf("name = %q — 持锁者的索引写入丢失", item.Name)
	}
}

// TestShutdownPersistenceProceedsWithoutLock v1.2 硬性策略：持久化段的还原/清理
// 绝不因取锁失败而跳过——外部持锁者压住 mutation.lock + 缩短 daemonLockWait，
// cleanupResidues / fullShutdown 仍须在短超时内完成落盘（警告后无锁继续），
// 返回值不携带锁错误。
func TestShutdownPersistenceProceedsWithoutLock(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	old := daemonLockWait
	daemonLockWait = 200 * time.Millisecond
	t.Cleanup(func() { daemonLockWait = old })

	holdExternal := func() *os.File {
		f, err := os.OpenFile(home.MutationLockFile(), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatalf("open mutation.lock: %v", err)
		}
		// LOCK_NB：测试只要求「占住锁」这一事实，绝不阻塞等待（同进程另一 fd 持锁时
		// 阻塞版会挂死测试进程）
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			t.Fatalf("external flock: %v", err)
		}
		return f
	}
	seedRunning := func() {
		st := store.DefaultState()
		st.Core.Desired = store.DesiredRunning
		st.GatewayPort = 39090
		if err := store.SaveState(home, st); err != nil {
			t.Fatal(err)
		}
	}
	assertStopped := func(phase string) {
		st, err := store.LoadState(home)
		if err != nil {
			t.Fatal(err)
		}
		if st.Core.Desired != store.DesiredStopped || st.GatewayPort != 0 {
			t.Fatalf("%s: Desired=%q GatewayPort=%d — 取锁失败时持久化被跳过（硬性策略红线）",
				phase, st.Core.Desired, st.GatewayPort)
		}
	}

	// cleanupResidues：外部持锁 → 短超时后无锁继续，清理落盘绝不跳过
	seedRunning()
	f := holdExternal()
	start := time.Now()
	err := cleanupResidues(home)
	elapsed := time.Since(start)
	f.Close() // 先释放再进入下一段（同进程另一 fd 持锁会让下一段的持锁挂死）
	if err != nil {
		t.Fatalf("cleanupResidues under contention = %v, want nil (proceed without lock)", err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("cleanupResidues took %s — 取锁失败路径未按 daemonLockWait 短超时收敛", elapsed)
	}
	assertStopped("cleanupResidues")

	// fullShutdown 持久化段：同款策略（还原/清理绝不跳过）
	seedRunning()
	f2 := holdExternal()
	start = time.Now()
	err = fullShutdown(home, nil, 0)
	elapsed = time.Since(start)
	f2.Close()
	if err != nil {
		t.Fatalf("fullShutdown under contention = %v, want nil", err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("fullShutdown took %s — 持久化段未按短超时让路", elapsed)
	}
	assertStopped("fullShutdown")
}

// TestSignalShutdownConvergesSchedulerBeforePersistence T19：信号关停时调度轮在途
// （慢 fetch 注入——loopback httptest 服务端挂起至客户端断开，newUpstreamReleaseClient
// 先例的仓内慢端点形态）→ Run 构造的 watcher+scheduler 双收敛闭包先取消调度 ctx 并
// 等待轮退出 → 关停持久化段短等锁、还原绝不跳过；fetch 被 ctx 取断 → 订阅文件零写入。
func TestSignalShutdownConvergesSchedulerBeforePersistence(t *testing.T) {
	entered := make(chan struct{}, 1)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-r.Context().Done() // 客户端断开（ctx 取消）才返回——模拟慢/挂起端点
	}))
	defer slow.Close()

	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	off := false
	settings := store.DefaultSettings()
	settings.UpdateCheckEnabled = &off // 更新检查轮关停：隔离出单条订阅拉取路径
	if err := store.SaveSettings(home, settings); err != nil {
		t.Fatal(err)
	}
	st := store.DefaultState() // applied=false：fullShutdown 还原分支早退，绝不触真系统代理
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	seedRemoteProfile(t, home, slow.URL, time.Now().Add(-48*time.Hour).Unix())

	old := schedulerTickInterval
	schedulerTickInterval = 20 * time.Millisecond
	t.Cleanup(func() { schedulerTickInterval = old })

	// Run 的后台双环构造（scheduler+watcher）与统一收敛闭包——与生产同一代码路径
	converge := startBackgroundLoops(context.Background(), home)

	// 等调度轮持锁在途（TryAcquire busy = autoUpdateRound 持锁）且 fetch 已抵达慢端点
	// （10s=失败上界，绿路径毫秒级完成——code-reviewer P3-3 加固）
	deadline := time.Now().Add(10 * time.Second)
	for {
		l, err := TryAcquireMutationLock(home)
		if err != nil {
			break // busy = 调度轮持锁
		}
		l.Release()
		if time.Now().After(deadline) {
			t.Fatal("scheduler round never acquired the mutation lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("fetch never reached the slow endpoint")
	}

	// 信号关停序：先收敛（cancel+Wait）→ 再持久化段（短等锁 + 还原执行）
	start := time.Now()
	if err := shutdownSequence(home, nil, 0, converge); err != nil {
		t.Fatalf("shutdownSequence: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("shutdown took %s — 调度轮未先收敛（StopW 20s 被拖爆的形态）", elapsed)
	}
	got, err := os.ReadFile(home.ProfileFile("rmt01.yaml"))
	if err != nil || string(got) != "proxies: []\n" {
		t.Fatalf("profile after shutdown = %q, err %v — fetch 未被取断（应零写入）", got, err)
	}
	final, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if final.Core.Desired != store.DesiredStopped {
		t.Fatalf("Desired = %q — 关停持久化被跳过（还原绝不跳过红线）", final.Core.Desired)
	}
	if l, aerr := TryAcquireMutationLock(home); aerr != nil {
		t.Fatalf("mutation lock still held after shutdown: %v", aerr)
	} else {
		l.Release()
	}
}

// TestShutdownSequenceTunPersistenceHoldsLock T19（stub 形态）：TUN 关停序列的
// 内联持久化段（snapshot→restore→服务 stop→markStopped）必须包锁——观测点=段内
// 第一步 snapshotBeforeStop 触发的 GET /proxies（桩内核 handler 内 TryAcquire
// 必忙=锁被持久化段持有）；段尾 markStopped 照常落盘。
func TestShutdownSequenceTunPersistenceHoldsLock(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	st := store.DefaultState()
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: 4242, Generation: 5, Tun: true}
	st.SysProxy.Applied = false // 还原分支早退，绝不触真系统代理
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	idx := store.Index{Current: "old01", Items: []store.ProfileItem{{
		UID: "old01", Type: store.ProfileTypeFile, Name: "old", File: "old01.yaml",
	}}}
	if err := store.SaveIndex(home, idx); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	busyAtSnapshot := false
	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"version":"stub"}`))
	})
	mux.HandleFunc("/proxies", func(w http.ResponseWriter, _ *http.Request) {
		l, err := TryAcquireMutationLock(home)
		if err != nil {
			mu.Lock()
			busyAtSnapshot = true
			mu.Unlock()
		} else {
			l.Release()
		}
		w.Write([]byte(`{"proxies":{"组A":{"name":"组A","type":"Selector","now":"HK-1"}}}`))
	})
	svc := &fakeTunService{}
	stubTunSeams(t, svc) // 锚→临时文件 + 客户端工厂→假服务（内部会重钉 broker 桩路径）
	// 必须在 stubTunSeams 之后监听（它会重钉 tunBrokerSockPath——先监听会被指向无人
	// 监听的新路径，snapshotSelected 按内核不可达跳过，观测点永不执行）
	listenHandlerAt(t, tunBrokerSockPath, mux)

	if err := shutdownSequenceTun(home, 5, func() {}); err != nil {
		t.Fatalf("shutdownSequenceTun: %v", err)
	}
	mu.Lock()
	held := busyAtSnapshot
	mu.Unlock()
	if !held {
		t.Fatal("mutation lock was free during the TUN persistence segment — 持久化段未包锁")
	}
	final, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if final.Core.Desired != store.DesiredStopped || final.Core.Tun {
		t.Fatalf("final core state = %+v — markStopped 未执行（持久化段被跳过）", final.Core)
	}
	if svc.stopCount() < 1 {
		t.Fatalf("service stops = %d, want >=1 (root core convergence)", svc.stopCount())
	}
}
