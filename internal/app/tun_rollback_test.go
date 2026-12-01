package app

// tun_rollback_test.go：批⑩ P2-2 tunRollback 语义（batch10-plan §2.5）——成功回滚
// 不再 return nil（假成功：壳端按退出 0 弹"TUN 模式已开启"toast），返回哨兵
// errTunRolledBack（errors.Is 判定），文案含回滚方向（tun_enabled=<preTun>）与
// 原因阶段（step）→ CLI 退出非零。T10。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
)

// TestTunRollbackOnSuccessReturnsSentinel 回滚成功 → errTunRolledBack（errors.Is
// 命中）且文案含回滚方向。tun on 失败形态：就绪判定超时 → 回滚到 preTun=false。
func TestTunRollbackOnSuccessReturnsSentinel(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOffHome(t, home)
	env, _, _, _, _ := newTunTestEnv(t)
	env.waitServiceCore = func(context.Context, paths.Home) (int, error) {
		return 0, errors.New("not ready")
	}
	old := tunReadyWindow
	tunReadyWindow = 200 * time.Millisecond
	t.Cleanup(func() { tunReadyWindow = old })

	err := tunOnWith(context.Background(), home, env)
	if !errors.Is(err, errTunRolledBack) {
		t.Fatalf("err = %v, want errTunRolledBack sentinel (回滚成功不得假成功 return nil)", err)
	}
	if !strings.Contains(err.Error(), "已回滚到切换前状态") || !strings.Contains(err.Error(), "tun_enabled=false") {
		t.Fatalf("err = %v, want rollback direction words (tun_enabled=false for tun on)", err)
	}
	if !strings.Contains(err.Error(), "阶段") {
		t.Fatalf("err = %v, want the failed forward step in the message", err)
	}
}

// TestTunRollbackOffDirectionWords `tun off` 失败回滚方向词：回滚到 preTun=true
// （文案方向词必须与切换方向一致——off 失败回到 TUN 开启前态）。失败注入=正向
// spawn 一次失败（回滚自身的 respawn 放行——cleanup 阶段失败走的是 guidance 分支，
// 不在成功回滚哨兵面内）。
func TestTunRollbackOffDirectionWords(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedTunOnHome(t, home)
	env, _, _, _, _ := newTunTestEnv(t)
	spawnCalls := 0
	env.spawnStart = func() error {
		spawnCalls++
		if spawnCalls == 1 {
			return errors.New("spawn failed")
		}
		return nil
	}

	err := tunOffWith(context.Background(), home, env)
	if !errors.Is(err, errTunRolledBack) {
		t.Fatalf("err = %v, want errTunRolledBack sentinel", err)
	}
	if !strings.Contains(err.Error(), "已回滚到切换前状态") || !strings.Contains(err.Error(), "tun_enabled=true") {
		t.Fatalf("err = %v, want rollback direction words (tun_enabled=true for tun off)", err)
	}
	if tunSettings(t, home).TunEnabled != true {
		t.Fatal("rolled-back tun_enabled must be true (preTun)")
	}
}
