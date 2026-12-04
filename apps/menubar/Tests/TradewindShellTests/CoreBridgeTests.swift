import Foundation
import Testing
@testable import TradewindKit

/// fake runner：记录调用参数，按脚本返回 stdout（壳层单测绝不真拉 tradewind 进程）。
final class FakeRunner: CommandLineRunning, @unchecked Sendable {
    struct Reply {
        let output: String
        let exitCode: Int32
    }

    private(set) var calls: [[String]] = []
    /// runWithTimeout 收到的超时档（现役消费：subs/settings/enhance 65s 写档与 read 档记录；selfUpdate 断言已随 CLI 三态退役删除——批⑤ code-reviewer P3-1）
    private(set) var timeouts: [TimeInterval] = []
    private var script: [Reply] = []
    /// 按参数分发应答（批⑪ c10：被调用方并行化后调用序不再确定，顺序敏感用例
    /// 改用本形态；nil=默认队列行为，既有用例零改动）。锁内消费，并发安全。
    private var responder: (([String]) -> Reply)?
    private let lock = NSLock()

    init(_ replies: Reply...) {
        script = replies
    }

    /// 数组形态（脚本化场景与 Swift 无数组展开变参的折中）。
    init(_ replies: [Reply]) {
        script = replies
    }

    /// responder 形态（批⑪ c10）：按 args 分发应答（并行化后的顺序敏感用例）。
    init(responder: @escaping ([String]) -> Reply) {
        self.responder = responder
    }

    func run(_ args: [String], tolerate: Set<Int32>) async throws -> String {
        // WHY withLock 而非 lock/defer unlock：async 上下文禁用手动 lock/unlock
        // （编译器警告 unavailable from asynchronous contexts），scoped 形态互斥语义不变。
        try lock.withLock {
            calls.append(args)
            let reply: Reply
            if let responder {
                reply = responder(args)
            } else {
                reply = script.isEmpty ? Reply(output: "", exitCode: 0) : script.removeFirst()
            }
            if reply.exitCode != 0 && !tolerate.contains(reply.exitCode) {
                // 批⑪ c9（S9）：透传脚本注入的退出码（cliFailed 分类断言面）
                throw CoreBridgeError.cliFailed(command: args.first ?? "tradewind",
                                                status: reply.exitCode)
            }
            return reply.output
        }
    }

    /// 记录超时档后转发常规 run（假执行器无进程可杀，超时值仅真实执行器有语义；
    /// 记录供写编排超时档契约断言）。
    func runWithTimeout(_ args: [String], timeout: TimeInterval, tolerate: Set<Int32>) async throws -> String {
        lock.withLock { timeouts.append(timeout) }
        return try await run(args, tolerate: tolerate)
    }

    /// 记录 stdin 内容后转发（批③ c6：enhance set 内容经 stdin 传参断言）。
    func runWithInput(_ args: [String], input: String, timeout: TimeInterval, tolerate: Set<Int32>) async throws -> String {
        lock.withLock {
            timeouts.append(timeout)
            inputs.append(input)
        }
        return try await run(args, tolerate: tolerate)
    }

    /// runWithInput 收到的 stdin 内容（序与 calls 对齐）。
    private(set) var inputs: [String] = []
}

@Suite struct CoreBridgeTests {
    static let statusJSON = """
    {"core":{"running":true,"pid":2640,"version":"v1.19.34"},"mode":"rule","sys_proxy":{"applied":true,"services":1},"profile":{"uid":"b89ed456","name":"TrojanFlare"},"panel_url":"http://127.0.0.1:39097/ui/abc123/"}
    """

    @Test func statusDecodesFromStdoutEvenWithExitOne() async throws {
        // 退出码契约：exit 1（内核异常）不算进程错误，stdout JSON 仍解码（M2-plan §2.5）
        let fake = FakeRunner(FakeRunner.Reply(output: Self.statusJSON + "\n", exitCode: 1))
        let report = try await CoreBridge(runner: fake).status()
        #expect(report.core.running)
        #expect(report.core.pid == 2640)
        #expect(report.mode == "rule")
        #expect(report.sysProxy.applied && report.sysProxy.services == 1)
        #expect(report.profile.uid == "b89ed456")
        #expect(report.panelURL == "http://127.0.0.1:39097/ui/abc123/")
        #expect(fake.calls == [["status", "--json"]])
    }

