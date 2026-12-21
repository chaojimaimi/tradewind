import Darwin
import Foundation

/// CLI 进程执行抽象（测试注入 fake，绝不真拉 tradewind 进程）。
protocol CommandLineRunning {
    /// 执行 CLI 子命令并返回 stdout；tolerate 中的非零退出码不算失败
    /// （status 的退出码契约 0/1：1=内核异常但 JSON 仍有效，M2-plan §2.5）。
    func run(_ args: [String], tolerate: Set<Int32>) async throws -> String
    /// 加长超时变体（M3-plan §11.2-4 评审 P1-3）：settings/autostart/subs 写编排
    /// 持 mutation.lock 最长 35s + reload 失败降级重启 15s，默认 10s SIGKILL
    /// 会制造半完成态。默认实现转发常规 run（fake 无进程可杀，超时仅真实执行器
    /// 需要语义；单测以覆写本方法断言注入的超时值）。
    func runWithTimeout(_ args: [String], timeout: TimeInterval, tolerate: Set<Int32>) async throws -> String
    /// stdin 携带内容变体（批③ c6 enhance set：内容经 stdin 传 CLI，不经 argv）。
    /// 默认实现转发 runWithTimeout 并丢弃 input（fake 无进程；真实执行器覆写）。
    func runWithInput(_ args: [String], input: String, timeout: TimeInterval, tolerate: Set<Int32>) async throws -> String
}

extension CommandLineRunning {
    func run(_ args: [String]) async throws -> String {
        try await run(args, tolerate: [])
    }

    func runWithTimeout(_ args: [String], timeout: TimeInterval) async throws -> String {
        try await runWithTimeout(args, timeout: timeout, tolerate: [])
    }

    /// 协议默认转发：调用方不感知实现差异（真实执行器覆写为有界等待）。
    func runWithTimeout(_ args: [String], timeout: TimeInterval, tolerate: Set<Int32>) async throws -> String {
        try await run(args, tolerate: tolerate)
    }

    /// stdin 变体默认转发（丢弃 input；真实执行器覆写为管道写入）。
    func runWithInput(_ args: [String], input: String, timeout: TimeInterval, tolerate: Set<Int32>) async throws -> String {
        try await runWithTimeout(args, timeout: timeout, tolerate: tolerate)
    }

    func runWithInput(_ args: [String], input: String, timeout: TimeInterval) async throws -> String {
        try await runWithInput(args, input: input, timeout: timeout, tolerate: [])
    }
}

/// tradewind CLI 的路径解析：环境变量显式指定优先，其次探测常见安装位置
/// （os.Executable 语义对齐：发版位置不定，M2-plan §2.3 同理）。
enum CLIPath {
    static let envKey = "TRADEDWIND_CLI"

    static func resolve(environment: [String: String] = ProcessInfo.processInfo.environment,
                        fileExists: (String) -> Bool = { FileManager.default.isExecutableFile(atPath: $0) }) -> String? {
        if let explicit = environment[envKey], !explicit.isEmpty, fileExists(explicit) {
            return explicit
        }
        for candidate in ["/opt/homebrew/bin/tradewind", "/usr/local/bin/tradewind"] where fileExists(candidate) {
            return candidate
        }
        // 批⑦ §3.6：DMG 安装器落位的数据目录候选（home 与 InstallerSupport.homeDir
        // 同源，TRADEDWIND_HOME 可覆盖）。homebrew 优先于数据目录——尊重 tarball
        // 用户显式安装与 self-update 通道。
        let dataDirCandidate = InstallerSupport.homeDir(environment: environment) + "/tradewind"
        return fileExists(dataDirCandidate) ? dataDirCandidate : nil
    }
}

