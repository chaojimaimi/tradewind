import Foundation
import SwiftUI
import Testing
@testable import TradewindKit

/// TrafficStore：退避序列 / 采样环形缓冲 / 今日累计 + 午夜重置 + 持久化 / 衰减归零。
@Suite @MainActor struct TrafficStoreTests {
    private func makeStore(now: @escaping () -> Date = Date.init) -> (TrafficStore, UserDefaults, String) {
        let suite = "test-traffic-\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        return (TrafficStore(defaults: defaults, now: now), defaults, suite)
    }

    @Test func backoffSequenceCapsAtSixty() {
        // 指数退避 1→2→4→…→60 封顶（M2-plan §6：重连退避序列）
        var value: TimeInterval = 1
        var sequence: [TimeInterval] = [value]
        while value < TrafficStore.backoffCap {
            value = TrafficStore.nextBackoff(after: value)
            sequence.append(value)
        }
        #expect(sequence == [1, 2, 4, 8, 16, 32, 60])
        #expect(TrafficStore.nextBackoff(after: 60) == 60) // 顶格不再翻倍
        #expect(TrafficStore.nextBackoff(after: 40) == 60)
    }

    @Test func ingestAccumulatesAndCapsHistory() {
        let (store, _, suite) = makeStore()
        for i in 1...80 {
            store.ingest(down: Double(i) * 1000, up: Double(i) * 100)
        }
        #expect(store.history.count == TrafficStore.maxSamples) // 环形 60 点
        #expect(store.history.last?.down == 80_000)
        #expect(store.todayBytes > 0)
        #expect(store.down == 80_000 && store.up == 8_000)
        UserDefaults().removePersistentDomain(forName: suite)
    }

    @Test func todayBytesPersistAcrossInstances() {
        // 持久化：同 suite 新实例读取累计（壳重启续计，M2-plan §5）
        let suite = "test-traffic-\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let today = Date()
        let first = TrafficStore(defaults: defaults, now: { today })
        first.ingest(down: 1_000, up: 500)
        first.persistNow()
        let second = TrafficStore(defaults: defaults, now: { today })
        #expect(second.todayBytes == 1_500)
        UserDefaults().removePersistentDomain(forName: suite)
    }

    @Test func midnightResetClearsAndStartsFresh() {
        // 午夜重置：日期变化 → 今日清零，新一天采样从零起算（M2-plan §5）。
        // 单键存储只保"今日"账：昨日在 rollDay 瞬间被今日键覆写（需求无昨日保留面）。
        let suite = "test-traffic-\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let day1 = date(2026, 11, 18, 12)
        let day2 = date(2026, 11, 19, 0, 5) // 跨午夜 5 分钟
        var now = day1
        let store = TrafficStore(defaults: defaults, now: { now })
        store.ingest(down: 10_000, up: 1_000)
        #expect(store.todayBytes == 11_000)
        now = day2
        store.ingest(down: 20_000, up: 2_000) // day2 首条采样：rollDay 清零后计入新一天
        #expect(store.todayBytes == 22_000)
        store.persistNow()
        // 同为 day2 的新实例读到本日累计；day1 视角读不到（键被 day2 覆写，符合"只保今日"）
        let reloadedDay2 = TrafficStore(defaults: defaults, now: { day2 })
        #expect(reloadedDay2.todayBytes == 22_000)
        let reloadedDay1 = TrafficStore(defaults: defaults, now: { day1 })
        #expect(reloadedDay1.todayBytes == 0)
        UserDefaults().removePersistentDomain(forName: suite)
    }

    @Test func decayDrivesRatesToZeroInSteps() {
        let (store, _, suite) = makeStore()
        store.ingest(down: 1_000_000, up: 500_000)
        store.decayTick()
        #expect(store.down == 450_000) // 1e6 * 0.45
        #expect(store.up == 225_000)
        for _ in 0..<20 {
            store.decayTick()
        }
        #expect(store.down == 0 && store.up == 0) // 尾部干脆归零
        UserDefaults().removePersistentDomain(forName: suite)
    }

    @Test func latencyColorScaleFollowsDemoThresholds() {
        // 2026-11-20 用户拍板四档：≤200 ok 绿 / ≤500 warn 黄 / >500 bad 红 / 未测灰
        // （边界：200 含绿、500 含黄、501 起红）
        let dark = ColorScheme.dark
        #expect(LatencyColor.scale(42, scheme: dark) == Theme.ok)
        #expect(LatencyColor.scale(99, scheme: dark) == Theme.ok)
        #expect(LatencyColor.scale(200, scheme: dark) == Theme.ok)
        #expect(LatencyColor.scale(201, scheme: dark) == Theme.warn)
        #expect(LatencyColor.scale(500, scheme: dark) == Theme.warn)
        #expect(LatencyColor.scale(501, scheme: dark) == Theme.bad)
        #expect(LatencyColor.scale(nil, scheme: dark) == Theme.muted(dark))
    }