    @Test func statusRejectsNonContractExitCodes() async {
        let fake = FakeRunner(FakeRunner.Reply(output: "", exitCode: 2))
        await #expect(throws: CoreBridgeError.cliFailed(command: "status", status: 2)) {
            try await CoreBridge(runner: fake).status()
        }
    }

    /// 批⑪ c9（T19）：cliFailed 退出码透传 + timedOut 分类辅助。
    @Test func cliFailedCarriesExitStatusAndTimedOutClassifies() async {
        let fake = FakeRunner(FakeRunner.Reply(output: "", exitCode: 3))
        do {
            _ = try await CoreBridge(runner: fake).panelURL()
            Issue.record("expected cliFailed")
        } catch let error as CoreBridgeError {
            #expect(error == .cliFailed(command: "panel", status: 3))
            #expect(error.exitStatus == 3)
            #expect(!error.isTimedOut)
        } catch {
            Issue.record("unexpected error type: \(error)")
        }
        #expect(CoreBridgeError.timedOut(command: "x").isTimedOut)
        #expect(CoreBridgeError.timedOut(command: "x").exitStatus == nil)
        #expect(CoreBridgeError.cliFailed(command: "x", status: 1).isTimedOut == false)
        #expect(CoreBridgeError.decode("y").exitStatus == nil)
    }

    @Test func statusRejectsGarbageOutput() async {
        let fake = FakeRunner(FakeRunner.Reply(output: "core: not reachable\n", exitCode: 1))
        await #expect {
            _ = try await CoreBridge(runner: fake).status()
        } throws: { error in
            if case CoreBridgeError.decode = error { return true }
            return false
        }
    }

    /// 批④终审 P2：sysProxy 升 65s write 档——CLI on/off 纳 mutation.lock（最坏等锁
    /// 35s），10s 档会把正常等待误判超时抛"可能已部分生效"。
    @Test func sysProxyRoutesExtendedTimeout() async throws {
        let fake = TimeoutRecordingRunner()
        try await CoreBridge(runner: fake).sysProxy(on: true)
        #expect(fake.calls == [["sysproxy", "on"]])
        #expect(fake.timeouts == [65])
    }

    /// 批⑪ c6（T11）：超时档位与 Go 侧有界等待对齐——select/unpin/setMode 走
    /// writeTimeout=65（Go 编排持 mutation.lock，锁等待上限 35s）、stop 走
    /// stopTimeout=30（Go StopW stopTimeout=20s）、delay 走 delayTimeout=300
    /// （Go 最坏 ceil(N/8)*5s ≈190s @300 节点）；常量契约一并锁定。
    @Test func timeoutTiersAlignWithGoBoundedWaits() async throws {
        #expect(CoreBridge.stopTimeout == 30)
        #expect(CoreBridge.delayTimeout == 300)
        let fake = TimeoutRecordingRunner()
        let bridge = CoreBridge(runner: fake)
        try await bridge.select(group: "G", node: "N")
        try await bridge.unpin(group: "G")
        try await bridge.setMode("global")
        try await bridge.stopCore()
        try await bridge.runDelay(group: "G")
        #expect(fake.timeouts == [CoreBridge.writeTimeout, CoreBridge.writeTimeout,
                                  CoreBridge.writeTimeout, CoreBridge.stopTimeout,
                                  CoreBridge.delayTimeout])
    }

    /// 批⑥ §4：setTUN 参数拼装 + 90s 档（首装含提权弹窗等待 + 编排就绪 45s +
    /// 回滚重拉，65s write 档不够）。两个方向都断言——开关拼装是本次交付的契约。
    @Test func setTUNRoutesArgumentsAndTimeout() async throws {
        let fake = TimeoutRecordingRunner()
        let bridge = CoreBridge(runner: fake)
        try await bridge.setTUN(enabled: true)
        try await bridge.setTUN(enabled: false)
        #expect(fake.calls == [["tun", "on"], ["tun", "off"]])
        #expect(fake.timeouts == [90, 90])
    }

    /// 批⑥ §4：status --json tun 三态段解码（enabled+running / enabled+服务异常 /
    /// disabled）；旧 CLI 缺 tun 键 → nil（版本偏斜兼容，sysProxy.form 同先例）。
    @Test func statusDecodesTunTriStateAndToleratesMissingKey() throws {
        let withTun = #"{"core":{"running":true,"pid":1,"version":"v"},"mode":"rule","sys_proxy":{"applied":false,"services":0},"tun":{"enabled":true,"running":true},"profile":{"uid":"","name":""},"panel_url":""}"#
        let report = try StatusReport.decode(withTun)
        #expect(report.tun?.enabled == true && report.tun?.running == true)
        let degraded = try StatusReport.decode(withTun.replacingOccurrences(
            of: #""tun":{"enabled":true,"running":true}"#,
            with: #""tun":{"enabled":true,"running":false}"#))
        #expect(degraded.tun?.enabled == true && degraded.tun?.running == false)
        let legacy = try StatusReport.decode(Self.statusJSONWithoutTun)
        #expect(legacy.tun == nil)
    }

    /// 无 tun 键的 status 输出（旧 CLI 形态）。
    private static let statusJSONWithoutTun = #"{"core":{"running":true,"pid":1,"version":"v"},"mode":"rule","sys_proxy":{"applied":false,"services":0},"profile":{"uid":"","name":""},"panel_url":""}"#

    /// 批⑪ c9（T17）：mixed_port 解码——有键透传 / 缺键 nil（旧 CLI 兼容）/
    /// 0 原样透传（Go 侧 settings 读失败形态，壳侧 sysProxyNote p>0 设防）。
    @Test func statusDecodesMixedPortAndToleratesMissingKey() throws {
        let withPort = Self.statusJSONWithoutTun.replacingOccurrences(
            of: "\"mode\":\"rule\"",
            with: "\"mode\":\"rule\",\"mixed_port\":7898")
        #expect(try StatusReport.decode(withPort).mixedPort == 7898)
        let zero = Self.statusJSONWithoutTun.replacingOccurrences(
            of: "\"mode\":\"rule\"",
            with: "\"mode\":\"rule\",\"mixed_port\":0")
        #expect(try StatusReport.decode(zero).mixedPort == 0)
        #expect(try StatusReport.decode(Self.statusJSONWithoutTun).mixedPort == nil)
    }

    @Test func controlPlaneOperationsPassExactArguments() async throws {
        let fake = FakeRunner(
            FakeRunner.Reply(output: "", exitCode: 0),
            FakeRunner.Reply(output: "", exitCode: 0),
            FakeRunner.Reply(output: "", exitCode: 0),
            FakeRunner.Reply(output: "", exitCode: 0),
            FakeRunner.Reply(output: "", exitCode: 0)
        )
        let bridge = CoreBridge(runner: fake)
        try await bridge.select(group: "🚀 节点选择", node: "🇭🇰 HK-01")
        try await bridge.setMode("global")
        try await bridge.sysProxy(on: false)
        try await bridge.stopCore()
        _ = try await bridge.panelURL()
        #expect(fake.calls == [
            ["select", "🚀 节点选择", "🇭🇰 HK-01"],
            ["mode", "global"],
            ["sysproxy", "off"],
            ["stop"],
            ["panel", "--url"],
        ])
    }

    @Test func cliPathResolutionPrefersEnvThenCommonLocations() {
        let existing = "/tmp/tw-cli-test"
        #expect(CLIPath.resolve(
            environment: [CLIPath.envKey: existing],
            fileExists: { $0 == existing }
        ) == existing)
        #expect(CLIPath.resolve(environment: [:], fileExists: { _ in false }) == nil)
    }
}

