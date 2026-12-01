// Package app 组装 tradewind 顶层行为：start/stop/status/add/update 的全流程编排。
package app

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
)

// killGrace 是向孤儿内核/残留进程发 SIGTERM 后等待退出的宽限。
const killGrace = 5 * time.Second

// ErrInstanceRunning 表示 pidfile flock 冲突（活实例持锁）。与 pidfile 打开失败等
// 其他错误类别显式区分：Run 的幂等分支只对"已在运行"返回成功——若把打开失败也
// 当幂等成功，launchd crash-restart 语义下会假报成功并永久停止拉起（守护静默下线）。
var ErrInstanceRunning = errors.New("instance running")

// pidLock 是持有期间阻止第二个 start 实例的 flock 文件锁。
type pidLock struct {
	f    *os.File
	path string
}

// LockPIDFile 以 flock 独占 pidfile；已有实例持锁 → 报错（防双开，M0-plan §4）。
func LockPIDFile(home paths.Home) (*pidLock, error) {
	f, err := os.OpenFile(home.PIDFile(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("app: open pidfile: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("app: another tradewind instance is running (%s locked): %w", home.PIDFile(), ErrInstanceRunning)
	}
	if err := f.Truncate(0); err == nil {
		fmt.Fprintf(f, "%d\n", os.Getpid())
	}
	return &pidLock{f: f, path: home.PIDFile()}, nil
}

// Release 解锁并删除 pidfile（优雅退出最后一步，M0-plan §5.1 步骤 10）。
func (l *pidLock) Release() {
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = os.Remove(l.path)
	_ = l.f.Close()
}

// processAlive 用 kill(pid,0) 探测进程存活（EPERM 也算存活——权限不足不代表进程不在）。
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// processCommand 返回进程命令行（ps）；进程不存在返回空串。
// 批⑪ E7：包级 var 供测试注入命令行桩（身份判定的唯一数据源缝；生产调用点
// stop.go/reload.go/lifecycle.go 语义不变）。
var processCommand = func(pid int) string {
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// argv0Base 取命令行首段 basename（严格大小写）——身份判定只认「可执行文件叫什么」，
// 不认路径里出现的子串（仓库目录 tradewind/ 与壳 Tradewind.app 都会让 Contains 误判）。
// 局限登记（v1.1）：strings.Fields 按空白切分，可执行路径含空格的进程（ps -o command=
// 输出无引号保护）首段会被截断误判——现网落点 /opt/homebrew/bin/tradewind 与 bin/mihomo
// 均无空格，接受；go run/dlv 产物的临时可执行名仍叫 tradewind（取包名），不被收窄。
func argv0Base(cmdline string) string {
	fields := strings.Fields(cmdline)
	if len(fields) == 0 {
		return ""
	}
	return filepath.Base(fields[0])
}

// killProcessGracefully SIGTERM → 等待 killGrace → SIGKILL。
func killProcessGracefully(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil // 已退出
		}
		return fmt.Errorf("app: sigterm %d: %w", pid, err)
	}
	if waitForExit(pid, killGrace) {
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("app: sigkill %d: %w", pid, err)
	}
	if !waitForExit(pid, killGrace) {
		return fmt.Errorf("app: process %d did not exit after SIGKILL", pid)
	}
	return nil
}

func waitForExit(pid int, grace time.Duration) bool {
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return !processAlive(pid)
}

// pidCommandIsCore 校验孤儿内核身份：可执行名必须是 mihomo 且命令行含
// "-d <dataDir>"（两条件缺一不可；防 pid 复用误杀）。
func pidCommandIsCore(pid int, home paths.Home) bool {
	cmd := processCommand(pid)
	return argv0Base(cmd) == "mihomo" && strings.Contains(cmd, "-d "+home.String())
}

// pidCommandIsTradewind 校验 pidfile 进程身份：可执行 basename 严格等于 tradewind
// 才允许 SIGTERM（防 pid 复用误杀；壳 Tradewind.app 的 basename 是 Tradewind，
// 大小写不命中——壳进程不经本判定路径）。
func pidCommandIsTradewind(pid int) bool {
	return argv0Base(processCommand(pid)) == "tradewind"
}
