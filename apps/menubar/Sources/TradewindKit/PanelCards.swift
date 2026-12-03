import SwiftUI

/// ② 当前节点卡（旗帜 + 节点名/链式节点 + 延迟徽标 + 组名 + 出站模式 seg）。
/// v0.4.10 链式展示（方案 B，2026-11-19 用户拍板）：当前节点是嵌套组时沿 now 下探，
/// 完整呈现 组A [组] → Auto → 🇭🇰尾节点 + 尾节点延迟——旧嵌套组口径「Auto [组] —」
/// 末端信息缺失，废止；当前节点为普通节点时维持单节点形态（v0.4.4 口径）。
/// 批⑮ U1-d 方案甲（2026-12-03 用户拍板）：有顶层 Selector 出口组（exitGroup）时
/// 顶部恒按真实出口渲染（exitPresentation，行尾徽标/组名取 owner 归属组），不再
/// 跟随正在查看的组；无出口组才回落上述链式形态（D5/D14，回退路径显示语义零变化）。
/// 不变量：顶部卡是只读投影，动作恒作用于正在查看的组（activeGroup）。
struct CurrentNodeCard: View {
    @ObservedObject var model: PanelModel
    @Environment(\.colorScheme) private var scheme

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 8) {
                if model.usesChainForm, let chain = nodeChain {
                    // 回退形态（D14）：无出口组时整体维持现状链式行——行尾徽标/组名
                    // 仍取正在查看的组（activeGroup），显示语义零变化
                    chainView(chain)
                    delayBadge(chain.tailDelay)
                    Spacer()
                    // 模式徽标（v0.4.16）：自动/手动/已固定三态（判定见 ProxyGroup.modeBadge）
                    if let badge = activeGroup?.modeBadge {
                        Text(badge)
                            .font(.system(size: 10, weight: .medium))
                            .padding(.horizontal, 6)
                            .padding(.vertical, 2)
                            .background(Capsule().fill(.quaternary))
                            .foregroundStyle(Theme.secondary(scheme))
                            .layoutPriority(1)
                    }
                    // 组名展示形态（v0.4.15 与 chips 同口径：icon+demo 中文名）；"当前组"
                    // 前缀语义由位置表达（M3-plan §3.2）
                    Text(currentGroupName ?? "—")
                        .font(.system(size: Theme.fontSizeSub))
                        .foregroundStyle(Theme.muted(scheme))
                        .layoutPriority(1)
                } else {
                    // 单节点形态（批⑮ U1-d 方案甲）：读真实出口呈现（exitPresentation），
                    // 行尾归属（徽标+组名）明示 owner；不放 Spacer（U1-a，见下）
                    let presentation = model.exitPresentation
                    if let name = presentation.tailName {
                        // v0.4.4：节点名是组 id（嵌套组）时不渲染旗帜——组无旗帜语义
                        // （🌐 误导），名称后「组」徽标标明类型（metacubexd 同类信息位）
                        if !isNestedGroup(name, in: model.groups) {
                            Text(CountryFlag.flag(for: name))
                                .font(.system(size: 16)) // 旗帜 16pt（M3-plan §3.2）
                        }
                        Text(name)
                            .font(.system(size: 14, weight: .semibold))
                            // U1-a 布局加固：名称吃满剩余宽度（无 Spacer）——348px 面板
                            // 里三级链固定元素曾把尾节点挤成「P… → A… → 🇸🇬 新…」（demo 实测）
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .truncationMode(.tail)
                            .help(name)
                        if isNestedGroup(name, in: model.groups) {
                            BadgeView(text: "组")
                        }
                        delayBadge(presentation.tailDelay)
                        // 行尾固定元素先占位不被挤成「…」（U1-a）
                        if let badge = presentation.owner?.modeBadge {
                            Text(badge)
                                .font(.system(size: 10, weight: .medium))
                                .padding(.horizontal, 6)
                                .padding(.vertical, 2)
                                .background(Capsule().fill(.quaternary))
                                .foregroundStyle(Theme.secondary(scheme))
                                .layoutPriority(1)
                        }
                        if let owner = presentation.owner {
                            Text(owner.display.icon.isEmpty
                                 ? owner.display.name
                                 : "\(owner.display.icon) \(owner.display.name)")
                                .font(.system(size: Theme.fontSizeSub))
                                .foregroundStyle(Theme.muted(scheme))
                                .layoutPriority(1)
                        }
                    } else {
                        Text("—")
                            .font(.system(size: 14, weight: .semibold))
                        delayBadge(nil)
                    }
                }
            }
            .lineLimit(1) // 整行截断（现口径）
            HStack {
                Text("出站模式")
                    .font(.system(size: 12))
                    .foregroundStyle(Theme.secondary(scheme))
                Spacer()
                // 自绘分段（批①.5 §3.3，demo .seg；去固定宽 168 改自然宽度，demo 无 flex）
                SegmentedPill(
                    options: [("rule", "规则"), ("global", "全局"), ("direct", "直连")],
                    selection: modeBinding
                )
                .disabled(!model.running || model.busy || model.modeInFlight)
            }
        }
        .cardStyle()
    }

    /// 链式形态：首位=当前组名（组不带旗帜、带「组」徽标），中间嵌套组名以
    /// 三级「 → 」衔接（Text(" → ") tertiary），尾节点追加旗帜；延迟徽标由
    /// 行内 delayBadge 统一呈现（取 tailDelay），此处不重复。
    @ViewBuilder private func chainView(_ chain: (names: [String], tailDelay: Int?)) -> some View {
        if let head = chain.names.first {
            Text(head)
                .font(.system(size: 14, weight: .semibold))
            BadgeView(text: "组")
        }
        ForEach(chain.names.dropFirst(), id: \.self) { name in
            Text(" → ")
                .font(.system(size: Theme.fontSizeSub))
                .foregroundStyle(.tertiary)
            if name == chain.names.last, !isNestedGroup(name, in: model.groups) {
                // 尾节点：旗帜 + 名称（组名不带旗帜的口径只约束链上组名；
                // code-reviewer P3：深度截断/环致链尾落组时不渲染误导性兜底旗帜）
                Text(CountryFlag.flag(for: name))
                    .font(.system(size: 16))
            }
            Text(name)
                .font(.system(size: 14, weight: .semibold))
        }
    }

    /// 延迟徽标：按延迟色阶着色（底色 16% + 字色同源，LatencyColor.scale 四档，
    /// 无记录显示"—"灰）。WHY 偏离 demo：demo .ms-chip 为固定绿，但 316ms 绿徽标
    /// 语义误导——用户 2026-11-19 拍板改延迟色阶（记验收偏差 #2，批①.5 §3.6）。
    /// 批⑮ 改为接收延迟参数（U1-d）：链式行传 chain.tailDelay、单节点行传
    /// exitPresentation.tailDelay——原 badgeDelay 的 else 臂依赖已删除的
    /// currentNodeDelay（D12），延迟源随所在行的数据走，不再单独派生
    @ViewBuilder private func delayBadge(_ delay: Int?) -> some View {
        if let delay {
            let color = LatencyColor.scale(delay, scheme: scheme)
            Text("\(delay) ms")
                .font(.system(size: Theme.fontSizeSub, weight: .semibold))
                .monospacedDigit()
                .padding(.horizontal, 7)
                .padding(.vertical, 1)
                .background(color.opacity(0.16), in: RoundedRectangle(cornerRadius: 5))
                .foregroundStyle(color)
        } else {
            Text("—")
                .font(.system(size: Theme.fontSizeSub))
                .monospacedDigit()
                .foregroundStyle(Theme.muted(scheme))
        }
    }

    private var activeGroup: ProxyGroup? {
        model.groups.first { $0.id == model.activeGroupID } ?? model.groups.first
    }

    /// 组名位用真名+类型图标展示形态（批⑩ U-1，见 ProxyGroup.display——v0.4.15 的
    /// 中文别名映射已退役）；选中/语义仍按 id（原名），展示只影响显示。
    private var currentGroupName: String? {
        guard let g = activeGroup else { return nil }
        return g.display.icon.isEmpty ? g.display.name : "\(g.display.icon) \(g.display.name)"
    }
    /// 链式解析数据路径（视图不自行下探，模型可单测）；批⑮ 起仅回退形态消费
    private var nodeChain: (names: [String], tailDelay: Int?)? { model.exitChain() }

    private var modeBinding: Binding<String> {
        Binding(
            // 批⑪ c9（S8）：effective 口径——点击立即翻转（乐观值），65s 档等待期不回弹
            get: { model.effectiveMode },
            set: { newValue in Task { await model.setMode(newValue) } }
        )
    }
}

