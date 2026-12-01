package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// validModes 是出站模式的合法枚举（与 store.Settings.Validate 一致，错误信息用）。
var validModes = []string{"rule", "global", "direct"}

// Mode 编排 `tradewind mode`：无参显示当前模式；带参切换。
// 切换顺序即崩溃安全语义（M2-plan §2.1 v1.1）：settings 回写 → 重合成 → 运行中 PATCH——
// 先落盘再动运行态，任意中途崩溃后重启，settings/runtime.yaml 与实际运行态一致，模式不回退。
func Mode(ctx context.Context, home paths.Home, mode string) error {
	settings, err := store.LoadSettings(home)
	if err != nil {
		return err
	}
	if mode == "" {
		fmt.Println(settings.Mode)
		return nil
	}
	return switchMode(ctx, home, settings, mode)
}

// switchMode 执行模式切换三步（回写/重合成/PATCH）。
func switchMode(ctx context.Context, home paths.Home, settings store.Settings, mode string) error {
	if !validMode(mode) {
		return fmt.Errorf("app: invalid mode %q (valid: %s)", mode, strings.Join(validModes, "|"))
	}
	// 批⑩ P2-7b（F2 mode 补列）：SaveSettings + 重合成（runtime.yaml 落盘）与持锁
	// 调度轮/CLI 编排无互斥会交错——cmd 编排层持 mutation.lock 覆盖三步全程。本函数
	// 仅 Mode 直达（无既有持锁调用方），无嵌套面；非法枚举在取锁前拒绝。
	lock, err := AcquireMutationLock(home)
	if err != nil {
		return err
	}
	defer lock.Release()
	// 锁内重读（code-reviewer P2-1）：入参快照加载于锁外——并发 `tun on` 持锁完成
	// TunEnabled 收敛后，陈旧快照会把旧值写回（丢更新对在 settings 面的同款残留）。
	// applySettingsMutationWith 的锁内重读同款纪律。
	settings, err = store.LoadSettings(home)
	if err != nil {
		return err
	}
	settings.Mode = mode
	if err := store.SaveSettings(home, settings); err != nil {
		return err
	}
	secret, err := store.EnsureSecret(home)
	if err != nil {
		return err
	}
	if err := Synthesize(home, secret); err != nil {
		return err
	}
	if !CoreReachable(home) {
		fmt.Printf("mode -> %s (core not running; takes effect on next start)\n", mode)
		return nil
	}
	if err := coreClient(home).PatchConfigsMode(ctx, mode); err != nil {
		return err
	}
	fmt.Printf("mode -> %s (hot-applied)\n", mode)
	return nil
}

// validMode 校验模式枚举。WHY 不复用 Settings.Validate：这里的错误面向 CLI 用户，
// 需要列出合法取值而非内部字段名。
func validMode(mode string) bool {
	for _, m := range validModes {
		if m == mode {
			return true
		}
	}
	return false
}

// currentMode 返回 settings 中的当前模式（供 status --json 复用）。
func currentMode(home paths.Home) (string, error) {
	settings, err := store.LoadSettings(home)
	if err != nil {
		return "", err
	}
	if !validMode(settings.Mode) {
		return "", errors.New("app: settings mode is invalid")
	}
	return settings.Mode, nil
}
