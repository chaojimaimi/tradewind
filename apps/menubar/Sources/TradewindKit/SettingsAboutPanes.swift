import AppKit
import SwiftUI

// MARK: - 页 4 增强链（M3-plan §11.3：批③ B2 转正——四槽做实编辑，Script.js 留占位）

/// 增强链页：四槽（全局 Merge.yaml + 当前订阅 rules/proxies/groups）已启用/未启用
/// 徽标 + 编辑 sheet（保存走 enhanceSet 65s 写档，内容经 stdin）；Script.js 槽
/// 徽标"后续版本"（需要内嵌 JS 引擎，与零依赖纪律冲突，暂缓——2026-11-20 拍板）。
struct EnhancePane: View {
    /// 当前订阅名（status --json；节标题括号内展示，无订阅退化为通用标题）
    let profileName: String?
    /// 模型由 ShellSettingsView 注入（toast 上浮窗口层）
    @ObservedObject var model: EnhanceModel
    @Environment(\.colorScheme) private var scheme
    /// 编辑目标（nil=无；sheet isPresented 由其派生）
    @State private var editingSlot: EnhanceSlot?
    @State private var editorText = ""
    /// 清除确认目标（confirm alert 沿用删除同款模式）
    @State private var clearTarget: EnhanceSlot?

    var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            VStack(alignment: .leading, spacing: 4) {
                Text("增强链").font(.system(size: 17, weight: .bold))
                Text("四槽位增强：订阅文件只读，所有个性化覆盖在合成前叠加——订阅更新永不冲掉自定义。保存即语义校验（mihomo -t）+ 热重载，写坏内容会被拦截并回滚。")
                    .font(.system(size: 12))
                    .foregroundStyle(Theme.muted(scheme))
            }
            SettingsSection(title: "全局增强（作用于所有订阅）") {
                slotRow(.globalMerge, "YAML 键级合并 + 四指令键 + 深覆盖；rules-prepend 优先级最高")
                Divider().overlay(Theme.muted(scheme).opacity(0.2))
                scriptSlotRow()
            }
            SettingsSection(title: currentSectionTitle) {
                slotRow(.rules, "规则 prepend（自定义分流优先于机场；含 MATCH 会拦截其后所有分流）")
                Divider().overlay(Theme.muted(scheme).opacity(0.2))
                slotRow(.proxies, "节点 append（新节点排尾，撞名自动跳过）")
                Divider().overlay(Theme.muted(scheme).opacity(0.2))
                slotRow(.groups, "策略组 append（新组排尾，可被 Merge 的 patch 命中）")
            }
        }
        .padding(.horizontal, 22)
        .padding(.vertical, 20)
        .frame(maxWidth: .infinity, alignment: .leading)
        .onAppear { Task { await model.load() } }
        .sheet(isPresented: Binding(
            get: { editingSlot != nil },
            set: { if !$0 { editingSlot = nil } }
        )) {
            if let slot = editingSlot {
                EnhanceEditSheet(slot: slot, model: model, text: $editorText,
                                 onClear: { clearTarget = slot; editingSlot = nil })
            }
        }
        .alert("清除 \(clearTarget?.title ?? "") 槽内容？", isPresented: Binding(
            get: { clearTarget != nil },
            set: { if !$0 { clearTarget = nil } }
        )) {
            Button("清除", role: .destructive) {
                if let slot = clearTarget {
                    Task { await model.clear(slot: slot) }
                }
                clearTarget = nil
            }
            Button("取消", role: .cancel) { clearTarget = nil }
        } message: {
            Text("槽将写 0 字节（空转）；配置会重新合成并热重载。")
        }
    }

    private var currentSectionTitle: String {
        guard let profileName, !profileName.isEmpty else { return "当前订阅独立增强" }
        return "当前订阅独立增强（\(profileName)）"
    }

    /// 四槽行：状态徽标（已启用/未启用）+ 行尾"编辑"按钮（busy 防抖禁用）。
    private func slotRow(_ slot: EnhanceSlot, _ desc: String) -> some View {
        SettingsRow(label: slot.title, subtitle: desc, boldLabel: true) {
            HStack(spacing: 10) {
                BadgeView(text: model.isEnabled(slot) ? "已启用" : "未启用")
                Button("编辑") {
                    editorText = model.content(of: slot)
                    editingSlot = slot
                }
                .font(.system(size: 12))
                .disabled(!model.available || model.busy)
                .accessibilityLabel("编辑 \(slot.title)")
            }
        }
    }

    /// Script.js 占位行（批③ 裁剪登记：徽标"后续版本" + 拍板说明副文案）。
    private func scriptSlotRow() -> some View {
        SettingsRow(label: "Script.js",
                    subtitle: "需要内嵌 JS 引擎，与零依赖纪律冲突，暂缓（2026-11-20 拍板）",
                    boldLabel: true) {
            BadgeView(text: "后续版本")
        }
    }
}