/// ③ 开关组的行（纯函数可测的装配单元）。TUN 与系统代理为独立开关（Go 编排保证切换
/// 不改 sysproxy 意图）；on 无内核前置——编排自带服务首装/内核拉起（90s 档）。
enum ToggleGroupRow: Hashable {
    case systemProxy
    case tun
}

/// ③ 开关组的纵向装配（纯函数，`@testable` 可测）：系统代理行始终在；TUN 行仅当
/// includeTUN（生产取 `FeatureFlags.privilegedTUN`）为 true 时加入。分隔由
/// RowListLayout 只放在相邻两行之间——TUN 行隐藏后卡片是单行"系统代理"（无分隔），
/// 显示时为"系统代理 + 分隔 + TUN"，不留空位或多余分隔。
enum ToggleGroupLayout {
    static func rows(includeTUN: Bool) -> [ToggleGroupRow] {
        var rows: [ToggleGroupRow] = [.systemProxy]
        if includeTUN {
            rows.append(.tun)
        }
        return rows
    }

    static func items(includeTUN: Bool) -> [RowListItem<ToggleGroupRow>] {
        RowListLayout.items(rows(includeTUN: includeTUN))
    }
}

/// ③ 开关组卡片：按 ToggleGroupLayout 的装配序列逐项渲染。
struct ToggleGroupCard: View {
    @ObservedObject var model: PanelModel
    /// TUN 行是否参与装配：生产默认取功能开关 `FeatureFlags.privilegedTUN`（批⑥b
    /// 阶段二已置 true 开放）；测试显式传 false/true 做渲染结构对比。
    /// WHY var：带默认值的 `let` 被排除出合成 memberwise init（NodeRow.selectable 同注）。
    var includeTUN = FeatureFlags.privilegedTUN
    @Environment(\.colorScheme) private var scheme

