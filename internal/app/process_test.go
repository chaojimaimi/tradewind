package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
)

// withProcessCommandStub 注入 processCommand 缝隙（批⑪ E7）；t.Cleanup 还原。
// 包内测试串行运行（无 t.Parallel），注入安全。
func withProcessCommandStub(t *testing.T, cmdline string) {
	t.Helper()
	old := processCommand
	processCommand = func(int) string { return cmdline }
	t.Cleanup(func() { processCommand = old })
}

// TestPidCommandIsTradewindStrict 批⑪ E7（T6）：身份判定只认「可执行文件 basename
// 严格等于 tradewind」——仓库路径/壳路径/tail/编辑器等命令行里恰好含 tradewind
// 字样的无关进程一律不命中（stale pid × PID 复用时防误杀）。
func TestPidCommandIsTradewindStrict(t *testing.T) {
	cases := []struct {
		cmdline string
		want    bool
	}{
		{"/usr/local/bin/tradewind start", true},
		{"/opt/homebrew/bin/tradewind", true},
		{"tradewind", true},
		// 壳：路径含 tradewind，basename 是 Tradewind（大小写敏感不命中）
		{"/Users/x/tradewind/apps/menubar/dist/Tradewind.app/Contents/MacOS/Tradewind", false},
		{"Tradewind", false},
		// tail / 编辑器：路径里含 tradewind 字样的无关进程
		{"tail -f /Users/x/tradewind/core.log", false},
		{"vim /Users/x/tradewind/main.go", false},
		{"", false},
	}
	pid := 12345 // 桩下不发真实信号，pid 值无关
	for _, tc := range cases {
		withProcessCommandStub(t, tc.cmdline)
		if got := pidCommandIsTradewind(pid); got != tc.want {
			t.Fatalf("pidCommandIsTradewind(%q) = %v, want %v", tc.cmdline, got, tc.want)
		}
	}
}

// TestPidCommandIsCoreRequiresBinaryAndHome 批⑪ E7（T7）：孤儿内核身份 = 可执行名
// 是 mihomo 且命令行含 "-d <数据目录>"——两个条件缺一不可。
func TestPidCommandIsCoreRequiresBinaryAndHome(t *testing.T) {
	home := paths.Home("/tmp/tw-home")
	cases := []struct {
		cmdline string
		want    bool
	}{
		{"/opt/homebrew/bin/mihomo -d /tmp/tw-home", true},
		{"mihomo -d /tmp/tw-home", true},
		// -d 巧合（含 -d 与数据目录字样但可执行名不是 mihomo）不构成身份
		{"vim -d /tmp/tw-home", false},
		{"vim /tmp/tw-home", false},
		// 二进制对但数据目录不对
		{"mihomo -d /other", false},
		{"", false},
	}
	pid := 12346
	for _, tc := range cases {
		withProcessCommandStub(t, tc.cmdline)
		if got := pidCommandIsCore(pid, home); got != tc.want {
			t.Fatalf("pidCommandIsCore(%q) = %v, want %v", tc.cmdline, got, tc.want)
		}
	}
}

// TestArgv0BaseStrict 覆盖 argv0Base 的边界：空串 / 纯空白 / 绝对与相对路径 basename。
func TestArgv0BaseStrict(t *testing.T) {
	cases := map[string]string{
		"":                                  "",
		"   ":                               "",
		"/opt/homebrew/bin/tradewind start": "tradewind",
		"mihomo":                            "mihomo",
		"./tradewind serve":                 "tradewind",
	}
	for in, want := range cases {
		if got := argv0Base(in); got != want {
			t.Fatalf("argv0Base(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestKillProcessGracefullyEscalates 批⑪ E7（T8）：忽略 SIGTERM 的进程必须在
// killGrace 后升级 SIGKILL 并成功回收；已退出 PID（ESRCH 路径）返回 nil。
// 只对自己启动的子进程发信号（defer 确保回收）。
func TestKillProcessGracefullyEscalates(t *testing.T) {
	// 臂 1：trap "" TERM 忽略 SIGTERM → 必须 SIGKILL 升级并返回 nil。
	// WHY marker 同步（code-reviewer P2-1 折入）：裸 `cmd.Start()` 后立即发 TERM 时
	// 子 shell 还没执行到 trap 安装，TERM 落在默认处置直接杀进程——升级段从未进入
	// （0.1s 假绿，变异删升级段仍通过）。子进程 trap 装好后写 marker，父进程等
	// marker 出现再动手；并以「耗时 ≥ killGrace」锁定确实走完 TERM 宽限才升级。
	// WHY 并发 reaper：本测试进程是子进程直接父进程——SIGKILL 后若不同步 Wait，
	// 子进程成 zombie 而 processAlive（kill(pid,0)）视 zombie 为存活，waitForExit
	// 会误判「未退出」（生产中收割方是 launchd/Manager，测试里由 goroutine 承担）。
	marker := filepath.Join(t.TempDir(), "trap-ready")
	cmd := exec.Command("/bin/sh", "-c", `trap "" TERM; : > "$1"; while :; do sleep 5; done`, "sh", marker)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sh: %v", err)
	}
	pid := cmd.Process.Pid
	reaped := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(reaped)
	}()
	defer func() {
		_ = cmd.Process.Kill() // 双保险：测试失败路径下也回收子进程
		<-reaped
	}()
	waitMarkerDeadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(waitMarkerDeadline) {
			t.Fatal("subprocess did not install TERM trap within 5s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !processAlive(pid) {
		t.Fatal("subprocess must be alive after Start")
	}
	started := time.Now()
	if err := killProcessGracefully(pid); err != nil {
		t.Fatalf("killProcessGracefully (TERM ignored) = %v, want nil after SIGKILL escalation", err)
	}
	if elapsed := time.Since(started); elapsed < killGrace-500*time.Millisecond {
		t.Fatalf("kill escalation returned after %v, want ≥ killGrace (%v) — SIGKILL path not exercised", elapsed, killGrace)
	}
	select {
	case <-reaped:
	case <-time.After(killGrace):
		t.Fatal("subprocess was not reaped after SIGKILL escalation")
	}
	if processAlive(pid) {
		t.Fatal("process must be dead after graceful kill escalation")
	}

	// 臂 2：已退出并 Wait 回收的 PID → kill(pid,0)=ESRCH → 返回 nil
	done := exec.Command("/usr/bin/true")
	if err := done.Start(); err != nil {
		t.Fatalf("start /usr/bin/true: %v", err)
	}
	exited := done.Process.Pid
	_ = done.Wait() // 回收：此后 kill 命中 ESRCH
	if err := killProcessGracefully(exited); err != nil {
		t.Fatalf("killProcessGracefully(reaped pid) = %v, want nil (ESRCH path)", err)
	}
}