// MARK: - 槽编辑 sheet（demo .sheet 形态：等宽 TextEditor + 语法提示 + 三动作）

/// 槽编辑 sheet：等宽 12px TextEditor + 语法提示 + 保存/清除/取消。
/// 清除按钮仅已启用时显示（batch3 §3.4）；确认 alert 由父页承接。
struct EnhanceEditSheet: View {
    let slot: EnhanceSlot
    @ObservedObject var model: EnhanceModel
    @Binding var text: String
    /// 清除动作（父页弹 confirm alert；sheet 先收起）
    let onClear: () -> Void
    @Environment(\.dismiss) private var dismiss
    @Environment(\.colorScheme) private var scheme

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text("编辑 \(slot.title)")
                .font(.system(size: 15, weight: .bold))
            Text(syntaxHint)
                .font(.system(size: 11))
                .foregroundStyle(Theme.muted(scheme))
            TextEditor(text: $text)
                .font(.system(size: 12, design: .monospaced))
                .scrollContentBackground(.hidden)
                .padding(6)
                .background(Theme.cardBackground(scheme))
                .clipShape(RoundedRectangle(cornerRadius: Theme.radiusCard))
                .overlay(
                    RoundedRectangle(cornerRadius: Theme.radiusCard)
                        .strokeBorder(Color.primary.opacity(0.12), lineWidth: 1)
                )
                .frame(minHeight: 220)
                .disabled(model.busy)
                .accessibilityLabel("增强链 \(slot.title) 内容")
            HStack {
                if model.isEnabled(slot) {
                    Button("清除", role: .destructive) { onClear() }
                        .disabled(model.busy)
                }
                Spacer()
                Button("取消") { dismiss() }
                    .keyboardShortcut(.cancelAction)
                Button("保存") {
                    Task {
                        if await model.save(slot: slot, content: text) {
                            dismiss()
                        }
                    }
                }
                .keyboardShortcut(.defaultAction)
                .disabled(model.busy)
            }
        }
        .padding(20)
        .frame(width: 520)
        .background(Theme.popBackground(scheme))
    }

    /// 语法提示（按槽形态区分：三槽=顶层序列，Merge=顶层映射 + 指令键说明）。
    private var syntaxHint: String {
        let format = slot == .globalMerge
            ? "YAML 顶层映射；指令键 rules-prepend / rules-append / proxies-append / proxy-groups-patch，其余键做全配置深覆盖。"
            : "YAML 顶层序列（每行 - 开头）。"
        return format + " 保存即 mihomo -t 语义校验 + 热重载；写坏内容会被拦截并回滚，槽内容不会被破坏。"
    }
}

// MARK: - 页 5 关于（M3-plan §11.3：品牌 mark + 版本 + 内核 + Bundle ID + 仓库 + 许可 + 数据目录）