    var body: some View {
        VStack(spacing: 2) {
            ForEach(ToggleGroupLayout.items(includeTUN: includeTUN), id: \.self) { item in
                switch item {
                case .row(.systemProxy):
                    systemProxyRow
                case .row(.tun):
                    tunRow
                case .divider:
                    rowDivider
                }
            }
        }
        .cardStyle()
    }

    private var rowDivider: some View {
        Divider().overlay(Theme.muted(scheme).opacity(0.2))
    }

    private var systemProxyRow: some View {
        ToggleRow(
            icon: "globe", label: "系统代理",
            note: model.sysProxyNote, // 批⑪ c9（S7）：端口透传（可改端口不再显示错误事实）
            isOn: Binding(
                // v0.4.7 effective 口径：点击立即翻转（乐观值），不等 networksetup 回读
                get: { model.effectiveSysProxy },
                set: { newValue in Task { await model.setSysProxy(on: newValue) } }
            ),
            disabled: !model.running || model.busy || model.sysProxyInFlight
        )
    }

    /// TUN 模式行（批⑥ §4）：行随功能开关进退（见 FeatureFlags.privilegedTUN，
    /// 批⑥b 阶段二已置 true 开放）。
    private var tunRow: some View {
        ToggleRow(
            icon: "rectangle.on.rectangle", label: "TUN 模式",
            note: model.tunNote,
            isOn: Binding(
                // 批⑥ effective 口径：同乐观模式（pendingTUN），权威值来自 status tun 段
                get: { model.effectiveTUN },
                set: { newValue in Task { await model.setTUN(on: newValue) } }
            ),
            disabled: model.busy || model.tunInFlight || !model.controlPlaneAvailable
        )
    }
}

struct BadgeView: View {
    let text: String

    var body: some View {
        Text(text)
            .font(.system(size: 10, weight: .medium))
            .padding(.horizontal, 6)
            .padding(.vertical, 1)
            .background(.quaternary, in: RoundedRectangle(cornerRadius: 4))
            .foregroundStyle(.tertiary)
    }
}

struct ToggleRow: View {
    let icon: String
    let label: String
    let note: String?
    @Binding var isOn: Bool
    let disabled: Bool
    var badge: String?

