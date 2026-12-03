import AppKit
import Combine
import Foundation
import os

/// 策略组视图模型（/proxies 裁剪）：组内成员按实测延迟升序（v0.4.15，用户指令
/// "延迟最低排最上"——偏离 demo 的订阅配置顺序，记偏差）。
struct ProxyGroup: Identifiable, Equatable {
    struct Node: Identifiable, Equatable {
        let id: String
        let name: String
        /// 最近延迟（毫秒）；nil=未测（灰点）
        let delay: Int?
        /// 成员本身是策略组=嵌套组，视图据此渲染「组」徽标（v0.4.4）
        let isGroup: Bool
        /// 机场信息伪节点（批⑮ U1-c）：「到期/剩余流量」类账户信息行，不可选、
        /// 灰显 + ℹ️ 徽标。WHY 默认值：带默认值的 var 不破坏 memberwise 直构点
        /// （测试等既有构造不用逐个补参）
        var isInfo = false
        /// 旗帜（批⑪ c10，P4）：构建时一次算好——CountryFlag 扫描较重（中文别名
        /// contains + uppercased + 城市表），逐行重复调用在百节点组下纯浪费
        let flag: String
    }

    let id: String
    let name: String
    /// mihomo 组类型（Selector/URLTest/Fallback/LoadBalance/Relay 等），展示图标映射依据
    let type: String
    let nodes: [Node]
    let currentNode: String?
    /// URLTest/Fallback 组的手动固定节点名（v0.4.16；nil=未固定=自动选择中）
    let fixed: String?

    /// 出站模式徽标（v0.4.16 用户拍板"全自动/手动固定两种模式可视化"）。
    /// 锚定所属组的出口语义：Selector 出口落嵌套组=自动引擎接管；落节点=手动；
    /// URLTest 看内核 fixed 字段（固定态 vs 自动选择中）。其余类型无此语义不显示。
    /// 批⑮ U1-d：顶部节点卡取出口归属组（exitPresentation.owner）的徽标，不再锚定
    /// 正在查看的组——顶部卡是真实出口的只读投影，动作恒作用于正在查看的组。
    var modeBadge: String? {
        switch type {
        case "Selector":
            guard let now = currentNode else { return nil }
            return nodes.first(where: { $0.name == now })?.isGroup == true ? "自动" : "手动"
        case "URLTest", "Fallback":
            return fixed == nil ? "自动" : "已固定"
        default:
            return nil
        }
    }

    /// 策略组展示形态（批⑩ U-1：v0.4.15 中文名映射的**反转**，2026-12-01 用户拍板
    /// "真名优先，前后端/CLI/面板四方一致防错"）：名字恒真名——显示名与内核 API、
    /// CLI、网页面板不一致时，用户对着壳选的节点在 CLI/网页面板里对不上号（v0.4.15
    /// 名字表即此事故源，真机 runtime.yaml 实际组名就是 Proxy/Auto）。订阅组名本身
    /// 杂乱也是真相，不再美化；⚠️ 勿再回翻名字映射表。图标按组类型配（demo 语义色）。
    var display: (icon: String, name: String) {
        switch type {
        case "Selector": return ("🚀", name)
        case "URLTest": return ("♻️", name)
        case "Fallback": return ("🪂", name)
        case "LoadBalance": return ("⚖️", name)
        case "Relay": return ("🔗", name)
        // DIRECT/REJECT：mihomo API 实际 type 拼写为 "Direct"/"Reject"，方案表按
        // 内置名记 "DIRECT"/"REJECT"——两拼写都吃，内置项不丢图标
        case "DIRECT", "Direct": return ("🎯", name)
        case "REJECT", "Reject": return ("⛔", name)
        case "GLOBAL": return ("🌐", name)
        default: return ("", name) // 未知类型：原名无图标（区分度不丢）
        }
    }
}

