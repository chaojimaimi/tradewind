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
	"strings"
	"time"
	"unicode/utf8"

	"github.com/chaojimaimi/tradewind/internal/paths"
)

// tunElevateTimeout 提权执行的有界等待：弹窗等待含用户输入 + 安装脚本执行自测与
// helper install，超时明确报错不无限挂起。
const tunElevateTimeout = 120 * time.Second

// errElevateCanceled 取消弹窗哨兵（elevatedRunError 取消臂改返回它；文案不变）：
// 兜底凭 errors.Is 识别「脚本一行未执行」的取消臂、零动作透传（批⑯ D2）。
var errElevateCanceled = errors.New("app: 已取消管理员授权弹窗，未执行任何更改")

// errElevateTimeout 提权超时哨兵：elevatedRunError 超时臂以 %w 包裹它返回——对外
// 文案逐字不变，但可被 errors.Is 识别（批⑯ D9 在超时臂插入孤儿脚本等待）。
// 两个哨兵的前缀形态刻意不同：取消臂裸返回哨兵（故 errElevateCanceled 自带
// `app: `），超时臂经 `app: %w` 包裹（故不带）——改任一臂的包裹方式须同步另一个，
// 否则对外文案会出现双重前缀或丢前缀。
var errElevateTimeout = errors.New("提权执行超时")

// errTunHelperStale / errTunCoreStale 已装服务与当前 CLI / 数据目录内核不一致（R4 陈旧检测）。
// `tun on` 的 preflight 与 `tun install` 的守卫（批⑰ G1）共用：errors.Is 可识别，文案只有一份。
var (
	errTunHelperStale = errors.New("app: 服务二进制已陈旧（self-update 后），请先执行 `tradewind tun reinstall`")
	errTunCoreStale   = errors.New("app: 服务内核副本已陈旧（self-update --core 后），请先执行 `tradewind tun reinstall`")
)

// tunOrphanGrace 提权超时后、探针之前的等待（批⑯ D9：runElevatedScript 超时只杀
// osascript，root 脚本进程不随之中止；先让它收敛再探针。变量缝：单测缩短）。
var tunOrphanGrace = 15 * time.Second

// TunInstall 编排 `tradewind tun install`（幂等）：已装且 helper 与 root 内核副本
// 均与当前一致 → no-op；已装但任一陈旧 → 拒绝并指引 `tradewind tun reinstall`
// （批⑰ G1）；未安装 → 生成脚本 → 提权执行 → 安装验证。root（sudo）运行直接
// 拒绝（批⑬ C1 守卫——DATA_UID=0 的安装必然失败）。本函数在测试中永远经桩
// elevate，绝不真实提权。
func TunInstall(home paths.Home) error {
	return tunInstallWith(home, productionTunEnv(home), false)
}

// TunReinstall 编排 `tradewind tun reinstall`（R4 陈旧修复）：强制重拷 helper + 内核
// root 副本 + helper install + bootstrap（批⑯ G1：停核随 root 脚本 `helper install`
// 内的 `launchctl bootout` 发生在授权之后——弹窗等待期间核保持在线，取消弹窗 =
// 零改动；旧服务收 SIGTERM 在自己 Run 的 ctx.Done 分支优雅停核，见 D1/F3）。root
// （sudo）运行直接拒绝（批⑬ C1 守卫）。TUN 开启期间，安装验证通过后把会话重收敛
// 回来（见 tunReconvergeTunSession）。
func TunReinstall(home paths.Home) error {
	return tunInstallWith(home, productionTunEnv(home), true)
}

// TunUninstall 编排 `tradewind tun uninstall`：提权 bootout + 清 plist/日志/锚文件/
// 遗留 helper/各候选三文件（批⑯ D3：与 reinstall 同型——用户侧 pre-stop 已删，停核
// 随脚本第一步的 `launchctl bootout` 发生在授权之后，取消弹窗 = 零改动）。锚与遗留
// 残留都不在 → no-op；只有遗留残留（失败安装留下的 root 属主 helper、没有
// service.json）同样走提权清理（卸载是收敛手段，必须永远可用）。
func TunUninstall(home paths.Home) error {
	return tunUninstallWith(home, productionTunEnv(home))
}

// tunRunningAsRoot CLI 进程是否以 root 运行（批⑬ C1 的包级 var 测试缝，D4：守卫
// 判据是 CLI 自身 uid、与服务状态无关，故不像编排缝隙放 tunEnv；同包先例
// processCommand/runOsaScript）。判据用 Getuid() 与安装脚本 dataUID 的表达式同源
// （D6）——sudo 下两者皆 0，守卫拦的正是「uid 0 生成 DATA_UID=0」这条链。
var tunRunningAsRoot = func() bool { return os.Getuid() == 0 }

