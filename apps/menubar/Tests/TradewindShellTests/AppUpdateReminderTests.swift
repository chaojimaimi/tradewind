import AppKit
import Testing
@testable import TradewindKit

// MARK: - 批⑯ S1 温和提醒（§3.2）：状态机 / Sparkle 回调翻译 / UpdateService 装配 /
// 右键菜单构造。全部不触网（F11）——UpdateService 一律 startsUpdater: false，
// Sparkle 网络路径零触碰，委托回调由测试直驱。

/// 状态机纯逻辑：found → 挂起；三种撤销事件 → 清空；连续 found 幂等；撤销后再 found 重挂。
@Suite struct AppUpdateReminderStateTests {
    @Test func scheduledFoundPendsWithVersion() {
        var state = AppUpdateReminder.State()
        state.apply(.scheduledUpdateFound(version: "v9.9.9"))
        #expect(state.pending)
        #expect(state.version == "v9.9.9")
    }

    /// 三种撤销事件各清空且 version=nil（评审 P3：Sparkle 弹任何模态窗/用户聚焦/
    /// 会话结束都撤徽标——无更新的用户检查靠 sparkleShowsAlert 撤）。
    @Test func cancellationEventsClearPendingAndVersion() {
        let cancellers: [AppUpdateReminder.Event] =
            [.sparkleShowsAlert, .userAttended, .sessionFinished]
        for event in cancellers {
            var state = AppUpdateReminder.State()
            state.apply(.scheduledUpdateFound(version: "v9.9.9"))
            state.apply(event)
            #expect(!state.pending)
            #expect(state.version == nil)
        }
    }

    @Test func repeatedFoundIsIdempotent() {
        var state = AppUpdateReminder.State()
        state.apply(.scheduledUpdateFound(version: "v9.9.9"))
        state.apply(.scheduledUpdateFound(version: "v9.9.9"))
        #expect(state == AppUpdateReminder.State(pending: true, version: "v9.9.9"))
    }

    @Test func foundWithNilVersionPendsWithNilVersion() {
        // appcast 缺 shortVersionString 且取不到（D8）：挂起但无版本号
        var state = AppUpdateReminder.State()
        state.apply(.scheduledUpdateFound(version: nil))
        #expect(state.pending)
        #expect(state.version == nil)
    }

    @Test func foundAgainAfterCancellationRepends() {
        // 「稍后提醒」（会话结束撤下）→ 下一次定时检查再挂（Sparkle 语义，§7 登记）
        var state = AppUpdateReminder.State()
        state.apply(.scheduledUpdateFound(version: "v1"))
        state.apply(.sessionFinished)
        state.apply(.scheduledUpdateFound(version: "v2"))
        #expect(state.pending)
        #expect(state.version == "v2")
    }
}

/// Sparkle 回调 → 状态机事件翻译（纯函数）。
@Suite struct GentleReminderPolicyTests {
    /// D7：壳一律徽标展示（false = 委托负责展示），immediateFocus 也不交给 Sparkle 弹窗。
    @Test func shellHandlesScheduledUpdates() {
        #expect(GentleReminderPolicy.sparkleHandlesScheduledUpdate == false)
    }

    @Test func eventTranslationFollowsHandleShowingUpdate() {
        // Sparkle 自管（用户发起恒自管，F9）→ 无提醒事件
        #expect(GentleReminderPolicy.event(handleShowingUpdate: true, version: "v1")
            == .sparkleShowsAlert)
        // 委托展示 → 挂起带版本
        #expect(GentleReminderPolicy.event(handleShowingUpdate: false, version: "v1")
            == .scheduledUpdateFound(version: "v1"))
        #expect(GentleReminderPolicy.event(handleShowingUpdate: false, version: nil)
            == .scheduledUpdateFound(version: nil))
    }
}

/// UpdateService 装配面：状态机写入口、相等不发布、委托以 internal 暴露只读。
@MainActor @Suite struct UpdateServiceReminderTests {
    @Test func startsWithNoPendingUpdate() {
        let service = UpdateService(startsUpdater: false)
        #expect(!service.appUpdate.pending)
        #expect(service.appUpdate.version == nil)
    }

    @Test func applyReminderDrivesPendingAndReset() {
        let service = UpdateService(startsUpdater: false)
        service.applyReminder(.scheduledUpdateFound(version: "v9.9.9"))
        #expect(service.appUpdate.pending)
        #expect(service.appUpdate.version == "v9.9.9")
        service.applyReminder(.sessionFinished)
        #expect(!service.appUpdate.pending)
        #expect(service.appUpdate.version == nil)
    }

    /// 相等事件不重复发布（图标免重绘）：$appUpdate 计数订阅断言发布次数。
    @Test func equalEventsDoNotRepublish() {
        let service = UpdateService(startsUpdater: false)
        var publishes = 0
        let cancellable = service.$appUpdate.sink { _ in publishes += 1 }
        #expect(publishes == 1) // @Published 订阅即发当前值
        service.applyReminder(.scheduledUpdateFound(version: "v9.9.9"))
        #expect(publishes == 2)
        service.applyReminder(.scheduledUpdateFound(version: "v9.9.9")) // 相同态：不发布
        #expect(publishes == 2)
        service.applyReminder(.sessionFinished)
        #expect(publishes == 3)
        _ = cancellable
    }

