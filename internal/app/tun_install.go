// tun_install.go：特权服务安装/卸载/重装编排 + 提权执行（批⑥ §3.3；批⑥b §4.5
// I5 改内联交付）。
//
// 脚本本体见 tun_script.go（纯函数生成器）。提权经 osascript `do shell script`：
// AppleScript 经标准输入交付（无 -e、无文件参数），osascript 自己的 argv 里只有
// "osascript"。**边界要说准**：`do shell script` 内部会起一个 `/bin/sh -c
// "<命令串>"`，脚本执行期间那个 sh 进程的 argv 里带着脚本文本（直接内联、
// `/bin/sh -c`、here-doc 三种写法都躲不掉，实测）。I5 保证的是：脚本不落盘（批⑥
// "写用户数据目录 0700 文件"的 R12 窗口随之关闭）、osascript 的 argv 干净；脚本
// 内容只有路径、uid、摘要，没有秘密，所以 sh 进程 argv 里的那份不构成暴露面。
// 密码不落盘/不落 argv/不落日志。
package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// tunElevateTimeout 提权执行的有界等待：弹窗等待含用户输入 + 安装脚本执行自测与
// helper install，超时明确报错不无限挂起。
const tunElevateTimeout = 120 * time.Second

// TunInstall 编排 `tradewind tun install`（幂等）：已装且 helper 与 root 内核副本
// 均与当前一致 → no-op；否则生成脚本 → 提权执行 → 安装验证。root（sudo）运行直接
// 拒绝（批⑬ C1 守卫——DATA_UID=0 的安装必然失败）。本函数在测试中永远经桩
// elevate，绝不真实提权。
func TunInstall(home paths.Home) error {
	return tunInstallWith(home, productionTunEnv(home), false)
}

// TunReinstall 编排 `tradewind tun reinstall`（R4 陈旧修复）：强制重拷 helper + 内核
// root 副本 + helper install + bootstrap（重装前服务 stop 收敛 root core，失败仅
// 警告——bootout/bootstrap 由 helper install 幂等处理）。root（sudo）运行直接拒绝
// （批⑬ C1 守卫）。TUN 开启期间，安装验证通过后把会话重收敛回来（见
// tunReconvergeTunSession）。
func TunReinstall(home paths.Home) error {
	return tunInstallWith(home, productionTunEnv(home), true)
}

// TunUninstall 编排 `tradewind tun uninstall`：服务 stop（先停 root core）→ 提权
// bootout + 清 plist/日志/锚文件/遗留 helper/各候选三文件。锚与遗留残留都不在 →
// no-op；只有遗留残留（失败安装留下的 root 属主 helper、没有 service.json）同样
// 走提权清理（卸载是收敛手段，必须永远可用）。
func TunUninstall(home paths.Home) error {
	return tunUninstallWith(home, productionTunEnv(home))
}

// tunRunningAsRoot CLI 进程是否以 root 运行（批⑬ C1 的包级 var 测试缝，D4：守卫
// 判据是 CLI 自身 uid、与服务状态无关，故不像编排缝隙放 tunEnv；同包先例
// processCommand/runOsaScript）。判据用 Getuid() 与安装脚本 dataUID 的表达式同源
// （D6）——sudo 下两者皆 0，守卫拦的正是「uid 0 生成 DATA_UID=0」这条链。
var tunRunningAsRoot = func() bool { return os.Getuid() == 0 }