/// batch10 §2.10（T15）：runBlocking 有界执行的进程级 fixture 测试。
/// fixture = /bin/sh 临时脚本，经 CommandLineRunner(executablePath:) 注入（F13 缝）——
/// 绝不真拉 tradewind CLI、不触网；超时与 gracePeriod 均注入毫秒级。
@Suite final class CoreBridgeProcessTests {
    /// 本用例产出的 fixture 路径（deinit 统一清理——code-reviewer P3-1：否则
    /// $TMPDIR 每次全量测试无界累积；class 套件每用例一实例，deinit 即用例收尾）。
    private var fixtures: [String] = []

    deinit {
        for path in fixtures {
            try? FileManager.default.removeItem(atPath: path)
        }
    }

    /// 写可执行 fixture 脚本并返回路径（系统临时目录，用例间独立）。
    private func makeFixture(_ body: String) throws -> String {
        let path = NSTemporaryDirectory() + "tw-fixture-\(UUID().uuidString).sh"
        try body.write(to: URL(fileURLWithPath: path), atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: path)
        fixtures.append(path)
        return path
    }

    private func makeRunner(script: String, grace: TimeInterval) throws -> CommandLineRunner {
        CommandLineRunner(executablePath: try makeFixture("#!/bin/sh\n" + script), gracePeriod: grace)
    }