/// 真实 CLI 执行器：同步 Process + 有界等待（超时 SIGTERM→宽限→SIGKILL，绝不挂死壳）。
struct CommandLineRunner: CommandLineRunning {
    let executablePath: String
    /// SIGTERM→SIGKILL 升级的宽限窗（batch10 §2.10 缝：生产 2s，测试注入毫秒级）。
    let gracePeriod: TimeInterval
    /// 控制面操作的安全上限；status/select 等本机 socket 操作毫秒级即可
    static let defaultTimeout: TimeInterval = 10
    /// SIGKILL 升级前的 SIGTERM 宽限（batch10 §2.10②：给优雅收尾留 2s）。
    static let defaultGracePeriod: TimeInterval = 2

    /// gracePeriod 默认值使既有调用点（CoreBridge.live 等）零改动；
    /// 测试经该参数注入毫秒级宽限（batch10 §2.10 可注入缝）。
    init(executablePath: String, gracePeriod: TimeInterval = CommandLineRunner.defaultGracePeriod) {
        self.executablePath = executablePath
        self.gracePeriod = gracePeriod
    }

    /// async 包装：fork/exec + 忙等整体卸到后台线程（WHY v0.4.6，2026-11-19 用户反馈
    /// 点开 popover/开关 sysproxy 明显卡顿根治——调用方全在 @MainActor，同步实现曾把
    /// status 的 ~50-200ms 与 networksetup 的数百 ms 全压在主线程忙等）。
    /// struct 值类型捕获进 @Sendable 闭包安全（仅含 String 常量）。
    func run(_ args: [String], tolerate: Set<Int32>) async throws -> String {
        try await Task.detached { try self.runBlocking(args, tolerate: tolerate, timeout: Self.defaultTimeout) }.value
    }

    /// 加长超时路径（M3-plan §11.2-4）：整体等待上限由调用方传入而非 defaultTimeout。
    func runWithTimeout(_ args: [String], timeout: TimeInterval, tolerate: Set<Int32>) async throws -> String {
        try await Task.detached { try self.runBlocking(args, tolerate: tolerate, timeout: timeout) }.value
    }

    /// stdin 携带内容变体（批③ c6 enhance set：内容经 stdin 传 CLI，不经 argv——
    /// ps 可见面为零）。整体卸后台线程，与 run 同款有界等待。
    func runWithInput(_ args: [String], input: String, timeout: TimeInterval,
                      tolerate: Set<Int32>) async throws -> String {
        try await Task.detached {
            try self.runBlocking(args, tolerate: tolerate, timeout: timeout, stdin: input)
        }.value
    }

    /// 同步实现体（仅经 detached 任务在后台线程执行，非隔离）。
    /// 有界执行（batch10 §2.10 / F12）：①stdout/stderr 各起专用串行队列读循环，
    /// 阻塞读只困住自己管道（旧实现 availableData 在主等待线程阻塞读，deadline
    /// 只在两次阻塞之间生效，静默子进程=超时失效壳挂死）；②主等待到 deadline →
    /// SIGTERM → gracePeriod 仍活 → SIGKILL → waitUntilExit（旧实现 SIGTERM 后
    /// 无界等待，忽略 SIGTERM 的子进程=壳永久挂起）；③读循环有界 join。
    /// timedOut 抛出语义、协议超时档、stderr 丢弃纪律均不变（R9 契约面）。
    private func runBlocking(_ args: [String], tolerate: Set<Int32>, timeout: TimeInterval,
                             stdin: String? = nil) throws -> String {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: executablePath)
        process.arguments = args
        let stdout = Pipe()
        let stderr = Pipe()
        process.standardOutput = stdout
        process.standardError = stderr
        if let stdin, !stdin.isEmpty {
            let inputPipe = Pipe()
            process.standardInput = inputPipe
            dispatchStdin(Data(stdin.utf8), to: inputPipe.fileHandleForWriting)
        }
        do {
            try process.run()
        } catch {
            // spawn 失败无退出码可带：哨兵 -1（批⑪ c9，S9）
            throw CoreBridgeError.cliFailed(command: args.first ?? "tradewind", status: -1)
        }
        // 父侧写端即刻关闭：EOF=所有写端关闭，父侧从不写子进程的 stdout/stderr，
        // 不关则子进程死后读循环可能永远等不到 EOF（Pipe 对象保活写端句柄）。
        stdout.fileHandleForWriting.closeFile()
        stderr.fileHandleForWriting.closeFile()
        let stdoutBox = PipeBox(handle: stdout.fileHandleForReading)
        let stderrBox = PipeBox(handle: stderr.fileHandleForReading)
        let readers = DispatchGroup()
        startReader(group: readers, box: stdoutBox, label: "tradewind.stdout-reader")
        startReader(group: readers, box: stderrBox, label: "tradewind.stderr-reader")