/// popover 主面板状态（demo 主面板语义，M2-plan §5）。
/// 降级契约：panel_url 缺失/网关不可达 → degraded=true 显示"面板数据不可用"，
/// 控制面（CLI）仍可用（M2-plan §5 v1.1）。
@MainActor
final class PanelModel: ObservableObject {
    @Published var report: StatusReport?
    @Published var groups: [ProxyGroup] = []
    @Published var activeGroupID: String?
    /// true = 面板数据不可用（无 panel_url 或网关拉取失败）
    @Published var degraded = true
    @Published var busy = false
    /// 操作失败的用户可读提示（toast 位）；自动 3s 清除
    @Published var toast: String?
    /// 出站模式切换在途守卫（批⑪ c9，S8；批⑫ c6 提 published 供 seg 禁用）：
    /// 在途时拒绝重入——seg 连点不再并发双写。
    @Published private(set) var modeInFlight = false
    /// 测速在途守卫（批⑫ c6，C4）：从 busy 拆出——300s 测速档不再禁用主开关/代理/TUN。
    @Published private(set) var latencyInFlight = false
    /// 系统代理/TUN 在途守卫（批⑫ c5，C7）：快速正向→反向连点会并发两个 CLI 争锁，
    /// 完成序不保证、最终态可能与末次点击相反。
    @Published private(set) var sysProxyInFlight = false
    @Published private(set) var tunInFlight = false
    /// bridge 可用性（批⑫ c5，C3）：CLI 缺失/DMG 直启回退面——false 时控件应禁用，
    /// 而不是可点击后 `guard let bridge` 静默 return。
    var controlPlaneAvailable: Bool { bridge != nil }
    /// 退出动作缝（批⑫ c5，C2）：stop 失败分支不得退出；测试注入断言未调用。
    var terminateApp: () -> Void = { NSApp.terminate(nil) }
    /// 节点名 → 旗帜缓存（批⑫ c7，D3）：refreshGroups 每 5s 重建全部组时复用，
    /// CountryFlag 扫描较重（中文别名 + uppercased + 城市表）。
    private(set) var flagCache: [String: String] = [:]
    /// 乐观值（v0.4.7 方案 B）：动作发起即翻转 UI，refresh 权威值落地后清除；
    /// 失败清除即视觉回退 + toast。nil = 无在途动作，一切以 report 权威值为准。
    /// WHY 2026-11-19 用户复测"点击仍有卡顿（较前减轻）"——async 化后主线程已不阻塞，
    /// 残余是状态确认延迟（sysproxy 走 networksetup 数百 ms-秒级）；乐观翻转给出即时反馈。
    @Published private(set) var pendingSysProxy: Bool?
    /// 同上，主开关（start/stop）的乐观值。
    @Published private(set) var pendingRunning: Bool?
    /// 同上，TUN 开关（批⑥ §4）的乐观值——90s 编排（首装含提权弹窗）期 UI 不悬空。
    @Published private(set) var pendingTUN: Bool?
    /// 同上，出站模式切换（批⑪ c9，S8）的乐观值——CLI 65s 档等待期 seg 不回弹，
    /// 连点被 modeInFlight 守卫拒绝（无乐观值时点击立即回弹 + 并发双写，F9）。
    @Published private(set) var pendingMode: String?
    private(set) var gateway: GatewayClient?
    private let bridge: CoreBridge?
    /// 网关会话注入点（URLProtocol stub 单测；生产默认 .shared）
    private let gatewaySession: URLSession
    /// WS 速率流（速率卡 + 菜单栏速率文本的数据源）
    let traffic: TrafficStore
    /// popover 开合事件（壳装配层在 show 时发送；面板据此刷新）
    let popoverDidShow = PassthroughSubject<Void, Never>()
    /// v0.4.5 openPanel 诊断面包屑：用户端"面板依然打不开"且 v0.4.2 失败分支未见触发，
    /// 经统一日志区分"动作未触发 / open 返回 false / CLI 抛错"三情形。
    /// WHY 日志绝不携带 URL/token 本体（token 内嵌 panel URL，落日志即泄露）；
    /// 排查后保留（个人工具，无害且利于日后定位）。
    private static let panelLog = Logger(subsystem: "io.github.chaojimaimi.tradewind", category: "panel")

    init(bridge: CoreBridge?, session: URLSession = .shared, traffic: TrafficStore? = nil) {
        self.bridge = bridge
        self.gatewaySession = session
        self.traffic = traffic ?? TrafficStore()
    }

    /// 壳装配层：popover 展示时触发一次刷新。
    func notifyPopoverShown() {
        popoverDidShow.send(())
    }

    /// 默认模型：live CLI 桥；CLI 不可用仍可进面板（控制面禁用 + 明确提示）。
    static func live() -> PanelModel {
        do {
            return PanelModel(bridge: try CoreBridge.live())
        } catch {
            let model = PanelModel(bridge: nil)
            model.toast = missingCLIToast(
                environment: ProcessInfo.processInfo.environment,
                fileExists: { FileManager.default.fileExists(atPath: $0) })
            return model
        }
    }

    /// 缺件引导文案（批⑦ §3.7）：CLI 不可达 且 数据目录缺 bin/mihomo 与
    /// ui/index.html（全新机器签名——拖拽误操作从 DMG 直启的回退面）→ DMG
    /// 引导文案；其余场景（装过 ui 或内核的老机器）旧文案不变。纯函数（env/
    /// fileExists 注入）可测，live() 只做真实环境接线。
    static func missingCLIToast(environment: [String: String],
                                fileExists: (String) -> Bool) -> String {
        let home = InstallerSupport.homeDir(environment: environment)
        let freshMachine = !fileExists(home + "/bin/mihomo") && !fileExists(home + "/ui/index.html")
        return freshMachine
            ? "未完成安装：请打开 DMG 里的 Tradewind 完成安装，或下载整包 tarball（见 README）"
            : "tradewind CLI 未找到（设 TRADEDWIND_CLI 或安装）"
    }

    // MARK: 派生状态（demo 状态行/图标口径）

