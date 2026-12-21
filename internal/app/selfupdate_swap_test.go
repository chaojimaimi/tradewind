package app

// selfupdate_swap_test.go：批⑩ P2-3 self-update 链（batch10-plan §2.4 c5 段）。
// 覆盖面：replaceBinary 相邻 tmp+rename 原子换盘（T7：失败零残留、半截文件不落
// 正位、只读目标可换、被占用目标旧句柄读旧内容=新 inode 证据）、core 链早退自愈
// （T8：bin 版本==target 但 sidecar 错配 → 不早退、重装后一致）、换盘段互斥时序
// （T9：换盘段持锁 busy 探针 + 并发持锁者压锁 → 三链换盘段前中止零改动）。
// 全程桩化：绝不触真实数据目录/launchd/网络（上游走 loopback httptest）。

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/core"
	"github.com/chaojimaimi/tradewind/internal/paths"
)

// assertNoTmpResidue 断言 dir 内零 .tmp 残留（失败路径必须只清自己的 tmp）。
func assertNoTmpResidue(t *testing.T, dir string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*.tmp*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("tmp residue left behind: %v", matches)
	}
}

// TestReplaceBinarySwapsViaAdjacentTmp T7 正常路径：内容正确、显式 0755、dst 换新
// inode、同目录零 .tmp 残留。
func TestReplaceBinarySwapsViaAdjacentTmp(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "dst.bin")
	if err := os.WriteFile(src, []byte("new-payload"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old-payload"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldIno := inodeOf(t, dst)
	if err := replaceBinary(src, dst); err != nil {
		t.Fatalf("replaceBinary: %v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "new-payload" {
		t.Fatalf("dst content = %q, err = %v, want new-payload", data, err)
	}
	if info, err := os.Stat(dst); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("dst perm = %v, err = %v, want 0755", info.Mode().Perm(), err)
	}
	if inodeOf(t, dst) == oldIno {
		t.Fatal("dst inode unchanged — rename 换盘未发生（原地覆写违 F8 铁律）")
	}
	assertNoTmpResidue(t, dir)
}

// TestReplaceBinaryMissingSourceLeavesTargetIntact T7：源缺失 → 报错且 dst 旧内容
// 完好。旧实现先 Remove(dst) 再 open src——失败路径已把正位目标拆掉（破坏性失败）。
func TestReplaceBinaryMissingSourceLeavesTargetIntact(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "dst.bin")
	if err := os.WriteFile(dst, []byte("old-payload"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := replaceBinary(filepath.Join(dir, "missing-src"), dst)
	if err == nil {
		t.Fatal("missing source: want error")
	}
	data, rerr := os.ReadFile(dst)
	if rerr != nil || string(data) != "old-payload" {
		t.Fatalf("dst destroyed by failed replace: content=%q err=%v — 失败路径不得动正位目标", data, rerr)
	}
	assertNoTmpResidue(t, dir)
}

// TestReplaceBinaryCopyFailureLeavesTargetIntact T7：src 中途读失败（目录 fd read
// 返回 EISDIR）→ 半截文件不得落正位：dst 旧内容完好、零 tmp 残留（F6 半截文件危害）。
func TestReplaceBinaryCopyFailureLeavesTargetIntact(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src-dir")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "dst.bin")
	if err := os.WriteFile(dst, []byte("old-payload"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := replaceBinary(srcDir, dst); err == nil {
		t.Fatal("directory source: want error")
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "old-payload" {
		t.Fatalf("dst clobbered by half-written copy: content=%q err=%v — 半截文件不得落正位", data, err)
	}
	assertNoTmpResidue(t, dir)
}

// TestReplaceBinaryReadOnlyTargetSucceeds T7：目标只读（0444）→ rename 换盘只依赖
// 目录写位、不 care 目标文件写位 → 仍成功且新文件 0755（旧实现 TRUNC 直写 0444 目标
// = EACCES）。计划 §2.4 测试面：「目标只读→tmp 零残留」。
func TestReplaceBinaryReadOnlyTargetSucceeds(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "dst.bin")
	if err := os.WriteFile(src, []byte("new-payload"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old-payload"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := replaceBinary(src, dst); err != nil {
		t.Fatalf("read-only target must still swap via rename: %v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "new-payload" {
		t.Fatalf("dst content = %q, err = %v", data, err)
	}
	if info, err := os.Stat(dst); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("dst perm = %v, err = %v, want 0755 after swap", info.Mode().Perm(), err)
	}
	assertNoTmpResidue(t, dir)
}

// TestReplaceBinaryBusyTargetKeepsOldHandleNewInode T7：目标被占用（测试持旧 inode
// 的打开句柄）→ 替换仍成功，dst 读到新内容，旧句柄读到的仍是旧内容（新 inode 证据
// ——运行中进程持旧 inode 不受影响的单测形态）。
func TestReplaceBinaryBusyTargetKeepsOldHandleNewInode(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "dst.bin")
	if err := os.WriteFile(src, []byte("new-payload"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old-payload"), 0o755); err != nil {
		t.Fatal(err)
	}
	holder, err := os.Open(dst) // 持旧 inode 的句柄（模拟运行中进程）
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := replaceBinary(src, dst); err != nil {
		t.Fatalf("replaceBinary over busy target: %v", err)
	}
	newData, err := os.ReadFile(dst)
	if err != nil || string(newData) != "new-payload" {
		t.Fatalf("dst = %q, err = %v, want new-payload", newData, err)
	}
	oldData, err := io.ReadAll(holder)
	if err != nil || string(oldData) != "old-payload" {
		t.Fatalf("old handle read = %q, err = %v, want old-payload (旧 inode 证据)", oldData, err)
	}
	assertNoTmpResidue(t, dir)
}

// TestSelfUpdateCoreMismatchedSidecarReinstalls T8（早退自愈）：盘上 bin 版本==
// target 但 sidecar 记载别的 sha（换盘中断残留的错配态）→ 不得早退假成功，走完整
// 重装，结束后 bin/sidecar 一致（VerifyBinary 可过）。
func TestSelfUpdateCoreMismatchedSidecarReinstalls(t *testing.T) {
	c := newCoreFixture(t)
	pinServiceAnchor(t, false)
	// 错配夹具：bin 已是 target 版本（-v 回读命中 tag → 旧代码在此早退假成功），
	// sidecar 记载别的 sha（"bb.." 占位，与 bin 真实 sha 不符）
	if err := os.WriteFile(c.coreBin, []byte(fakeCoreScript(upstreamTag)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.f.home.Sidecar(),
		[]byte(strings.Repeat("b", 64)+"  "+c.coreBin+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := c.env()
	env.reachable = func(paths.Home) bool { return false }
	tag, _, err := SelfUpdateCore(context.Background(), c.f.home, env)
	if err != nil {
		t.Fatalf("SelfUpdateCore: %v", err)
	}
	if tag != upstreamTag {
		t.Fatalf("tag = %q, want %q", tag, upstreamTag)
	}
	if !c.f.wasRequested("/repos/MetaCubeX/mihomo/releases/assets/9") {
		t.Fatal("mismatched bin/sidecar must NOT early-return — 完整重装未发生（零下载）")
	}
	body := env.progress.(*strings.Builder).String()
	if !strings.Contains(body, "binary/sidecar mismatch; reinstalling") {
		t.Fatalf("progress = %q, want mismatch notice", body)
	}
	if err := core.VerifyBinary(c.f.home.Bin(), c.f.home.Sidecar()); err != nil {
		t.Fatalf("bin/sidecar must be consistent after reinstall: %v", err)
	}
}

// swapLockProbeWriter 是 T9 锁时序探针：进度流经此 writer 转发；遇到换盘段标记行
// （"replacing"）时同步 TryAcquireMutationLock——换盘段持锁 → 必 busy；遇到锁外
// 阶段标记行（"downloading"）时尝试 → 必可取。Write 与 SelfUpdate 同 goroutine
// 顺序执行 = 确定性时序断言，不实等 35s。
type swapLockProbeWriter struct {
	t    *testing.T
	home paths.Home
	buf  bytes.Buffer
}

func (w *swapLockProbeWriter) Write(p []byte) (int, error) {
	s := string(p)
	switch {
	case strings.Contains(s, "replacing "):
		l, err := TryAcquireMutationLock(w.home)
		if err == nil {
			l.Release()
			w.t.Error("mutation lock was free during the swap segment — 换盘段未包锁")
		}
	case strings.Contains(s, "downloading"):
		l, err := TryAcquireMutationLock(w.home)
		if err != nil {
			w.t.Errorf("lock must be free during download (outside swap segment): %v", err)
		} else {
			l.Release()
		}
	}
	return w.buf.Write(p)
}

// TestSelfUpdateSwapSegmentHoldsMutationLock T9 正向：换盘段执行期间并发持锁者
// 必然等待（TryAcquire 必 busy），下载段（锁外）必可取——锁恰覆盖换盘段。
func TestSelfUpdateSwapSegmentHoldsMutationLock(t *testing.T) {
	f := newSelfUpdateFixture(t)
	env := f.env()
	env.progress = &swapLockProbeWriter{t: t, home: f.home}
	if _, err := SelfUpdate(context.Background(), f.home, env); err != nil {
		t.Fatalf("SelfUpdate: %v", err)
	}
}

// TestSelfUpdateChainsAbortUnderBusyLock T9 对偶面：换盘段前已有并发持锁者 →
// 三链在换盘段前短等锁（daemonLockWait 缩短）后中止，正位目标零改动——若换盘段
// 未取锁（旧实现），swap 照常发生 = 目标被替换（红）。
func TestSelfUpdateChainsAbortUnderBusyLock(t *testing.T) {
	shortenLockWait := func(t *testing.T) {
		t.Helper()
		old := daemonLockWait
		daemonLockWait = 200 * time.Millisecond
		t.Cleanup(func() { daemonLockWait = old })
	}

	t.Run("app", func(t *testing.T) {
		f := newSelfUpdateFixture(t)
		shortenLockWait(t)
		holder, err := TryAcquireMutationLock(f.home)
		if err != nil {
			t.Fatal(err)
		}
		_, uerr := SelfUpdate(context.Background(), f.home, f.env())
		holder.Release()
		if uerr == nil || !strings.Contains(uerr.Error(), "another mutation") {
			t.Fatalf("err = %v, want busy-lock abort", uerr)
		}
		if data, rerr := os.ReadFile(f.oldBin); rerr != nil || string(data) != "old" {
			t.Fatalf("caller bin replaced under busy lock: %q, err %v — 换盘段必须让锁", data, rerr)
		}
	})

	t.Run("core", func(t *testing.T) {
		c := newCoreFixture(t)
		pinServiceAnchor(t, false)
		shortenLockWait(t)
		holder, err := TryAcquireMutationLock(c.f.home)
		if err != nil {
			t.Fatal(err)
		}
		_, _, uerr := SelfUpdateCore(context.Background(), c.f.home, c.env())
		holder.Release()
		if uerr == nil || !strings.Contains(uerr.Error(), "another mutation") {
			t.Fatalf("err = %v, want busy-lock abort", uerr)
		}
		if data, rerr := os.ReadFile(c.coreBin); rerr != nil || string(data) != fakeCoreScript(upstreamOldTag) {
			t.Fatalf("core bin replaced under busy lock: %q, err %v — 换盘段必须让锁", data, rerr)
		}
	})

	t.Run("panel", func(t *testing.T) {
		f := newPanelFixture(t)
		oldIndex := "<html>old ui</html>"
		seedPanelInstall(t, f.home, oldIndex, nil)
		shortenLockWait(t)
		holder, err := TryAcquireMutationLock(f.home)
		if err != nil {
			t.Fatal(err)
		}
		_, _, uerr := SelfUpdatePanel(context.Background(), f.home, f.env)
		holder.Release()
		if uerr == nil || !strings.Contains(uerr.Error(), "another mutation") {
			t.Fatalf("err = %v, want busy-lock abort", uerr)
		}
		data, rerr := os.ReadFile(filepath.Join(f.home.UIDir(), "index.html"))
		if rerr != nil || string(data) != oldIndex {
			t.Fatalf("ui swapped under busy lock: %q, err %v — 换盘段必须让锁", data, rerr)
		}
	})
}
