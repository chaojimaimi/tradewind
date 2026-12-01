import Combine
import Foundation

// MARK: - WS 任务最小面（批⑪ c5；ConnectionsStore.ConnectionsSocket 同款测试缝）

/// WS 任务抽象：生产 = GatewayClient.webSocketTask，测试 = fake socket 驱动退避/
/// 看门狗状态机（壳层测试绝不真连网络；T9/T14 可观察性前提）。
protocol TrafficSocket: AnyObject {
    func resume()
    func receive() async throws -> URLSessionWebSocketTask.Message
    func cancel(with closeCode: URLSessionWebSocketTask.CloseCode, reason: Data?)
}

extension URLSessionWebSocketTask: TrafficSocket {}

/// 迷你图单点采样（demo 60 点历史）。
struct TrafficSample: Identifiable, Equatable {
    let id: Int // 序号即时间序（ ring buffer 内自增）
    let down: Double
    let up: Double
}

/// 今日流量持久化载荷：日期键 + 累计字节（跨壳重启续计；午夜重置，M2-plan §5）。
struct TrafficDailyRecord: Codable, Equatable {
    let day: String
    let bytes: Double
}

/// WS /traffic 速率流（M2-plan §5）：指数退避重连（1→2→4→…上限 60s）；
/// 断线期间速率衰减归零（demo 排空语义）；今日流量壳内累计 + 持久化 + 午夜重置。
/// 显式限制：壳关闭期间欠计（mihomo 无聚合端点，方案已声明）。
@MainActor
final class TrafficStore: ObservableObject {
    static let maxSamples = 60
    static let backoffCap: TimeInterval = 60
    /// 断线后速率衰减系数（demo 无接入时更快排空：cur *= 1-0.55）
    static let decayFactor: Double = 0.45
    /// 衰减尾部归零阈值（demo 3e3）
    static let decayFloor: Double = 3_000
    /// 看门狗静默判死阈值（批⑪ c8，S4）：mihomo 1Hz 推送，连接建立后连续 5 帧丢失
    /// 即判死（TCP 半开/休眠唤醒/网关 stall 的「活着但无帧」形态 receiveLoop 察觉不了）
    static let staleTimeout: TimeInterval = 5

    @Published private(set) var down: Double = 0
    @Published private(set) var up: Double = 0
    @Published private(set) var history: [TrafficSample] = []
    @Published private(set) var todayBytes: Double = 0
    @Published private(set) var connected = false
    /// 最近一帧到达时刻（批⑪ c8 看门狗基准；distantPast=从未收到帧）
    private(set) var lastFrameAt: Date = .distantPast

    private var gateway: GatewayClient?
    /// 活跃流标记（batch10 §2.11 幂等判据）：attach 建流置 true、stop() 置 false。
    /// true 覆盖三态——存活 / 已死（receiveLoop 已退出）/ 退避等待中（reconnectTask
    /// 挂起）；false=stop 态或无网关，同身份 attach 必须重建（流量复活）。
    private var flowActive = false
    private var receiveLoopTask: Task<Void, Never>?
    private var reconnectTask: Task<Void, Never>?
    private var webSocket: (any TrafficSocket)?
    private(set) var backoff: TimeInterval = 1
    /// 看门狗定时器（批⑪ c8，S4）：1s tick 检测「连接活着但无帧」；测试直调
    /// watchdogTick() 驱动，不依赖真实定时器。
    private var watchdogTimer: Timer?
    /// 衰减定时器单例持有（批⑪ c8，S10）：旧实现不持有引用——断连期每次接收失败
    /// /attach(nil) 各建一个 Timer，叠加 tick 重复乘 decayFactor（瞬跳归零）且无法统一取消
    private(set) var decayTimer: Timer?
    private var sampleCounter = 0
    private var samplesSincePersist = 0
    private var currentDayKey = ""
    /// 注入点：测试用可控时钟
    private let now: () -> Date
    private let defaults: UserDefaults?
    /// 退避抖动缝（批⑪ c5）：生产 ±15% 防惊群；测试注入恒等即可读确定性序列
    /// （backoff 字段仍是确定性值，jitter 只作用于休眠时长）。
    private let jitter: (TimeInterval) -> TimeInterval
    /// WS 构造缝（批⑪ c5，ConnectionsStore.socketFactory 同款 optional-init-param 先例）：
    /// 测试注入 fake socket 计数重建；默认路径复用 GatewayClient 构造缝（attach 测试
    /// 的 task 计数仍有效）。
    private let socketFactory: (GatewayClient) -> any TrafficSocket

    init(defaults: UserDefaults? = .standard,
         now: @escaping () -> Date = Date.init,
         jitter: @escaping (TimeInterval) -> TimeInterval = { $0 * Double.random(in: 0.85...1.15) },
         socketFactory: ((GatewayClient) -> any TrafficSocket)? = nil) {
        self.defaults = defaults
        self.now = now
        self.jitter = jitter
        self.socketFactory = socketFactory ?? { $0.webSocketTask(path: "traffic") }
        loadPersisted()
    }