    /// 批⑪ c8（T15）：衰减 Timer 单例——startDecay 连续触发只存在一个有效 Timer
    /// （旧实现每次新建且不持有：叠加 tick 重复乘 decayFactor，衰减瞬跳归零）。
    /// startDecay 经 attach(gateway: nil) 分支驱动（生产断流路径）。
    @Test func startDecayReplacesPriorTimerKeepingSingleInstance() {
        let (store, _, suite) = makeStore()
        store.attach(gateway: nil)
        let first = store.decayTimer
        #expect(first?.isValid == true)
        store.attach(gateway: nil)
        let second = store.decayTimer
        #expect(second?.isValid == true)
        #expect(first !== second)        // 先撤旧再建
        #expect(first?.isValid == false) // 旧实例已失效（旧实现红：仍 valid）
        store.stop()
        #expect(store.decayTimer == nil) // stop 统一取消（引用一并清空）
        UserDefaults().removePersistentDomain(forName: suite)
    }

    private func date(_ year: Int, _ month: Int, _ day: Int, _ hour: Int, _ minute: Int = 0) -> Date {
        var components = DateComponents()
        components.year = year
        components.month = month
        components.day = day
        components.hour = hour
        components.minute = minute
        return Calendar.current.date(from: components)!
    }
}

/// batch10 §2.11（T16）：attach 值比较幂等矩阵。
/// 断言面 = webSocket task 重建计数（URLSessionWebSocketTask 不走 URLProtocol，
/// StubURLProtocol 拦不到 WS——经 GatewayClient 构造缝注入计数工厂，batch10 §2.11）。
/// session 指向 127.0.0.1 保留端口（连接立即 ECONNREFUSED）：无真实网关、无外网。
@Suite @MainActor struct TrafficStoreAttachTests {
    /// task 构造计数容器：计数仅在 MainActor 读写（TrafficStore.connect 与本套件
    /// 同一 actor），@unchecked Sendable 为闭包捕获合规所需。
    private final class TaskCounter: @unchecked Sendable {
        private(set) var count = 0
        let session = URLSession(configuration: .ephemeral)

        func make(_ request: URLRequest) -> URLSessionWebSocketTask {
            count += 1
            return session.webSocketTask(with: request)
        }
    }

    /// 计数缝客户端：同 panelURL 恒同身份串（端口区分身份；token 固定）。
    private func makeClient(port: Int, counter: TaskCounter) -> GatewayClient {
        GatewayClient(panelURL: "http://127.0.0.1:\(port)/ui/tok/",
                      session: counter.session,
                      makeWebSocketTask: { counter.make($0) })!
    }

    @Test func sameIdentityNewInstancesDoNotRebuild() {
        // 同端口新实例×N → 重建 0 次：PanelModel.refresh 每 5s 新建 GatewayClient
        // （F14），旧实现每次刷新拆建 /traffic WS
        let counter = TaskCounter()
        let store = TrafficStore(defaults: nil)
        store.attach(gateway: makeClient(port: 1, counter: counter))
        for _ in 0..<4 {
            store.attach(gateway: makeClient(port: 1, counter: counter))
        }
        #expect(counter.count == 1) // 旧实现红：count == 5
        store.stop()
    }

    @Test func portChangeRebuildsExactlyOnce() {
        // 端口（身份）变化 → 拆建恰 1 次（契约锚：变化必须换流，也不能双拆）
        let counter = TaskCounter()
        let store = TrafficStore(defaults: nil)
        store.attach(gateway: makeClient(port: 1, counter: counter))
        store.attach(gateway: makeClient(port: 2, counter: counter))
        #expect(counter.count == 2)
        store.stop()
    }

    @Test func backoffWaitAttachDoesNotRebuildOrResetBackoff() async throws {
        // 断连+退避等待中 attach×N → 重建 0 次且 backoff 不重置（网关宕机期 popover
        // 频繁开合不得击穿退避；旧实现每次 attach 重置 backoff=1 并拆建）。
        // 时窗：回环拒绝毫秒级进入退避；重连在 2s 后触发（批⑪ c5 起重连后须收到
        // 有效帧才重置 backoff），断言在窗口内完成。
        let counter = TaskCounter()
        let store = TrafficStore(defaults: nil)
        store.attach(gateway: makeClient(port: 1, counter: counter))
        for _ in 0..<200 {
            if store.backoff > 1 { break }
            try await Task.sleep(nanoseconds: 5_000_000)
        }
        #expect(store.backoff == 2) // 已进退避等待（1→2）
        let buildsBefore = counter.count
        for _ in 0..<3 {
            store.attach(gateway: makeClient(port: 1, counter: counter))
        }
        #expect(counter.count == buildsBefore) // 退避等待中不拆建（旧实现红：+3）
        #expect(store.backoff == 2)            // 退避不被 attach 重置（旧实现红：=1）
        store.stop()
    }

