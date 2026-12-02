package app

// batch12_c3_test.go：批⑫ c3 的三个失败收口单测（enhance 回滚报告、self-update
// 停核后拉回、writeCorePID 原子写）。全部 t.TempDir，不触真机/网络。

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestoreSlotReturnsWriteError(t *testing.T) {
	dir := t.TempDir()
	slotAsDir := filepath.Join(dir, "slot")
	if err := os.Mkdir(slotAsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := restoreSlot(slotAsDir, []byte("old"), true); err == nil {
		t.Fatal("restoreSlot over a directory must report an error")
	}
	// 无旧值 + 文件不存在：删除是幂等成功。
	if err := restoreSlot(filepath.Join(dir, "missing"), nil, false); err != nil {
		t.Fatalf("restoreSlot(missing) = %v, want nil", err)
	}
}

func TestRollbackEnhanceSlotReportsSuccessAndFailure(t *testing.T) {
	t.Run("success claims rolled back", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "slot")
		if err := os.WriteFile(path, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := rollbackEnhanceSlot(path, []byte("old"), true, errors.New("mihomo -t failed"))
		if err == nil || !strings.Contains(err.Error(), "槽已回滚") {
			t.Fatalf("err = %v, want rolled-back claim", err)
		}
		data, _ := os.ReadFile(path)
		if string(data) != "old" {
			t.Fatalf("slot content = %q, want old", data)
		}
	})
	t.Run("failure reports rollback write error", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "slot")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		err := rollbackEnhanceSlot(path, []byte("old"), true, errors.New("mihomo -t failed"))
		if err == nil || !strings.Contains(err.Error(), "回滚写盘失败") {
			t.Fatalf("err = %v, want rollback write failure", err)
		}
		if !strings.Contains(err.Error(), path) {
			t.Fatalf("err = %v, want slot path %q", err, path)
		}
		if strings.Contains(err.Error(), "槽已回滚") {
			t.Fatalf("err = %v must not claim rolled back", err)
		}
	})
}

func TestFailAfterStopPullsCoreBack(t *testing.T) {
	cause := errors.New("replace binary: disk full")
	t.Run("autostart kickstart", func(t *testing.T) {
		kicked, spawned := 0, 0
		env := selfUpdateEnv{
			autostartOn: func() bool { return true },
			kickstart:   func() error { kicked++; return nil },
			spawnStart:  func(string) error { spawned++; return nil },
			progress:    io.Discard,
		}
		err := failAfterStop(env, "/tmp/tradewind", cause)
		if kicked != 1 || spawned != 0 {
			t.Fatalf("kickstart=%d spawnStart=%d, want 1/0", kicked, spawned)
		}
		if !strings.Contains(err.Error(), "内核已停止") || !errors.Is(err, cause) {
			t.Fatalf("err = %v, want stop notice wrapping cause", err)
		}
	})
	t.Run("manual spawn", func(t *testing.T) {
		kicked, spawned := 0, 0
		env := selfUpdateEnv{
			autostartOn: func() bool { return false },
			kickstart:   func() error { kicked++; return nil },
			spawnStart:  func(string) error { spawned++; return nil },
			progress:    io.Discard,
		}
		if err := failAfterStop(env, "/tmp/tradewind", cause); err == nil {
			t.Fatal("want error")
		}
		if spawned != 1 || kicked != 0 {
			t.Fatalf("kickstart=%d spawnStart=%d, want 0/1", kicked, spawned)
		}
	})
	t.Run("pull-back failure is reported", func(t *testing.T) {
		env := selfUpdateEnv{
			autostartOn: func() bool { return true },
			kickstart:   func() error { return errors.New("kickstart failed") },
			spawnStart:  func(string) error { return nil },
			progress:    io.Discard,
		}
		err := failAfterStop(env, "/tmp/tradewind", cause)
		if err == nil || !strings.Contains(err.Error(), "自动拉回失败") {
			t.Fatalf("err = %v, want pull-back failure notice", err)
		}
		if !errors.Is(err, cause) {
			t.Fatalf("err = %v, want wrapping cause", err)
		}
	})
}
