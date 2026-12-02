// logcleanup.go：服务侧锚目录日志的 retention 清理（批⑫ A1）。
//
// WHY 需要服务侧清理：用户侧 app.cleanupLogs 只清 home.LogsDir()（用户数据目录），
// 而批⑥b 起内核与服务日志都在 root 属主的 <anchor>/logs/——用户态无权删，服务侧
// 此前没有任何 ticker，导致：
//   - core.log 只有 spawn 时的 5MB 轮转（.1 覆盖式，永不按天删）；
//   - service.log 是 launchd StandardOutPath/StandardErrorPath 直写，无上限。
//
// WHY service.log 只能截断不能 rename：写端是 launchd 持有的 O_APPEND fd，rename 后
// fd 仍指向旧 inode，新日志会写进被改名的文件且永不轮转；截断后 O_APPEND 下次写入
// 从 0 开始（截断瞬间可能丢几行，日志可接受）。
package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chaojimaimi/tradewind/internal/store"
	"gopkg.in/yaml.v3"
)

// serviceLogMaxBytes 是 service.log 的截断阈值（与 core.log 轮转阈值一致）。
const serviceLogMaxBytes = 5 << 20

// cleanupRootLogs 清理锚目录 logs/：删除过期的 core.log.* 轮转产物，截断超限的
// service.log。活动 core.log 不在删除谓词内（spawn 轮转负责）。单文件失败收集
// 返回，不阻断其余（与 app.cleanupLogs 同语义）。
func cleanupRootLogs(logsDir string, retentionDays int) error {
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // logs/ 尚未创建：无可清理
		}
		return fmt.Errorf("service: read logs dir: %w", err)
	}
	cutoff := time.Now().AddDate(0, 0, -retentionDays)
	var errs []error
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		path := filepath.Join(logsDir, name)
		if strings.HasPrefix(name, CoreLogName+".") {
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
			}
			continue
		}
		if name != ServiceLogName {
			continue
		}
		// service.log 是活动文件：只按大小截断，不按 mtime 删（launchd 的 fd 会写入
		// 已 unlink 的 inode，日志静默丢失）。
		info, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			errs = append(errs, fmt.Errorf("stat %s: %w", name, err))
			continue
		}
		if !info.Mode().IsRegular() {
			// 目录项由 root 属主目录保护，符号链接理论不可由用户制造；防御性跳过。
			svcErrf("service: log cleanup: %s is not a regular file (skipping)", name)
			continue
		}
		if info.Size() > serviceLogMaxBytes {
			if err := os.Truncate(path, 0); err != nil {
				errs = append(errs, fmt.Errorf("truncate %s: %w", name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// logRetentionDays 读用户 settings.yaml 的 log_retention_days（服务侧清理跟随用户
// 设置）。WHY 经 readSafe：root 读用户可写目录的唯一通道（O_NOFOLLOW + 属主校验 +
// 字节上限，I1）。任何失败回退默认 14 天——清理是尽力而为，不能让坏设置阻断服务。
func (s *Server) logRetentionDays() int {
	path := filepath.Join(s.conf.DataDir, "settings.yaml")
	data, err := readSafe(path, s.conf.DataUID, 1<<20)
	if err != nil {
		svcErrf("service: log cleanup: read settings: %v (using default %d days)", err, store.DefaultLogRetentionDays)
		return store.DefaultLogRetentionDays
	}
	var user struct {
		LogRetentionDays int `yaml:"log_retention_days"`
	}
	if err := yaml.Unmarshal(data, &user); err != nil {
		svcErrf("service: log cleanup: parse settings: %v (using default %d days)", err, store.DefaultLogRetentionDays)
		return store.DefaultLogRetentionDays
	}
	if user.LogRetentionDays <= 0 || user.LogRetentionDays > 3650 {
		return store.DefaultLogRetentionDays
	}
	return user.LogRetentionDays
}

// logCleanupLoop 启动即清理一次，之后每日一次；ctx 结束退出。失败只记日志。
func (s *Server) logCleanupLoop(ctx context.Context) {
	s.runLogCleanup()
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runLogCleanup()
		}
	}
}

func (s *Server) runLogCleanup() {
	days := s.logRetentionDays()
	if err := cleanupRootLogs(filepath.Dir(s.conf.CoreLog), days); err != nil {
		svcErrf("service: log cleanup: %v", err)
	}
}
