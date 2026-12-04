import SwiftUI
import Testing
@testable import TradewindKit

/// 批⑰ S1（清单 8）：refreshIcon 的决策收敛到 statusPresentation(scheme:) 后，
/// 「appUpdate.pending → 徽标 / tooltip」接线在无 NSStatusItem 环境下的单测面。
/// WHY scheme 显式传参：Theme.currentScheme() 读 NSApp，测试进程里可能为 nil——
/// 一律显式 .light，不触 NSApp；不创建 NSStatusItem（不在用户菜单栏闪现图标）；
/// UpdateService 一律 startsUpdater: false（不触发真实 Sparkle 检查）。
@MainActor @Suite struct AppStatusPresentationTests {
    /// status --json（AppDelegateQuitMenuTests.statusWithUpdates 蓝本：sys_proxy 关、
    /// tun 节 enabled+running、删 updates 节）= TUN-only 会话形态
    private static let tunOnlyStatus = #"{"core":{"running":true,"pid":2640,"version":"v1.19.34"},"mode":"rule","sys_proxy":{"applied":false,"services":0},"tun":{"enabled":true,"running":true},"profile":{"uid":"b89ed456","name":"TrojanFlare"},"panel_url":""}"#

    /// 与 AppDelegateQuitMenuTests.makeDelegate 同款装配，区别是 report 为 nil 时**同样**注入
    /// 降级模型（modelBuilder 缝）——不构建 live 模型：无 CLI 路径探测、无 defaults 读写。
    /// WHY ensureService 缝：要断言 updateService 缺位（安装器模式恒 nil）时降级为「不 pending」。
    private func makeDelegate(report: StatusReport?, ensureService: Bool = true)
        throws -> (AppDelegate, UpdateService) {
        let delegate = AppDelegate()
        let service = UpdateService(startsUpdater: false)
        delegate.updateServiceBuilder = { service }
        let model = PanelModel(bridge: nil, traffic: TrafficStore(defaults: nil))
        model.report = report
        delegate.modelBuilder = { model }
        if ensureService {
            delegate.ensureUpdateService()
        }
        return (delegate, service)
    }

    /// pending 提醒驱动 tooltip 追加语 + stopped 淡化；前提基线：无 report → 已停止。
    @Test func pendingReminderDrivesTooltipAndAlpha() throws {
        let (delegate, service) = try makeDelegate(report: nil)
        #expect(delegate.statusPresentation(scheme: .light).tooltip == "Tradewind · 已停止")
        service.applyReminder(.scheduledUpdateFound(version: "v9.9.9"))
        let presentation = delegate.statusPresentation(scheme: .light)
        #expect(presentation.tooltip == "Tradewind · 已停止 · 有新版本可用")
        #expect(presentation.alpha == 0.5)
    }

    /// 会话结束撤销提醒 → tooltip 回基线（徽标与追加语同撤）。
    @Test func sessionFinishedWithdrawsTheNotice() throws {
        let (delegate, service) = try makeDelegate(report: nil)
        service.applyReminder(.scheduledUpdateFound(version: "v9.9.9"))
        service.applyReminder(.sessionFinished)
        #expect(delegate.statusPresentation(scheme: .light).tooltip == "Tradewind · 已停止")
    }

    /// TUN-only 会话（sys_proxy 关）→ tooltip 点名 TUN——旧文案恒写「系统代理已开启」
    /// 与事实不符，这正是提 intake 参数的动机。
    @Test func tunOnlySessionReadsTunInTooltip() throws {
        let (delegate, _) = try makeDelegate(
            report: try StatusReport.decode(Self.tunOnlyStatus))
        #expect(delegate.statusPresentation(scheme: .light).tooltip
            == "Tradewind · 运行中（TUN 已开启）")
    }

    /// updateService 缺位 → 降级为「不 pending」：无追加语、无淡化（Optional 链短路口径）。
    @Test func noUpdateServiceMeansNotPending() throws {
        let (delegate, _) = try makeDelegate(report: nil, ensureService: false)
        let presentation = delegate.statusPresentation(scheme: .light)
        #expect(!presentation.tooltip.contains("有新版本可用"))
        #expect(presentation.alpha == 0.5) // 已停止基线淡化不变，与 pending 无关
    }
}