        let timedOut = awaitExitOrEscalate(process, timeout: timeout)
        // ③ join 读循环：进程已死则 EOF 立即到达；上限=宽限+排空裕量（落在整体
        // deadline+grace 界内），防「子进程的子进程继承写端存活」的极端形态挂死 join。
        _ = readers.wait(timeout: .now() + gracePeriod + 0.5)
        if timedOut {
            throw CoreBridgeError.timedOut(command: args.first ?? "tradewind")
        }
        if process.terminationStatus != 0 && !tolerate.contains(process.terminationStatus) {
            // 批⑪ c9（S9）：退出码随错误透传（面板 toast「（退出码 N）」分类依据）
            throw CoreBridgeError.cliFailed(command: args.first ?? "tradewind",
                                            status: process.terminationStatus)
        }
        _ = stderrBox.text // 错误信息不进壳日志/弹窗：可能含本机路径（错误信息不泄露内部细节）
        return stdoutBox.text
    }

    // MARK: 进程 IO 与生命周期（私有，函数 ≤50 行）

    /// stdin 异步派发写侧（原样保留，§2.10④）：进程读侧未消费时大内容不阻塞读侧
    /// （管道缓冲死锁防御）。WHY try?：非 throwing write(_:) 遇 EPIPE（进程早退
    /// 已关读侧，典型=超时被 terminate）抛 NSFileHandleOperationException，GCD 闭包内
    /// 未捕获 ObjC 异常直接终止 app（code-reviewer P2-3）。
    private func dispatchStdin(_ data: Data, to handle: FileHandle) {
        DispatchQueue.global(qos: .userInitiated).async {
            try? handle.write(contentsOf: data)
            handle.closeFile()
        }
    }

    /// 专用串行队列读循环（§2.10①）：readData(ofLength:) 分块到 EOF。封顶后继续
    /// 读到 EOF 但丢弃超额（旧 readAll 在封顶处 break——子进程被自己写满的管道
    /// 卡死，正常大输出必被误判超时；读到 EOF 让其自然收场，累计仍封顶 1MB）。
    private func startReader(group: DispatchGroup, box: PipeBox, label: String) {
        group.enter()
        DispatchQueue(label: label, qos: .userInitiated).async {
            box.drainToEOF(chunkBytes: Self.readChunkBytes, capBytes: Self.maxPipeBytes)
            group.leave()
        }
    }

    /// 主等待 + 杀伤升级（§2.10②）：deadline 内 20ms 轮询；到点 terminate()
    /// （SIGTERM——对 CLI 的 mutation.lock flock 释放语义相同，进程死亡锁即解，
    /// c2 审查 P2 注释修正）→ gracePeriod 内仍活 → kill(SIGKILL) 强杀兜底
    /// （F12 根因②：忽略 SIGTERM 的子进程不再能挂死壳）→ waitUntilExit。
    /// 返回是否超时；timedOut 语义不变（写编排可能已部分生效——settings.yaml
    /// 先落盘后 reload，消费方不得按普通失败回退乐观回显），抛点统一移到读循环
    /// join 之后（资源确定性收尾）。
    private func awaitExitOrEscalate(_ process: Process, timeout: TimeInterval) -> Bool {
        // 批⑫ D4：terminationHandler + 信号量替代 20ms/5ms 忙等——每次 CLI 调用的
        // 完成检测不再最多推迟 20ms；长任务（delay 300s ≈15k 次、self-update 180s
        // ≈9k 次唤醒）不再持续阻止后台线程进入低功耗空闲。
        let exited = DispatchSemaphore(value: 0)
        process.terminationHandler = { _ in exited.signal() }
        guard process.isRunning else {
            process.waitUntilExit() // 已退出：直接收割（handler 可能同步触发过）
            return false
        }
        guard exited.wait(timeout: .now() + timeout) == .timedOut else {
            process.waitUntilExit()
            return false
        }
        process.terminate() // SIGTERM
        if process.isRunning, exited.wait(timeout: .now() + gracePeriod) == .timedOut {
            // SIGTERM 无效时强杀；进程恰在判定与调用之间退出则 kill 返回 -1，无害
            kill(process.processIdentifier, SIGKILL)
        }
        process.waitUntilExit()
        return true
    }

    /// 管道读缓冲 + 读循环宿主：读队列独占 handle 与累计的写，主线程 join 后读
    /// text（group.wait 先行建立 happens-before，锁兜底互斥）；@unchecked Sendable
    /// 合规跨队列捕获（FakeRunner 同款形态）。
    private final class PipeBox: @unchecked Sendable {
        private let lock = NSLock()
        private var data = Data()
        private let handle: FileHandle

        init(handle: FileHandle) {
            self.handle = handle
        }

        /// 分块阻塞读到 EOF（专用队列上执行，阻塞只困住本管道）；封顶后丢弃超额。
        func drainToEOF(chunkBytes: Int, capBytes: Int) {
            while true {
                let chunk = handle.readData(ofLength: chunkBytes)
                if chunk.isEmpty { break } // EOF
                lock.withLock {
                    guard data.count < capBytes else { return } // 单管道封顶 1MB（防御异常输出）
                    data.append(chunk)
                }
            }
        }

        /// 解码失败回空串（旧 readAll 同款语义，契约面不变）。
        var text: String {
            lock.withLock { String(data: data, encoding: .utf8) ?? "" }
        }
    }

    /// 读循环分块大小（64KB：管道缓冲量级，块数少且不占过多内存）。
    private static let readChunkBytes = 64 << 10
    /// 单管道累计封顶（控制面输出不应超 1MB，防御异常输出，旧 readAll 同款上限）。
    private static let maxPipeBytes = 1 << 20
}