    var running: Bool { report?.core.running ?? false }
    /// 派生口径（v0.4.7 乐观优先）：pending 在途即取乐观值，UI 点击立即翻转；
    /// refresh 权威值落地后 pending 清除，自动回权威口径。
    var effectiveSysProxy: Bool { pendingSysProxy ?? report?.sysProxy.applied ?? false }
    var effectiveRunning: Bool { pendingRunning ?? running }
    /// TUN 开关 effective 口径（批⑥ §4）：pending 优先，权威值取 status --json tun
    /// 段（nil=旧 CLI 缺键 → false 渲染）。running=enabled 且服务托管内核健康
    /// （Go 侧三态：enabled+running / enabled+服务异常 / disabled）。
    var effectiveTUN: Bool { pendingTUN ?? (report?.tun?.enabled ?? false) }
    var tunRunning: Bool { report?.tun?.running ?? false }
    /// TUN 行副注（三态呈现，§4"单图标+菜单态文案"）：服务异常态显著提示。
    var tunNote: String? {
        guard effectiveTUN, report != nil, !tunRunning else { return nil }
        return "服务异常"
    }
    /// 出站模式 effective 口径（批⑪ c9，S8）：pending 优先——点击立即翻转 seg，
    /// refresh 权威值落地后清除交接。无 report 时回落 "rule"（与旧渲染口径一致）。
    var effectiveMode: String { pendingMode ?? report?.mode ?? "rule" }
    /// 系统代理行副注（批⑪ c9，S7）：mixed_port 透传自 status --json（c3 新键）。
    /// WHY p > 0 才渲染地址：旧 CLI 缺键 nil、Go 侧 settings 读失败输出 0——
    /// 都不得渲染出错误事实（硬编码 "127.0.0.1:7897" 已删，端口可改）。
    var sysProxyNote: String {
        if let p = report?.mixedPort, p > 0 { return "127.0.0.1:\(p)" }
        return "本机混合端口"
    }
    /// 接入路径：系统代理或 TUN 至少一开（demo 口径 sysProxy || tun；批⑥ TUN 转正）。
    /// WHY effective 口径：菜单栏图标绿点随开关点击立即翻转（v0.4.7）
    /// WHY 不按 FeatureFlags.privilegedTUN 关门（M3 batch6 release-gate）：开关管的是
    /// "用户能否在壳里点 TUN"，不是"本机是否实际在走 TUN"——TUN 会话在跑时 status
    /// --json 的 tun 段如实报告 enabled，图标应照常显示有接入。本属性是
    /// 纯计算：不订阅、不触发额外的解码或刷新（tun 段的解码在 StatusReport.decode，
    /// 有意保留），所以"不订阅"也省不下任何工作。
    var intake: Bool { effectiveSysProxy || effectiveTUN }
    var iconState: StatusIconState { StatusIcon.state(running: effectiveRunning, intake: intake) }

    /// 出口组（批⑮ U1-d 方案甲，2026-12-03 用户拍板"顶部按出口归属渲染"）：
    /// groups 内未被任何组引用的顶层 Selector，多个时取 groups 顺序（字典序）首个，
    /// 稳定可预期；无（Relay/LoadBalance 作出口的订阅等，D3 边界）→ nil 回落现状。
    /// WHY「被引用」只数 groups 成员的 nodes：GLOBAL 聚合组已被 refreshGroups 剔除
    /// （真机 GLOBAL.all 含全部组，按原始载荷计引用则恒 nil，T9 钉住）。
    var exitGroup: ProxyGroup? {
        let referenced = Set(groups.flatMap { $0.nodes.map(\.id) })
        return groups.first { $0.type == "Selector" && !referenced.contains($0.id) }
    }

    /// 顶部卡形态选择（D13）：仅当无出口组且链式解析成功才走链式形态。
    /// WHY 先判 exitGroup == nil：exitChain() 缺省起点已是 exitGroup——出口组存在时
    /// 其 now 指向嵌套组同样解析出链，沿用 if let chain 会让「exitGroup.now→Auto」
    /// 误走链式，与方案甲相反（有出口组恒单节点形态，owner 徽标/组名明示归属）。
    var usesChainForm: Bool { exitGroup == nil && exitChain() != nil }

    /// 顶部卡呈现（批⑮ U1-d）：真实出口的尾节点名/延迟/归属组（owner）。
    /// 起点 = exitGroup ?? activeGroup（方案甲的出口归属；回退形态回落正在查看的组）。
    /// 起点 now 是普通节点（链 nil）→ tail=起点.now、owner=起点、delay=该节点在
    /// 起点 nodes 里的延迟；now 是嵌套组（链非 nil）→ tail=链尾、owner=链上最深层
    /// 裁决组（names 自尾向前的首个组 id，D4——一层时即该嵌套组，Proxy→中间组→Auto
    /// →节点 时为 Auto）；groups 空 → 全 nil（卡片显示「—」）。
    var exitPresentation: (tailName: String?, tailDelay: Int?, owner: ProxyGroup?) {
        guard let start = exitGroup ?? activeGroup else { return (nil, nil, nil) }
        if let chain = exitChain(from: start) {
            let ownerID = chain.names.reversed().first { name in
                groups.contains { $0.id == name }
            }
            let owner = groups.first { $0.id == ownerID }
            return (chain.names.last, chain.tailDelay, owner)
        }
        let tail = start.currentNode
        let tailDelay = tail.flatMap { name in start.nodes.first { $0.name == name }?.delay }
        return (tail, tailDelay, start)
    }

