package app

// lifecycle_respawn_test.go：批⑩ P2-8 respawn 回写 PID（batch10-plan §2.6，F8）。
// 用户态内核自愈 respawn（Manager.Monitor 内部）此前不回写 state.Core.PID——stale
// PID 会破坏 degradeRestartW 的 kill 判据（reload.go）与 cleanupResidues 的孤儿
// 判定。startCore 构造 Manager 时设 OnSpawned：仅用户态 + Desired==running 时
// TryAcquireMutationLock best-effort 回写（忙则跳过留痕，与 CLI 写点无嵌套面）。
// T11。全程桩化：假内核=while 壳脚本（进程由 mgr.Stop/SIGKILL 回收），sock=短路径桩。

import (
	"bytes"
	"net/http"
	"syscall"
	"testing"
	"time"

	"context"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// TestNoteRespawnedPIDWritesState running 会话 → PID 回写落盘。
func TestNoteRespawnedPIDWritesState(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	st := store.DefaultState()
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: 111, Generation: 3}
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}

	onCoreSpawned(home, 424242)
	got, err := store.LoadState(home)
	if err != nil {
		t.Fatal(err)
	}
	if got.Core.PID != 424242 {
		t.Fatalf("state.Core.PID = %d, want 424242 — respawn 后 PID 未回写（F8 stale PID）", got.Core.PID)
	}
}

// TestNoteRespawnedPIDGuards 非目标态不写：Desired=stopped（start 早期/已停）与
// TUN 形态（root pid 由服务记 core.pid）都跳过。
func TestNoteRespawnedPIDGuards(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)

	st := store.DefaultState() // Desired=stopped
	st.Core.PID = 111
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	onCoreSpawned(home, 424242)
	got, _ := store.LoadState(home)
	if got.Core.PID != 111 {
		t.Fatalf("stopped 会话 PID = %d, want unchanged 111", got.Core.PID)
	}

	st2 := store.DefaultState()
	st2.Core = store.CoreState{Desired: store.DesiredRunning, PID: 222, Tun: true}
	if err := store.SaveState(home, st2); err != nil {
		t.Fatal(err)
	}
	onCoreSpawned(home, 424243)
	got2, _ := store.LoadState(home)
	if got2.Core.PID != 222 {
		t.Fatalf("TUN 形态 PID = %d, want unchanged 222（root pid 由服务记）", got2.Core.PID)
	}
}

// TestNoteRespawnedPIDYieldsWhenBusy 持锁让路（R8 best-effort）：CLI 编排持锁期间
// 回写跳过并留痕（stdout 警告一行），绝不等待/自旋（秒级内返回），state 不动。
func TestNoteRespawnedPIDYieldsWhenBusy(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	st := store.DefaultState()
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: 333}
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}
	lock, err := TryAcquireMutationLock(home)
	if err != nil {
		t.Fatalf("test holder acquire: %v", err)
	}

	start := time.Now()
	var out string
	done := make(chan struct{})
	go func() {
		out = captureStdout(t, func() { onCoreSpawned(home, 424244) })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("onCoreSpawned blocked under a held lock — best-effort 让路面被破坏")
	}
	lock.Release()
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("elapsed = %s — 忙时应立即跳过", elapsed)
	}
	if !bytes.Contains([]byte(out), []byte("skip writing respawned pid")) {
		t.Fatalf("stdout = %q, want the skip 留痕 line", out)
	}
	got, _ := store.LoadState(home)
	if got.Core.PID != 333 {
		t.Fatalf("PID = %d, want unchanged 333（忙时跳过回写）", got.Core.PID)
	}
}

// TestStartCoreWiresOnSpawned 集成：startCore 构造 Manager 设 OnSpawned——初始
// spawn（预置 running 态）即回写；Monitor 自愈 respawn（杀掉当前进程触发真实的
// Monitor→respawn 路径，OnSpawned 同源触发）后 PID 跟随新进程。WHY 不二次调
// mgr.Spawn()：Manager 语义=每次启动 new 一个（二次 Spawn 会 close 已关闭的 exit
// channel panic，manager.go）。
func TestStartCoreWiresOnSpawned(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	writeLingeringCoreBinary(t, home)
	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"version":"stub"}`))
	})
	listenHandlerAt(t, home.SockFile(), mux)
	st := store.DefaultState()
	st.Core = store.CoreState{Desired: store.DesiredRunning, PID: 9, Generation: 1}
	if err := store.SaveState(home, st); err != nil {
		t.Fatal(err)
	}

	secret, err := store.EnsureSecret(home)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := startCore(home, secret)
	if err != nil {
		t.Fatalf("startCore: %v", err)
	}
	first := mgr.PID()
	monCtx, cancelMon := context.WithCancel(context.Background())
	defer cancelMon()
	go mgr.Monitor(monCtx, func(error) {}) //nolint:errcheck // 自愈环：退出经 ctx/Stop 收敛
	// 清理：停 Monitor 环 + 回收当前与遗留的假内核进程
	t.Cleanup(func() {
		cancelMon()
		_ = mgr.Stop()
	})

	got, _ := store.LoadState(home)
	if got.Core.PID != first {
		t.Fatalf("state.Core.PID = %d, want %d — 初始 spawn 未回写（OnSpawned 未接线）", got.Core.PID, first)
	}

	// 触发真实的 Monitor 自愈 respawn：杀当前假内核 → Monitor 1s 退避后 respawn
	// → OnSpawned 再次触发 → PID 跟随新进程（F8 修复面）
	if err := syscall.Kill(first, syscall.SIGTERM); err != nil {
		t.Fatalf("kill first core: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		got, _ = store.LoadState(home)
		if got.Core.PID != first && got.Core.PID > 0 && mgr.PID() == got.Core.PID && processAlive(got.Core.PID) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("state.Core.PID = %d (mgr=%d) — respawn 后 PID 停留旧值（F8）", got.Core.PID, mgr.PID())
		}
		time.Sleep(50 * time.Millisecond)
	}
}
