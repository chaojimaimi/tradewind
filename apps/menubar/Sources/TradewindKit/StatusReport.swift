import Foundation

/// `tradewind status --json` 的解码模型（壳控制面唯一状态源，M2-plan §2.5）。
/// 字段名与 Go 侧 StatusJSON 精确对齐（snake_case 直用，零转换层）。
struct StatusReport: Codable, Equatable {
    struct Core: Codable, Equatable {
        let running: Bool
        let pid: Int
        let version: String
    }

    struct SysProxy: Codable, Equatable {
        let applied: Bool
        let services: Int
        /// 会话写入形态（"manual"/"pac"；批④ §2.1 新键，旧 CLI 缺键 → nil）。
        let form: String?
        /// 代理守护抢改事件计数（批④ §2.1；nil=旧 CLI 缺键 → 按 0 处理）。
        let hijackEvents: Int?
        /// 最近还原时间戳（unix 秒；nil=旧 CLI 缺键）。
        let lastRestore: Int64?

        enum CodingKeys: String, CodingKey {
            case applied, services, form
            case hijackEvents = "hijack_events"
            case lastRestore = "last_restore"
        }
    }

    struct Profile: Codable, Equatable {
        let uid: String
        let name: String
    }

    /// TUN 三态数据源（批⑥ §4：enabled+running / enabled+服务异常 / disabled）。
    /// WHY 可选：旧 CLI 缺 tun 键 → nil（版本偏斜兼容，form/hijackEvents 同先例）。
    struct Tun: Codable, Equatable {
        let enabled: Bool
        let running: Bool
    }

    let core: Core
    let mode: String
    let sysProxy: SysProxy
    let tun: Tun?
    let profile: Profile
    let panelURL: String
    /// 混合端口透传（批⑪ c9，S7）：面板系统代理行副注数据源。nil=旧 CLI 缺键
    /// （版本偏斜容忍，tun/form 同先例）；0=Go 侧 settings 读失败——消费侧必须
    /// p > 0 才渲染地址（sysProxyNote）。
    let mixedPort: Int?
    /// 统一更新中心投影（批⑧ §2.6）：nil=从未检查过/旧 CLI 缺键（Go 侧指针 omitempty
    /// 不输出该节——版本偏斜容忍，tun 同先例；投影已剥离 notified_tag 簿记）。
    let updates: UpdateCenterReport?

    enum CodingKeys: String, CodingKey {
        case core
        case mode
        case sysProxy = "sys_proxy"
        case tun
        case profile
        case panelURL = "panel_url"
        case mixedPort = "mixed_port"
        case updates
    }

    /// 解码单行 JSON 输出；解析失败显式报错（壳按降级态处理而非崩溃）。
    static func decode(_ line: String) throws -> StatusReport {
        let decoder = JSONDecoder()
        guard let data = line.data(using: .utf8) else {
            throw CoreBridgeError.decode("status output is not UTF-8")
        }
        do {
            return try decoder.decode(StatusReport.self, from: data)
        } catch {
            throw CoreBridgeError.decode("status --json: \(error.localizedDescription)")
        }
    }
}

/// 壳侧错误类型：面向用户可读，绝不回显进程内部细节（stderr 可能含路径）。
enum CoreBridgeError: Error, Equatable {
    case cliNotFound
    /// CLI 非零退出（批⑪ c9，S9 加退出码分类）：status=-1 为哨兵值（进程 spawn
    /// 失败/网关 HTTP 非成功，无真实退出码可携带）；其余为 process.terminationStatus。
    case cliFailed(command: String, status: Int32)
    case decode(String)
    case badPanelURL(String)
    /// 无当前订阅（subsIntervalCurrent 的 current 定位落空；status --json profile.uid 为空）
    case noCurrentProfile
    /// CLI 写编排超时被壳终止（c2 审查 P2）：settings.yaml 先于 reload 落盘，
    /// 超时=可能已部分生效——消费方不得按普通失败回退乐观回显
    case timedOut(command: String)
    /// CLI --json 契约的 error 字段文案（批③：version --check / self-update /
    /// enhance set|clear 恒退出 0，失败信息在 stdout JSON error 字段——直接透传
    /// 给 toast/三态展示，不掺壳侧措辞）
    case cliMessage(String)

    /// 超时分类（批⑪ c9，S9）：写编排超时=可能已部分生效，消费方给独立文案
    /// （SettingsModel:299-306 口径推广到面板动作；集中放扩展防各处 `if case` 散落）。
    var isTimedOut: Bool {
        if case .timedOut = self { return true }
        return false
    }

    /// cliFailed 携带的退出码（非 cliFailed / spawn 哨兵 -1 场景照常透传，消费侧
    /// 自行决定是否展示）。
    var exitStatus: Int32? {
        if case let .cliFailed(_, status) = self { return status }
        return nil
    }
}
