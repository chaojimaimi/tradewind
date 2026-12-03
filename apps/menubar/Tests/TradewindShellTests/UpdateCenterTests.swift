import AppKit
import Foundation
import Testing
@testable import TradewindKit

// MARK: - 批⑧ c2 测试（§3 第 10 项）：UpdateCenterReport 解码 / SettingsModel 检查-升级
// 状态机 / 菜单纯函数 / 定向 pane 落位。全部 FakeRunner 脚本化——F11 壳测试不触网、
// 不触真实数据目录；Sparkle/UpdateService 面零触碰零断言。

/// 分流 runner（更新中心脚本）：按首参分发 status / update check / self-update 三形态，
/// settings/autostart/list 落基线（load() 次级数据源）。记录 calls 与超时档供断言。
final class UpdateCenterRunner: CommandLineRunning, @unchecked Sendable {
    private let lock = NSLock()
    private(set) var calls: [[String]] = []
    /// 与 runWithTimeout 调用同序的超时档记录
    private(set) var timeouts: [TimeInterval] = []
    let statusLine: String
    let checkLine: String
    let selfUpdateLine: String
    private let baseline = #"{"mixed_port":7897,"gateway_port":39097,"panel_enabled":true,"allow_lan":false,"mode":"rule","log_level":"info","log_retention_days":14}"#

    init(statusLine: String, checkLine: String = "", selfUpdateLine: String = "") {
        self.statusLine = statusLine
        self.checkLine = checkLine
        self.selfUpdateLine = selfUpdateLine
    }

    func run(_ args: [String], tolerate: Set<Int32>) async throws -> String {
        try lock.withLock {
            calls.append(args)
            switch args.first ?? "" {
            case "status": return statusLine
            case "update": return checkLine
            case "self-update": return selfUpdateLine
            case "settings": return baseline
            case "autostart": return #"{"installed":true,"loaded":true}"#
            case "list": return "[]"
            default: return ""
            }
        }
    }

    func runWithTimeout(_ args: [String], timeout: TimeInterval, tolerate: Set<Int32>) async throws -> String {
        try lock.withLock { timeouts.append(timeout) }
        return try await run(args, tolerate: tolerate)
    }
}

/// status --json 基线（无 updates 节——旧 CLI/从未检查形态）。
private let statusPlainLine =
    #"{"core":{"running":true,"pid":2640,"version":"v1.19.34"},"mode":"rule","sys_proxy":{"applied":false,"services":0},"profile":{"uid":"b89ed456","name":"TrojanFlare"},"panel_url":""}"#

/// status --json 携带 updates 节（面板可更新形态，批⑧ Go 侧投影）。
private let statusWithUpdatesLine = #"{"core":{"running":true,"pid":2640,"version":"v1.19.34"},"mode":"rule","sys_proxy":{"applied":false,"services":0},"profile":{"uid":"b89ed456","name":"TrojanFlare"},"panel_url":"","updates":{"checked_at":1700000000,"cli":{"current":"0.5.0-m3f4","available":false},"core":{"current":"v1.19.34","available":false},"panel":{"current":"1.277.1","latest":"v1.278.0","available":true}}}"#

/// `update check --json` 完整输出（面板+命令行可更新、内核最新）。
private let checkLineFull = #"{"checked_at":1700000100,"cli":{"current":"0.5.0-m3f4","latest":"v0.5.0-m3f5","available":true},"core":{"current":"v1.19.34","available":false},"panel":{"current":"1.277.1","latest":"v1.278.0","available":true}}"#

// MARK: - 解码模型（完整 / 缺字段 / 旧 CLI 无 updates 节）

@Suite struct UpdateCenterReportDecodingTests {
    @Test func decodesFullProjection() throws {
        let report = try UpdateCenterReport.decode(checkLineFull)
        #expect(report.checkedAt == 1_700_000_100)
        #expect(report.cli?.current == "0.5.0-m3f4")
        #expect(report.cli?.latest == "v0.5.0-m3f5")
        #expect(report.cli?.available == true)
        #expect(report.core?.available == false)
        #expect(report.panel?.latest == "v1.278.0")
        #expect(report.hasAvailableUpdate) // CLI 与面板可更新
    }