/// 控制面桥（M2-plan §2.1）：壳全部启停/切换/模式操作走 CLI 子进程，
/// 全部机器可读输出；壳不解析人读文本。
final class CoreBridge {
    private let runner: CommandLineRunning
    /// detached start 动作注入点（审查 P3-3）：生产默认 Process spawn（见 spawnDetached），
    /// 单测替换为 no-op——"壳层单测绝不真拉 tradewind 进程"契约对纯 spawn 同样适用
    /// （真机装有 CLI 时，无缝隙的 start 测试会拉起用户真内核）。
    var startDetached: () throws -> Void

    init(runner: CommandLineRunning) {
        self.runner = runner
        self.startDetached = { try CoreBridge.spawnDetached() }
    }

    /// 默认桥：解析 CLI 路径失败显式报错（壳按"CLI 不可用"降级，控制面禁用）。
    static func live() throws -> CoreBridge {
        guard let path = CLIPath.resolve() else {
            throw CoreBridgeError.cliNotFound
        }
        return CoreBridge(runner: CommandLineRunner(executablePath: path))
    }

    /// status --json；exit 1（内核异常）不视为进程错误——stdout JSON 仍是有效状态。
    /// WHY async：CLI 子进程经 runner 卸后台，5s 周期探测不再阻塞主线程（v0.4.6）。
    func status() async throws -> StatusReport {
        let output = try await runner.run(["status", "--json"], tolerate: [1])
        return try StatusReport.decode(output.trimmingCharacters(in: .whitespacesAndNewlines))
    }

    /// 网页面板入口 URL（panel --url 仅打印不开浏览器）。
    func panelURL() async throws -> String {
        try await runner.run(["panel", "--url"]).trimmingCharacters(in: .whitespacesAndNewlines)
    }