func tunInstallWith(home paths.Home, env tunEnv, force bool) error {
	// 批⑬ C1 root 守卫（先于 no-op 判定与提权弹窗——不触任何缝隙）：sudo 下
	// uid=0 直通脚本生成 DATA_UID=0，helper install 必然 usage 失败，且 root CLI
	// 连 broker 被 peer-uid 白名单拒（2026-12-02 真机事故起源）。
	if tunRunningAsRoot() {
		return errors.New("app: 特权服务安装须以普通用户运行（sudo 下会以 uid 0 生成安装脚本，" +
			"helper install 必然 usage 失败）；请直接运行该命令，CLI 会经 osascript 弹窗自提权")
	}
	if !force && env.serviceAnchorExists() {
		return tunInstalledOutcome(home, env) // 幂等 no-op（nil）或陈旧拒绝（批⑰ G1）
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
	// 批⑯ G1：不再有用户侧 pre-stop——弹窗等待（最长 120s）期间核保持在线；停核随
	// root 脚本 `helper install` 的 `launchctl bootout` 发生在授权之后（D1/F3：旧服务
	// 收 SIGTERM 在自己 Run 的 ctx.Done 分支优雅停核并删 core.pid，服务持有自己的
	// 子进程句柄，pid 复用面为零）。取消弹窗 = 脚本一行未执行 = 核/代理/守护全部
	// 原样；授权后失败欠恢复的场景由 recoverTunAfterFailedReinstall 按状态判据兜底。
	//
	// 兜底只接 reinstall（force）：force=false 的调用点是 `tun on` 锁段一内的 preflight
	// 安装（tunPreflightOn → 锚缺失才装）——那时本就没有可保护的会话，失败不欠恢复；
	// 且在该锁内重收敛会在持 mutation lock 时 stopStart，复发批⑭ 消除的 H1 锁序反转
	// （批⑯ 域审 P1：批⑮的 preStopped 门对 force=false 恒 false，换成 TunEnabled 判据
	// 后这条路径才暴露）。CLI `tun install` 同理不兜底（批⑮ 语义不变）。
	recoverOnFailure := func(err error) error {
		if !force {
			return err
		}
		return recoverTunAfterFailedReinstall(home, env, err)
	}
	if err := tunRunElevated(env, script); err != nil {
		// 提权失败（2026-12-03 真机事故：弹窗未获批准）→ 兜底按状态判据分流
		return recoverOnFailure(err)
	}
	// 安装验证（真机 fold-in）：提权成功 ≠ 服务可用——helper 被 SIGKILL 时脚本
	// 未必以非零退出告终，故以"服务 status 可达"为安装成功的判据。
	if err := env.waitForServiceReady(); err != nil {
		// 验证失败同样接同一兜底（按状态判据分流）；重收敛失败点不接（批⑮ D9）：
		// 其错误已自带 `tun on` 指引，再兜一次是同一逻辑重试且使调用序列翻倍。
		return recoverOnFailure(err)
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

// tunInstalledOutcome 服务已安装时非 force `tun install` 的唯一出路（批⑰ G1）：helper 与 root
// 内核副本皆与当前一致 → 幂等 no-op；否则拒绝并指引 `tradewind tun reinstall`。
// WHY 不再「陈旧就照常提权重装」：重装脚本会 bootout 旧服务（停核）再 bootstrap，而收尾的会话
// 重收敛只属于 reinstall（force 门控——force=false 的另一调用点是 `tun on` 锁段一内锚缺失时的
// 前置安装，那里不能重收敛，见 tunInstallWith 内注释）——放行的结果是「命令成功、exit 0、
// TUN 静默死亡」。两项同时陈旧只报 helper：reinstall 一次把两者都换新。
func tunInstalledOutcome(home paths.Home, env tunEnv) error {
	if !env.helperMatchesCurrent() {
		return errTunHelperStale
	}
	if !env.coreMatchesCurrent(home) {
		return errTunCoreStale
	}
	fmt.Println("tun: service already installed and up to date; nothing to do")
	return nil
}

func tunUninstallWith(home paths.Home, env tunEnv) error {
	anchor := env.serviceAnchorExists()
	if !anchor && !env.legacyResidueExists() {
		fmt.Println("tun: service is not installed; nothing to do")
		return nil
	}
	// 批⑯ G1/D3：同型 pre-stop 一并删除——uninstall 同样在授权弹窗之前停核、取消
	// 即断网（§7.17① 的教训是同型模式要穷举调用点）；脚本第一步就是
	// `launchctl bootout`（tun_script.go），停核语义与 reinstall 完全对称地移入
	// 授权之后。取消弹窗 = 零改动。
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
// 以 -128 报 User canceled，返回 errElevateCanceled 哨兵）／「超时」（返回以 %w
// 包裹 errElevateTimeout 的错误，对外文案不变、可被 errors.Is 识别）／「脚本执行
// 失败」（带输出摘要）。
func elevatedRunError(ctxErr error, stdout, stderr string, runErr error) error {
	switch {
	case strings.Contains(stderr, "(-128)"):
		return errElevateCanceled
	case ctxErr != nil:
		return fmt.Errorf("app: %w（%s 内弹窗未响应或脚本未结束）", errElevateTimeout, tunElevateTimeout)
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