    /// 链式解析：当前节点是嵌套组时沿 now 逐层下探至尾节点（v0.4.10 方案 B）。
    /// WHY 2026-11-19 用户拍板方案 B：Proxy(Selector).now 可能是嵌套组（如 Auto），
    /// 真实链路 组A→Auto→香港节点；旧卡片在嵌套态显示「Auto [组] —」末端信息缺失。
    /// 返回 names（首位为起点组名，其后自 currentNode 起依次为链上嵌套组名与尾节点
    /// 名）与 tailDelay（尾节点延迟毫秒；链尾仍是组=深度截断/环、或全局查无该节点
    /// 延迟记录时为 nil）。当前节点是普通节点时返回 nil（卡片维持单节点形态）。
    /// 批⑮ U1-d：起点参数化——缺省 = 出口组 ?? 正在查看的组（回退形态与现状同；
    /// 下探体组无关，参数化复用）。组名入链上限 3、尾节点另计（names 至多 4）+
    /// names.contains 防环（code-reviewer P3：注释精度修正），保证有界终止。
    func exitChain(from group: ProxyGroup? = nil) -> (names: [String], tailDelay: Int?)? {
        guard let group = group ?? exitGroup ?? activeGroup, let start = group.currentNode,
              groups.contains(where: { $0.id == start }) else { return nil }
        var names = [group.name]
        var current = start
        // 自指防护（code-reviewer P3）：now==自身名时直接收尾，避免 names 重复项
        // 破坏 ForEach(id: \.self) 唯一性不变量（规整内核数据不可达，防御性收口）
        if current == group.name {
            return (names, nil)
        }
        while names.count < 3, let nested = groups.first(where: { $0.id == current }) {
            names.append(nested.name)
            guard let next = nested.currentNode, !names.contains(next) else { break }
            current = next
        }
        // 尾节点入链：链尾落在普通节点才追加；仍是组（截断/环）保持组名收尾
        if !names.contains(current), !groups.contains(where: { $0.id == current }) {
            names.append(current)
        }
        let tail = names.last ?? group.name
        if groups.contains(where: { $0.id == tail }) {
            return (names, nil) // 链尾仍是组：无尾节点延迟语义
        }
        // 尾节点延迟：全局按名查找（遍历各组 nodes 找同名成员），查无记录为 nil
        let tailDelay = groups.flatMap(\.nodes).first { $0.name == tail }?.delay
        return (names, tailDelay)
    }

    // MARK: 刷新与动作

    /// 在途刷新合流（批⑪ c7）：单飞 Task + 等待者合并补刷 + 相等短路。
    /// 一次开面板 .task/.onReceive 双触发或 timer+动作并发时，status 只探测一次；
    /// 慢 status 下旧结果不得覆盖新结果（report/degraded 相等不回写）。
    private var refreshTask: Task<Void, Never>?
    /// 首飞是否已含 /proxies 段（等待者据此判定是否补刷）
    private var refreshIncludesGroups = false
    /// 补刷防重入（多个等待者只触发一次 /proxies）
    private var groupsRefreshPending = false

    /// 拉取 status（+可选节点列表）；失败不抛出（降级态呈现）。
    /// includeGroups=false（收起态 30s timer）：跳过 /proxies——无人可见的组重建
    /// 与图标重绘纯属浪费（F5/S3）；popover 展开后的首个 refresh 会补上。
    func refresh(includeGroups: Bool = true) async {
        if let inFlight = refreshTask {
            // 在途合流：等待首飞结束。补刷判定按**进入时**的首飞标志求值（此后
            // 首飞完成会清标志，事后读会漏判）；pending 标志让多个等待者只补一次
            let needsGroupsTopUp = includeGroups && !refreshIncludesGroups
            await inFlight.value
            if needsGroupsTopUp, !groupsRefreshPending {
                groupsRefreshPending = true
                await refreshGroups()
                groupsRefreshPending = false
            }
            return
        }
        refreshIncludesGroups = includeGroups
        let task = Task { [weak self] in
            guard let self else { return }
            await self.performRefresh(includeGroups: includeGroups)
        }
        refreshTask = task
        await task.value
        refreshTask = nil
        refreshIncludesGroups = false
    }