    var body: some View {
        HStack(spacing: 10) {
            Label {
                Text(label).font(.system(size: 12.5))
            } icon: {
                Image(systemName: icon)
                    .font(.system(size: 13))
                    .foregroundStyle(.secondary)
            }
            Spacer()
            if let note {
                Text(note)
                    .font(.system(size: Theme.fontSizeSub))
                    .monospacedDigit()
                    .foregroundStyle(.tertiary)
            }
            if let badge {
                BadgeView(text: badge)
            }
            // 自绘复刻 demo .switch（小号）；v0.4.3 缘由：原生 tint 在 NSPopover 首呈现
            // 竞态丢色（M3-plan §3.3.1 的"接受系统色"预案被真机证伪——macOS 26 无 tint
            // 即灰轨且首开必现，2026-11-19 用户截图实锤），自绘为确定性修复
            SwitchPill(isOn: $isOn, small: true, accessibilityLabel: label)
                .disabled(disabled)
        }
        .padding(.vertical, 7)
        .padding(.horizontal, 8)
    }
}

/// ⑤ 策略组：chips + 节点列表（延迟点三色阶 + ✓ 当前）+ 测速按钮。
struct GroupsCardView: View {
    @ObservedObject var model: PanelModel
    @Environment(\.colorScheme) private var scheme

    private var activeGroup: ProxyGroup? {
        model.groups.first { $0.id == model.activeGroupID } ?? model.groups.first
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Text("策略组")
                    .font(.system(size: 12, weight: .semibold))
                    .foregroundStyle(Theme.secondary(scheme))
                Spacer()
                // 恢复自动（v0.4.16）：仅当前组为 URLTest/Fallback 且处于固定态时出现
                // ——固定态死角收口（此前固定后 UI 无解除路径）。WHY 按 fixed 数据
                // 判定而非展示文案（审查 P3-1）：改文案不应静默失效功能
                if activeGroup?.fixed != nil {
                    Button {
                        Task { await model.unpinFixed() }
                    } label: {
                        Label("恢复自动", systemImage: "arrow.counterclockwise")
                            .font(.system(size: 11.5))
                    }
                    .controlSize(.small)
                    .disabled(model.latencyInFlight)
                    .help("解除手动固定，恢复自动测速选择")
                }
                Button {
                    Task { await model.testLatency() }
                } label: {
                    Label("测速", systemImage: "bolt")
                        .font(.system(size: 11.5))
                }
                .controlSize(.small)
                .disabled(model.latencyInFlight || model.groups.isEmpty)
            }
            if model.degraded {
                Text("面板数据不可用")
                    .font(.system(size: Theme.fontSizeSub))
                    .foregroundStyle(.tertiary)
            } else {
                GroupChips(model: model)
                // §13.2 c3：URLTest 组说明小字（视觉顺序 chips→说明→列表）。落位卡片
                // VStack 直接子级而非 chips 横向 ScrollView 内——不随 chips 滚动（评审 P3）
                if activeGroup?.type == "URLTest" {
                    Text("按延迟自动切换 · 不可手动固定")
                        .font(.system(size: 11))
                        .foregroundStyle(Theme.muted(scheme))
                }
                NodeList(model: model)
            }
        }
        .cardStyle()
    }
}

private struct GroupChips: View {
    @ObservedObject var model: PanelModel
    @Environment(\.colorScheme) private var scheme

    var body: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: 6) {
                ForEach(model.groups) { group in
                    Button {
                        model.activeGroupID = group.id
                    } label: {
                        // pill 用真名+类型图标展示形态（icon+真名，如 "♻️ Auto"——批⑩ U-1）；
                        // 选中态仍按 id（原名）判定，展示不影响语义
                        Text(group.display.icon.isEmpty
                             ? group.display.name
                             : "\(group.display.icon) \(group.display.name)")
                            .font(.system(size: 12))
                            .padding(.horizontal, 11)
                            .padding(.vertical, 4)
                            // 选中态 brand（demo chips active 背景 --brand；M3-plan §3.3.2，
                            // 原 Color.accentColor 为系统蓝的 tokens 应用缺口）
                            .background(
                                Capsule().fill(group.id == model.activeGroupID
                                               ? AnyShapeStyle(Theme.brand(scheme))
                                               : AnyShapeStyle(.quaternary))
                            )
                            .foregroundStyle(group.id == model.activeGroupID ? Color.white : .secondary)
                    }
                    .buttonStyle(.plain)
                    // 批⑫ c6（C9）：选中态对 VoiceOver 可见（颜色/底色对辅助技术无意义）。
                    .accessibilityAddTraits(group.id == model.activeGroupID ? [.isSelected] : [])
                }
            }
        }
    }
}

