import Foundation
import Testing
@testable import TradewindKit

/// 批⑫ c5/c6/c7 壳层回归：
///   C1 启动失败诊断 toast、C2 stop 失败不退出、C3 bridge nil 禁用、
///   C6 刷新失败只提示一次、C7 在途守卫、C8 同值短路、D3 旗帜缓存、D5 组选中稳定。
@Suite(.serialized) @MainActor struct Batch12ShellTests {
    private nonisolated static let statusRunning = """
    {"core":{"running":true,"pid":1,"version":"v1"},"mode":"rule","sys_proxy":{"applied":true,"services":1},"profile":{"uid":"u1","name":"sub"},"panel_url":"http://127.0.0.1:19097/ui/tok/"}
    """

    private nonisolated static let statusStopped = """
    {"core":{"running":false,"pid":0,"version":""},"mode":"rule","sys_proxy":{"applied":false,"services":0},"profile":{"uid":"u1","name":"sub"},"panel_url":"http://127.0.0.1:19097/ui/tok/"}
    """

    private nonisolated static let proxiesJSON = """
    {"proxies":{
      "GLOBAL":{"name":"GLOBAL","type":"Selector","now":"组A"},
      "组A":{"name":"组A","type":"Selector","now":"HK-1","all":["HK-1","JP-1"]},
      "HK-1":{"name":"HK-1","type":"Socks5","history":[{"delay":42}]},
      "JP-1":{"name":"JP-1","type":"Socks5","history":[{"delay":180}]}
    }}
    """

    private func makeModel(_ runner: FakeRunner) -> PanelModel {
        PanelModel(bridge: CoreBridge(runner: runner), session: StubURLProtocol.install())
    }

    @Test func startFailureShowsDiagnosticToast() async {
        let runner = FakeRunner(responder: { args in
            if args.contains("start") { return .init(output: "", exitCode: 0) }
            return .init(output: Self.statusStopped, exitCode: 0)
        })
        let model = makeModel(runner)
        await model.toggleMaster(on: true) // 5 轮 1s 轮询：内核始终未起
        #expect(model.toast?.contains("启动失败") == true)
        #expect(model.pendingRunning == nil)
    }

    @Test func stopFailureKeepsShellAlive() async {
        let runner = FakeRunner(responder: { args in
            args.contains("stop") ? .init(output: "boom", exitCode: 1)
                                  : .init(output: Self.statusRunning, exitCode: 0)
        })
        let model = makeModel(runner)
        var terminated = false
        model.terminateApp = { terminated = true }
        await model.stopCoreAndQuit()
        #expect(!terminated, "stop 失败必须取消退出（toast 需可见）")
        #expect(model.toast?.contains("已取消退出") == true)
    }

    @Test func nilBridgeDisablesControlPlane() {
        let model = PanelModel(bridge: nil)
        #expect(!model.controlPlaneAvailable)
    }

    @Test func repeatedRefreshFailureToastsOnlyOnce() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        var statusCalls = 0
        let runner = FakeRunner(responder: { args in
            guard args.first == "status" else { return .init(output: "", exitCode: 0) }
            statusCalls += 1
            return statusCalls == 1 ? .init(output: Self.statusRunning, exitCode: 0)
                                    : .init(output: "down", exitCode: 1)
        })
        let model = makeModel(runner)
        await model.refresh(includeGroups: true) // 成功：degraded=false（清旗标在 refreshGroups）
        #expect(!model.degraded)
        await model.refresh(includeGroups: true) // 成功→失败迁移：提示一次
        #expect(model.degraded)
        let firstToast = model.toast
        #expect(firstToast != nil)
        await model.refresh(includeGroups: true) // 同失败态：不重发
        #expect(model.toast == firstToast)
    }

    @Test func sysProxyInFlightRejectsOppositeToggle() async {
        let runner = SuspendingRunner(command: "sysproxy", delayMs: 300)
        let model = PanelModel(bridge: CoreBridge(runner: runner), session: StubURLProtocol.install())
        async let first: Void = model.setSysProxy(on: true)
        try? await Task.sleep(nanoseconds: 50_000_000) // 首调用在途
        await model.setSysProxy(on: false)             // 反向重入被守卫拒绝
        await first
        #expect(runner.count(of: "sysproxy") == 1, "在途期第二次 setSysProxy 必须被拒")
    }

    @Test func sameValueModeAndNodeClicksShortCircuit() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let runner = FakeRunner(responder: { args in
            args.first == "status" ? .init(output: Self.statusRunning, exitCode: 0)
                                   : .init(output: "", exitCode: 0)
        })
        let model = makeModel(runner)
        await model.refresh(includeGroups: true)
        await model.setMode("rule")     // report.mode == rule：同值
        await model.selectNode("HK-1")  // 当前节点：同值
        #expect(runner.count(of: "mode") == 0)
        #expect(runner.count(of: "select") == 0)
    }

    @Test func flagCachePopulatedAndActiveGroupStable() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let runner = FakeRunner(responder: { args in
            args.first == "status" ? .init(output: Self.statusRunning, exitCode: 0)
                                   : .init(output: "", exitCode: 0)
        })
        let model = makeModel(runner)
        await model.refresh(includeGroups: true)
        #expect(model.flagCache["HK-1"] != nil)
        let firstGroup = model.activeGroupID
        await model.refresh(includeGroups: true)
        #expect(model.activeGroupID == firstGroup, "同数据刷新不得重置当前组")
    }
}

/// 在途测试执行器：目标命令挂起 delayMs 后成功返回（其余命令即时成功）。
/// run 不持锁 sleep（async 挂起），第二个调用可进入 model 的在途守卫。
private final class SuspendingRunner: CommandLineRunning, @unchecked Sendable {
    private let lock = NSLock()
    private var calls: [[String]] = []
    private let command: String
    private let delayMs: UInt64

    init(command: String, delayMs: UInt64) {
        self.command = command
        self.delayMs = delayMs
    }

    func run(_ args: [String], tolerate: Set<Int32>) async throws -> String {
        lock.withLock { calls.append(args) }
        if args.first == command {
            try? await Task.sleep(nanoseconds: delayMs * 1_000_000)
        }
        return ""
    }

    func runWithTimeout(_ args: [String], timeout: TimeInterval, tolerate: Set<Int32>) async throws -> String {
        try await run(args, tolerate: tolerate)
    }

    func count(of command: String) -> Int {
        lock.withLock { calls.filter { $0.first == command }.count }
    }
}

private extension FakeRunner {
    func count(of command: String) -> Int {
        calls.filter { $0.first == command }.count
    }
}
