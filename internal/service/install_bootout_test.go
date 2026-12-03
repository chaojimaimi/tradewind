package service

// install_bootout_test.go：批⑯-b A1–A5——installDaemon 尾段「bootout → 等旧服务
// 退出（print 探测，有界）→ bootstrap（有界重试）」的时序用例。serviceSleep 换成
// 计数桩（记录次数与每次时长，绝不真睡）；fakeLaunchctl 的 print/bootstrap 支持
// 「恒在/恒败」（负数语义，见 install_test.go），挂死型变异（M-A2/M-A4）由主代理
// 以 `go test -timeout` 的超时 panic 为证据独立重放。全部用 newInstallPlan +
// seedRootCoreCopy 的临时目录，绝不触碰真实 launchd / 真实系统目录。

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stubServiceSleep 把 serviceSleep 换成计数桩：记录调用次数与每次时长（不真睡），
// t.Cleanup 还原。挂死型变异的「挂死」由此仍然成立——桩不睡但循环不退出。
func stubServiceSleep(t *testing.T) (*int, *[]time.Duration) {
	t.Helper()
	count := 0
	var durs []time.Duration
	old := serviceSleep
	serviceSleep = func(d time.Duration) {
		count++
		durs = append(durs, d)
	}
	t.Cleanup(func() { serviceSleep = old })
	return &count, &durs
}

// assertLaunchctlSeq 「调用序列恰为…」断言：两边各 join 成可读形式比较，失败时
// 带出完整实际序列。
func assertLaunchctlSeq(t *testing.T, calls [][]string, want ...string) {
	t.Helper()
	got := make([]string, len(calls))
	for i, c := range calls {
		got[i] = strings.Join(c, " ")
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("launchctl calls = [%s], want exactly [%s]", strings.Join(got, ","), strings.Join(want, ","))
	}
}

// bootstrapCalls 数 fake 里的 bootstrap 调用次数（序列断言之外的重试次数钉子）。
func bootstrapCalls(calls [][]string) int {
	n := 0
	for _, c := range calls {
		if c[0] == "bootstrap" {
			n++
		}
	}
	return n
}

// TestInstallDaemonWaitsForOldServiceExit A1：print 前三次仍在 domain 内、第四次才
// 报不在 → 恰等三轮（sleeps==3 且每次时长==serviceGonePoll），序恰为 bootout,
// print×4, bootstrap。
func TestInstallDaemonWaitsForOldServiceExit(t *testing.T) {
	p := newInstallPlan(t)
	seedRootCoreCopy(t, p, "")
	lc := &fakeLaunchctl{printPresent: 3}
	sleeps, durs := stubServiceSleep(t)

	if err := installDaemon(p, lc, &strings.Builder{}); err != nil {
		t.Fatalf("installDaemon: %v", err)
	}
	assertLaunchctlSeq(t, lc.calls,
		"bootout system/"+DaemonLabel,
		"print system/"+DaemonLabel,
		"print system/"+DaemonLabel,
		"print system/"+DaemonLabel,
		"print system/"+DaemonLabel,
		"bootstrap system "+filepath.Join(p.launchDaemonsDir, DaemonLabel+".plist"))
	if *sleeps != 3 {
		t.Fatalf("sleeps = %d, want 3 (one wait per still-present probe)", *sleeps)
	}
	for i, d := range *durs {
		if d != serviceGonePoll {
			t.Fatalf("sleep[%d] = %v, want serviceGonePoll %v", i, d, serviceGonePoll)
		}
	}
}

// TestInstallDaemonBootoutSkippedBootstrapsWithoutWaiting A2：bootout 报「未加载」
// （幂等分支）→ print 首探即不在 → 零等待直通 bootstrap；stdout 有 bootout skipped
// 留痕。
func TestInstallDaemonBootoutSkippedBootstrapsWithoutWaiting(t *testing.T) {
	p := newInstallPlan(t)
	seedRootCoreCopy(t, p, "")
	lc := &fakeLaunchctl{bootoutErr: errors.New("Could not find service")}
	sleeps, _ := stubServiceSleep(t)
	var stdout strings.Builder

	if err := installDaemon(p, lc, &stdout); err != nil {
		t.Fatalf("installDaemon: %v", err)
	}
	assertLaunchctlSeq(t, lc.calls,
		"bootout system/"+DaemonLabel,
		"print system/"+DaemonLabel,
		"bootstrap system "+filepath.Join(p.launchDaemonsDir, DaemonLabel+".plist"))
	if *sleeps != 0 {
		t.Fatalf("sleeps = %d, want 0 (never-loaded branch must not wait)", *sleeps)
	}
	if !strings.Contains(stdout.String(), "bootout skipped") {
		t.Fatalf("stdout = %q, want the bootout-skipped notice", stdout.String())
	}
}