    @Test func toleratesMissingComponentFields() throws {
        // omitempty 形态：latest/error 缺键、单组件缺键、空对象——解码不炸、按可选落 nil
        let report = try UpdateCenterReport.decode(#"{"checked_at":1,"cli":{},"core":{"current":"v1"}}"#)
        #expect(report.checkedAt == 1)
        #expect(report.cli?.current == nil)
        #expect(report.cli?.available == nil)
        #expect(report.core?.current == "v1")
        #expect(report.panel == nil)
        #expect(!report.hasAvailableUpdate) // available 缺键 ≠ 可更新（保守口径）
    }

    @Test func toleratesEmptyObject() throws {
        // 病理输出（如 CLI 异常空 JSON）：全 nil，不抛解码错（UI 落「未知」降级）
        let report = try UpdateCenterReport.decode("{}")
        #expect(report == UpdateCenterReport(checkedAt: nil, cli: nil, core: nil, panel: nil))
    }

    @Test func statusToleratesLegacyCLIWithoutUpdatesSection() throws {
        // 旧 CLI：updates 节缺键 → nil（F11 版本偏斜容忍，tun 同先例）
        let legacy = try StatusReport.decode(statusPlainLine)
        #expect(legacy.updates == nil)
        // 防御形态：显式 null 同样落 nil（JSONDecoder 可选键 null → nil）
        let nullLine = statusPlainLine.replacingOccurrences(
            of: #""panel_url":""}"#, with: #""panel_url":"","updates":null}"#)
        let report = try StatusReport.decode(nullLine)
        #expect(report.updates == nil)
    }

    @Test func statusDecodesUpdatesSection() throws {
        let report = try StatusReport.decode(statusWithUpdatesLine)
        #expect(report.updates?.checkedAt == 1_700_000_000)
        #expect(report.updates?.panel?.available == true)
        #expect(report.updates?.core?.available == false)
    }
}

// MARK: - 菜单纯函数（右键「组件更新可用…」显隐）+ 展示纯逻辑

@Suite struct UpdateMenuEntryTests {
    private static func view(_ available: Bool?, error: String? = nil) -> ComponentUpdateView {
        ComponentUpdateView(current: "1.0", latest: available == true ? "2.0" : nil,
                            available: available, error: error)
    }

    @Test func showsOnlyWhenAnyComponentAvailable() {
        #expect(!UpdateMenuEntry.shouldShow(updates: nil)) // 从未检查过/旧 CLI：不显示
        #expect(!UpdateMenuEntry.shouldShow(updates: UpdateCenterReport(
            checkedAt: 1, cli: Self.view(false), core: Self.view(false), panel: Self.view(false))))
        #expect(UpdateMenuEntry.shouldShow(updates: UpdateCenterReport(
            checkedAt: 1, cli: Self.view(false), core: Self.view(false), panel: Self.view(true))))
        #expect(UpdateMenuEntry.shouldShow(updates: UpdateCenterReport(
            checkedAt: 1, cli: Self.view(true), core: nil, panel: nil)))
    }

    @Test func componentErrorDoesNotCountAsAvailable() {
        // 组件 error（检查失败）≠ 可更新——菜单不显示（避免假提醒）
        #expect(!UpdateMenuEntry.shouldShow(updates: UpdateCenterReport(
            checkedAt: 1, cli: Self.view(false, error: "面板版本不可识别"), core: nil, panel: nil)))
    }

    @Test func statusBadgeLadder() {
        #expect(UpdateCenterLogic.statusBadge(nil) == "未知") // updates=nil 或组件缺键
        #expect(UpdateCenterLogic.statusBadge(Self.view(false, error: "网络失败")) == "未知")
        #expect(UpdateCenterLogic.statusBadge(Self.view(true)) == "可更新")
        #expect(UpdateCenterLogic.statusBadge(Self.view(false)) == "最新")
        #expect(UpdateCenterLogic.statusBadge(Self.view(nil)) == "最新") // available 缺键（旧 CLI）按最新展示
    }

    @Test func checkedAtLabelTreatsZeroAndNilAsNever() {
        #expect(UpdateCenterLogic.checkedAtLabel(nil) == "无")
        #expect(UpdateCenterLogic.checkedAtLabel(0) == "无") // 全组件失败轮 Go 置 0
        #expect(UpdateCenterLogic.checkedAtLabel(1_700_000_000) != "无") // 有值：本地时间形态
    }
}

// MARK: - 批⑯ S1（壳自身新版本菜单项文案）

@Suite struct AppUpdateMenuEntryTests {
    /// 有版本（D8：displayVersionString，v0.5.0-m3f12 形态）→ 带版本号
    @Test func titleWithVersionIncludesIt() {
        #expect(AppUpdateMenuEntry.title(version: "v0.5.0-m3f13") == "有新版本 v0.5.0-m3f13 可用…")
    }

    /// 版本未知（appcast 缺 shortVersionString 且取不到 / 空串）→ 退化不带版本号
    @Test func titleWithoutVersionOrEmptyFallsBack() {
        #expect(AppUpdateMenuEntry.title(version: nil) == "有新版本可用…")
        #expect(AppUpdateMenuEntry.title(version: "") == "有新版本可用…")
    }
}