    deinit {
        receiveLoopTask?.cancel()
        reconnectTask?.cancel()
        watchdogTimer?.invalidate()
        decayTimer?.invalidate()
    }

    // MARK: 生命周期

    /// 网关变化（刷新周期内降级/恢复）：恢复 → 启动 WS；降级 → 断流 + 衰减归零。
    /// 值比较幂等（batch10 §2.11 / F14）：PanelModel.refresh 每次新建 GatewayClient
    /// 实例（对象判等恒假），按网关身份串（baseURL+token）比较——身份未变且非
    /// stop 态（flowActive 覆盖存活/已死/退避等待中三态）→ 仅换新实例引用，
    /// 不拆建 /traffic WS；身份变化才拆建（backoff=1 重置仅随拆建发生——网关
    /// 宕机期 popover 频繁开合不得击穿退避）。
    func attach(gateway: GatewayClient?) {
        if gateway?.identity == self.gateway?.identity, flowActive {
            self.gateway = gateway // 新实例同身份：换引用，连接面（含退避）原样保留
            return
        }
        flowActive = gateway != nil
        receiveLoopTask?.cancel()
        reconnectTask?.cancel()
        webSocket?.cancel(with: .normalClosure, reason: nil)
        invalidateWatchdog() // 旧流作废：看门狗一并撤（重建连接时 startWatchdog 再挂）
        connected = false
        self.gateway = gateway
        guard gateway != nil else {
            startDecay()
            return
        }
        backoff = 1
        connect()
    }

    /// 主动断流（popover 关闭仍保持：壳常驻期间速率持续；仅壳退出时 deinit 取消）。
    func stop() {
        flowActive = false // stop 态：之后的同身份 attach 必须能重建（流量复活，T16）
        receiveLoopTask?.cancel()
        reconnectTask?.cancel()
        webSocket?.cancel(with: .normalClosure, reason: nil)
        invalidateWatchdog()
        decayTimer?.invalidate()
        decayTimer = nil
        connected = false
        persistNow()
    }

    // MARK: 连接与重连

    private func connect() {
        guard let gateway else { return }
        let socket = socketFactory(gateway)
        webSocket = socket
        socket.resume()
        // 批⑪ 复验折入：连接建立即重置看门狗基准——「建立成功但一帧都不来」也是假活，
        // 旧实现在首帧前 connected 恒 false，看门狗永不判死（receiveLoop 永久挂起）
        lastFrameAt = now()
        startWatchdog() // 连接建立即挂看门狗（半开/stall 期 receiveLoop 永久挂起的防线）
        receiveLoopTask = Task { [weak self] in
            await self?.receiveLoop(socket: socket)
        }
    }

    // MARK: 看门狗（批⑪ c8，S4）

    private func startWatchdog() {
        watchdogTimer?.invalidate() // 先撤旧再挂：重连链上不叠加多个 tick
        watchdogTimer = Timer.scheduledTimer(withTimeInterval: 1, repeats: true) { [weak self] timer in
            Task { @MainActor in
                guard let self else {
                    timer.invalidate()
                    return
                }
                self.watchdogTick()
            }
        }
    }

    /// 看门狗单 tick（1s 周期；internal 供测试直调驱动）：连接活着但超过 staleTimeout
    /// 无帧 → cancel socket（receiveLoop catch 异步感知并走既有退避重连）。
    /// 判据只看「最近一帧（或建连）时刻」——不要求 connected：建连成功后一帧都不来
    /// （网关接受 WS 但内核不推）同样是假活；退避/重连期旧 socket 被 cancel 无害，
    /// connect 会重建并重置基准。
    func watchdogTick() {
        guard webSocket != nil else {
            invalidateWatchdog()
            return
        }
        if now().timeIntervalSince(lastFrameAt) > Self.staleTimeout {
            webSocket?.cancel(with: .goingAway, reason: nil)
            invalidateWatchdog()
        }
    }

    private func invalidateWatchdog() {
        watchdogTimer?.invalidate()
        watchdogTimer = nil
    }

    private func scheduleReconnect() {
        guard gateway != nil else { return } // 仅存在性检查（绑定值未用，消 unused 警告）
        reconnectTask?.cancel() // 单活重连不变式（ConnectionsStore:261 同款，批⑪ c5）
        let delay = jitter(backoff)
        reconnectTask = Task { [weak self] in
            let nanoseconds = UInt64(delay * 1_000_000_000)
            try? await Task.sleep(nanoseconds: nanoseconds)
            guard !Task.isCancelled else { return }
            self?.connect()
        }
    }

    /// 指数退避序列（纯函数，可单测）：1→2→4→…封顶 60。
    static func nextBackoff(after current: TimeInterval) -> TimeInterval {
        min(current * 2, backoffCap)
    }

    // MARK: 接收与采样

