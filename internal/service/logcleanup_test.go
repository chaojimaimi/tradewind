package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/store"
)

// writeLogFile 造一个普通日志文件（内容短小），可选 mtime。
func writeLogFile(t *testing.T, dir, name string, mtime time.Time) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// TestCleanupRootLogs 覆盖：过期轮转产物删除、活动 core.log 永久保留、新鲜轮转产物
// 保留、service.log 超限截断、无关文件不动。
func TestCleanupRootLogs(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().AddDate(0, 0, -40)
	recent := time.Now().Add(-time.Hour)
	writeLogFile(t, dir, "core.log", old)   // 活动文件：即使 mtime 老也不删
	writeLogFile(t, dir, "core.log.1", old) // 过期轮转产物：删
	writeLogFile(t, dir, "core.log.2", recent)
	writeLogFile(t, dir, "other.txt", old)

	serviceLog := filepath.Join(dir, "service.log")
	if err := os.WriteFile(serviceLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(serviceLog, serviceLogMaxBytes+1); err != nil {
		t.Fatal(err)
	}

	if err := cleanupRootLogs(dir, 14); err != nil {
		t.Fatalf("cleanupRootLogs: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "core.log")); err != nil {
		t.Fatalf("core.log must be kept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "core.log.1")); !os.IsNotExist(err) {
		t.Fatalf("core.log.1 should be removed, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "core.log.2")); err != nil {
		t.Fatalf("fresh core.log.2 must be kept: %v", err)
	}
	info, err := os.Stat(serviceLog)
	if err != nil {
		t.Fatalf("service.log must exist: %v", err)
	}
	if info.Size() != 0 {
		t.Fatalf("service.log size = %d, want 0 (truncated)", info.Size())
	}
	if _, err := os.Stat(filepath.Join(dir, "other.txt")); err != nil {
		t.Fatalf("other.txt must be untouched: %v", err)
	}
}

func TestCleanupRootLogsMissingDir(t *testing.T) {
	if err := cleanupRootLogs(filepath.Join(t.TempDir(), "nope"), 14); err != nil {
		t.Fatalf("missing dir should be a no-op: %v", err)
	}
}

func TestCleanupRootLogsSmallServiceLogKept(t *testing.T) {
	dir := t.TempDir()
	path := writeLogFile(t, dir, "service.log", time.Time{})
	if err := cleanupRootLogs(dir, 14); err != nil {
		t.Fatalf("cleanupRootLogs: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() == 0 {
		t.Fatalf("small service.log must be untouched, err=%v", err)
	}
}

func TestCleanupRootLogsSymlinkServiceLogSkipped(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "service.log")); err != nil {
		t.Fatal(err)
	}
	// 符号链接形态下即使目标大也不得截断目标（Lstat 判定非普通文件）。
	if err := cleanupRootLogs(dir, 14); err != nil {
		t.Fatalf("cleanupRootLogs: %v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "keep me" {
		t.Fatalf("symlink target was modified: %q", data)
	}
}

// TestLogRetentionDays 覆盖设置读取与回退。
func TestLogRetentionDays(t *testing.T) {
	t.Run("explicit value", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "settings.yaml"),
			[]byte("log_retention_days: 3\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		s := &Server{conf: ConfigFile{DataDir: dir, DataUID: os.Getuid()}}
		if got := s.logRetentionDays(); got != 3 {
			t.Fatalf("logRetentionDays = %d, want 3", got)
		}
	})
	t.Run("missing file falls back to default", func(t *testing.T) {
		s := &Server{conf: ConfigFile{DataDir: t.TempDir(), DataUID: os.Getuid()}}
		if got := s.logRetentionDays(); got != store.DefaultLogRetentionDays {
			t.Fatalf("logRetentionDays = %d, want default %d", got, store.DefaultLogRetentionDays)
		}
	})
	t.Run("bad yaml falls back to default", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "settings.yaml"),
			[]byte("log_retention_days: [\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		s := &Server{conf: ConfigFile{DataDir: dir, DataUID: os.Getuid()}}
		if got := s.logRetentionDays(); got != store.DefaultLogRetentionDays {
			t.Fatalf("logRetentionDays = %d, want default %d", got, store.DefaultLogRetentionDays)
		}
	})
	t.Run("negative value falls back to default", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "settings.yaml"),
			[]byte("log_retention_days: -1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		s := &Server{conf: ConfigFile{DataDir: dir, DataUID: os.Getuid()}}
		if got := s.logRetentionDays(); got != store.DefaultLogRetentionDays {
			t.Fatalf("logRetentionDays = %d, want default %d", got, store.DefaultLogRetentionDays)
		}
	})
}

// TestWriteCorePIDAtomic 覆盖批⑫ B5：tmp+rename 原子写、无 .tmp 残留。
func TestWriteCorePIDAtomic(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "core.pid")
	s := &Server{cfg: ServerConfig{PIDPath: pidPath}}
	s.writeCorePID(4321)
	data, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatalf("read core.pid: %v", err)
	}
	if string(data) != "4321\n" {
		t.Fatalf("core.pid = %q, want %q", data, "4321\n")
	}
	if _, err := os.Stat(pidPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("tmp file must not remain, stat err = %v", err)
	}
}

// TestWriteCorePIDReportsFailure 写失败不 panic、不留半截文件（父目录不存在）。
func TestWriteCorePIDReportsFailure(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "missing", "core.pid")
	s := &Server{cfg: ServerConfig{PIDPath: pidPath}}
	s.writeCorePID(7) // 失败只经 svcErrf 留痕
	if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
		t.Fatalf("core.pid must not exist after failed write, stat err = %v", err)
	}
}