    /// 单飞执行体：status → 相等短路回写 → 网关接线（attach 幂等，每次执行）→
    /// 可选 /proxies；失败保持降级（degraded 写入加比较）。
    private func performRefresh(includeGroups: Bool) async {
        guard let bridge else { return }
        do {
            let report = try await bridge.status()
            if report != self.report {
                self.report = report // 相等短路：旧结果覆盖新结果与无谓图标重绘一并消除
            }
            // 批⑪ 域审 P3-1 折入：权威值追上任一在途乐观值时才清除交接——动作后的
            // refresh 若合流到「动作前快照」的在途首飞，旧快照不得把 pending 清掉
            // （否则 seg/开关短暂回弹）；下一周期真实快照落地后在这里完成交接。
            if let pending = pendingMode, report.mode == pending { pendingMode = nil }
            if let pending = pendingSysProxy, report.sysProxy.applied == pending { pendingSysProxy = nil }
            if let pending = pendingTUN, (report.tun?.enabled ?? false) == pending { pendingTUN = nil }
            gateway = GatewayClient(panelURL: report.panelURL, session: gatewaySession)
            traffic.attach(gateway: gateway)
            if includeGroups {
                await refreshGroups()
            }
        } catch {
            // 批⑫ c5（C6）：仅在「成功→失败」迁移时提示一次（初值 degraded=true 时
            // 已有横幅，不再刷屏）；超时/解码错走 failureToast 分类，不再误称
            // 「CLI 不可用」、也不再每 5s 重发。
            if !degraded {
                degraded = true
                showToast(failureToast(error, fallback: "状态获取失败"))
            }
            traffic.attach(gateway: nil)
        }
    }

    /// 主开关：开=detached start（壳是观察者），关=stop（优雅还原）。
    /// 乐观更新（v0.4.7）：入口即置 pendingRunning 翻转 UI；CLI 失败清除（视觉回退），
    /// 终态统一清 pending 交接权威口径。WHY 见 pendingRunning 定义处。
    /// WHY 入口 busy 守卫（批② c5，M3-plan §11.2-7）：快捷键与 popover 开关共享本路径，
    /// busy 在途时拒绝重入——toggle 期间 popover 点击与快捷键连按都被防抖。
    func toggleMaster(on: Bool) async {
        guard let bridge, !busy else { return }
        pendingRunning = on
        busy = true
        defer { busy = false }
        do {
            if on {
                var ready = false
                try bridge.startCoreDetached()
                showToast("Tradewind 已启动：内核就绪后自动刷新")
                // WHY P2（2026-11-19 审查折入）：startCoreDetached 是纯 spawn，内核 socket
                // 就绪晚于首个 status 探测——原先"refresh 一次即无条件清 pending"会让
                // 权威值（未起）先落地，图标"绿→灰→绿"闪回，每次冷启动必现。改有界轮询：
                // 保留 pendingRunning 反复 refresh，running 命中 true 即 break（权威值
                // 接管=运行）；5 轮仍未起则回落停止态（真未起，如实呈现，不无限乐观）。
                for _ in 0..<5 {
                    await refresh()
                    if running { ready = true; break }
                    try? await Task.sleep(nanoseconds: 1_000_000_000)
                }
                // 批⑫ c5（C1）：有界轮询仍未就绪 → 失败提示（此前静默回弹，
                // 用户先看到"已启动"再看到变回停止、全程无解释）。
                if !ready {
                    showToast("启动失败：内核未就绪，请检查 tradewind status")
                }
            } else {
                try await bridge.stopCore()
                showToast("Tradewind 已停止：系统代理已按备份精确还原")
                await refresh() // stop 管线同步生效，无 P2 时序，权威值一次落地即交接
            }
        } catch {
            pendingRunning = nil
            showToast(failureToast(error, fallback: on ? "启动失败" : "停止失败"))
        }
        pendingRunning = nil
    }

    /// 全局快捷键启停动作（M3-plan §11.2-7，批② c5）：方向判定用**现场 status 探测**
    /// （评审 P2：收起态 report 每 30s 才刷新一次，按缓存判定在 stale 窗口会双 start/
    /// 误 stop），随后复用 toggleMaster——busy 防抖、乐观翻转、有界轮询、toast 全部
    /// 与 popover 主开关同路（共享 busy：toggle 期间 popover 点击同样被拒）。
    func toggleFromHotkey() async {
        guard let bridge, !busy else { return }
        guard let report = try? await bridge.status() else {
            showToast("状态探测失败：快捷键未执行")
            return
        }
        await toggleMaster(on: !report.core.running)
    }

