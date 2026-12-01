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
        // 时窗：回环拒绝毫秒级进入退避；重连在 2s 后触发（会重置 backoff——既有
        // receiveLoop 行为，非本批面），断言在窗口内完成。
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