func tunInstallWith(home paths.Home, env tunEnv, force bool) error {
	// 批⑬ C1 root 守卫（先于 no-op 判定与 pre-stop——不触任何缝隙）：sudo 下
	// uid=0 直通脚本生成 DATA_UID=0，helper install 必然 usage 失败，且 root CLI
	// 连 broker 被 peer-uid 白名单拒（2026-12-02 真机事故起源）。
	if tunRunningAsRoot() {
		return errors.New("app: 特权服务安装须以普通用户运行（sudo 下会以 uid 0 生成安装脚本，" +
			"helper install 必然 usage 失败）；请直接运行该命令，CLI 会经 osascript 弹窗自提权")
	}
	if !force && env.serviceAnchorExists() && env.helperMatchesCurrent() && env.coreMatchesCurrent(home) {
		fmt.Println("tun: service already installed and up to date; nothing to do")
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("app: resolve executable: %w", err)
	}
	// 候选过滤（review P2）：祖先目录用户/admin 可写的候选不进脚本——那种目录下
	// 执行目录可被整个换成符号链接。一个都不剩 → 说明原因，不生成脚本。
	candidates, err := env.safeExecDirCandidates()
	if err != nil {
		return err
	}
	// 摘要绑定（批⑥b §4.5）：在生成脚本之前算出 CLI 与内核的 sha256——只在安装
	// 路径上算，其余命令不付这份开销。任一算不出、或不是 64 位十六进制 → 直接
	// 报错：不生成脚本、不提权。
	cliSHA, err := installSourceSHA("CLI", exe)
	if err != nil {
		return err
	}
	coreSHA, err := installSourceSHA("内核", home.Bin())
	if err != nil {
		return err
	}
	script := tunInstallScriptFor(installSources{
		cliPath: exe,
		cliSHA:  cliSHA,
		coreSHA: coreSHA,
		dataDir: home.String(),
		dataUID: os.Getuid(),
	}, installScriptLayout(candidates))
	// pre-stop（批⑮ G1-b 下移）：从这里才开始停 root core。候选过滤/摘要计算/脚本
	// 生成（全部只读纯函数）在旧位置已把核停掉而提权未必发生——下移零代价消除三个
	// 提权前丢核点；弹窗等待（最长 120s）是挪位置消不掉的主暴露面，由 G1-c 兜底
	// 覆盖。preStopped 必须「确实尝试过 且 成功」（F8）：锚缺失时 tunStopCoreForward
	// 不发请求也返回 nil，单看 err==nil 会把「没停过」误当「停过」→ 多余的恢复重启。
	preStopped := false
	if force && env.serviceAnchorExists() {
		if err := tunStopCoreForward(env); err != nil {
			fmt.Printf("warning: pre-reinstall service stop skipped (%v)\n", err)
		} else {
			preStopped = true
		}
	}
	if err := tunRunElevated(env, script); err != nil {
		// 提权失败（2026-12-03 真机事故：弹窗未获批准）= 已停核且安装未做 → 兜底拉回
		return recoverTunAfterFailedReinstall(home, env, preStopped, err)
	}
	// 安装验证（真机 fold-in）：提权成功 ≠ 服务可用——helper 被 SIGKILL 时脚本
	// 未必以非零退出告终，故以"服务 status 可达"为安装成功的判据。
	if err := env.waitForServiceReady(); err != nil {
		// 验证失败同样已停核，同一兜底；重收敛失败点不接（D9）：其错误已自带 `tun on`
		// 指引，再兜一次是同一逻辑重试且使调用序列翻倍。
		return recoverTunAfterFailedReinstall(home, env, preStopped, err)
	}
	fmt.Println("tun: privileged service installed")
	// 只有 reinstall 重收敛：`tun on` 的前置安装（force=false）自身随后就会走
	// converge，且它仍处在锁段一内（持 mutation lock）——在这里再收敛会双重重启，
	// 且 preflight 持锁 × stopStart 等旧 start 退出会复发 H1 锁序反转（批⑭）。
	if force {
		if err := tunReconvergeTunSession(home, env); err != nil {
			return err
		}
	}
	return nil
}