    /// 出站模式切换（PATCH 热生效；settings 回写由 CLI 保证崩溃不回退）。
    /// 批⑪ c9（S8）：乐观值 + 在途守卫——点击立即翻转（pendingMode 撑住 65s 档
    /// 等待期不回弹），连点/并发被 modeInFlight 拒绝；成功后保留到 refresh 权威值
    /// 落地再清，失败立即清除（视觉回退）+ toast。
    func setMode(_ mode: String) async {
        // 批⑫ c6（C8）：同值点击短路——重复点当前档不再 spawn CLI/排队 65s 写档。
        guard let bridge, !modeInFlight, mode != effectiveMode else { return }
        modeInFlight = true
        defer { modeInFlight = false }
        pendingMode = mode
        do {
            try await bridge.setMode(mode)
        } catch {
            pendingMode = nil
            showToast(failureToast(error, fallback: "模式切换失败"))
        }
        await refresh()
        // 批⑪ 域审 P3-1 折入：只在权威值追上时清（refresh 可能合流到动作前快照——
        // 旧快照不得把乐观值清掉；真实快照由 performRefresh 在下一周期接管）
        if report?.mode == mode { pendingMode = nil }
    }

    /// 系统代理开关（幂等；on 需内核可达——CLI 侧守卫，失败明确报错）。
    /// 乐观更新（v0.4.7）：入口即置 pendingSysProxy 翻转 UI，CLI 失败清除（视觉回退）；
    /// 权威值追上后清除（交接给权威口径，批⑪ 域审 P3-1 同款条件清除防合流回弹）。
    func setSysProxy(on: Bool) async {
        // 批⑫ c5（C7）：在途拒绝重入——正/反向连点并发争锁，完成序不保证。
        guard let bridge, !sysProxyInFlight else { return }
        sysProxyInFlight = true
        defer { sysProxyInFlight = false }
        pendingSysProxy = on
        do {
            try await bridge.sysProxy(on: on)
        } catch {
            pendingSysProxy = nil
            showToast(failureToast(error, fallback: on ? "系统代理开启失败（内核未运行？）" : "系统代理关闭失败"))
        }
        await refresh()
        if report?.sysProxy.applied == on { pendingSysProxy = nil }
    }

    /// TUN 模式开关（批⑥ §4 → `tun on|off`，90s 档：首装含提权弹窗等待）。
    /// 乐观回显同 setSysProxy（pendingTUN）；失败视觉回退 + toast；
    /// 权威值追上后清除（批⑪ 域审 P3-1 同款条件清除）。
    /// WHY 不设 busy 独占重入守卫：Go 编排幂等（已是目标态 no-op），双发无害。
    func setTUN(on: Bool) async {
        // 批⑫ c5（C7）：在途拒绝重入（90s 编排窗口更长）；同向幂等无必要放行——
        // 拒绝期间用户看到控件禁用态（tunInFlight）。
        guard let bridge, !tunInFlight else { return }
        tunInFlight = true
        defer { tunInFlight = false }
        pendingTUN = on
        do {
            try await bridge.setTUN(enabled: on)
        } catch {
            pendingTUN = nil
            showToast(failureToast(error, fallback: on ? "TUN 开启失败（提权被取消或服务安装失败）" : "TUN 关闭失败"))
        }
        await refresh()
        if (report?.tun?.enabled ?? false) == on { pendingTUN = nil }
    }

    /// 切换节点：PUT 成功后本地乐观更新（内核失败不更新，重拉修正）。
    func selectNode(_ node: String) async {
        guard let group = activeGroup, let bridge else { return }
        // 批⑮ U1-c：信息伪节点（机场账户信息，非代理节点）不可选——视图层已转纯
        // 展示态，模型侧再拦一道防其他调用路径直达内核（select 指向无效服务器无意义）
        guard group.nodes.first(where: { $0.name == node })?.isInfo != true else { return }
        // 批⑫ c6（C8）：点已选中节点短路——不再 spawn CLI、排队 mutation.lock、刷新。
        guard node != group.currentNode else { return }
        do {
            try await bridge.select(group: group.id, node: node)
        } catch {
            showToast(failureToast(error, fallback: "节点切换失败"))
        }
        await refreshGroups()
    }

    /// 恢复自动（v0.4.16）：DELETE /proxies/{group} 清除 URLTest/Fallback 手动固定。
    /// WHY 不做显式乐观：DELETE 是即时生效语义且网关本地毫秒级，refreshGroups 权威值
    /// 落地即正确态；selectNode 的乐观模式针对 PUT 后内核确认延迟，此处无此时序。
    /// §13.2 c3 返回 Bool=是否实际清除：fixed==nil 早退返 false；DELETE 失败
    /// （toast 后）返 false，成功 true。WHY 不按组类型过滤：Fallback 组 fixed 可
    /// 非 nil（modeBadge/unpin 链同口径），本函数对 URLTest/Fallback 均真实清除。
    /// @discardableResult：恢复自动按钮链路（GroupsCardView）无需返回值。
    /// WHY 组参数（§13 review P2 身份漂移）：testLatency 的 runDelay 期间用户可点
    /// chips 换组，unpinFixed 内部重解析 activeGroup 会清错组/漏清被测组——测速链
    /// 显式传入口捕获组；缺省 nil=现行为（按钮链路零改动）。
    @discardableResult
    func unpinFixed(for target: ProxyGroup? = nil) async -> Bool {
        guard let group = target ?? activeGroup, let bridge, group.fixed != nil else { return false }
        let cleared: Bool
        do {
            try await bridge.unpin(group: group.id)
            cleared = true
        } catch {
            showToast(failureToast(error, fallback: "恢复自动失败"))
            cleared = false
        }
        await refreshGroups()
        return cleared
    }