// MARK: - CoreBridge 桥（参数拼装 + 超时档 + 恒退出 0 解码契约）

@Suite struct UpdateCenterBridgeTests {
    @Test func updateCheckRoutesArgumentsAnd120sTimeout() async throws {
        let fake = UpdateCenterRunner(statusLine: statusPlainLine, checkLine: checkLineFull)
        let report = try await CoreBridge(runner: fake).updateCheckJSON()
        #expect(fake.calls == [["update", "check", "--json"]])
        #expect(fake.timeouts == [120]) // 三组件串行最坏 ~90s 的加长档（批⑧ §2.2）
        #expect(report.panel?.available == true)
    }

    @Test func selfUpdateRoutesArgumentsAnd180sTimeout() async throws {
        let fake = UpdateCenterRunner(statusLine: statusPlainLine,
                                      selfUpdateLine: #"{"ok":true,"updated_to":"v9.9.9"}"#)
        let bridge = CoreBridge(runner: fake)
        try await bridge.selfUpdateJSON()
        try await bridge.selfUpdateCoreJSON()
        try await bridge.selfUpdatePanelJSON()
        #expect(fake.calls == [
            ["self-update", "--json"],
            ["self-update", "--core", "--json"],
            ["self-update", "--panel", "--json"],
        ])
        #expect(fake.timeouts == [180, 180, 180]) // 内核停启/回滚/换目录全链的再加长档
    }

    @Test func selfUpdateErrorLineSurfacesCliMessage() async {
        // 恒退出 0 契约：失败是 stdout {"error":...} 单行——cliMessage 文案透传不掺壳侧措辞
        let fake = UpdateCenterRunner(statusLine: statusPlainLine,
                                      selfUpdateLine: #"{"error":"下载校验失败：digest 不匹配"}"#)
        do {
            _ = try await CoreBridge(runner: fake).selfUpdateCoreJSON()
            Issue.record("self-update error line must throw")
        } catch let CoreBridgeError.cliMessage(message) {
            #expect(message == "下载校验失败：digest 不匹配")
        } catch {
            Issue.record("unexpected error: \(error)")
        }
    }
}

// MARK: - SettingsModel 状态机（检查/升级 busy 防重入 + toast + 完成后 refresh）

@MainActor
@Suite struct UpdateCenterModelTests {
    private func loadedModel(_ runner: UpdateCenterRunner) async -> SettingsModel {
        let model = SettingsModel(bridge: CoreBridge(runner: runner))
        await model.load()
        return model
    }

    /// load() 的 4 个常规调用（settings get / autostart status / list / status）。
    private static let loadCalls: [[String]] = [
        ["settings", "get", "--json"],
        ["autostart", "status", "--json"],
        ["list", "--json"],
        ["status", "--json"],
    ]

    /// 批⑫ D2：load 的后三读并发后调用序不再确定——按内容排序做集合语义比较。
    private static func loadCallsUnordered(_ calls: [[String]]) -> [[String]] {
        calls.sorted { $0.joined(separator: " ") < $1.joined(separator: " ") }
    }

    @Test func checkUpdatesSuccessPlacesUpdatesAndClearsBusy() async throws {
        let fake = UpdateCenterRunner(statusLine: statusPlainLine, checkLine: checkLineFull)
        let model = await loadedModel(fake)
        #expect(model.updates == nil) // 基线 status 无 updates 节
        await model.checkUpdates()
        #expect(model.updates?.checkedAt == 1_700_000_100) // 检查结果落位
        #expect(model.updates?.panel?.available == true)
        #expect(model.checkBusy == false && model.updateBusy == nil) // 完成后无 busy
        #expect(model.toast == "检查完成")
        let calls = fake.calls
        #expect(calls.count == Self.loadCalls.count + 1)
        #expect(Self.loadCallsUnordered(Array(calls.prefix(Self.loadCalls.count))) == Self.loadCallsUnordered(Self.loadCalls))
        #expect(calls.last == ["update", "check", "--json"])
        #expect(fake.timeouts == [120])
    }

    @Test func checkUpdatesFailureShowsToastKeepsPreviousUpdates() async throws {
        let fake = UpdateCenterRunner(statusLine: statusWithUpdatesLine, checkLine: "not json")
        let model = await loadedModel(fake)
        await model.checkUpdates()
        #expect(model.updates?.checkedAt == 1_700_000_000) // 旧值不被坏输出冲掉
        #expect(model.toast == "更新检查失败")
        #expect(model.checkBusy == false)
    }

