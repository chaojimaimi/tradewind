import Foundation

// MARK: - 统一更新中心（批⑧ §2.6）：CLI/内核/面板三组件检查与升级的解码模型 + 判定纯函数
// 数据源 = `update check --json` 与 `status --json` updates 节（Go updatesCheckJSON /
// componentUpdateView 投影：current/latest/available/error，notified_tag 簿记已在 Go 侧
// 剥离不外泄）。壳不本地比较版本——判定语义（tag 不等）全在 CLI，壳只消费投影。

/// 组件枚举（更新中心三组件；SettingsModel.updateBusy 与 About 区块行共用）。
enum UpdateComponent: String, CaseIterable {
    case cli
    case core
    case panel

    /// 行展示名（对齐方案 §2.6 三行命名；CLI 行升级=停内核再拉起，语义见 About 副文案）。
    var title: String {
        switch self {
        case .cli: return "命令行"
        case .core: return "代理内核"
        case .panel: return "网页面板"
        }
    }
}

/// 单组件更新视图（Go componentUpdateView 精确对齐）。WHY 全可选：版本偏斜容忍
/// （旧 CLI/残缺输出单键缺失不炸整份解码——StatusReport.tun 同先例），UI 按「未知」
/// 降级展示；Go 侧 latest/error 带 omitempty，available 恒有。
struct ComponentUpdateView: Codable, Equatable {
    let current: String?
    let latest: String?
    let available: Bool?
    let error: String?
}

/// `update check --json` / `status --json` updates 节的解码模型。全可选容错旧 CLI：
/// updates 节缺键 → StatusReport.updates=nil（从未检查过）；单键缺失不炸。
struct UpdateCenterReport: Codable, Equatable {
    let checkedAt: Int64?
    let cli: ComponentUpdateView?
    let core: ComponentUpdateView?
    let panel: ComponentUpdateView?

    enum CodingKeys: String, CodingKey {
        case checkedAt = "checked_at"
        case cli
        case core
        case panel
    }

    /// 解码单行 JSON 输出（decodeJSON 共享入口，SettingsReport.swift 先例）。
    static func decode(_ line: String) throws -> UpdateCenterReport {
        try decodeJSON(UpdateCenterReport.self, line: line, label: "update check --json")
    }

    /// 组件视图取值（nil=旧 CLI 或该组件缺键 → UI「未知」）。
    func view(for component: UpdateComponent) -> ComponentUpdateView? {
        switch component {
        case .cli: return cli
        case .core: return core
        case .panel: return panel
        }
    }

    /// 任一组件可更新（右键菜单项与区块徽标的数据面）。
    var hasAvailableUpdate: Bool {
        [cli, core, panel].contains { $0?.available == true }
    }
}

// MARK: - 判定/展示纯函数（可单测；F11 壳测试不触网）

/// 右键菜单「组件更新可用…」项（批⑧ §2.6 F14）：判定抽纯函数——输入 updates 投影
/// 报告，输出是否显示；nil=从未检查过/旧 CLI → 不显示。菜单每次右键重建，
/// 无陈旧窗口面；report 由 PanelModel 5s/30s 刷新保持新鲜。
enum UpdateMenuEntry {
    static let title = "组件更新可用…"

    static func shouldShow(updates: UpdateCenterReport?) -> Bool {
        updates?.hasAvailableUpdate == true
    }
}

/// 右键菜单「有新版本 vX 可用…」项（批⑯ S1）：壳自身 Sparkle 定时检查发现新版后的
/// 菜单入口文案（点击 → checkForUpdates，用户发起 → Sparkle 标准窗，D7）。
/// WHY 版本可选：D8 用 displayVersionString，appcast 缺 shortVersionString 且取不到
/// 时 Sparkle 回落 build 号——仍可能为空/nil，此时退化为不带版本号的文案。
enum AppUpdateMenuEntry {
    static func title(version: String?) -> String {
        guard let version, !version.isEmpty else { return "有新版本可用…" }
        return "有新版本 \(version) 可用…"
    }
}

/// 更新区块展示纯逻辑集合（徽标文案/脚行时间文案；nonisolated 可单测，GeneralPaneLogic
/// 同款收口——视图只做布线）。
enum UpdateCenterLogic {
    /// 组件状态徽标：组件视图缺失或带 error → 「未知」（updates=nil 或该组件检查失败，
    /// 方案 §2.6）；available → 「可更新」；其余（含 available 缺键的旧 CLI）→ 「最新」。
    static func statusBadge(_ view: ComponentUpdateView?) -> String {
        guard let view, (view.error ?? "").isEmpty else { return "未知" }
        return view.available == true ? "可更新" : "最新"
    }

    /// 脚行「上次检查」文案：unix 秒 → 本地 "yyyy-MM-dd HH:mm"；nil/0=从未检查过
    /// （全组件失败轮 Go 侧 CheckedAt 置 0——不打 1970 时间戳，`update check` human
    /// 输出同口径）。WHY 每次新建 formatter：展示低频（窗口渲染期），无状态纯函数可单测。
    static func checkedAtLabel(_ checkedAt: Int64?) -> String {
        guard let checkedAt, checkedAt > 0 else { return "无" }
        let formatter = DateFormatter()
        formatter.dateFormat = "yyyy-MM-dd HH:mm"
        return formatter.string(from: Date(timeIntervalSince1970: TimeInterval(checkedAt)))
    }

    /// TUN 形态内核行副文案（batch⑱：一键链 reinstall 语义预告——升级将同步 root
    /// 内核副本，弹授权窗 + 代理短暂中断）；tunEnabled 非 true（缺键/未开启）→ nil
    ///（GeneralPaneLogic.allowLanDisabled 同款保守口径，不误标旧 CLI 场景）。
    static func coreSubtitle(tunEnabled: Bool?) -> String? {
        guard tunEnabled == true else { return nil }
        return "TUN 形态：升级将同步 root 内核副本（弹授权窗，代理短暂中断）"
    }
}