// TestInstallDaemonStuckOldServiceStillBootstraps A3：服务卡死不退（print 恒成功）
// × timeout=0 → 有界：恰探一次、零等待，留痕后照常 bootstrap（launchd 真要拒绝再
// 经错误如实报出——fake 里 bootstrap 成功，故 err==nil）。serviceGoneTimeout 用
// t.Cleanup 还原。
func TestInstallDaemonStuckOldServiceStillBootstraps(t *testing.T) {
	p := newInstallPlan(t)
	seedRootCoreCopy(t, p, "")
	lc := &fakeLaunchctl{printPresent: -1}
	oldTimeout := serviceGoneTimeout
	serviceGoneTimeout = 0
	t.Cleanup(func() { serviceGoneTimeout = oldTimeout })
	sleeps, _ := stubServiceSleep(t)
	var stdout strings.Builder

	if err := installDaemon(p, lc, &stdout); err != nil {
		t.Fatalf("installDaemon: %v", err)
	}
	assertLaunchctlSeq(t, lc.calls,
		"bootout system/"+DaemonLabel,
		"print system/"+DaemonLabel,
		"bootstrap system "+filepath.Join(p.launchDaemonsDir, DaemonLabel+".plist"))
	if *sleeps != 0 {
		t.Fatalf("sleeps = %d, want 0 (bounded: probe once, wait never)", *sleeps)
	}
	for _, want := range []string{"still present", "bootstrapping anyway"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("stdout = %q, want it to carry %q", stdout.String(), want)
		}
	}
}

// TestInstallDaemonRetriesBootstrap A4：bootstrap 前两次失败、第三次成功 → 恰
// bootstrap 3 次、sleeps==2 且每次时长==bootstrapRetryWait；留痕含 1/3 与 2/3。
func TestInstallDaemonRetriesBootstrap(t *testing.T) {
	p := newInstallPlan(t)
	seedRootCoreCopy(t, p, "")
	lc := &fakeLaunchctl{bootstrapFailures: 2}
	sleeps, durs := stubServiceSleep(t)
	var stdout strings.Builder

	if err := installDaemon(p, lc, &stdout); err != nil {
		t.Fatalf("installDaemon: %v", err)
	}
	if got := bootstrapCalls(lc.calls); got != 3 {
		t.Fatalf("bootstrap calls = %d, want 3 (two failures + one success)", got)
	}
	if *sleeps != 2 {
		t.Fatalf("sleeps = %d, want 2 (one wait per failed attempt before the last)", *sleeps)
	}
	for i, d := range *durs {
		if d != bootstrapRetryWait {
			t.Fatalf("sleep[%d] = %v, want bootstrapRetryWait %v", i, d, bootstrapRetryWait)
		}
	}
	for _, want := range []string{"bootstrap attempt 1/3 failed", "bootstrap attempt 2/3 failed"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("stdout = %q, want it to carry %q", stdout.String(), want)
		}
	}
}

// TestInstallDaemonBootstrapRetriesExhausted A5：bootstrap 恒败 → 耗尽
// bootstrapAttempts 次后报最后一次（带 bootstrap daemon 前缀与 launchd 文本）；末次
// 失败后不再等待——无 3/3 的 retrying 行；sleeps == bootstrapAttempts-1。
func TestInstallDaemonBootstrapRetriesExhausted(t *testing.T) {
	p := newInstallPlan(t)
	seedRootCoreCopy(t, p, "")
	lc := &fakeLaunchctl{bootstrapFailures: -1}
	sleeps, _ := stubServiceSleep(t)
	var stdout strings.Builder

	err := installDaemon(p, lc, &stdout)
	if err == nil || !strings.Contains(err.Error(), "bootstrap daemon") || !strings.Contains(err.Error(), "Operation already in progress") {
		t.Fatalf("err = %v, want the wrapped last bootstrap failure", err)
	}
	if got := bootstrapCalls(lc.calls); got != bootstrapAttempts {
		t.Fatalf("bootstrap calls = %d, want %d (exhausted)", got, bootstrapAttempts)
	}
	if *sleeps != bootstrapAttempts-1 {
		t.Fatalf("sleeps = %d, want %d (no wait after the final failure)", *sleeps, bootstrapAttempts-1)
	}
	if !strings.Contains(stdout.String(), "attempt 2/3 failed") {
		t.Fatalf("stdout = %q, want the 2/3 retrying line", stdout.String())
	}
	if strings.Contains(stdout.String(), "attempt 3/3 failed") {
		t.Fatalf("stdout = %q, want no retrying line after the final failure", stdout.String())
	}
}