    @Test func updateComponentSuccessToastsThenRefreshesStatus() async throws {
        let fake = UpdateCenterRunner(
            statusLine: statusWithUpdatesLine,
            selfUpdateLine: #"{"ok":true,"updated_to":"v1.278.0"}"#)
        let model = await loadedModel(fake)
        await model.updateComponent(.panel)
        #expect(model.toast == "网页面板升级完成")
        #expect(model.updateBusy == nil) // 升级完成清 busy
        let calls = fake.calls
        #expect(calls.count == Self.loadCalls.count * 2 + 1)
        #expect(Self.loadCallsUnordered(Array(calls.prefix(Self.loadCalls.count))) == Self.loadCallsUnordered(Self.loadCalls))
        #expect(calls[Self.loadCalls.count] == ["self-update", "--panel", "--json"])
        #expect(Self.loadCallsUnordered(Array(calls.suffix(Self.loadCalls.count))) == Self.loadCallsUnordered(Self.loadCalls)) // 完成后再 refresh（updates 节重同步）
        #expect(fake.timeouts == [180])
    }

    @Test func updateComponentFailureSurfacesCliMessageWithoutRefresh() async throws {
        let fake = UpdateCenterRunner(
            statusLine: statusWithUpdatesLine,
            selfUpdateLine: #"{"error":"下载校验失败：digest 不匹配"}"#)
        let model = await loadedModel(fake)
        await model.updateComponent(.core)
        #expect(model.toast == "代理内核升级失败：下载校验失败：digest 不匹配") // CLI 文案透传
        #expect(model.updateBusy == nil) // 失败也清 busy（不卡死 UI）
        let calls = fake.calls
        #expect(calls.count == Self.loadCalls.count + 1)
        #expect(Self.loadCallsUnordered(Array(calls.prefix(Self.loadCalls.count))) == Self.loadCallsUnordered(Self.loadCalls))
        #expect(calls.last == ["self-update", "--core", "--json"]) // 失败不 refresh
    }

    @Test func busyGateBlocksCheckAndUpdateReentry() async throws {
        let fake = UpdateCenterRunner(statusLine: statusWithUpdatesLine, checkLine: checkLineFull)
        let model = await loadedModel(fake)
        let countAfterLoad = fake.calls.count
        model.testHooksSetUpdateBusy(.cli) // 模拟升级在途
        #expect(model.updateCenterBusy)
        await model.checkUpdates() // 检查在途被闸门拒绝：无新调用
        await model.updateComponent(.panel) // 升级互斥被闸门拒绝：无新调用
        #expect(fake.calls.count == countAfterLoad)
        #expect(fake.timeouts.isEmpty)
        model.testHooksSetUpdateBusy(nil)
    }
}

// MARK: - 定向 pane 落位（showSettings(target:) → PaneCoordinator）

@MainActor
@Suite struct UpdateCenterPaneRoutingTests {
    /// 装配单测公共入口（降级桥，SettingsTests.makeController 同款——无默认参数纪律；
    /// 批⑨ P1-3 增必填 updateService，startsUpdater:false 不触网）。
    private static func makeController() -> SettingsWindowController {
        SettingsWindowController(model: SettingsModel(bridge: nil),
                                 subsModel: SubsModel(bridge: nil),
                                 traffic: TrafficStore(defaults: nil),
                                 connectionsStore: ConnectionsStore(bridge: nil),
                                 guardModel: GuardModel(bridge: nil),
                                 updateService: UpdateService(startsUpdater: false),
                                 importCoordinator: ImportCoordinator())
    }

    @Test func showSettingsTargetsRequestedPane() {
        let controller = Self.makeController()
        controller.window?.setFrameTopLeftPoint(CGPoint(x: 2600, y: 2600)) // 屏幕外（免闪窗，SettingsTests 同款）
        controller.showSettings(target: .about)
        #expect(controller.paneCoordinator.pendingPane == .about) // 落位待视图消费
        controller.paneCoordinator.clear() // 消费即清位语义（视图 onChange 内同款）
        #expect(controller.paneCoordinator.pendingPane == nil)
        controller.window?.orderOut(nil) // 清场：不留可见窗
    }

    @Test func plainShowSettingsLeavesPendingUntouched() {
        let controller = Self.makeController()
        controller.window?.setFrameTopLeftPoint(CGPoint(x: 2600, y: 2600)) // 屏幕外（免闪窗，SettingsTests 同款）
        controller.showSettings() // 无 target：不置位（既有打开路径行为不变）
        #expect(controller.paneCoordinator.pendingPane == nil)
        controller.showSettings(target: .subs)
        #expect(controller.paneCoordinator.pendingPane == .subs)
        controller.window?.orderOut(nil)
    }
}