    @Test func stopThenSameIdentityAttachRevivesExactlyOnce() {
        // stop 后同身份 attach → 重建恰 1 次（流量复活；v1.3 消歧锁点：防
        // 「无论连接态」字面实现把流量流永久打死）
        let counter = TaskCounter()
        let store = TrafficStore(defaults: nil)
        store.attach(gateway: makeClient(port: 1, counter: counter))
        store.stop()
        store.attach(gateway: makeClient(port: 1, counter: counter))
        #expect(counter.count == 2)
        store.stop()
    }
}

/// 批⑪ c5（T9）：真指数退避状态机（fake socket 驱动，绝不真连网络）。
/// jitter 注入恒等——重连休眠=真实 backoff 秒，使「观察到 backoff=N」与
/// 「已完成失败次数」确定性对应（下一次重连在 N 秒后，窗口内计数稳定）。
@Suite @MainActor struct TrafficStoreBackoffTests {
    /// fake socket：默认 receive 立即抛错（断连路径）；可切换为回有效帧。
    private final class ScriptedSocket: TrafficSocket {
        enum StubError: Error { case disconnected }
        var failOnReceive = true
        private(set) var resumed = false
        private(set) var cancelled = false

        func receive() async throws -> URLSessionWebSocketTask.Message {
            if failOnReceive { throw StubError.disconnected }
            return .string(#"{"up":1000,"down":2000}"#)
        }

        func resume() { resumed = true }

        func cancel(with closeCode: URLSessionWebSocketTask.CloseCode, reason: Data?) {
            cancelled = true
        }
    }

    /// socket 构造计数容器（connect 在 MainActor，本套件同 actor，无竞争）。
    private final class FactoryCounter: @unchecked Sendable {
        private(set) var sockets: [ScriptedSocket] = []
        func make(_ gateway: GatewayClient) -> any TrafficSocket {
            let socket = ScriptedSocket()
            sockets.append(socket)
            return socket
        }
    }

    /// 长窗轮询（真实退避时序：2s+4s 到 backoff=8；上限 15s——域审 P3-2：10s 仅
    /// 4s 余量，负载尖峰下会假红）。
    private func waitUntil(_ condition: () -> Bool) async -> Bool {
        let deadline = Date().addingTimeInterval(15)
        while Date() < deadline {
            if condition() { return true }
            try? await Task.sleep(nanoseconds: 20_000_000)
        }
        return condition()
    }

    private func makeStore(counter: FactoryCounter) -> TrafficStore {
        TrafficStore(defaults: nil, jitter: { $0 }, socketFactory: { counter.make($0) })
    }

    @Test func consecutiveFailuresAdvanceBackoffAndReconnectCountMatches() async {
        // 连续失败 3 次：backoff 依次 1→2→4→8（旧实现红：入口重置使恒 ≈2）；
        // socketFactory 重连计数 == 已完成的失败次数（观察到 backoff=8 时恰为 3；
        // 确定性序列即单活重连证据——不断言「只构造 1 个 socket」）
        let counter = FactoryCounter()
        let store = makeStore(counter: counter)
        store.attach(gateway: GatewayClient(panelURL: "http://127.0.0.1:1/ui/tok/")!)
        let reached = await waitUntil { store.backoff == 8 }
        #expect(reached)
        #expect(store.backoff == 8)
        #expect(!store.connected)
        #expect(counter.sockets.count == 3) // 首连 + 2 轮重连 == 已完成失败次数
        store.stop()
    }