/// 关于页：品牌位图取 icns 128pt@2x 派生（256×256，与 Dock 图标同构；§12 c1 取代
/// v0.4.13 前"SF wind 压渐变方块"的早期近似——用户拍板品牌资产=深色底板+青渐变标形）。
/// WHY 显式 NSImage 加载（m3b2 返修实锤）：SwiftUI `Image(name, bundle:)` 只认
/// asset catalog 图像，对资源 bundle 里的散装 PNG 查不到（v0.5.0-m3b2 真机图标整块
/// 丢失）；Bundle.module.url + NSImage(contentsOf:) 是确定路径（AboutBrandTests 锁点）。
struct AboutPane: View {
    @ObservedObject var model: SettingsModel
    /// 更新服务（批⑨ P1-3）：updater 生命周期随进程（App 层单例，经 SettingsWindowController
    /// 透传），本页只消费——@ObservedObject 观察而非旧 @StateObject 自管，页面重建不丢
    /// Sparkle 装配态（R8：状态源在 App 层，重建反而应保留）。
    @ObservedObject var updateService: UpdateService
    @Environment(\.colorScheme) private var scheme

    /// WHY 必填 init（批⑨ P1-3）：装配点收敛到 App 层进程级单例，删掉旧
    /// `?? 自管` 默认装配——旧 @StateObject 把 updater 生命周期钉在关于页挂载期，
    /// 页面卸载即停 updater 与每日自动检查（「自动检查已启用（每日）」文案失实的根因）；
    /// 测试注入 startsUpdater=false 实例（F11 壳测试不触网）。
    init(model: SettingsModel, updateService: UpdateService) {
        self.model = model
        self.updateService = updateService
    }

    /// 品牌位图（进程级单次加载；资源缺失时 nil 走兜底块，绝不静默空渲染）
    private static let brandIcon: NSImage? = {
        guard let url = Bundle.module.url(forResource: "tradewind-about-icon",
                                          withExtension: "png") else { return nil }
        return NSImage(contentsOf: url)
    }()

    var body: some View {
        VStack(spacing: 0) {
            // 品牌 mark（demo .about-icon 84×84 圆角 20 观感）：真品牌位图源=icns
            // 128pt@2x 派生，与 Dock 图标同构。100pt = icns 画布自带 ~10% 留白的补偿
            // （alpha 包围盒实测 25-230/256），底板实高 ≈80pt ≈ demo 84pt 观感；shadow
            // 对照 demo .about-icon box-shadow 0 12px 30px（CSS blur 30 → radius 15、
            // y 偏移 12 直取）。兜底块=早期近似（资源不可能缺失，防御性可辨降级）。
            if let icon = Self.brandIcon {
                Image(nsImage: icon)
                    .resizable()
                    .frame(width: 100, height: 100)
                    .shadow(color: Theme.brand(scheme).opacity(0.35), radius: 15, x: 0, y: 12)
                    .padding(.bottom, 14)
            } else {
                RoundedRectangle(cornerRadius: 20)
                    .fill(LinearGradient(colors: [Theme.brandDeep(scheme), Theme.brand(scheme)],
                                         startPoint: .topLeading, endPoint: .bottomTrailing))
                    .frame(width: 100, height: 100)
                    .overlay { Image(systemName: "wind").font(.system(size: 40)).foregroundStyle(.white) }
                    .padding(.bottom, 14)
            }
            Text("Tradewind 信风")
                .font(.system(size: 19, weight: .bold))
            Text(ShellVersion.display(shellVersion))
                .font(.system(size: 12))
                .foregroundStyle(Theme.muted(scheme))
                .padding(.top, 2)
            updateSection
                .padding(.top, 14)
            componentUpdateSection
                .padding(.top, 14)
            VStack(spacing: 0) {
                kv(label: "代理内核", value: "mihomo \(model.coreVersion ?? "—")（外挂 · self-update --core 可升级；用户态失败自动回滚，TUN 形态一键同步 root 副本）")
                kv(label: "Bundle ID", value: bundleID, monospaced: true)
                repoRow
                kv(label: "开源许可", value: "MIT")
                kv(label: "数据目录", value: "~/Library/Application Support/tradewind/", small: true)
            }
            .background(Theme.cardBackground(scheme))
            .clipShape(RoundedRectangle(cornerRadius: Theme.radiusCard))
            .overlay(
                RoundedRectangle(cornerRadius: Theme.radiusCard)
                    .strokeBorder(Color.primary.opacity(0.08), lineWidth: 1)
            )
            .padding(.top, 18)
        }
        .padding(.horizontal, 22)
        .padding(.vertical, 26)
        .frame(maxWidth: .infinity)
    }

