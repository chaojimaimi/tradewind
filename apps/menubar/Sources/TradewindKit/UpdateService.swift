import Foundation
import Sparkle

// MARK: - Sparkle 更新服务（batch5 §3.2：壳内自动更新，替代 CLI 三态区块，F10）

/// Sparkle 薄包装：feed/公钥由 build.sh 注入 app bundle Info.plist（SUFeedURL/
/// SUPublicEDKey），SPUStandardUpdaterController 自行从主 bundle 读取——本类不做
/// 任何配置搬运，只面向 UI 暴露"检查更新"动作。自动检查沿用 Sparkle 默认（每日）；
/// 有更新 → 标准窗安装流程，无更新 → 标准窗"已是最新"（public 前私有仓 feed 404
/// → Sparkle 标准错误窗不静默，README/报告注明）。
///
/// WHY 不做 nil 失败面：装配失败（feed/密钥配置缺失）由 Sparkle 记为 updater 未就绪，
/// canCheckForUpdates 恒 false——按钮禁用降级即达成，无需自造 optional。
/// Sparkle 网络/UI 行为不进单测（F11：壳测试不触网哲学，装配面锁点即可）。
@MainActor
final class UpdateService: ObservableObject {
    private let controller: SPUStandardUpdaterController
    /// UI 可观察态（updater 异步启动成功后翻 true；配置缺失/未启动恒 false）
    @Published private(set) var canCheckForUpdates = false
    /// 壳自身新版本温和提醒态（批⑯ S1）：定时检查发现新版 → pending（菜单栏徽标）；
    /// Sparkle 弹任何模态窗/用户聚焦/会话结束 → 撤下。private(set)：写入口只有 applyReminder。
    @Published private(set) var appUpdate = AppUpdateReminder.State()
    /// 温和提醒委托（批⑯ S1）。WHY 强持有：SPUStandardUpdaterController 对委托是弱引用
    ///（F9，「you are responsible for keeping them alive」）；internal 供单测直驱委托回调。
    let reminderDriver = GentleReminderDriver()
    private var observation: NSKeyValueObservation?

    /// WHY startsUpdater 参数：生产默认 true（启动 updater，Sparkle 默认每日自动检查）；
    /// 单测以 false 装配（不触网、不启动自动检查）。SPUUpdater.canCheckForUpdates
    /// 是 KVO 可观察属性（SPUStandardUpdaterController 的菜单项使能同源绑定）——
    /// 映射进 @Published 供 SwiftUI 按钮 disabled 派生；变化可能来自 Sparkle 内部
    /// 线程，统一 hop 主 actor。
    init(startsUpdater: Bool = true) {
        // Sparkle 2.9.1 Swift API：init(startingUpdater:updaterDelegate:userDriverDelegate:)
        // 批⑯ S1：装配温和提醒委托（原 nil = Sparkle 日志里 "does not implement gentle
        // reminders" 的装配形态）
        controller = SPUStandardUpdaterController(startingUpdater: startsUpdater,
                                                  updaterDelegate: nil,
                                                  userDriverDelegate: reminderDriver)
        reminderDriver.onEvent = { [weak self] event in
            Task { @MainActor [weak self] in self?.applyReminder(event) }
        }
        observation = controller.updater.observe(\.canCheckForUpdates, options: [.initial, .new]) {
            [weak self] updater, _ in
            let value = updater.canCheckForUpdates
            Task { @MainActor [weak self] in
                self?.canCheckForUpdates = value
            }
        }
    }

    /// 提醒状态机唯一写入口（internal：单测不经 Sparkle 直接驱动）。
    /// WHY 相等不发布：@Published 短路可省图标重绘（Sparkle 重复回调不触发无谓刷新）。
    func applyReminder(_ event: AppUpdateReminder.Event) {
        var next = appUpdate
        next.apply(event)
        guard next != appUpdate else { return }
        appUpdate = next
    }

    /// 检查更新（弹 Sparkle 标准窗）；未就绪时 no-op（按钮同时由 canCheckForUpdates 禁用）。
    func checkForUpdates() {
        guard canCheckForUpdates else { return }
        controller.checkForUpdates(nil)
    }
}