// recoverTunAfterFailedReinstall 批⑮ G1 reinstall 失败兜底：pre-stop 已停 root core
// 之后 reinstall 失败（提权被拒/超时、安装验证失败）→ 尽力拉回 TUN 会话，不再以
// 「静默断网 + state 漂移」收场（2026-12-03 真机事故闭环）。!preStopped（确实没停
// 过核）→ 不欠恢复，透传 cause；settings 未开 TUN（无会话可恢复）或读失败（不臆测
// 意图）→ 同样透传。恢复走 tunReconvergeTunSession（D10）：不经 `tun on` 的陈旧
// 闸门（helper 陈旧正是 reinstall 主场景）、不嵌套完整编排；reconverge 批⑭已去锁
// 无持久化写点，本函数又在锁外调用，无嵌套。恢复成功仍返回非 nil（未完成是事实），
// 失败合并两个错误（reconverge 的错误自带 `tun on` 指引）。
func recoverTunAfterFailedReinstall(home paths.Home, env tunEnv, preStopped bool, cause error) error {
	if !preStopped {
		return cause
	}
	settings, err := store.LoadSettings(home)
	if err != nil || !settings.TunEnabled {
		return cause
	}
	fmt.Printf("warning: reinstall 未完成（%v）；正在恢复 TUN 会话…\n", cause)
	if err := tunReconvergeTunSession(home, env); err != nil {
		return fmt.Errorf("app: reinstall 未完成，TUN 会话恢复失败（root core 已停，网络可能中断）: %w；%v", cause, err)
	}
	return fmt.Errorf("app: reinstall 未完成，TUN 会话已自动恢复（可重试 `tradewind tun reinstall`）: %w", cause)
}

// tunReconvergeTunSession 重装后的 TUN 会话重收敛（真机 fold-in 2）：helper install
// 会 bootout 旧 daemon，root core 随之停下，而 start 进程的健康轮询只通知不自愈
// ——TUN 开启期间重装后会话就此断掉。settings 说 TUN 开 → 复用既有缝隙
// stopStart → spawnStart → waitServiceCore 把会话拉回来（不写 settings、不碰
// sysproxy）；未开启 → 无动作。任一步失败 → 报错并给出恢复指引。
//
// 批⑬ C2：stopStart 失败不再立即放弃。2026-12-02 真机事故里旧 start（pid 53971）
// 被 SIGTERM 后 20s 窗口超时报错，实际数秒后自行退出、单独 `tun on` 即恢复——
// 超时 ≠ 存活，指引 `tun off && tun on` 过重多绕一步。现改为复检（D2：不嗅探
// 错误类型，超时/拒杀/损坏 pidfile 走同一「读 pidfile → 垂死窗口轮询 → 判定」）：
// 已退则留痕继续收敛，仍阻塞才报错。窗口复用 tunDyingWindow（D5）；判据用 pid
// 存活而非 tunDyingWait 的「pidfile 消失」信号（D7：旧 start 被硬杀且 pidfile
// 残留时后者会误判仍存活而放弃收敛）。不自动 fallback `tun on`（批⑬ D1）：失败
// 走显式指引而非嵌套完整编排（原「已持锁嵌套会撞锁」的理由随批⑭ c1-e 去锁失效，
// D1 裁决本身不变）。
//
// 批⑭ c1-e（D4）：整体去锁——本函数无持久化写点（不写 settings/state），spawn+
// waitReady 45s 轮询不该持锁；且批⑬ 版本持锁调 stopStart，与 start 侧关停序列取
// 同一把锁构成锁序反转（同 tun on/off 的 H1，批⑭ F4）。与并发切换编排的交错靠
// 调用方幂等判定兜底（stopStart 失败复检已由批⑬ C2 覆盖）。
func tunReconvergeTunSession(home paths.Home, env tunEnv) error {
	settings, err := store.LoadSettings(home)
	if err != nil {
		return err
	}
	if !settings.TunEnabled {
		return nil
	}
	const guidance = "请执行 `tradewind tun on` 恢复会话"
	if err := env.stopStart(home); err != nil {
		pid, blocking, readErr := oldStartStillBlocking(home, env)
		switch {
		case readErr != nil:
			// 读错误 fail-safe：不因读失败盲继续，视同旧 start 仍持 flock
			return fmt.Errorf("app: 重装后重收敛 TUN 会话失败（停止旧 start）: %v；pidfile 读取失败（%v），视同旧 start 仍在运行；%s", err, readErr, guidance)
		case blocking:
			return fmt.Errorf("app: 重装后重收敛 TUN 会话失败（停止旧 start）: %v；旧 start（pid %d，或 pid 已被复用）仍未退出；%s", err, pid, guidance)
		}
		// 留痕（自愈/收编路径必须留日志——静默继续会掩盖事故形态）：带上 stopStart
		// 的原始失败原因（超时/拒杀/损坏 pidfile 是事后取证的唯一线索）。
		if pid > 0 {
			fmt.Printf("tun: old-start stop failed (%v); re-check: old start (pid %d) exited, continuing re-convergence\n", err, pid)
		} else {
			fmt.Printf("tun: old-start stop failed (%v); re-check: old start exited (pidfile missing or unparseable), continuing re-convergence\n", err)
		}
	}
	if err := env.spawnStart(); err != nil {
		return fmt.Errorf("app: 重装后重收敛 TUN 会话失败（拉起 start）: %v；%s", err, guidance)
	}
	if _, err := tunWaitReady(context.Background(), home, env, true); err != nil {
		return fmt.Errorf("app: 重装后重收敛 TUN 会话失败（TUN core 未就绪）: %v；%s", err, guidance)
	}
	fmt.Println("tun: TUN session re-converged after reinstall")
	return nil
}