    /// 切换节点（组名/节点名含 emoji 由 CLI 侧 PathEscape 处理，原样传参即可）。
    /// 批⑪ c6：65s write 档——Go 编排在调用层 AcquireMutationLock（nodes.go:69），
    /// 锁等待上限 mutationWait=35s，10s 默认档会把正常等锁误判超时（sysProxy 先例）。
    func select(group: String, node: String) async throws {
        _ = try await runner.runWithTimeout(["select", group, node], timeout: Self.writeTimeout)
    }

    /// 清除 URLTest/Fallback 组的手动固定节点，恢复自动测速选择（v0.4.16）。
    /// 批⑪ c6：65s write 档（同 select——Go unpin 编排持 mutation.lock，最坏等锁 35s）。
    func unpin(group: String) async throws {
        _ = try await runner.runWithTimeout(["unpin", group], timeout: Self.writeTimeout)
    }

    /// 出站模式热切换（rule|global|direct；非法值由 CLI 校验并报错）。
    /// 批⑪ c6：65s write 档（Go mode 编排持 mutation.lock，mode.go:39）。
    func setMode(_ mode: String) async throws {
        _ = try await runner.runWithTimeout(["mode", mode], timeout: Self.writeTimeout)
    }

    /// 系统代理开关（幂等语义由 CLI 保证；networksetup 可达数百 ms，async 化主因之一）。
    /// WHY 65s write 档（批④终审 P2）：SysProxyOn/Off 已纳 mutation.lock（最坏等锁
    /// 35s），10s 档会把正常等待误判超时抛"可能已部分生效"。
    func sysProxy(on: Bool) async throws {
        _ = try await runner.runWithTimeout(["sysproxy", on ? "on" : "off"], timeout: Self.writeTimeout)
    }

    /// 停止内核编排超时（批⑪ c6）：Go StopW 等 stopTimeout=20s（stop.go:17/:58），
    /// 30s 留余量——10s 档会在优雅管线（含系统代理精确还原）中途 SIGTERM 壳侧子进程。
    static let stopTimeout: TimeInterval = 30

    /// 测速编排超时（批⑪ c6）：Go 测速最坏 ceil(N/8)*5s（nodes.go:298-312，
    /// delayConcurrency=8、DefaultDelayTimeoutMS=5000）——300 节点可达 190s，
    /// 300s 留余量。仅放宽壳侧上限，CLI 内界不变。
    static let delayTimeout: TimeInterval = 300

    /// 停止内核（优雅管线含系统代理精确还原）。
    func stopCore() async throws {
        _ = try await runner.runWithTimeout(["stop"], timeout: Self.stopTimeout)
    }

    /// 组延迟测试（CLI delay [group]；有界并发 ≤8 由 CLI 保证，M1-plan §9）。
    func runDelay(group: String) async throws {
        _ = try await runner.runWithTimeout(["delay", group], timeout: Self.delayTimeout)
    }

    /// 前台拉起内核（detached 子进程：壳退出不影响内核，M2-plan §2.1）。
    /// WHY 保持同步：纯 spawn 不等待子进程（毫秒级返回），无主线程阻塞问题。
    func startCoreDetached() throws {
        try startDetached()
    }

    /// spawn 实现体（生产默认注入；静态私有：无实例状态，单测不可达）。
    private static func spawnDetached() throws {
        let process = Process()
        guard let path = CLIPath.resolve() else {
            throw CoreBridgeError.cliNotFound
        }
        process.executableURL = URL(fileURLWithPath: path)
        process.arguments = ["start"]
        // WHY detach + discard stdout：start 前台阻塞，壳是观察者不能等它
        process.standardOutput = FileHandle.nullDevice
        process.standardError = FileHandle.nullDevice
        try process.run()
    }

    // MARK: 设置窗口桥（M3-plan §11.2-10：全部经 CLI 机器可读输出，壳不写 YAML）

