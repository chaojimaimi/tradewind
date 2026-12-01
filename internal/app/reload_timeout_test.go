package app

// reload_timeout_test.go：批⑩ P2-10 reloadIfRunning 的 PUT 超时归位（batch10-plan
// §2.7，F9）——热重载 PUT 预算从 2s 的 reloadProbeTimeout（探测档误用）改为
// putConfigsTimeout（20s，与 core/api.go 的 PUT 内联档同值）。reload.go:78 硬构
// client 抽 var 缝，注入记录 deadline 的桩客户端断言 ≥20s（T12）；降级路径回归。

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
)

// deadlineStub 记录 PutConfigs 收到 ctx 的剩余预算（reloadCoreClient 注入桩）。
type deadlineStub struct {
	fn func(ctx context.Context, configPath string) error
}

func (d deadlineStub) PutConfigs(ctx context.Context, configPath string) error {
	return d.fn(ctx, configPath)
}

// TestReloadIfRunningPutDeadline PUT 预算 ≥20s（旧实现 2s 必超时 → 不必要降级）。
func TestReloadIfRunningPutDeadline(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	listenVersionStub(t, home) // CoreReachable 探测（reloadProbeTimeout 探测档保留）

	var gotBudget time.Duration
	sawPut := false
	old := reloadNewClient
	reloadNewClient = func(sockPath, secret string) reloadCoreClient {
		return deadlineStub{fn: func(ctx context.Context, _ string) error {
			if dl, ok := ctx.Deadline(); ok {
				gotBudget = time.Until(dl)
			}
			sawPut = true
			return nil
		}}
	}
	t.Cleanup(func() { reloadNewClient = old })

	if err := reloadIfRunning(context.Background(), home, io.Discard, false); err != nil {
		t.Fatalf("reloadIfRunning: %v", err)
	}
	if !sawPut {
		t.Fatal("PUT never issued through the client seam")
	}
	if gotBudget < 19*time.Second {
		t.Fatalf("PUT deadline budget = %s, want >=19s (putConfigsTimeout 20s 档; 旧实现 2s)", gotBudget)
	}
}

// TestReloadIfRunningDegradesOnPutFailure 降级路径回归：PUT 失败 → 进入 degrade
// 重启分支（无可管理内核 → 显式报错带指引），绝不静默吞掉。
func TestReloadIfRunningDegradesOnPutFailure(t *testing.T) {
	home := paths.Home(stubSocketDir(t))
	seedRuntimeInputs(t, home)
	listenVersionStub(t, home)

	old := reloadNewClient
	reloadNewClient = func(sockPath, secret string) reloadCoreClient {
		return deadlineStub{fn: func(ctx context.Context, _ string) error {
			return errors.New("stub: put rejected")
		}}
	}
	t.Cleanup(func() { reloadNewClient = old })

	err := reloadIfRunning(context.Background(), home, io.Discard, false)
	if err == nil || !strings.Contains(err.Error(), "no manageable core") {
		t.Fatalf("err = %v, want degrade-restart path surfaced (no manageable core guidance)", err)
	}
}