    // MARK: 数据源

    /// 壳版本（发版注入 CFBundleShortVersionString；swift build 开发态无值落 dev）
    private var shellVersion: String {
        Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "dev"
    }

    // MARK: 更新区块（batch5 §3.2：Sparkle 标准窗接管——CLI 三态区块退役，F10；
    // CLI `version --check`/`self-update` 命令保留为守护/CLI 场景 fallback，DESIGN #22）

    /// "检查更新"按钮 → UpdateService（弹 Sparkle 标准窗）；不可检查时禁用
    ///（canCheckForUpdates 恒 false 态：updater 未就绪/feed 配置缺失）。
    private var updateSection: some View {
        SettingsSection(title: "检查更新") {
            SettingsRow(label: "检查可用新版本",
                        subtitle: "自动检查已启用（每日）；发现新版本时菜单栏图标显示橙色圆点，点右键菜单里的更新项即可安装") {
                updateButton("检查更新", disabled: !updateService.canCheckForUpdates) {
                    updateService.checkForUpdates()
                }
            }
        }
    }

    /// 区块按钮（.btn 语义的小号形态；禁用由 disabled 参数传入——
    /// UpdateService.canCheckForUpdates 闸门）
    private func updateButton(_ title: String, disabled: Bool, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Text(title)
                .font(.system(size: 12, weight: .medium))
                .padding(.vertical, 4)
                .padding(.horizontal, 10)
                .background(
                    RoundedRectangle(cornerRadius: Theme.radiusControl)
                        .fill(Theme.controlBackground(scheme))
                )
                .overlay(
                    RoundedRectangle(cornerRadius: Theme.radiusControl)
                        .strokeBorder(Color.primary.opacity(0.1), lineWidth: 1)
                )
        }
        .buttonStyle(.plain)
        .disabled(disabled)
        .accessibilityLabel(title)
    }

    // MARK: 组件更新区块（批⑧ §2.6：命令行/代理内核/网页面板统一更新中心——上方
    // updateSection 是 Sparkle（壳 App 自身）专属区块，本区块零触碰 Sparkle 面；
    // 数据源 model.updates（status --json updates 节同步 + update check 手动检查），
    // 升级走 self-update 180s 写档。判定/tag 语义全在 CLI 侧，壳只消费投影）

    /// 三组件行（current → latest + 状态徽标 +「升级」钮仅 available 可用、busy 行转圈）
    /// + 脚行（上次检查 +「立即检查」busy 防重入）。
    private var componentUpdateSection: some View {
        SettingsSection(title: "组件更新") {
            componentRow(.cli)
            Divider().overlay(Theme.muted(scheme).opacity(0.2))
            componentRow(.core)
            Divider().overlay(Theme.muted(scheme).opacity(0.2))
            componentRow(.panel)
            Divider().overlay(Theme.muted(scheme).opacity(0.2))
            checkedRow
        }
    }

    /// 组件行：WHY CLI 行副文案标注连接中断——self-update 停内核再拉起，与终端
    /// 升级语义一致（方案 §2.6 风险条目登记）；batch⑱ core 行 TUN 形态动态副文案
    ///（UpdateCenterLogic.coreSubtitle，tunEnabled 数据源 = model）；panel 行无副文案。
    /// 升级钮禁用面 = 桥不可用/非 available/任一更新操作在途（updateCenterBusy 总闸门）。
    private func componentRow(_ component: UpdateComponent) -> some View {
        let view = model.updates?.view(for: component)
        let subtitle: String?
        switch component {
        case .cli: subtitle = "升级会短暂中断代理连接（内核停止后拉起）"
        case .core: subtitle = UpdateCenterLogic.coreSubtitle(tunEnabled: model.tunEnabled)
        case .panel: subtitle = nil
        }
        return SettingsRow(label: component.title,
                           subtitle: subtitle,
                           boldLabel: true) {
            HStack(spacing: 10) {
                Text(componentVersionText(view))
                    .font(.system(size: 12).monospacedDigit())
                    .foregroundStyle(Theme.muted(scheme))
                BadgeView(text: UpdateCenterLogic.statusBadge(view))
                if model.updateBusy == component {
                    ProgressView().controlSize(.small) // 该组件升级在途：行内转圈
                } else {
                    updateButton("升级", disabled: !model.available
                                    || !(view?.available == true)
                                    || model.updateCenterBusy) {
                        Task { await model.updateComponent(component) }
                    }
                    .accessibilityLabel("升级 \(component.title)")
                }
            }
        }
    }

    /// 版本展示（current → latest 仅可更新态；视图缺失/未装落 "—"；ShellVersion.display
    /// 补 v 前缀归一展示——判定基线仍在 Go 侧 release tag，壳不做本地比较）
    private func componentVersionText(_ view: ComponentUpdateView?) -> String {
        guard let view else { return "—" }
        let current = ShellVersion.display(view.current ?? "")
        guard view.available == true, let latest = view.latest, !latest.isEmpty else {
            return current.isEmpty ? "—" : current
        }
        return "\(current) → \(ShellVersion.display(latest))"
    }

    /// 脚行：上次检查时间 +「立即检查」（busy 防重入；检查期转圈）。全组件失败轮
    /// Go 侧 CheckedAt 置 0 → 显示「无」（不打 1970 时间戳，CLI human 输出同口径）。
    /// 每日检查开关本批 CLI-only（settings set update_check_enabled），副文案登记。
    private var checkedRow: some View {
        SettingsRow(label: "上次检查",
                    subtitle: "每日自动检查一次；可用 CLI 关闭：tradewind settings set update_check_enabled off") {
            HStack(spacing: 10) {
                Text(UpdateCenterLogic.checkedAtLabel(model.updates?.checkedAt))
                    .font(.system(size: 12))
                    .foregroundStyle(Theme.muted(scheme))
                if model.checkBusy {
                    ProgressView().controlSize(.small)
                } else {
                    updateButton("立即检查", disabled: !model.available || model.updateCenterBusy) {
                        Task { await model.checkUpdates() }
                    }
                    .accessibilityLabel("立即检查组件更新")
                }
            }
        }
    }

    /// Bundle ID（真机 app bundle 由 Info.plist 提供；开发态落安装标识兜底）
    private var bundleID: String {
        Bundle.main.bundleIdentifier ?? "io.github.chaojimaimi.tradewind"
    }

    /// 源码仓库行（demo 品牌色 + 可点击外链）
    private var repoRow: some View {
        HStack {
            Text("源码仓库")
                .font(.system(size: 12))
                .foregroundStyle(Theme.muted(scheme))
            Spacer()
            // 字面常量 URL，构造失败仅会因输入非法（此处不可能）——强制解包安全
            Link("github.com/chaojimaimi/tradewind",
                 destination: URL(string: "https://github.com/chaojimaimi/tradewind")!)
                .font(.system(size: 12.5, weight: .medium))
                .foregroundStyle(Theme.brand(scheme))
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
        .overlay(Divider().padding(.leading, 12), alignment: .top)
        .overlay(Divider().padding(.leading, 12), alignment: .bottom)
    }

    /// 键值行（demo .kv：label muted 左置 + 值右置 550 字重；数据目录 11px 等宽）
    private func kv(label: String, value: String, monospaced: Bool = false, small: Bool = false) -> some View {
        HStack {
            Text(label)
                .font(.system(size: 12))
                .foregroundStyle(Theme.muted(scheme))
            Spacer()
            Text(value)
                .font(monospaced || small ? .system(size: small ? 11 : 12.5).monospaced()
                                          : .system(size: 12.5, weight: .medium))
                .minimumScaleFactor(0.7)
                .lineLimit(1)
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
        .overlay(Divider().padding(.leading, 12), alignment: .top)
    }
}