    /// 测速：CLI delay（并发 ≤8 由 CLI 保证）→ 清历史固定态 → 重拉 /proxies。
    /// §13.2 c3 b：URLTest 组曾误点击固定（fixed≠nil）则内核永不自动切换，测速后
    /// unpinFixed 真实清除（与 mihomo GET /group/:name/delay 清 fixed 同构）；内核
    /// 300s tick 用新延迟重选。调用序定死（评审 P2）：unpinFixed 在前、保留尾部
    /// refreshGroups——"URLTest 且曾固定"罕见路径双拉 /proxies 显式接受（多一次
    /// 本地网关 GET 无害）。toast 仅 URLTest 且确有清除（Fallback 清固定静默，
    /// 状态变化经 refreshGroups 徽标呈现——"选中最低延迟"对 fallback 优先级选主
    /// 是误导）。
    func testLatency() async {
        // 批⑫ c6（C4）：独立在途守卫，不再用全局 busy——300s 档期间主开关/代理/TUN
        // 仍可用（此前测速卡死时用户无法从壳内关闭系统代理）。
        guard let bridge, let group = activeGroup, !latencyInFlight else { return }
        latencyInFlight = true
        defer { latencyInFlight = false }
        do {
            try await bridge.runDelay(group: group.id)
            let cleared = await unpinFixed(for: group) // 显式传被测组：防 await 期间换组致身份漂移
            if cleared, group.type == "URLTest" {
                showToast("已恢复自动切换，内核将在测速周期内选中最低延迟")
            }
        } catch {
            showToast(failureToast(error, fallback: "测速失败"))
        }
        await refreshGroups()
    }

    /// 网页面板：panel --url → 浏览器唤起。
    /// WHY 接收 open 返回值并做剪贴板兜底（v0.4.2 热修，2026-11-19 真机反馈"点击没反应"）：
    /// 旧实现静默丢弃 NSWorkspace.open 的 Bool 返回值，违反"不静默吞错"准则；
    /// 打开失败时把入口 URL 复制到剪贴板，保证用户总能拿到入口。catch 分支维持原提示。
    /// code-reviewer P3：CLI exit 0 但输出空时不复制（清空用户剪贴板）也不谎报"已复制"。
    /// v0.4.5 追加诊断面包屑（panelLog WHY 见定义处）：fired 无后续即桥缺失，
    /// 各失败分支各留一条含分支名的记录；动态值显式 .public，否则统一日志里被脱敏成 <private>。
    func openPanel() async {
        Self.panelLog.notice("openPanel fired")
        guard let bridge else { return }
        do {
            let url = try await bridge.panelURL()
            // 只记长度不记内容，足以区分"URL 空"与"URL 正常"
            Self.panelLog.notice("panelURL acquired (length=\(url.count, privacy: .public))")
            guard let u = URL(string: url), !url.isEmpty else {
                Self.panelLog.notice("branch: URL empty")
                showToast("面板不可用：入口 URL 为空")
                return
            }
            // WHY 先存后判：open 的 Bool 结果落日志再走剪贴板兜底
            let ok = NSWorkspace.shared.open(u)
            Self.panelLog.notice("NSWorkspace.open -> \(ok, privacy: .public)")
            if ok { return }
            Self.panelLog.notice("branch: open false")
            copyToClipboard(url)
            showToast("面板打开失败，入口 URL 已复制到剪贴板")
        } catch {
            // error 为 CoreBridgeError.cliFailed：该类型无 LocalizedError 遵从，
            // localizedDescription 落系统默认文案（仅类型名+case 序号，无关联值/路径/token）。
            // ⚠️ 若日后为其添加回显 payload 的 LocalizedError（如内嵌 URL），此处 .public 即泄露通道
            Self.panelLog.notice("branch: cli error: \(error.localizedDescription, privacy: .public)")
            showToast("面板不可用：\(error.localizedDescription)")
        }
    }

    /// 剪贴板兜底（v0.4.2）：面板打不开时用户仍可手动粘贴入口 URL。
    private func copyToClipboard(_ string: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(string, forType: .string)
    }

    /// 面板底部退出：停内核 + 精确还原代理 → 退壳。
    func stopCoreAndQuit() async {
        guard let bridge else { terminateApp(); return }
        do {
            try await bridge.stopCore()
        } catch {
            // 批⑫ c5（C2）：失败不退出——此前 toast 刚发布即 terminate（不可见），
            // 而系统代理可能仍 applied、内核仍在跑。是否退出交还用户重新决策。
            showToast("停止失败，已取消退出（系统代理可能未还原）")
            return
        }
        terminateApp()
    }