    /// 写编排操作的加长超时（M3-plan §11.2-4 评审 P1-3/c2 审查 P2）：最坏路径
    /// 串行段 = 等锁 35s + 探测 2s + PUT 2s + 降级重启 15s + retarget 数秒 ≈ 60s+，
    /// 取 65s 留裕量（45s 会把壳 SIGTERM 在 retarget 前——半完成态正是本设计要消灭的）。
    static let writeTimeout: TimeInterval = 65

    /// TUN 编排超时（批⑥ §4）：90s——首装含提权弹窗等待用户输入 + 编排就绪判定
    /// 窗口 45s + 失败回滚重拉，65s write 档不够（settings set 65s 先例的加长档）。
    static let tunTimeout: TimeInterval = 90

    /// TUN 模式开关（批⑥ §4）：`tun on|off` 编排（含服务首装/就绪等待/失败回滚），
    /// 绝不经 settings set tun_enabled（Go 侧双入口封死）。
    func setTUN(enabled: Bool) async throws {
        _ = try await runner.runWithTimeout(["tun", enabled ? "on" : "off"], timeout: Self.tunTimeout)
    }

    /// `settings get --json`：通用页初始值数据源（读操作，常规 10s 足够）。
    func settingsGetJSON() async throws -> SettingsSnapshot {
        let output = try await runner.run(["settings", "get", "--json"])
        return try SettingsSnapshot.decode(output.trimmingCharacters(in: .whitespacesAndNewlines))
    }

    /// `settings set <key> <value>`：65s 加长超时（写编排含热重载/降级重启链）。
    func settingsSet(key: String, value: String) async throws {
        _ = try await runner.runWithTimeout(["settings", "set", key, value], timeout: Self.writeTimeout)
    }

    /// `settings reset`：恢复默认，走同一写编排（mixed_port 定制时含 retarget 联动）。
    func settingsReset() async throws {
        _ = try await runner.runWithTimeout(["settings", "reset"], timeout: Self.writeTimeout)
    }

    /// `subs interval <target> <mode>`（c3 订阅页同用）；65s（持 mutation.lock）。
    func subsInterval(target: String, mode: String) async throws {
        _ = try await runner.runWithTimeout(["subs", "interval", target, mode], timeout: Self.writeTimeout)
    }

    /// 当前订阅的自动更新间隔写入（通用页 interval select 的动作）。
    /// WHY 壳侧定位 current：Go resolveProfile 仅按 uid/name 精确匹配（subs.go:170），
    /// 不支持 "current" 关键字（c1 实况）——经 status --json 的 profile.uid 解析
    /// （机器可读输出契约不变）；无当前订阅显式报错，不静默写错条目。
    func subsIntervalCurrent(mode: String) async throws {
        let report = try await status()
        guard !report.profile.uid.isEmpty else {
            throw CoreBridgeError.noCurrentProfile
        }
        try await subsInterval(target: report.profile.uid, mode: mode)
    }

    /// `autostart status --json`：开机自启开关初始值数据源（读操作）。
    func autostartStatusJSON() async throws -> AutostartStatus {
        let output = try await runner.run(["autostart", "status", "--json"])
        return try AutostartStatus.decode(output.trimmingCharacters(in: .whitespacesAndNewlines))
    }

    /// `autostart on|off`：launchctl load/unload（on 含 manual 实例迁移 stop）。
    func autostart(on: Bool) async throws {
        _ = try await runner.runWithTimeout(["autostart", on ? "on" : "off"], timeout: Self.writeTimeout)
    }

    /// `list --json`：间隔 select 初值数据源（当前条目定位）。
    /// 完整订阅卡解码模型见 subsListJSON（c3）。
    func listJSON() async throws -> [ProfileIntervalEntry] {
        let output = try await runner.run(["list", "--json"])
        return try ProfileIntervalEntry.decodeArray(output.trimmingCharacters(in: .whitespacesAndNewlines))
    }

    // MARK: 订阅管理页桥（M3-plan §11.3 页 1，c3；写操作全部走 65s writeTimeout）