// oldStartStillBlocking 批⑬ C2 重收敛复检（只读）：读 pidfile → 可解析 pid →
// env.waitPidExit 在 tunDyingWindow 内轮询其退出。返回 pid（pidfile 消失/不可解析
// 为 0）、旧 start 是否仍阻塞、pidfile 读错误（非 ErrNotExist 的 IO 错误——
// fail-safe 归阻塞臂，由调用方报出，不因读失败盲继续）。损坏 pidfile 视同无运行
// 实例（与 StopW 同语义）；不删 pidfile、不发信号、不持第二把锁（F12）——stale
// pidfile 由 spawnStart 的 LockPIDFile（死进程 flock 必已释放 + truncate 重写）
// 自然收敛（D3）。
func oldStartStillBlocking(home paths.Home, env tunEnv) (pid int, stillUp bool, readErr error) {
	data, err := os.ReadFile(home.PIDFile())
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, true, err
	}
	pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, false, nil
	}
	return pid, !env.waitPidExit(pid, tunDyingWindow), nil
}

func tunUninstallWith(home paths.Home, env tunEnv) error {
	anchor := env.serviceAnchorExists()
	if !anchor && !env.legacyResidueExists() {
		fmt.Println("tun: service is not installed; nothing to do")
		return nil
	}
	if err := tunStopCoreForward(env); err != nil {
		fmt.Printf("warning: pre-uninstall service stop skipped (%v)\n", err)
	}
	if err := tunRunElevated(env, tunUninstallScript()); err != nil {
		return err
	}
	if anchor {
		fmt.Println("tun: privileged service uninstalled")
	} else {
		fmt.Println("tun: legacy helper residue removed")
	}
	return nil
}

// tunRunElevated 把脚本文本交给提权执行缝隙（批⑥b §4.5 I5：不落盘——批⑥写
// 用户数据目录 0700 文件的 R12 窗口随之关闭）。
func tunRunElevated(env tunEnv, script string) error {
	return env.elevate(script)
}

// installSourceSHA 计算安装源文件的 sha256 并校验形状（批⑥b §4.5 摘要绑定）：
// 嵌入脚本的是 `shasum -c` 的期望值，形状不对只会让 root 侧校验静默失配——
// 这里 fail-closed，不让坏摘要进脚本。
func installSourceSHA(label, path string) (string, error) {
	sum, err := sha256SumFile(path)
	if err != nil {
		return "", fmt.Errorf("app: 计算%s摘要失败: %w", label, err)
	}
	if !isSHA256Hex(sum) {
		return "", fmt.Errorf("app: %s摘要不是 64 位十六进制（%s），中止安装", label, path)
	}
	return sum, nil
}

// isSHA256Hex 校验 s 是 64 位十六进制（摘要绑定的形状守卫）。
func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}