    // MARK: 私有（数据整形）

    private var activeGroup: ProxyGroup? {
        groups.first { $0.id == activeGroupID } ?? groups.first
    }

    /// /proxies → 组视图模型；GLOBAL 聚合组与非组条目排除（与 CLI nodes 口径一致）。
    /// v0.4.15：组内成员按实测延迟升序（未测排尾，用户指令"延迟最低排最上"；
    /// 同延迟保持内核稳定序）——展示层排序，内核/CLI 口径不变。
    /// 批⑪ c7：相等短路——/proxies 内容不变时不回写 @Published（免无谓 diff/重绘）。
    private func refreshGroups() async {
        guard let gateway else {
            if !degraded { degraded = true }
            return
        }
        do {
            let proxies = try await gateway.proxies()
            let names = proxies.proxies.keys
                .filter { $0 != "GLOBAL" && proxies.proxies[$0]?.isGroup == true }
                .sorted()
            let newGroups = names.map { name in
                let entry = proxies.proxies[name]!
                let nodes = (entry.all ?? []).map { node in
                    let flag: String
                    if let cached = flagCache[node] {
                        flag = cached
                    } else {
                        flag = CountryFlag.flag(for: node)
                        flagCache[node] = flag // 批⑫ c7（D3）：跨刷新复用，纯函数缓存
                    }
                    return ProxyGroup.Node(id: node, name: node, delay: proxies.proxies[node]?.lastDelay,
                                           isGroup: proxies.proxies[node]?.isGroup ?? false,
                                           isInfo: NodeKind.isInfoPseudo(node),
                                           flag: flag)
                }
                return ProxyGroup(
                    id: name,
                    name: name,
                    type: entry.type,
                    nodes: nodes.enumerated().sorted { a, b in
                        // 批⑮ U1-b：嵌套组置顶——「自动模式入口」（Auto 等嵌套组）通常
                        // 无 history，旧比较器落「未测排尾」桶被排到列表末尾，违反
                        // "选中项可见"（D7）；组优先于节点，其后沿用延迟升序
                        if a.element.isGroup != b.element.isGroup { return a.element.isGroup }
                        switch (a.element.delay, b.element.delay) {
                        case let (x?, y?): return x != y ? x < y : a.offset < b.offset
                        case (.some, nil): return true // 有延迟在前
                        case (nil, .some): return false // 未测排尾
                        case (nil, nil): return a.offset < b.offset // 同未测保持内核稳定序
                        }
                    }.map(\.element),
                    currentNode: entry.now,
                    // 归一化空串（审查 P1，mihomo MarshalJSON 无 omitempty：未固定态
                    // 线格式是 "fixed":"" 而非缺省——String? 解码得 Optional("")，不
                    // 归一化则徽标恒"已固定"、解除闭环失效）
                    fixed: entry.fixed.flatMap { $0.isEmpty ? nil : $0 }
                )
            }
            if newGroups != groups { groups = newGroups }
            // 批⑫ c7（D5）：仅 nil 或当前组已消失时写——同值赋值也会触发
            // @Published objectWillChange，展开态每 5s 一次整树重估。
            if let current = activeGroupID, groups.contains(where: { $0.id == current }) {
                // 保持当前组
            } else {
                activeGroupID = groups.first?.id
            }
            if degraded { degraded = false }
        } catch {
            if !groups.isEmpty { groups = [] }
            if !degraded { degraded = true }
        }
    }

    /// 动作失败文案分类（批⑪ c9，S9）：timedOut=编排可能已部分生效（SettingsModel
    /// :299-306 口径推广到面板动作，不按普通失败回退语义误导）；cliFailed 追加退出码；
    /// 其余（decode/cliNotFound/非桥错误）维持原 fallback 文案。
    private func failureToast(_ error: Error, fallback: String) -> String {
        guard let bridgeError = error as? CoreBridgeError else { return fallback }
        if bridgeError.isTimedOut { return "操作可能仍在生效，稍后自动校正" }
        // 哨兵 -1（spawn 失败/网关 HTTP 失败）无真实退出码语义，不展示给用户
        if let status = bridgeError.exitStatus, status > 0 { return "\(fallback)（退出码 \(status)）" }
        return fallback
    }

    private func showToast(_ message: String) {
        toast = message
        Task { [weak self] in
            try? await Task.sleep(nanoseconds: 3_000_000_000)
            if self?.toast == message {
                self?.toast = nil
            }
        }
    }
}

extension GatewayProxies.Entry {
    /// 策略组判定（与 Go 侧 core.Proxy.IsGroup 同口径）。
    var isGroup: Bool {
        ["Selector", "URLTest", "Fallback", "LoadBalance", "Relay"].contains(type)
    }

    /// 最近一次延迟采样；无记录或 0 视为未测。
    var lastDelay: Int? {
        guard let last = history?.last, last.delay > 0 else { return nil }
        return last.delay
    }
}