    /// `list --json`（订阅卡全量数据源）：与 listJSON 同 CLI 读，解码模型不同
    /// （完整订阅卡 vs 通用页间隔初值裁剪——两模型并存系 SettingsModel 不动的约束）。
    func subsListJSON() async throws -> [SubsCardEntry] {
        let output = try await runner.run(["list", "--json"])
        return try SubsCardEntry.decodeArray(output.trimmingCharacters(in: .whitespacesAndNewlines))
    }

    /// `add <url> [--name <name>]`：URL 导入（file 型导入不做 UI，仅 URL 路径）。
    /// WHY flags 前置（cmdAdd 实况核对）：Go flag 在首个非 flag 参数处停止解析——
    /// `add <url> --name X` 的 `--name X` 会被吞为位置参数，名称静默丢失。
    /// 名称空白则省略 --name（Go 默认取 URL host）。
    func subsAdd(url: String, name: String) async throws {
        var args = ["add"]
        if !name.isEmpty { args += ["--name", name] }
        args.append(url)
        _ = try await runner.runWithTimeout(args, timeout: Self.writeTimeout)
    }

    /// `update <target>`：拉取更新 + 合成 + 热重载（target=uid|name）。
    func subsUpdate(target: String) async throws {
        _ = try await runner.runWithTimeout(["update", target], timeout: Self.writeTimeout)
    }

    /// `use <target>`：切换当前订阅 + 合成 + 热重载。
    func subsUse(target: String) async throws {
        _ = try await runner.runWithTimeout(["use", target], timeout: Self.writeTimeout)
    }

    /// `subs delete <target> [--force]`：删除订阅；current 需 force（Go 侧保护，
    /// 删除后裸内核态语义与提示文案归 SubsModel）。WHY 位置参数在前（cmdSubs
    /// 实况核对）：fs.Parse(args[2:]) 先取 target 再解析余下 flag，`--force`
    /// 置于 target 前会因多余位置参数报错。
    func subsDelete(target: String, force: Bool) async throws {
        var args = ["subs", "delete", target]
        if force { args.append("--force") }
        _ = try await runner.runWithTimeout(args, timeout: Self.writeTimeout)
    }

    /// `subs rename <target> <new_name>`：订阅卡 ✎ 重命名（纯索引写，Go 不触发
    /// reload）。WHY 与 cmdSubs rename 直取形态对应——rename 无 flag 项，壳侧
    /// 全位置参数传四元素数组，subsAdd 的 flags 前置教训不适用； newName 以
    /// "-" 开头也不会被误解析（Go 侧不经 flag.FlagSet）。
    func subsRename(target: String, name: String) async throws {
        _ = try await runner.runWithTimeout(["subs", "rename", target, name], timeout: Self.writeTimeout)
    }

    // MARK: 统一更新中心桥（批⑧ §2.6：批⑤ 退役的自升级桥复活 + update check 新增
    // ——CLI/内核/面板三组件「检查 + 手动升级」回归壳面；Sparkle（UpdateService）只管
    // 壳 App 自身零触碰。CLI `version --check`/`self-update` 的守护/CLI 场景 fallback
    // 定位不变（DESIGN #22），「壳内不消费其 --json 输出」的批⑤约束自本批对更新中心放开）

    /// 更新检查超时（批⑧ §2.2）：单组件 30s 闸门 × 三组件串行最坏 ~90s，120s 留裕量。
    static let updateCheckTimeout: TimeInterval = 120

    /// 组件升级超时（批⑧ §2.6）：CLI 行含内核停启握手、面板行含下载/校验/解包/换目录
    /// 全链——写动词 runWithTimeout 先例的再加长档（65s 档不够）。CLI/panel 档。
    static let selfUpdateTimeout: TimeInterval = 180

    /// 内核组件升级超时（batch⑱）：TUN 形态一键链 reinstall = 下载 60s + 授权弹窗
    /// 120s + 脚本验证 + 会话重收敛，最坏约 285s，420s 留余量（180s 档会误杀半完成态）。
    static let selfUpdateCoreTimeout: TimeInterval = 420

