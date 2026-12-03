import Foundation
import Sparkle

// MARK: - 壳自身新版本的温和提醒（批⑯ S1，D7）：定时检查发现新版 → 菜单栏徽标 +
// 右键菜单项，不弹窗；用户点菜单项 → checkForUpdates（用户发起 → Sparkle 恒走标准窗）。

/// 壳自身新版本的温和提醒状态（纯值类型，可单测）。
/// WHY 状态机独立于 Sparkle 对象：pending/version 只随事件翻转，UpdateService 持有
/// 并 @Published 暴露给图标与菜单；Sparkle 网络/UI 行为不进单测（F11），状态机可纯测。
enum AppUpdateReminder {
    enum Event: Equatable {
        /// 定时检查发现新版，由壳提醒（徽标挂起；version 取 displayVersionString，D8）
        case scheduledUpdateFound(version: String?)
        /// Sparkle 标准窗（更新/无更新/出错）即将在前台
        case sparkleShowsAlert
        /// 用户已聚焦/操作更新窗
        case userAttended
        /// 更新会话结束（跳过/关闭/出错）
        case sessionFinished
    }

    struct State: Equatable {
        var pending = false
        var version: String?

        mutating func apply(_ event: Event) {
            switch event {
            case .scheduledUpdateFound(let v):
                pending = true
                version = v
            // 撤销事件三臂同形：任一「用户已看到/会话已收场」即撤徽标（评审 P3：
            // 用户发起检查而无更新时没有「找到更新」回调，靠 sparkleShowsAlert 撤）
            case .sparkleShowsAlert, .userAttended, .sessionFinished:
                pending = false
                version = nil
            }
        }
    }
}

/// Sparkle 回调 → 状态机事件的翻译（纯函数）。
enum GentleReminderPolicy {
    /// `standardUserDriverShouldHandleShowingScheduledUpdate` 的返回值：
    /// false = 壳负责展示（D7：一律徽标，immediateFocus 也不交给 Sparkle 弹窗——
    /// 菜单栏壳静默启动、无常驻窗口，登录即弹更新窗与「温和」相悖）
    static let sparkleHandlesScheduledUpdate = false

    static func event(handleShowingUpdate: Bool, version: String?) -> AppUpdateReminder.Event {
        handleShowingUpdate ? .sparkleShowsAlert : .scheduledUpdateFound(version: version)
    }
}

/// SPUStandardUserDriverDelegate 薄实现：无状态、只转发。Sparkle 在主线程回调；事件经
/// Task { @MainActor } 交给 UpdateService（与其既有 KVO 转发同款）。UpdateService 强持有
/// （controller 对委托是弱引用，F9）。
final class GentleReminderDriver: NSObject, SPUStandardUserDriverDelegate {
    var onEvent: ((AppUpdateReminder.Event) -> Void)?

    var supportsGentleScheduledUpdateReminders: Bool { true }

    /// 恒 false = 壳负责展示（徽标）。无副作用（头文件硬性要求：本方法只许返回 YES/NO）。
    func standardUserDriverShouldHandleShowingScheduledUpdate(_ update: SUAppcastItem,
                                                              andInImmediateFocus immediateFocus: Bool) -> Bool {
        GentleReminderPolicy.sparkleHandlesScheduledUpdate
    }

    func standardUserDriverWillHandleShowingUpdate(_ handleShowingUpdate: Bool, forUpdate update: SUAppcastItem,
                                                   state: SPUUserUpdateState) {
        onEvent?(GentleReminderPolicy.event(handleShowingUpdate: handleShowingUpdate,
                                            version: update.displayVersionString))
    }

    /// Sparkle 即将弹任何模态窗（更新窗 /「已是最新」/错误窗）→ 撤徽标（评审 P3）：
    /// 用户发起检查而无更新（feed 回滚/撤版）时没有任何「找到更新」回调——若不在
    /// 此时撤下，徽标会挂到进程重启。
    func standardUserDriverWillShowModalAlert() {
        onEvent?(.sparkleShowsAlert)
    }

    func standardUserDriverDidReceiveUserAttention(forUpdate update: SUAppcastItem) {
        onEvent?(.userAttended)
    }

    func standardUserDriverWillFinishUpdateSession() {
        onEvent?(.sessionFinished)
    }
}
