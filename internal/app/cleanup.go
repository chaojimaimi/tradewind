package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// rotatedLogPrefix 是滚动日志轮转产物的前缀（core.log.1 等）。
// 活动中的 core.log 不在此列——按大小轮转由 core.Manager.rotateLog 负责（5MB，M2-plan §2.4）。
const rotatedLogPrefix = "core.log."

// launchdLogPrefix 是 launchd 直写日志的前缀（launchd.out.log / launchd.err.log，
// start 进程的 stdout/stderr）。批⑫ A2：这两个文件无轮转/无保留，长期运行单调增长。
const launchdLogPrefix = "launchd."

// launchdLogMaxBytes 是 launchd 日志截断阈值（与 core.log 轮转阈值一致）。
const launchdLogMaxBytes = 5 << 20

// cleanupLogs 按天清理滚动日志（M2-plan §2.4）：删除 mtime 早于 log_retention_days 的
// core.log.* 轮转产物。执行点：start 启动时 + 调度器每日 ticker。
// 单个文件删除失败不阻断其余（合并报错，由调用方记日志）。
func cleanupLogs(home paths.Home) error {
	settings, err := store.LoadSettings(home)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(home.LogsDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // logs/ 尚未创建：无可清理
		}
		return fmt.Errorf("app: read logs dir: %w", err)
	}
	cutoff := time.Now().AddDate(0, 0, -settings.LogRetentionDays)
	var errs []error
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		path := filepath.Join(home.LogsDir(), name)
		// launchd 直写日志：只按大小截断，不按 mtime 删。WHY：写端是 launchd 持有的
		// O_APPEND fd，删除后日志会写进已 unlink 的 inode（静默丢失）；截断后追加从 0
		// 开始（批⑫ A2，与服务侧 service.log 同理）。
		if strings.HasPrefix(name, launchdLogPrefix) {
			info, err := e.Info()
			if err != nil {
				errs = append(errs, fmt.Errorf("stat %s: %w", name, err))
				continue
			}
			if info.Size() > launchdLogMaxBytes {
				if err := os.Truncate(path, 0); err != nil {
					errs = append(errs, fmt.Errorf("truncate %s: %w", name, err))
				}
			}
			continue
		}
		if !strings.HasPrefix(name, rotatedLogPrefix) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			errs = append(errs, fmt.Errorf("stat %s: %w", name, err))
			continue
		}
		if !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(path); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", name, err))
			continue
		}
		fmt.Printf("cleanup: removed expired log %s\n", name)
	}
	return errors.Join(errs...)
}
