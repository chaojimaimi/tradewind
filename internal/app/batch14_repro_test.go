package app

// batch14_repro_test.go：批⑭ T7（回归）——原「锁序反转死锁」阶段一调查复现用例
// 改名转正。它钉的是 **start 侧**不变量：shutdownSequenceTun 的关停持久化段必须
// 取 mutation.lock（批⑩ P2-7b；外部持锁期间必须阻塞、放锁后才能 markStopped），
// 防回归到「无锁写 state」（丢更新面）。CLI 侧的锁序不变量（stopStart 一律锁外）
// 由 T1-T3（batch14_test.go：TestTunOff/OnReleasesLockBeforeStoppingStart、
// TestTunReinstallReconvergeHoldsNoLock）钉住——两层分层，互不替代。

import (
	"os"
	"sync"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// TestTunShutdownPersistenceSegmentTakesMutationLock start 侧关停持久化段仍取
// mutation.lock：外部持锁者（=修复前持锁调 stopStart 的 CLI）压住锁时，
// shutdownSequenceTun 必须卡在取锁（完成=false）；放锁后才完成 markStopped。
// 若持久化段回归为无锁写，持锁窗口内即完成 → 首个断言转红。
func TestTunShutdownPersistenceSegmentTakesMutationLock(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	st := store.DefaultState()
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: 4242, Generation: 5, Tun: true}
	st.SysProxy.Applied = false
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	old := daemonLockWait
	daemonLockWait = 800 * time.Millisecond
	t.Cleanup(func() { daemonLockWait = old })

	// 「CLI」：占住 mutation.lock 400ms（模拟修复前 tun off 持锁 stopStart 的
	// waitForExit 窗口；批⑭修复后 CLI 已在 stopStart 前放锁，见 T1-T3）
	cliLock, err := TryAcquireMutationLock(home)
	if err != nil {
		t.Fatalf("cli acquire: %v", err)
	}
	var mu sync.Mutex
	shutdownDone := false
	go func() {
		_ = shutdownSequenceTun(home, 5, func() {})
		mu.Lock()
		shutdownDone = true
		mu.Unlock()
	}()

	// 锁被 CLI 持有期间，start 的关停必须处于阻塞（未完成）
	time.Sleep(250 * time.Millisecond)
	mu.Lock()
	doneWhileLocked := shutdownDone
	mu.Unlock()
	if doneWhileLocked {
		t.Fatalf("shutdownSequenceTun completed while the CLI held mutation.lock — 关停持久化段未取锁（批⑩ P2-7b 不变量被击穿）")
	}

	// CLI 放锁（=修复后 CLI 在 stopStart 前即放锁的时序）→ start 拿到锁继续
	time.Sleep(150 * time.Millisecond)
	cliLock.Release()

	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		done := shutdownDone
		mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("shutdownSequenceTun never finished after the lock was released")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// 锁释放后 start 才完成 markStopped：这正是「CLI 已报错、settings 已回写，但旧
	// start 事后才退」的真机现象
	final, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if final.Core.Desired != store.DesiredStopped {
		t.Fatalf("Desired = %q, want stopped", final.Core.Desired)
	}
	_ = os.Remove(home.MutationLockFile())
}