    /// `update check --json`：恒退出 0 契约——错误折进组件 error 字段（部分成功也要展示）。
    func updateCheckJSON() async throws -> UpdateCenterReport {
        let output = try await runner.runWithTimeout(["update", "check", "--json"],
                                                     timeout: Self.updateCheckTimeout)
        return try UpdateCenterReport.decode(output.trimmingCharacters(in: .whitespacesAndNewlines))
    }

    /// `self-update --json`（CLI 组件升级：停内核再拉起，代理连接短暂中断——按钮文案标注）。
    /// 返回解码 report（batch⑱：note 附注透传 toast 的数据面）。
    func selfUpdateJSON() async throws -> EnhanceOKReport {
        try await runSelfUpdate(["self-update", "--json"], timeout: Self.selfUpdateTimeout)
    }

    /// `self-update --core --json`（内核升级：用户态握手失败自动回滚；TUN 形态
    /// 一键链 reinstall，batch⑱）。420s core 档（TUN 链最坏 ~285s，selfUpdateCoreTimeout 注释）。
    func selfUpdateCoreJSON() async throws -> EnhanceOKReport {
        try await runSelfUpdate(["self-update", "--core", "--json"], timeout: Self.selfUpdateCoreTimeout)
    }

    /// `self-update --panel --json`（网页面板升级，无需重启守护）。
    func selfUpdatePanelJSON() async throws -> EnhanceOKReport {
        try await runSelfUpdate(["self-update", "--panel", "--json"], timeout: Self.selfUpdateTimeout)
    }

    /// self-update 共用执行与解码：--json 恒退出 0 契约（结果/错误均为 stdout 单行 JSON，
    /// 进度走 stderr），EnhanceOKReport 同款 ok/error 契约复用——error 字段非空抛
    /// cliMessage 透传文案（错误信息不掺壳侧措辞，批③先例）。report 返回消费方
    ///（note 附注透传）。
    private func runSelfUpdate(_ args: [String], timeout: TimeInterval) async throws -> EnhanceOKReport {
        let output = try await runner.runWithTimeout(args, timeout: timeout)
        return try EnhanceOKReport.decode(output.trimmingCharacters(in: .whitespacesAndNewlines),
                                          label: "self-update")
    }

    // MARK: 增强链桥（M3 批③ B2：双轨制 F11——壳一切经 CLI，绝不直接写槽文件；
    // 自升级桥退役见上方统一更新中心桥，批⑧ §2.6 复活并扩为三组件）

    /// `enhance show <slot> --json`（读档；恒退出 0 契约，exists=false 是空转态非错误）。
    func enhanceShow(slot: String) async throws -> EnhanceSlotReport {
        let output = try await runner.run(["enhance", "show", slot, "--json"])
        return try EnhanceSlotReport.decode(output.trimmingCharacters(in: .whitespacesAndNewlines))
    }

    /// `enhance set <slot> --file - --json`（65s 写档；内容经 stdin 传 CLI——
    /// 绝不经 argv/壳直接写文件，batch3 §3.3）。失败抛 cliMessage（error 字段文案）。
    func enhanceSet(slot: String, content: String) async throws {
        let output = try await runner.runWithInput(
            ["enhance", "set", slot, "--file", "-", "--json"],
            input: content, timeout: Self.writeTimeout)
        _ = try EnhanceOKReport.decode(output.trimmingCharacters(in: .whitespacesAndNewlines),
                                       label: "enhance set")
    }

    /// `enhance clear <slot> --json`（65s 写档，契约同 set）。
    func enhanceClear(slot: String) async throws {
        let output = try await runner.runWithTimeout(
            ["enhance", "clear", slot, "--json"], timeout: Self.writeTimeout)
        _ = try EnhanceOKReport.decode(output.trimmingCharacters(in: .whitespacesAndNewlines),
                                       label: "enhance clear")
    }
}
