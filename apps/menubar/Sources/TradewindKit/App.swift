// Tradewind 菜单栏壳装配（M2-plan §5/§3 批②）：NSStatusItem + NSPopover。
// LSUIElement 由 .app bundle 的 Info.plist 声明；运行期 accessory 兜底（swift run 直启场景）。
// 壳是观察者：退出壳不停内核（内核由 tradewind start 进程守护）。
import AppKit
import Combine
import SwiftUI

/// 应用装配入口（供 TradewindShell 可执行调用；跨模块需 public）。
public enum TradewindApp {
    public static func run() {
        let app = NSApplication.shared
        let delegate = MainActor.assumeIsolated { AppDelegate() }
        app.delegate = delegate
        app.run()
    }
}

/// WHY @MainActor：AppKit 回调与 PanelModel/TrafficStore 同处主 actor，编译器据此放行隔离访问。
@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    /// internal 供单测断言（§3.9 #7：安装器早返回时状态项绝不装配）
    var statusItem: NSStatusItem?
    /// popover 展开期间的全局点击监听（收起兜底，见 popoverWillShow）
    private var outsideClickMonitor: Any?
    private let popover = NSPopover()
    /// 面板状态与 WS 速率（壳的数据中枢；菜单栏图标与 popover 速率卡同源于此）。
    /// WHY 显式闭包而非 `.live()`：构建次数计数进 modelBuildCount——§3.9 #7 以
    /// 「terminate/reopen 不触碰 lazy model」为断言面（构建即触碰，计数即证据）。
    private lazy var model: PanelModel = {
        modelBuildCount += 1
        return modelBuilder()
    }()
    /// 模型构建注入缝（安装器守卫测试用；生产恒 .live()）
    var modelBuilder: () -> PanelModel = { .live() }
    /// lazy model 实际构建次数（安装器模式全程应为 0）
    private(set) var modelBuildCount = 0
    /// 设置窗口懒创建单例（M3 批② c2 §11.2-2）：关闭=orderOut 保活，复开零重建。
    /// WHY 自持独立桥：PanelModel.bridge 私有，设置页读写链路自成一体；
    /// c3 订阅页/通用页与 c4 连接页共用同一条桥（同一 CLI 路径解析，无状态）。
    private lazy var settingsBridge = try? CoreBridge.live()
    /// 连接页数据中枢（c4 §11.2-3）：独立 WS /connections，与 TrafficStore 的
    /// /traffic 并行无冲突；网关地址经同一条桥的 panelURL 解析。
    private lazy var connectionsStore = ConnectionsStore(bridge: settingsBridge)
    /// 代理守护 toast 模型（批④ §2.3）：窗口打开期轮询 HijackEvents 变化（settingsBridge
    /// 同源注入；窗口层 start/stop，壳不做常驻轮询）
    private lazy var guardModel = GuardModel(bridge: settingsBridge)
    /// tradewind:// 导入协调器（批④ §2.3）：URL 事件 → 订阅页确认 alert（宿主与落点
    /// 对齐——handleIncomingURL 先 openSettings 落订阅管理页）。WHY 非 private：
    /// URLScheme.swift 扩展访问（同模块 internal 即可）。
    let importCoordinator = ImportCoordinator()
    /// NSAppleEventManager kAEGetURL 装配注入缝（单测 stub 捕获 (target, selector)，
    /// 不真注册全局 Apple 事件面；生产默认实现为真装配）。
    var installGetURLHandler: (_ target: AnyObject, _ selector: Selector) -> Void = { target, selector in
        NSAppleEventManager.shared().setEventHandler(
            target,
            andSelector: selector,
            // 惯例顺序（code-reviewer P3-1）：class=kInternetEventClass、id=kAEGetURL
            // ——两常量恰同值 'GURL'，写反当前侥幸等值，防未来常量重定义踩坑
            forEventClass: AEEventClass(kInternetEventClass),
            andEventID: AEEventID(kAEGetURL))
    }
    /// Sparkle 更新服务（批⑨ P1-3）：进程级单例——壳模式启动即创建，updater 与自动检查
    /// 随进程常驻，不再依赖「关于」页挂载；安装器模式恒 nil。注入缝供单测（startsUpdater: false）。
    private(set) var updateService: UpdateService?
    /// UpdateService 构建注入缝（单测换 startsUpdater:false 实例并计数）；生产默认闭包
    /// 是 Sources 内唯一零参构造点（startsUpdater=true，源码锁点见 UpdateServiceLifecycleTests）。
    var updateServiceBuilder: () -> UpdateService = { UpdateService() }
    /// WHY 显式 Optional 懒创建而非 lazy var（§12 c2 评审 P3 定案）：保懒创建语义
    /// 且 applyAppearance 的 KVO 路径可安全触碰——Optional 链在窗口未创建时直接
    /// 短路，不会因切主题误触发整窗构建。
    /// WHY private(set)（批⑨ P1-3）：单测断言窗口与 App 层 updateService 同源（===）。
    private(set) var settingsWindow: SettingsWindowController?
    /// 安装器模式标志（批⑦ §3.2，App 层持有；三条既有路径守卫读它分叉）。
    /// internal set 供单测直接置位驱动守卫分支。
    var installerMode = false
    /// 安装器窗（单例；重入=前置既有窗）。nil=未创建。
    private var installerWindow: NSWindow?
    /// 安装器窗前置记录（§3.9 #7 reopen 守卫断言面）。
    private(set) var installerWindowShown = false
    /// 安装器检测注入缝（§3.1 双判据；单测替换避免 Bundle.main 依赖）。
    var installerDetection: () -> Bool = {
        InstallerSupport.detect(bundlePath: Bundle.main.bundlePath)
    }

    /// 按原 lazy 闭包同参构造设置窗口（openSettings 唯一触发点）。
    /// WHY internal（批⑨ P1-3）：单测直测「窗口消费 App 层 updateService 单例」。
    /// updateService 兜底只在「窗口先于启动完成被打开」的角落触发（ensureUpdateService
    /// 未及执行），且以 startsUpdater:false 显式构造——绝不因兜底再起第二个 updater（R9）。
    func makeSettingsWindowIfNeeded() {
        guard settingsWindow == nil else { return }
        settingsWindow = SettingsWindowController(
            model: SettingsModel(bridge: settingsBridge),
            subsModel: SubsModel(bridge: settingsBridge),
            traffic: model.traffic,
            connectionsStore: connectionsStore,
            guardModel: guardModel,
            updateService: updateService ?? UpdateService(startsUpdater: false),
            importCoordinator: importCoordinator)
    }
    /// 幂等装配进程级 updateService（批⑨ P1-3）：壳模式启动路径唯一调用（安装器早返回
    /// 挡在前面）；重入/兜底路径短路，builder 恒只跑一次。
    func ensureUpdateService() {
        guard updateService == nil else { return }
        updateService = updateServiceBuilder()
        // 批⑯ S1：壳自身更新提醒态（定时检查发现新版 → pending 翻转）驱动图标重绘
        // （右上琥珀徽标挂/撤）。
        updateService?.$appUpdate
            .receive(on: DispatchQueue.main)
            .sink { [weak self] _ in self?.refreshIcon() }
            .store(in: &cancellables)
    }
    private var cancellables = Set<AnyCancellable>()
    /// 周期刷新（M2-plan §8：壳每次操作前探测；v0.4.6 起随 popover 开合变频）
    private var refreshTimer: Timer?
    /// 全局启停快捷键 ⌥⇧T（M3 批② c5，M3-plan §11.2-7）；nil=未注册
    /// （hotkey_enabled 关或注册失败），热开关经 prefChangedNotification 动态装卸
    private var hotKey: GlobalHotKey?

    func applicationDidFinishLaunching(_ notification: Notification) {
        // 安装器模式（批⑦ §3.2）：DMG 里的 app 首语句分支——命中即早返回，
        // observeModel/observeShellPrefs/URL Scheme/状态项/热键/速率刷新/静默启动
        // 全部不执行（lazy model 全程不构建）；主菜单是唯一保留的既有装配项。
        if launchInstallerIfNeeded() { return }
        ensureUpdateService() // 批⑨ P1-3：updater 随进程常驻（安装器模式已被上面早返回挡住）
        NSApp.setActivationPolicy(.accessory)
        popover.behavior = .transient // 系统行为：点击面板外自动收起
        // 设置…回调闭包注入（M3 批② c2）：popover 收起在 openSettings 内先行执行
        popover.contentViewController = NSHostingController(
            rootView: ShellRootView(model: model, onOpenSettings: { [weak self] in
                self?.openSettings()
            }))
        popover.delegate = self
        setupStatusItem()
        observeModel()
        observeShellPrefs()
        installURLSchemeHandler() // tradewind://import（批④ §2.3；注册面在 build.sh plist）
        applyAppearance() // 启动即应用主题偏好（§12 c2；窗口未建时仅 popover 生效）
        installMainMenu() // §12 c3 最小主菜单（.regular 期编辑快捷键依赖）
        rescheduleRefresh() // 初值 30s：启动时 popover 未展开
        Task { await model.refresh() }
        if ShellPrefs.hotkeyEnabled() { registerHotKey() } // 缺省 true（§11.2-7）
        // 静默启动（§13 R1 用户拍板）：缺省开=恒静默现状；关=启动后自动打开设置窗口。
        // WHY async：推迟到 launch 完成后再建窗/激活，避免 didFinishLaunching 期
        // .accessory→.regular 策略切换与窗口首建竞态
        DispatchQueue.main.async { [weak self] in
            if !ShellPrefs.silentLaunch() { self?.openSettings() }
        }
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool {
        installerMode // 安装器关窗即退出（不留常驻，§3.2）；壳仅状态栏驻留恒 false
    }

    /// Dock 图标点击 reopen（§12 c3）：设置窗口在 .regular 期收进 Dock 后，点击 Dock
    /// 图标统一走 openSettings（deminiaturize 已内聚于 showSettings）；返回 false 声明
    /// 已处理。.accessory 下无 Dock 图标 reopen 不可达；边缘路径触发时退化为开窗，无害。
    /// 安装器模式守卫（§3.2）：前置安装器窗、绝不 openSettings（不触碰 lazy model）。
    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        if installerMode {
            makeInstallerWindowIfNeeded()
            return false
        }
        openSettings()
        return false
    }

    func applicationWillTerminate(_ notification: Notification) {
        if installerMode { return } // 安装器守卫（§3.2）：不触碰 lazy model（退出期强建面板栈防御）
        model.traffic.persistNow() // 今日流量落盘（壳内累计的收尾）
    }

    deinit {
        // 壳偏好通知解除（observeShellPrefs 注册对；进程退出才 deinit，惯例防御）
        NotificationCenter.default.removeObserver(self)
    }

    // MARK: 安装器模式（批⑦ c1 §3.2：DMG 里的 app 进安装器模式）

    /// 安装器模式启动分支：检测命中 → 置 installerMode → .regular（安装器需要
    /// Dock 图标与前台定位；实例短命装完即退）→ 装主菜单（.regular 期无主菜单则
    /// ⌘W/⌘Q/⌘C/⌘V 全失效，§12 c3 既有坑）→ 安装器窗前置。返回 true = didFinish
    /// Launching 余下装配（状态项/热键/静默启动等）全部跳过。
    /// internal 供单测直测检测分支（不跑 didFinishLaunching 全量的 AppKit 副作用）。
    @discardableResult
    func launchInstallerIfNeeded() -> Bool {
        guard installerDetection() else { return false }
        installerMode = true
        NSApp.setActivationPolicy(.regular)
        installMainMenu()
        makeInstallerWindowIfNeeded()
        return true
    }

    /// 安装器窗创建/前置（重入只前置）。模型与视图都在同模块，窗口关闭经
    /// applicationShouldTerminateAfterLastWindowClosed(installerMode) 退出进程。
    private func makeInstallerWindowIfNeeded() {
        if let window = installerWindow {
            window.makeKeyAndOrderFront(nil)
            installerWindowShown = true
            return
        }
        let model = InstallerModel(bundlePath: Bundle.main.bundlePath)
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 480, height: 560),
                              styleMask: [.titled, .closable], backing: .buffered, defer: false)
        window.title = "安装 Tradewind"
        window.contentView = NSHostingView(rootView: InstallerWindow(model: model))
        window.center()
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
        installerWindow = window
        installerWindowShown = true
    }

    // MARK: 状态栏装配

    private func setupStatusItem() {
        let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        guard let button = item.button else {
            fatalError("app: status item button unavailable") // 环境损坏，静默继续无意义
        }
        button.target = self
        button.action = #selector(statusItemClicked(_:))
        // WHY 扩展 sendAction 掩码：状态项按钮默认仅左键触发 action——不扩展则右键
        // 事件永远到不了 statusItemClicked，Quit 菜单入口失效（M2 真机验收缺陷）
        button.sendAction(on: [.leftMouseUp, .rightMouseUp])
        item.menu = nil // 事件全走 action：左键 popover / 右键菜单
        // 速率 title 字体（M3 批② c5）：monospacedDigit 11px——等宽数字防
        // "↓42.0 MB/s" 逐秒宽度抖动（opt-in title 与 image 共存，图像左、文本右）
        button.font = .monospacedDigitSystemFont(ofSize: 11, weight: .regular)
        statusItem = item
        refreshIcon()
    }

    @objc private func statusItemClicked(_ sender: NSStatusBarButton) {
        guard let event = NSApp.currentEvent else { return }
        // 右键（或 control+左键）→ Quit 菜单（退壳不停内核，M2-plan §5 v1.1）
        if event.type == .rightMouseUp || (event.type == .leftMouseUp && event.modifierFlags.contains(.control)) {
            if popover.isShown { popover.performClose(sender) } // code-reviewer LOW：避免菜单下悬挂
            showQuitMenu(sender)
            return
        }
        if popover.isShown {
            popover.performClose(sender)
        } else {
            popover.show(relativeTo: sender.bounds, of: sender, preferredEdge: .minY)
            // 批⑪ c7：删 statusItemClicked 的 notifyPopoverShown——popoverWillShow
            // 已发一次（PopoverView .task + .onReceive 同帧共 2-3 条并发 refresh，
            // 合流后首次双触发成本≈0，此处再发属纯重复）
        }
    }

    private func showQuitMenu(_ sender: NSStatusBarButton) {
        let menu = buildQuitMenu()
        statusItem?.menu = menu
        // WHY 借道 item.menu：NSStatusItem 弹出系统菜单需要 menu 归属；弹出后立即还原 nil
        statusItem?.button?.performClick(sender)
        DispatchQueue.main.async { [weak self] in self?.statusItem?.menu = nil }
    }

    /// 右键菜单构造（批⑯ S1 拆分：纯构造 internal 可单测，展示壳 showQuitMenu 调用）。
    /// 菜单顺序：[有新版本 vX 可用…]（仅 pending）→ [组件更新可用…]（仅当有）→
    /// separator（两类更新项任一存在时）→ 退出。
    /// WHY 纯函数判定（UpdateMenuEntry.shouldShow / appUpdate.pending）：F11 可单测不触网；
    /// 菜单每次右键重建、report 由 PanelModel 5s/30s 刷新，无陈旧窗口面。
    func buildQuitMenu() -> NSMenu {
        let menu = NSMenu()
        // 批⑯ S1（D7）：壳自身新版本（Sparkle 定时检查发现）→ 首项；点击走
        // checkForUpdates（用户发起 → Sparkle 恒走标准窗，徽标不弹窗语义不破）。
        if updateService?.appUpdate.pending == true {
            let appUpdateItem = NSMenuItem(
                title: AppUpdateMenuEntry.title(version: updateService?.appUpdate.version),
                action: #selector(showAppUpdate), keyEquivalent: "")
            appUpdateItem.target = self
            menu.addItem(appUpdateItem)
        }
        // 批⑧ §2.6：任一组件（CLI/内核/面板）可更新 → 「组件更新可用…」；
        // 点击落 About 页组件更新区块。
        if UpdateMenuEntry.shouldShow(updates: model.report?.updates) {
            let updateItem = NSMenuItem(title: UpdateMenuEntry.title,
                                        action: #selector(openUpdateCenter), keyEquivalent: "")
            updateItem.target = self
            menu.addItem(updateItem)
        }
        // 分隔符规则（批⑯ 改）：两类更新项任一存在就加分隔符（原「组件更新项存在才加」）。
        if menu.items.count > 0 {
            menu.addItem(NSMenuItem.separator())
        }
        let quit = NSMenuItem(title: "退出壳（内核继续运行）", action: #selector(quitShell), keyEquivalent: "q")
        quit.target = self
        menu.addItem(quit)
        return menu
    }

    /// 菜单「有新版本 vX 可用…」动作（批⑯ S1，D7）：用户发起检查 → Sparkle 标准窗
    /// （userInitiated 恒自管）；「温和」约束只针对定时发现的路径，此处不适用。
    @objc func showAppUpdate() {
        updateService?.checkForUpdates()
    }

    /// 菜单「组件更新可用…」动作：开设置窗定向 About 页（组件更新区块含升级钮）。
    @objc private func openUpdateCenter() {
        openSettings(target: .about)
    }

    @objc private func quitShell() {
        NSApp.terminate(nil) // 壳退出即终止进程；内核由 start 进程守护，不受影响
    }

    // MARK: 设置窗口（M3 批② c2）

    /// 打开设置窗口（M3-plan §11.2-2）：**先收 popover** —— outsideClickMonitor 是
    /// 全局监视器不接收本进程事件（popoverDidClose 注释），不收起则 popover 悬挂在
    /// 设置窗口之上；再 key 化窗口并激活应用（accessory 应用惯例）。
    /// WHY 非 private：URLScheme.swift 的 handleIncomingURL 扩展调用（同模块 internal）。
    /// target 非 nil 时定向 pane（批⑧ §2.6：右键菜单更新项 → About 页组件更新区块）；
    /// 既有调用点（菜单栏设置/Dock reopen/静默启动/URL 导入）不传参，行为不变。
    func openSettings(target: SettingsPane? = nil) {
        if popover.isShown {
            popover.performClose(nil)
        }
        makeSettingsWindowIfNeeded()
        settingsWindow?.showSettings(target: target)
    }

    // MARK: 最小主菜单（M3-plan §12 c3，评审 P2-2）

    /// LSUIElement 应用开窗经典缺陷：运行期切 .regular 后若无主菜单，⌘C/⌘V/⌘X/⌘A/
    /// ⌘Z/⌘M/⌘W 全部失效（键位事件经主菜单匹配后走 responder chain）。启动装配一次；
    /// .accessory 下主菜单不显示，无副作用。结构最小化：应用（退出壳）+ Edit（标准
    /// 编辑 selector）+ Window（最小化/关闭）。菜单项不设 target——动作由 responder
    /// chain 派发到 key window / first responder（Edit 落输入框、Window 落设置窗口）。
    private func installMainMenu() {
        let mainMenu = NSMenu()
        // 应用菜单：首项空 item 惯例（系统以应用名注入首项标题）；⌘Q 退壳不停内核
        let appMenu = NSMenu()
        appMenu.addItem(NSMenuItem())
        // 退出项文案分叉（评审顺手修 2）：安装器模式退出即终止安装器进程本身，
        // 无壳的「内核继续运行」语义；主菜单照常装配的原则不变（§3.2）。
        appMenu.addItem(NSMenuItem(title: installerMode ? "退出安装器" : "退出壳（内核继续运行）",
                                   action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q"))
        let appItem = NSMenuItem()
        appItem.submenu = appMenu
        mainMenu.addItem(appItem)
        // Edit 菜单：标准 responder-chain selector。WHY NSSelectorFromString 而非
        // #selector：undo/redo/cut/copy/paste 无 Swift 暴露的 @objc 声明
        // （NSResponder 无同名成员，#selector 编译失败），Selector 字符串构造又触发
        // "use #selector" 警告——运行时 selector API 是两条约束下的正规途径。
        // 修复 .regular 期全部输入框编辑快捷键
        let editMenu = NSMenu(title: "编辑")
        editMenu.addItem(Self.menuItem("撤销", NSSelectorFromString("undo:"), "z"))
        editMenu.addItem(Self.menuItem("重做", NSSelectorFromString("redo:"), "z",
                                       modifiers: [.command, .shift]))
        editMenu.addItem(NSMenuItem.separator())
        editMenu.addItem(Self.menuItem("剪切", NSSelectorFromString("cut:"), "x"))
        editMenu.addItem(Self.menuItem("拷贝", NSSelectorFromString("copy:"), "c"))
        editMenu.addItem(Self.menuItem("粘贴", NSSelectorFromString("paste:"), "v"))
        editMenu.addItem(Self.menuItem("全选", NSSelectorFromString("selectAll:"), "a"))
        let editItem = NSMenuItem()
        editItem.submenu = editMenu
        mainMenu.addItem(editItem)
        // Window 菜单：设置窗口最小化/关闭快捷键（performMiniaturize:/performClose:
        // 经 responder chain 到 key window）
        let windowMenu = NSMenu(title: "窗口")
        windowMenu.addItem(Self.menuItem("最小化", NSSelectorFromString("performMiniaturize:"), "m"))
        windowMenu.addItem(Self.menuItem("关闭", NSSelectorFromString("performClose:"), "w"))
        let windowItem = NSMenuItem()
        windowItem.submenu = windowMenu
        mainMenu.addItem(windowItem)
        NSApp.mainMenu = mainMenu
    }

    /// 标准 selector 菜单项（默认 ⌘ 键位；无 target 走 responder chain）
    private static func menuItem(_ title: String, _ action: Selector, _ key: String,
                                 modifiers: NSEvent.ModifierFlags = .command) -> NSMenuItem {
        let item = NSMenuItem(title: title, action: action, keyEquivalent: key)
        item.keyEquivalentModifierMask = modifiers
        return item
    }

    // MARK: 界面主题（M3-plan §12 c2，评审 P1-1 AppKit appearance 机制）

    /// 主题偏好应用到应用根 + popover + 设置窗口。WHY NSApp 根（m3b2 返修）：
    /// popover.appearance 单点赋值真机未见效（截图三 popover 仍浅色，macOS 26 对
    /// NSPopover 外观覆盖的传播不可靠），NSApp.appearance 是外观继承链的根
    /// （App→window/popover→view），popover 内容、sheet、窗口全部经继承跟随；
    /// window 显式赋值保留（机制测试 T2 锁定：铬+宿主 SwiftUI 均即时跟随）。
    /// nil=跟随系统（清除覆盖）。WHY Optional 链：窗口未创建时直接短路，不因切
    /// 主题误触发懒创建。菜单栏图标为烘焙品牌色不随主题（v0.4.13 既定）；状态项
    /// 速率 title 文字色恒随系统外观（预期行为，目验注明）。
    private func applyAppearance() {
        let resolved = ShellPrefs.ShellAppearance.appearance().nsAppearance
        NSApp.appearance = resolved
        popover.appearance = resolved
        settingsWindow?.window?.appearance = resolved
    }

    // MARK: 状态观察（图标三态）

    private func observeModel() {
        model.$report
            .receive(on: DispatchQueue.main)
            .sink { [weak self] _ in self?.refreshIcon() }
            .store(in: &cancellables)
        // WHY v0.4.7 乐观值（方案 B）也驱动图标：pending 在动作发起即翻转，
        // 不订阅它们图标要等 CLI+refresh 完成才变（"随点击立即翻转"落空）；
        // 权威值落地后的收敛由上面的 $report 订阅承担
        model.$pendingSysProxy
            .receive(on: DispatchQueue.main)
            .sink { [weak self] _ in self?.refreshIcon() }
            .store(in: &cancellables)
        model.$pendingRunning
            .receive(on: DispatchQueue.main)
            .sink { [weak self] _ in self?.refreshIcon() }
            .store(in: &cancellables)
        // 菜单栏速率 opt-in（M3 批② c5，§11.2-8）：TrafficStore 的 /traffic WS 推送驱动。
        // WHY 启动即订阅：traffic 是 let（publisher 自 PanelModel.init 存在），数据在
        // model.refresh() 的 attach 之后才流入——pref 关时 refreshRateTitle 只做清空，
        // 开销为零；订阅无需等 attach。
        model.traffic.$down
            .combineLatest(model.traffic.$up)
            .receive(on: DispatchQueue.main)
            .sink { [weak self] _, _ in self?.refreshRateTitle() }
            .store(in: &cancellables)
    }

    // MARK: 菜单栏速率 opt-in（v0.4.5 默认关闭 → 批② c5 转设置开关，§11.2-8）

    /// WHY v0.4.5（2026-11-19 第四轮反馈）默认关闭：运行态横向速率文本占宽且随数值
    /// 宽度抖动，用户反馈干扰菜单栏。批② c5 起 opt-in（tradewind.shell.menubar_rate，
    /// 通用页开关 @AppStorage 即时生效）：开关开且运行态时 title = RateText.statusItem
    /// （停止态传 nil → nil 文本 → 清空，RateText 既有契约）；关时清空只留图标。
    /// title 唯一写入点：WS 速率推送 + 图标刷新（运行态翻转即隐藏/显现）+ 壳偏好通知。
    /// P3-1 提纯（批④ §4）：判定收敛 RateTitle.forModel（两态断言进测试），
    /// 调用点只剩赋值——不再内联 statusItem 副作用。
    private func refreshRateTitle() {
        guard let button = statusItem?.button else { return }
        // WHY effectiveRunning：与图标同口径（v0.4.7 乐观值优先），toggle 期间 title 同步翻转
        let running = model.effectiveRunning
        let text = RateTitle.forModel(
            enabled: ShellPrefs.menubarRate(),
            running: running,
            down: running ? model.traffic.down : nil,
            up: running ? model.traffic.up : nil) ?? ""
        if button.title != text { button.title = text }
    }

    // MARK: 全局启停快捷键（M3 批② c5，§11.2-7）

    /// 注册 ⌥⇧T。动作经 PanelModel.toggleFromHotkey：现场 status 探测定向 + 与
    /// popover toggleMaster 共享 busy 防抖；注册失败经 onError toast 显式上报
    /// （不静默，§11.6 冲突风险对策；OSStatus 无用户语义不回显错误码）。
    /// P3-4（批④ §4）：失败 toast 不自清（直赋值持久化，直至下次注册尝试——成功
    /// 清除既有失败 toast，失败重写同文案）；热装卸链不变。
    private func registerHotKey() {
        guard hotKey == nil else { return } // 已注册：热开关重复开启不重注册
        let hotKey = GlobalHotKey(handler: { [weak self] in
            guard let self else { return }
            Task { await self.model.toggleFromHotkey() }
        }, onError: { [weak self] _ in
            self?.model.toast = HotKeyToast.resolve(afterSuccess: false, current: nil)
        })
        self.hotKey = hotKey
        if hotKey.isRegistered {
            model.toast = HotKeyToast.resolve(afterSuccess: true, current: model.toast)
        }
    }

    /// 热卸载（hotkey_enabled 关闭时；热开关语义——不重启壳即时生效）
    private func unregisterHotKey() {
        hotKey?.unregister()
        hotKey = nil
    }

    /// 壳偏好热开关观察（GeneralPane 写 @AppStorage 后 post prefChangedNotification，
    /// userInfo 带变更键名）。WHY 通知而非 UserDefaults KVO（m3b2 返修实锤）：
    /// "tradewind.shell.*" 键含点，KVO 解析为嵌套 keyPath 致 observeValue 永不触发
    /// （该机制事实曾由取证测试证实，测试本体后移除、证据见 commit 133330d）。
    @objc private func shellPrefChanged(_ note: Notification) {
        let changed = (note.userInfo?.keys.compactMap { $0 as? String }) ?? []
        for key in changed {
            switch key {
            case ShellPrefs.hotkeyEnabledKey:
                ShellPrefs.hotkeyEnabled() ? registerHotKey() : unregisterHotKey()
            case ShellPrefs.menubarRateKey:
                refreshRateTitle()
            case ShellPrefs.appearanceKey:
                applyAppearance()
            case ShellPrefs.silentLaunchKey: break // 下次启动生效，运行期无动作
            default:
                break
            }
        }
    }

    /// 壳偏好通知注册（与 GeneralPane 写入点配对；选择器式观察随对象释放自动拆除，
    /// deinit 防御性 removeObserver 兜底）
    private func observeShellPrefs() {
        NotificationCenter.default.addObserver(self,
                                               selector: #selector(shellPrefChanged(_:)),
                                               name: ShellPrefs.prefChangedNotification,
                                               object: nil)
    }

    /// WHY v0.4.6（2026-11-19 拍板 A+C 的 C）随 popover 开合变频：async 化后主线程已不阻塞，
    /// 降频进一步省 CPU 与子进程探测次数——展开态 5s 供面板/图标保持新鲜，收起态每 30s
    /// 一次 status 探测足够维持图标新鲜（速率本就由 WS 推送，不依赖该 timer）。
    private func rescheduleRefresh() {
        refreshTimer?.invalidate()
        let interval: TimeInterval = popover.isShown ? 5 : 30
        refreshTimer = Timer.scheduledTimer(withTimeInterval: interval, repeats: true) { [weak self] _ in
            Task { @MainActor in
                guard let self else { return }
                // 批⑪ c7（P1）：收起态 timer 跳过 /proxies（无人可见的组重建+图标重绘
                // 纯浪费）；按**触发时**的开合态判定——timer 存续期 popover 可随时开合
                await self.model.refresh(includeGroups: self.popover.isShown)
            }
        }
    }

    // MARK: 图标四态（v0.4.6）

    /// 状态栏项的刷新输入汇总（批⑰ S1）：图标态 + 接入来源 + 壳自身更新提醒态 → 三个待赋值。
    /// 独立成方法使「appUpdate.pending → 徽标 / tooltip」这段接线无需 NSStatusItem 即可单测；
    /// refreshIcon 只负责贴值。scheme 由调用方传入（Theme.currentScheme 读 NSApp，测试进程里
    /// 可能为 nil）。
    func statusPresentation(scheme: ColorScheme) -> StatusIcon.Presentation {
        StatusIcon.presentation(
            state: model.iconState, // effective 系推导（v0.4.7：乐观值优先，点击即翻转）
            scheme: scheme,
            intake: StatusIntake(systemProxy: model.effectiveSysProxy, tun: model.effectiveTUN),
            appUpdatePending: updateService?.appUpdate.pending == true)
    }

    /// 图标刷新唯一写入点：合成图像（含代理绿点与更新徽标）+ 淡化 + 三态可辨 tooltip。
    /// WHY v0.4.6：色与形之外补 tooltip 文案兜底，悬停即可知运行/接入/停止。
    /// 批⑯ S1：壳自身更新提醒态（UpdateService.appUpdate.pending）→ 右上琥珀徽标 +
    /// tooltip 追加语。合成图为非 template（主形色已离屏渐变烘焙，v0.4.13 双色），
    /// 不设 contentTintColor——对非 template 图是 no-op 死赋值（code-reviewer P3）。
    private func refreshIcon() {
        guard let button = statusItem?.button else { return }
        let presentation = statusPresentation(scheme: Theme.currentScheme())
        button.image = presentation.image
        button.alphaValue = presentation.alpha
        button.toolTip = presentation.tooltip
        // 速率 title 随运行态翻转即时隐藏/显现（停止态清空，opt-in 开时）
        refreshRateTitle()
    }
}

/// popover 生命周期：展示时刷新面板数据 + 全局收起兜底（与周期 timer 双保险）。
extension AppDelegate: NSPopoverDelegate {
    func popoverWillShow(_ notification: Notification) {
        model.notifyPopoverShown()
        // WHY 全局监听兜底：.transient 在 accessory（LSUIElement）应用下的自动收起不可靠——
        // 点击桌面/其他状态项不触发 resignKey，popover 悬挂不收（M2 真机验收缺陷）。
        // 显式监听进程外点击保证交互契约"点击外部即收起"；全局监听不接收本进程事件，
        // 状态项 toggle 与 popover 内部点击不受影响。
        outsideClickMonitor = NSEvent.addGlobalMonitorForEvents(
            matching: [.leftMouseDown, .rightMouseDown]
        ) { [weak self] _ in
            DispatchQueue.main.async { self?.popover.performClose(nil) }
        }
    }

    /// 展开态 5s 高频刷新挂此而非 willShow（code-reviewer P1 实测：willShow 时
    /// popover.isShown 仍为 false，rescheduleRefresh 会误挂 30s——展开高频从未生效）
    func popoverDidShow(_ notification: Notification) {
        rescheduleRefresh()
    }

    func popoverDidClose(_ notification: Notification) {
        if let monitor = outsideClickMonitor {
            NSEvent.removeMonitor(monitor)
            outsideClickMonitor = nil
        }
        rescheduleRefresh() // 收起态 30s 低频
    }
}