    private func receiveLoop(socket: any TrafficSocket) async {
        // 批⑪ c5：删「入口无条件 backoff=1」——每次重连后重置会把指数序列打回恒 ≈2s；
        // 重置只随拆建（attach/start 的 backoff=1）与「收到有效帧」（handle）发生
        while !Task.isCancelled {
            do {
                let message = try await socket.receive()
                handle(message: message)
            } catch {
                connected = false
                if !Task.isCancelled {
                    startDecay()
                    backoff = Self.nextBackoff(after: backoff)
                    scheduleReconnect()
                }
                return
            }
        }
    }

    /// 处理一条 WS 消息：{up, down} 每秒推送 ≈1s 字节量。
    /// WHY internal：单测直调驱动退避重置语义（ConnectionsStore.handle 同款先例）。
    func handle(message: URLSessionWebSocketTask.Message) {
        lastFrameAt = now() // 批⑪ c8：任何一帧到达即刷新看门狗基准（收到帧=传输层活着）
        guard case let .string(text) = message,
              let payload = try? JSONDecoder().decode(TrafficPayload.self, from: Data(text.utf8))
        else { return } // 非 JSON 心跳帧忽略（保持连接继续收；不计健康——退避不重置）
        connected = true
        backoff = 1 // 批⑪ c5：成功解码后才算健康（v1.1 口径与 ConnectionsStore 统一）
        ingest(down: payload.down, up: payload.up)
    }

    /// 采样入库（WS 消息与测试共用）：历史环形 60 点 + 今日累计 + 午夜重置 + 节流落盘。
    func ingest(down newDown: Double, up newUp: Double) {
        down = newDown
        up = newUp
        sampleCounter += 1
        history.append(TrafficSample(id: sampleCounter, down: newDown, up: newUp))
        if history.count > Self.maxSamples {
            history.removeFirst(history.count - Self.maxSamples)
        }
        rollDayIfNeeded()
        todayBytes += newDown + newUp
        samplesSincePersist += 1
        if samplesSincePersist >= 15 {
            persistNow()
        }
    }

    /// 断线衰减一步（demo：更快排空 + 尾部干脆归零）。500ms 定时器驱动，测试直调。
    func decayTick() {
        down = decay(down)
        up = decay(up)
    }

    private func decay(_ value: Double) -> Double {
        let next = value * Self.decayFactor
        return next < Self.decayFloor ? 0 : next
    }

    /// 衰减定时器：断线时把余量排到 0（收到新样本即停）。
    /// 批⑪ c8（S10）：持有单例引用——先撤旧再建，断连期多次触发只存在一个衰减
    /// Timer（旧实现叠加 tick 重复乘 decayFactor，衰减瞬跳归零）。
    private func startDecay() {
        decayTimer?.invalidate()
        // WHY 不用 Combine timer：500ms 轻量 Timer 足够，且 MainActor 上下文确定
        decayTimer = Timer.scheduledTimer(withTimeInterval: 0.5, repeats: true) { [weak self] timer in
            Task { @MainActor in
                guard let self else {
                    timer.invalidate()
                    return
                }
                if self.connected || (self.down == 0 && self.up == 0) {
                    timer.invalidate()
                    return
                }
                self.decayTick()
            }
        }
    }

    // MARK: 今日流量持久化（壳内累计；午夜重置）

    /// 午夜重置：日期键变化 → 清零（先落盘昨天的账，避免丢计）。
    private func rollDayIfNeeded() {
        let key = Self.dayKey(now())
        if currentDayKey.isEmpty {
            currentDayKey = key
            return // 首次加载：loadPersisted 已对齐
        }
        guard key != currentDayKey else { return }
        persistNow()
        todayBytes = 0
        currentDayKey = key
        persistNow()
    }

    static func dayKey(_ date: Date) -> String {
        let formatter = DateFormatter()
        formatter.dateFormat = "yyyy-MM-dd"
        formatter.timeZone = .current
        return formatter.string(from: date)
    }

    private func loadPersisted() {
        guard let defaults,
              let data = defaults.data(forKey: Self.storageKey),
              let record = try? JSONDecoder().decode(TrafficDailyRecord.self, from: data)
        else { return }
        currentDayKey = Self.dayKey(now())
        todayBytes = record.day == currentDayKey ? record.bytes : 0 // 跨天读取直接归零
    }

    func persistNow() {
        guard let defaults else { return }
        samplesSincePersist = 0
        let record = TrafficDailyRecord(day: currentDayKey.isEmpty ? Self.dayKey(now()) : currentDayKey,
                                        bytes: todayBytes)
        if let data = try? JSONEncoder().encode(record) {
            defaults.set(data, forKey: Self.storageKey)
        }
    }

    static let storageKey = "tradewind.shell.traffic.today"
}

/// /traffic 单条推送：{"up": bytes/s, "down": bytes/s}（mihomo 语义，行为参考 only）。
private struct TrafficPayload: Decodable {
    let up: Double
    let down: Double
}