    /// 委托以 internal 暴露只读（driver 由 service 强持有，F9 弱引用面）：
    /// gentle reminders 声明开启。
    @Test func driverDeclaresGentleReminderSupport() {
        let service = UpdateService(startsUpdater: false)
        #expect(service.reminderDriver.supportsGentleScheduledUpdateReminders)
    }

    /// 评审 P3 分支：Sparkle 即将弹任何模态窗（用户检查而无更新时没有「找到更新」
    /// 回调）→ 撤徽标。事件经 Task { @MainActor } 异步转发——主 actor 单队列，
    /// 有界让步即可等转发落地。
    @Test func willShowModalAlertResetsPending() async {
        let service = UpdateService(startsUpdater: false)
        service.applyReminder(.scheduledUpdateFound(version: "v9.9.9"))
        #expect(service.appUpdate.pending)
        service.reminderDriver.standardUserDriverWillShowModalAlert()
        for _ in 0..<10 {
            await Task.yield()
        }
        #expect(!service.appUpdate.pending)
        #expect(service.appUpdate.version == nil)
    }
}

/// 右键菜单构造（批⑯ S1 拆分 buildQuitMenu）：壳自身新版本项的显隐/标题/动作/排序。
/// WHY modelBuilder 注入：model 是 private lazy，测试以注入缝装配降级模型后再写
/// report（UpdateServiceLifecycleTests 同款降级装配；无 CLI 子进程、无 defaults 读写）。
@MainActor @Suite struct AppDelegateQuitMenuTests {
    /// status --json（面板可更新形态，UpdateCenterTests 同源 JSON——含 updates 节）
    private static let statusWithUpdates = #"{"core":{"running":true,"pid":2640,"version":"v1.19.34"},"mode":"rule","sys_proxy":{"applied":false,"services":0},"profile":{"uid":"b89ed456","name":"TrojanFlare"},"panel_url":"","updates":{"checked_at":1700000000,"cli":{"current":"0.5.0-m3f4","available":false},"core":{"current":"v1.19.34","available":false},"panel":{"current":"1.277.1","latest":"v1.278.0","available":true}}}"#

    private func makeDelegate(report: StatusReport?) throws -> (AppDelegate, UpdateService) {
        let delegate = AppDelegate()
        let service = UpdateService(startsUpdater: false)
        delegate.updateServiceBuilder = { service }
        if let report {
            let model = PanelModel(bridge: nil, traffic: TrafficStore(defaults: nil))
            model.report = report
            delegate.modelBuilder = { model }
        }
        delegate.ensureUpdateService()
        return (delegate, service)
    }

    @Test func noUpdateShowsNoAppUpdateEntry() throws {
        let (delegate, _) = try makeDelegate(report: nil)
        let menu = delegate.buildQuitMenu()
        #expect(menu.items.count == 1) // 只有退出项（无更新项、无分隔符）
        #expect(!menu.items.contains { $0.title.contains("有新版本") })
        #expect(menu.items.first?.title == "退出壳（内核继续运行）")
    }

    @Test func pendingWithVersionShowsTitledEntryWiredToShowAppUpdate() throws {
        let (delegate, service) = try makeDelegate(report: nil)
        service.applyReminder(.scheduledUpdateFound(version: "v9.9.9"))
        let menu = delegate.buildQuitMenu()
        let first = try #require(menu.items.first)
        #expect(first.title == "有新版本 v9.9.9 可用…")
        #expect(first.target === delegate)
        #expect(first.action == #selector(AppDelegate.showAppUpdate))
        // 新分隔符规则（批⑯）：两类更新项任一存在就加分隔符——壳更新项单独在场也有
        #expect(menu.items.count == 3)
        #expect(menu.items[1].isSeparatorItem)
        #expect(menu.items[2].title == "退出壳（内核继续运行）")
    }

    @Test func pendingWithoutVersionShowsVersionlessEntry() throws {
        let (delegate, service) = try makeDelegate(report: nil)
        service.applyReminder(.scheduledUpdateFound(version: nil))
        let first = try #require(delegate.buildQuitMenu().items.first)
        #expect(first.title == "有新版本可用…")
    }

    @Test func appUpdateEntryPrecedesComponentUpdateWithSeparator() throws {
        let (delegate, service) = try makeDelegate(
            report: try StatusReport.decode(Self.statusWithUpdates))
        service.applyReminder(.scheduledUpdateFound(version: "v9.9.9"))
        let menu = delegate.buildQuitMenu()
        // 顺序：[有新版本, 组件更新, 分隔符, 退出]
        #expect(menu.items.count == 4)
        #expect(menu.items[0].title == "有新版本 v9.9.9 可用…")
        #expect(menu.items[1].title == UpdateMenuEntry.title) // 组件更新项原位次席
        #expect(menu.items[2].isSeparatorItem)
        #expect(menu.items[3].title == "退出壳（内核继续运行）")
    }
}