// shQuote 单引号包裹转义（含空格/单引号用户名场景，批⑥ §3.3）。
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// appleScriptLiteral 把任意文本包成 AppleScript 字符串字面量（批⑥b §4.5；P2 实测
// 的转义规则：`\`→`\\`、`"`→`\"`、换行→`\n`、回车→`\r`——多行 POSIX sh 源码按
// 此转义后由 `do shell script "…"` 逐字执行）。watcher.go 的 quoteAS 服务固定文案
// 的通知、不覆盖多行脚本，两者不共用。
func appleScriptLiteral(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// newOsaCommand 组装 osascript 命令（纯函数——测试缝）：AppleScript 经标准输入
// 交付（P2 实测：无 -e、无文件参数时 osascript 从 stdin 读脚本，argv 恰为
// ["osascript"]）。脚本文本因此不落盘、不进 osascript 的 argv（`do shell script`
// 起的那个 `sh -c` 进程在执行期间仍带着它，见文件头注释的边界说明）。
func newOsaCommand(ctx context.Context, appleScript string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "osascript")
	cmd.Stdin = strings.NewReader(appleScript)
	return cmd
}

// runOsaScript 经 osascript 执行 AppleScript 片段的生产实现（缝隙——测试注入桩，
// 绝不真实提权）。stdout/stderr 原文返回供失败诊断：脚本的 stderr 经
// `do shell script` 原样透传到 osascript 的 stderr。
var runOsaScript = func(ctx context.Context, appleScript string) (stdout, stderr string, err error) {
	cmd := newOsaCommand(ctx, appleScript)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	runErr := cmd.Run()
	return out.String(), errOut.String(), runErr
}

// runElevatedScript 经 osascript do shell script 提权执行脚本文本（弹窗交互；
// 脚本源码内联进 AppleScript 字符串字面量——`do shell script` 自带 /bin/sh 语义，
// 不再套一层路径）。失败时把 osascript 的输出带进错误——真机首测时 CLI 丢弃了
// 它，只报出含糊的 "exit status 1"，根因（AppleSystemPolicy 拦截）要翻系统日志
// 才看得到。
func runElevatedScript(source string) error {
	ctx, cancel := context.WithTimeout(context.Background(), tunElevateTimeout)
	defer cancel()
	stdout, stderr, err := runOsaScript(ctx,
		"do shell script "+appleScriptLiteral(source)+" with administrator privileges")
	if err == nil {
		return nil
	}
	return elevatedRunError(ctx.Err(), stdout, stderr, err)
}

// elevatedRunError 组装提权失败诊断（纯函数）：三分类——「用户取消弹窗」（osascript
// 以 -128 报 User canceled）／「超时」／「脚本执行失败」（带输出摘要）。
func elevatedRunError(ctxErr error, stdout, stderr string, runErr error) error {
	switch {
	case strings.Contains(stderr, "(-128)"):
		return errors.New("app: 已取消管理员授权弹窗，未执行任何更改")
	case ctxErr != nil:
		return fmt.Errorf("app: 提权执行超时（%s 内弹窗未响应或脚本未结束）", tunElevateTimeout)
	default:
		return fmt.Errorf("app: 提权脚本执行失败（%v）；脚本输出:\n%s", runErr, elevatedOutputSnippet(stdout, stderr))
	}
}

// elevatedOutputMaxBytes 是提权失败诊断携带的输出上限。
const elevatedOutputMaxBytes = 2000

// elevatedOutputSnippet 提权失败时的输出摘要：stderr 在前（诊断信息主体——脚本
// 自身的 stderr 与 osascript 的错误行都在这里），stdout 在后；合计截断到
// elevatedOutputMaxBytes，且不切断多字节字符。
func elevatedOutputSnippet(stdout, stderr string) string {
	var parts []string
	for _, s := range []string{stderr, stdout} {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	joined := strings.Join(parts, "\n")
	if len(joined) <= elevatedOutputMaxBytes {
		return joined
	}
	cut := joined[:elevatedOutputMaxBytes]
	for !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut + "\n…(已截断)"
}