/// 节点列表：延迟点四档色阶（≤200 ok / ≤500 warn / >500 bad / 未测灰，
/// 2026-11-20 用户拍板口径，LatencyColor 注释同源）
/// + ✓ 当前（色阶口径同节点卡延迟徽标——批①.5 起两处统一按延迟分级）。
private struct NodeList: View {
    @ObservedObject var model: PanelModel
    @Environment(\.colorScheme) private var scheme

    private var group: ProxyGroup? {
        model.groups.first { $0.id == model.activeGroupID } ?? model.groups.first
    }

    // 确定性高度（批①.5 §3.1）：≤5 行全显、>5 行固定 168 滚动——
    // maxHeight 在 NSPopover fittingSize 路径收缩为 0（M3-plan §2.2），判定逻辑见 NodeListLayout
    var body: some View {
        switch NodeListLayout.layout(forCount: group?.nodes.count ?? 0) {
        case .fitAll:
            rows(lazy: false)
        case .fixedScroll:
            ScrollView(showsIndicators: true) {
                rows(lazy: true) // 批⑪ c10（P4）：百节点组视口外行不再全量建 body
            }
            .frame(height: NodeListLayout.scrollHeight)
        }
    }

    /// 行装配（批⑪ c10，P4）：lazy 分支用 LazyVStack（>5 行滚动视口），fitAll 保持
    /// VStack（少量行上惰性容器无收益）。
    @ViewBuilder private func rows(lazy: Bool) -> some View {
        if lazy {
            LazyVStack(spacing: 2) {
                rowsContent
            }
        } else {
            VStack(spacing: 2) {
                rowsContent
            }
        }
    }

    private var rowsContent: some View {
        ForEach(group?.nodes ?? []) { node in
            // §13.2 c3：URLTest 组行不可点（内核按延迟自动切换）；其余组
            // （Selector/Fallback 等）默认可点，selectable 缺省 true 零回归。
            // 批⑮ U1-c：信息伪节点行同样转纯展示态（机场账户信息，select 无意义）。
            // onSelect 显式标签且置于 selectable 前（memberwise 形参序）：
            // 尾闭包落在 selectable 之后属 backward matching deprecated 警告
            NodeRow(node: node,
                    selected: node.name == group?.currentNode,
                    onSelect: { Task { await model.selectNode(node.name) } },
                    selectable: group?.type != "URLTest" && !node.isInfo)
        }
    }
}

private struct NodeRow: View {
    let node: ProxyGroup.Node
    let selected: Bool
    let onSelect: () -> Void
    /// 可点性（§13.2 c3）：URLTest 组传 false → 纯展示态（内核按延迟自动切换，
    /// 误点击 PUT 固定会"永不自动切换"）；Fallback 组维持可点现状（有意裁剪，§13.3）。
    /// 批⑮ U1-c：信息伪节点行（isInfo）同样不可点——模型侧 selectNode 另有 guard 兜底。
    /// WHY var：带默认值 `let` 被排除出合成 memberwise init，调用点传 selectable:
    /// false 直接编译失败（M3-plan §13.2 c3 评审 P1 语言级约束）
    var selectable = true
    @Environment(\.colorScheme) private var scheme

    var body: some View {
        if selectable {
            Button(action: onSelect) {
                content
            }
            .buttonStyle(.plain)
            // 批⑫ c6（C9）：可点分支此前是裸 Button——VoiceOver 逐行听到旗帜/名称/
            // 延迟/checkmark 碎片且不知当前选中；与非可选分支统一合并播报 + 选中 trait。
            .accessibilityElement(children: .combine)
            .accessibilityLabel([node.name,
                                 node.delay.map { "\($0) ms" },
                                 selected ? "当前节点" : nil].compactMap { $0 }
                .joined(separator: "，"))
            .accessibilityAddTraits(selected ? [.isSelected] : [])
        } else {
            // 纯展示态：无 Button/hover/灰化；可访问性合并为单元素（节点名+延迟+当前态，
            // §13.3 去 Button 退化对策）
            content
                .accessibilityElement(children: .combine)
                .accessibilityLabel([node.name,
                                     node.delay.map { "\($0) ms" },
                                     selected ? "当前节点" : nil].compactMap { $0 }
                    .joined(separator: "，"))
                .accessibilityAddTraits(selected ? [.isSelected] : [])
        }
    }

