import AppKit
import Foundation
import Testing
@testable import TradewindKit

// MARK: - 批⑨ P1-3 Sparkle updater 随进程常驻（生命周期装配面）

/// AppDelegate 持进程级 UpdateService 单例：壳模式启动即创建、重入幂等、窗口同源消费、
/// 安装器模式零装配。updater 网络行为不进单测（F11）——builder 一律注入 startsUpdater:false。
@MainActor @Suite struct UpdateServiceLifecycleTests {
    /// 仓库根（测试文件位于 <root>/apps/menubar/Tests/TradewindShellTests/）
    private static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Tests/TradewindShellTests
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // apps/menubar
        .deletingLastPathComponent() // apps
        .deletingLastPathComponent() // repo root

    /// ensureUpdateService 幂等：调用前恒 nil；两次调用同一实例（`===`，R8 状态源锁点）
    /// 且 builder 恰被调用一次——「关于」页开关窗/重建绝不再造 updater。
    @Test func ensureUpdateServiceCreatesOneSharedInstance() {
        let delegate = AppDelegate()
        var builds = 0
        delegate.updateServiceBuilder = {
            builds += 1
            return UpdateService(startsUpdater: false)
        }
        #expect(delegate.updateService == nil) // 启动完成前恒 nil（未装配）
        delegate.ensureUpdateService()
        let first = delegate.updateService
        #expect(first != nil)
        delegate.ensureUpdateService() // 重入：幂等短路
        #expect(delegate.updateService === first) // 同一实例
        #expect(builds == 1) // builder 恰一次
    }

    /// 设置窗口消费 App 层单例（不自带第二个 updater）：ensureUpdateService 后建窗，
    /// 窗口透传的 updateService 与 delegate 同一实例。WHY 注入面：settingsBridge/
    /// connectionsStore 等 lazy 装配的 init 均纯存储/路径解析（无 CLI 子进程、无 defaults
    /// 读写）；model 走 InstallerAppLaunchTests:57 同款降级装配（桥 nil + defaults nil）。
    /// 窗口建后不 show（SettingsTests 先例：不调 makeKeyAndOrderFront 即无可见面）。
    @Test func settingsWindowSharesAppLevelUpdateService() {
        let delegate = AppDelegate()
        delegate.updateServiceBuilder = { UpdateService(startsUpdater: false) }
        delegate.modelBuilder = { PanelModel(bridge: nil, traffic: TrafficStore(defaults: nil)) }
        delegate.ensureUpdateService()
        delegate.makeSettingsWindowIfNeeded()
        #expect(delegate.settingsWindow?.updateService === delegate.updateService)
    }

    /// 安装器模式早返回：didFinishLaunching 全程不装配 updater（builder 0 次、恒 nil）——
    /// 安装器短命进程不背 Sparkle 自动检查。
    @Test func installerModeLaunchNeverBuildsUpdater() {
        let delegate = AppDelegate()
        var builds = 0
        delegate.updateServiceBuilder = {
            builds += 1
            return UpdateService(startsUpdater: false)
        }
        delegate.installerDetection = { true }
        delegate.applicationDidFinishLaunching(
            Notification(name: NSApplication.didFinishLaunchingNotification))
        #expect(builds == 0)
        #expect(delegate.updateService == nil)
    }

    /// 源码锁点（SparkleIntegrationTests 删除集审计手法）：零参构造（startsUpdater=true，
    /// 即「启动 updater + 自动检查」）在 Sources 内恰一处且在 App.swift 的 builder 默认
    /// 闭包——AboutPane 默认装配已删，兜底路径用 startsUpdater:false 显式构造（R9：
    /// 绝不因兜底再起第二个常驻 updater）。
    @Test func zeroArgUpdateServiceConstructorLivesOnlyInAppDelegate() throws {
        let fm = FileManager.default
        let sources = Self.repoRoot.appendingPathComponent("apps/menubar/Sources")
        let enumerator = fm.enumerator(at: sources, includingPropertiesForKeys: nil)
        // 词边界计数（lookbehind）：`ensureUpdateService()` 这类以之结尾的更长标识符
        // 不计入——锁的是真正的零参构造表达式（含等价的 `UpdateService.init()`，
        // code-reviewer P3-2）。
        let token = try NSRegularExpression(pattern: "(?<![A-Za-z0-9_])UpdateService(?:\\.init)?\\(\\)")
        var hits: [String] = []
        while let file = enumerator?.nextObject() as? URL {
            guard file.pathExtension == "swift" else { continue }
            let content = try String(contentsOf: file, encoding: .utf8)
            let matches = token.matches(in: content, range: NSRange(content.startIndex..., in: content))
            hits.append(contentsOf: repeatElement(file.lastPathComponent, count: matches.count))
        }
        #expect(hits == ["App.swift"])
    }

    /// 启动路径锁点（code-reviewer P2-1）：`ensureUpdateService()` 的**调用语句**在 App.swift
    /// 恰一条，且位于安装器早返回之后——删掉这条调用=回到「updater 只在关于页挂载期存在」
    /// 的原始 bug；早返回之前误调=安装器短命进程背上 Sparkle 自动检查。只数调用语句
    ///（行首缩进 + 标识符 + 空参括号），不数 `func` 定义与注释里的提及。
    @Test func launchPathCallsEnsureUpdateServiceOnceAfterInstallerBranch() throws {
        let appSwift = try String(contentsOf: Self.repoRoot
            .appendingPathComponent("apps/menubar/Sources/TradewindKit/App.swift"), encoding: .utf8)
        let callPattern = try NSRegularExpression(pattern: #"(?m)^[ \t]*ensureUpdateService\(\)"#)
        let matches = callPattern.matches(in: appSwift, range: NSRange(appSwift.startIndex..., in: appSwift))
        #expect(matches.count == 1)
        let firstMatch = try #require(matches.first)
        let callRange = try #require(Range(firstMatch.range, in: appSwift))
        let installerGuard = try #require(
            appSwift.range(of: "if launchInstallerIfNeeded() { return }"))
        #expect(installerGuard.upperBound <= callRange.lowerBound)
        #expect(appSwift.contains("func ensureUpdateService()"))
    }
}