    @Test func validFrameResetsBackoffButMalformedDoesNot() async throws {
        // 有效 JSON 帧成功解码 → backoff 归 1（v1.1 口径：非 JSON 帧不计健康）
        let counter = FactoryCounter()
        let store = makeStore(counter: counter)
        store.attach(gateway: GatewayClient(panelURL: "http://127.0.0.1:1/ui/tok/")!)
        _ = await waitUntil { store.backoff == 2 } // 首败已发生（毫秒级）
        #expect(store.backoff == 2)
        store.handle(message: .string("not json"))
        #expect(store.backoff == 2)      // 非 JSON 帧：不重置
        #expect(!store.connected)        // 也不置建流标记
        store.handle(message: .string(#"{"up":1,"down":2}"#))
        #expect(store.backoff == 1)      // 有效帧成功解码 → 归 1
        #expect(store.connected)
        store.stop()
    }
}

/// 批⑪ c8（T14）：WS 看门狗（S4）——「活着但无帧」的半开/TCP stall 检测。
/// 时钟注入快进判死窗口，watchdogTick 直调驱动（不依赖真实 1s 定时器）。
@Suite @MainActor struct TrafficStoreWatchdogTests {
    /// 单帧后挂起的 fake socket：serve 一条有效帧后 receive 轮询 cancel 标志直至
    /// 抛错（模拟真 socket：cancel 使 receive 失败——receiveLoop catch 异步感知）。
    private final class FrameThenParkSocket: TrafficSocket {
        enum StubError: Error { case cancelled }
        private(set) var resumed = false
        private(set) var cancelled = false
        private var servedFrame = false

        func receive() async throws -> URLSessionWebSocketTask.Message {
            if !servedFrame {
                servedFrame = true
                return .string(#"{"up":1,"down":2}"#)
            }
            while !cancelled {
                try? await Task.sleep(nanoseconds: 20_000_000)
                if Task.isCancelled { throw CancellationError() }
            }
            throw StubError.cancelled
        }

        func resume() { resumed = true }

        func cancel(with closeCode: URLSessionWebSocketTask.CloseCode, reason: Data?) {
            cancelled = true
        }
    }

    /// 轮询等待 MainActor 异步状态就绪（上限 5s 防挂死）。
    private func waitUntil(_ condition: () -> Bool) async -> Bool {
        let deadline = Date().addingTimeInterval(5)
        while Date() < deadline {
            if condition() { return true }
            try? await Task.sleep(nanoseconds: 10_000_000)
        }
        return condition()
    }

    @Test func staleConnectionCancelledByWatchdog() async {
        // 有效帧已收（lastFrameAt 更新、connected=true）→ 快进 6s（>staleTimeout 5s）
        // → watchdogTick 判死：cancel 被调用；connected == false 由 receiveLoop 的
        // catch 异步置位，须 waitUntil 轮询（ConnectionsStoreTests.swift:34-41 先例）
        var fakeNow = Date(timeIntervalSince1970: 1_000_000)
        let socket = FrameThenParkSocket()
        let store = TrafficStore(defaults: nil, now: { fakeNow },
                                 jitter: { $0 }, socketFactory: { _ in socket })
        store.attach(gateway: GatewayClient(panelURL: "http://127.0.0.1:1/ui/tok/")!)
        #expect(await waitUntil { store.connected }) // 帧已处理
        fakeNow = fakeNow.addingTimeInterval(6)
        store.watchdogTick()
        #expect(socket.cancelled)
        let settled = await waitUntil { !store.connected } // catch 异步置位
        #expect(settled)
        store.stop()
    }

    @Test func framesWithinThresholdAreNotCancelled() async {
        // 快进 4s（<staleTimeout 5s）→ 不 cancel、连接保持（1Hz 推送容忍单帧抖动）
        var fakeNow = Date(timeIntervalSince1970: 1_000_000)
        let socket = FrameThenParkSocket()
        let store = TrafficStore(defaults: nil, now: { fakeNow },
                                 jitter: { $0 }, socketFactory: { _ in socket })
        store.attach(gateway: GatewayClient(panelURL: "http://127.0.0.1:1/ui/tok/")!)
        #expect(await waitUntil { store.connected })
        fakeNow = fakeNow.addingTimeInterval(4)
        store.watchdogTick()
        #expect(!socket.cancelled)
        #expect(store.connected)
        store.stop()
    }

    /// 建连后一帧都不来的假活（批⑪ 复验折入）：旧实现看门狗要求 connected，
    /// 而 connected 只在首帧置位 → 此形态 receiveLoop 永久挂起、永不判死。
    private final class NeverFrameSocket: TrafficSocket {
        enum StubError: Error { case cancelled }
        private(set) var cancelled = false
        func receive() async throws -> URLSessionWebSocketTask.Message {
            while !cancelled {
                try? await Task.sleep(nanoseconds: 20_000_000)
                if Task.isCancelled { throw CancellationError() }
            }
            throw StubError.cancelled
        }
        func resume() {}
        func cancel(with closeCode: URLSessionWebSocketTask.CloseCode, reason: Data?) {
            cancelled = true
        }
    }

    @Test func silentFromConnectCancelledByWatchdog() async {
        // 建连成功但从未收到帧：connected 恒 false，看门狗仍须按「建连基准」判死
        var fakeNow = Date(timeIntervalSince1970: 1_000_000)
        let socket = NeverFrameSocket()
        let store = TrafficStore(defaults: nil, now: { fakeNow },
                                 jitter: { $0 }, socketFactory: { _ in socket })
        store.attach(gateway: GatewayClient(panelURL: "http://127.0.0.1:1/ui/tok/")!)
        #expect(!store.connected) // 从未收到帧
        fakeNow = fakeNow.addingTimeInterval(6)
        store.watchdogTick()
        #expect(socket.cancelled) // 旧实现红：connected 门槛使永不判死
        store.stop()
    }
}