    @Test func normalEchoReturnsFullOutput() async throws {
        // a) 正常子进程：输出完整、退出码 0（R9 契约锚——回归守护）
        // WHY timeout 6s（批⑪放宽自 2s）：套件并行期机器负载尖峰（load>7 实测）
        // 会把进程 spawn/排空推过紧预算成假阳超时——只放宽预算，断言不变。
        let runner = try makeRunner(script: "echo hello", grace: 0.05)
        let output = try await runner.runWithTimeout(["x"], timeout: 6, tolerate: [])
        #expect(output == "hello\n")
    }

    /// 批⑪ c9（T19）：spawn 失败走哨兵 status=-1（无真实退出码可带）。
    @Test func spawnFailureSurfacesSentinelStatus() async {
        let runner = CommandLineRunner(executablePath: "/tmp/tw-missing-cli-\(UUID().uuidString)")
        do {
            _ = try await runner.run(["x"])
            Issue.record("expected cliFailed")
        } catch let error as CoreBridgeError {
            #expect(error == .cliFailed(command: "x", status: -1))
        } catch {
            Issue.record("unexpected error type: \(error)")
        }
    }

    @Test func silentHangKilledAtDeadlineAndThrowsTimedOut() async throws {
        // b) 静默挂起子进程：deadline 杀伤 + timedOut、耗时有界（F12 根因①：旧实现
        // 卡死在 availableData 阻塞读内，deadline 失效=壳挂死）。exec：信号直接落
        // sleep 本体，不留孤儿（code-reviewer P3-2 同法）
        let runner = try makeRunner(script: "exec sleep 300", grace: 0.05)
        let started = Date()
        await #expect(throws: CoreBridgeError.timedOut(command: "x")) {
            try await runner.runWithTimeout(["x"], timeout: 0.3, tolerate: [])
        }
        let elapsed = Date().timeIntervalSince(started)
        #expect(elapsed >= 0.3)
        #expect(elapsed < 5) // 旧实现此用例挂死，需外部 timeout 杀 swift-test 才收场
    }

    @Test func termIgnoringProcessEscalatedToSigkill() async throws {
        // c) 忽略 SIGTERM 的子进程：宽限到期 SIGKILL 升级生效（F12 根因②：旧实现
        // terminate() 后无界 waitUntilExit=壳永久挂起）。elapsed 下界=超时+宽限窗。
        // trap 的 SIG_IGN 跨 execve 保留 + exec：SIGKILL 直接落在 sleep 本体上，
        // 不孤儿化 sh 的子进程（code-reviewer P3-2：孤儿继承管道写端会让读队列滞留）
        // 批⑰ S2：被测前提是「TERM 到达时 trap 已就位」。重负载下（隔离副本重编后的首轮）
        // sh 可能还没执行到 trap 就到了超时——子进程死于 TERM、耗时≈超时窗，前提没成立 =
        // 无结论，重试（最多 3 次）。宽限窗被跳过这类确定性回归每次都短，照常转红。
        var elapsed: TimeInterval = 0
        for _ in 0..<3 {
            let runner = try makeRunner(script: "trap '' TERM\nexec sleep 300", grace: 0.2)
            let started = Date()
            await #expect(throws: CoreBridgeError.timedOut(command: "x")) {
                try await runner.runWithTimeout(["x"], timeout: 1.0, tolerate: [])
            }
            elapsed = Date().timeIntervalSince(started)
            if elapsed >= 1.2 { break }
        }
        #expect(elapsed >= 1.2, "SIGKILL 升级没有等满宽限窗（3 次尝试均偏短）")
        #expect(elapsed < 5)
    }

    @Test func stderrOnlyProcessDoesNotBlockStdoutReader() async throws {
        // d) 大量 stderr + 迟到 stdout：两管道并行排空——stderr 无人消费时子进程写满
        // 64KB 管道即阻塞，永远写不出 DONE（旧实现顺序阻塞读=挂死）。
        // WHY 不直断 errText：stderr 显式丢弃防路径泄露（F13）；「子进程不被 stderr
        // 管道卡死」即读侧已消费 stderr 的可观侧面。
        // WHY timeout 6s（批⑪放宽自 3s）：空闲机 dd 512KB 毫秒级，但套件并行期
        // 机器负载尖峰（load>7 实测 3 连发超时假阳）会把进程fixture 推过紧预算
        // ——只放宽预算，断言不变。
        let runner = try makeRunner(script: "dd if=/dev/zero bs=1024 count=512 1>&2\necho DONE", grace: 0.05)
        let output = try await runner.runWithTimeout(["x"], timeout: 6, tolerate: [])
        #expect(output == "DONE\n")
    }

    @Test func oversizedStdoutTruncatedAtOneMB() async throws {
        // e) 大输出截断面：>1MB 只累计 1MB，且子进程正常收场不误判超时
        // （读到 EOF 丢弃超额——封顶即 break 会让子进程被写满的管道卡死）
        // WHY timeout 5s（批⑪放宽自 2s）：同 stderrOnly 用例——并行负载尖峰下
        // 2MB dd 偶发越过 2s 预算成假阳；截断断言（封顶 + 过冲界）不变。
        let runner = try makeRunner(script: "dd if=/dev/zero bs=1024 count=2048", grace: 0.05)
        let output = try await runner.runWithTimeout(["x"], timeout: 5, tolerate: [])
        let bytes = Data(output.utf8).count
        #expect(bytes >= 1 << 20)
        #expect(bytes <= (1 << 20) + (80 << 10)) // 封顶 + 至多一个 64KB 分块过冲
    }
}