    /// 行内容两形态共用（padding 一并归 content，行高/内容语义完全一致）。
    /// 批⑮ U1-c：伪节点行灰显、延迟点隐藏、名称后 ℹ️ 徽标 + 悬浮提示；
    /// 旗帜口径不变（仍走构建期预计算值/🌐 兜底）。WHY 包一层：.help 无 nilable
    /// 变体，用 @ViewBuilder 条件挂接，非伪节点行零变化
    @ViewBuilder private var content: some View {
        if node.isInfo {
            rowContent.help("机场账户信息（非代理节点）")
        } else {
            rowContent
        }
    }

    private var rowContent: some View {
        HStack(spacing: 9) {
            if !node.isInfo {
                Circle()
                    .fill(LatencyColor.scale(node.delay, scheme: scheme))
                    .frame(width: 8, height: 8)
            }
            // WHY v0.4.4：嵌套组不渲染旗帜——CountryFlag 对组名无语义（🌐 误导），
            // 「组」徽标标明类型（metacubexd 同类信息位）；2026-11-19 拍板
            // Auto（url-test）组自身形态保留现状，本批只做组成员识别
            if !node.isGroup {
                Text(node.flag) // 批⑪ c10（P4）：读构建期预计算值，不再逐行扫描
                    .font(.system(size: 12.5))
                    .lineLimit(1)
            }
            Text(node.name)
                .font(.system(size: 12.5, weight: selected ? .semibold : .regular))
                .lineLimit(1)
                .foregroundStyle(node.isInfo ? Theme.muted(scheme) : Color.primary)
            if node.isGroup {
                BadgeView(text: "组")
            }
            if node.isInfo {
                BadgeView(text: "ℹ️")
            }
            Spacer()
            if !node.isInfo {
                Text(node.delay.map { "\($0) ms" } ?? "—")
                    .font(.system(size: 11.5))
                    .monospacedDigit()
                    .foregroundStyle(.tertiary)
            }
            Image(systemName: "checkmark")
                .font(.system(size: 12, weight: .bold))
                .foregroundStyle(Theme.brand(scheme))
                .opacity(selected ? 1 : 0)
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 7)
        .contentShape(Rectangle())
    }
}

/// 嵌套组判定：成员名命中任一组 id 即为组（CurrentNodeCard 徽标位用；
/// NodeRow 直接读 node.isGroup 数据字段，无须 contains）
private func isNestedGroup(_ name: String, in groups: [ProxyGroup]) -> Bool {
    groups.contains { $0.id == name }
}

/// 延迟色阶（2026-11-20 用户拍板四档：≤200 绿 / ≤500 黄 / >500 红 / 不可达灰）。
enum LatencyColor {
    static func scale(_ delay: Int?, scheme: ColorScheme) -> Color {
        guard let delay else { return Theme.muted(scheme) } // 未测/不可用 → 灰
        if delay <= 200 { return Theme.ok }
        if delay <= 500 { return Theme.warn }
        return Theme.bad
    }
}

/// ⑥ 底部（批①.5 §3.4，demo .pop-foot）：网页面板 / 设置… / ⏻ 退出；
/// 前两钮等宽（flex:1），⏻ 自然宽（flex:0）+ 危险红（.btn.danger）。
struct PopoverFootView: View {
    @ObservedObject var model: PanelModel
    /// 设置窗口激活回调（M3 批② c2）：经闭包注入避免 PanelCards 依赖窗口层；
    /// nil 时维持批①.5 弱化禁用态（壳装配未接线时的兜底）
    var onOpenSettings: (() -> Void)?

    var body: some View {
        HStack(spacing: 8) {
            FootButton(fillsWidth: true, action: { Task { await model.openPanel() } }) {
                Label("网页面板", systemImage: "globe")
            }
            FootButton(fillsWidth: true, action: { onOpenSettings?() }) {
                Text("设置…")
            }
            .disabled(onOpenSettings == nil)
            .help(onOpenSettings == nil ? "M3 交付：随原生设置窗口" : "打开 Tradewind 设置窗口")
            // ⏻ 保留 SF Symbol "power"（偏差 #3：demo 文本字形 ⏻ 弃用防字体回退 tofu，观感等价）
            FootButton(horizontalPadding: 10, action: { Task { await model.stopCoreAndQuit() } }) {
                Image(systemName: "power").foregroundStyle(Theme.bad)
            }
            .help("停止内核并还原系统代理，然后退出壳")
        }
        .padding(.top, 12)
    }
}