@Suite struct GatewayClientTests {
    @Test func parsesPanelURLIntoBaseAndToken() throws {
        let client = try #require(GatewayClient(panelURL: "http://127.0.0.1:39097/ui/abc123def/"))
        #expect(client.baseURL.absoluteString == "http://127.0.0.1:39097")
        #expect(client.token == "abc123def")
    }

    @Test func rejectsMalformedPanelURLs() {
        #expect(GatewayClient(panelURL: "") == nil)
        #expect(GatewayClient(panelURL: "http://127.0.0.1:39097/") == nil)
        #expect(GatewayClient(panelURL: "http://127.0.0.1:39097/ui/") == nil)
    }

    @Test func requestsCarryExplicitCookieHeader() throws {
        // 凭据显式 Cookie 头（M2-plan §2.1）：不走 URLSession cookie storage
        let client = try #require(GatewayClient(panelURL: "http://127.0.0.1:39097/ui/tok/"))
        let request = client.makeRequest(path: "traffic")
        #expect(request.url?.absoluteString == "http://127.0.0.1:39097/traffic")
        #expect(request.value(forHTTPHeaderField: "Cookie") == "tradewind_panel=tok")
        #expect(request.value(forHTTPHeaderField: "Origin") == "http://127.0.0.1:39097")
    }

    @Test func requestsNeverOverrideHostHeader() throws {
        // 回归（M2 真机缺陷）：手动 Host 头携带 scheme 属非法值 → 网关 400 → 数据面降级；
        // Host 由 CFNetwork 按 URL 生成，请求不得覆写
        let client = try #require(GatewayClient(panelURL: "http://127.0.0.1:39097/ui/tok/"))
        for path in ["proxies", "traffic"] {
            let request = client.makeRequest(path: path)
            #expect(request.value(forHTTPHeaderField: "Host") == nil)
        }
    }
}
