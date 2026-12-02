import Foundation
import Testing
@testable import TradewindKit

/// ConnectionsStore：快照解码健壮性（null/缺字段）/排序与 500 上限/搜索过滤/
/// 退避重连状态机（fake socket）/start-stop 生命周期（M3-plan §11.4 c4 计划）。
@Suite @MainActor struct ConnectionsStoreTests {
    /// c4 交付 fixture（真实 mihomo 全量快照条目形态；chains[0]=实际出口节点）
    private let fixtureJSON = #"""
    {"downloadTotal":1024000,"uploadTotal":204800,"connections":[{"id":"abc","metadata":{"network":"tcp","type":"HTTP","sourceIP":"127.0.0.1","sourcePort":"51024","host":"www.apple.com","destinationIP":"17.253.144.10","destinationPort":"443"},"upload":1234,"download":567890,"start":"2026-11-20T01:02:03Z","chains":["HK-1","Auto","Proxy"],"rule":"Match"}]}
    """#

    private func decode(_ json: String) throws -> ConnectionsSnapshot {
        try JSONDecoder().decode(ConnectionsSnapshot.self, from: Data(json.utf8))
    }

    /// 测试行构造（memberwise init；字段默认值与 fixture 同形）
    private func conn(id: String, start: String, host: String = "", sniffHost: String = "",
                      chains: [String] = ["N1", "G"], rule: String = "Match") -> Connection {
        Connection(id: id,
                   metadata: ConnectionMetadata(network: "tcp", type: "HTTP", sourceIP: "127.0.0.1",
                                                sourcePort: "51024", host: host, sniffHost: sniffHost,
                                                destinationIP: "17.253.144.10", destinationPort: "443"),
                   upload: 1234, download: 567_890, start: start, chains: chains, rule: rule)
    }

    private let stampFormatter = ISO8601DateFormatter()

    private func stamp(_ secondsFromBase: Int) -> String {
        stampFormatter.string(from: Date(timeIntervalSince1970: TimeInterval(1_742_700_000 + secondsFromBase)))
    }

    /// 轮询等待 MainActor 上的异步状态就绪（fake socket 立即抛错路径；上限 2s 防挂死）
    private func waitUntil(_ condition: () -> Bool) async -> Bool {
        let deadline = Date().addingTimeInterval(2)
        while Date() < deadline {
            if condition() { return true }
            try? await Task.sleep(nanoseconds: 10_000_000)
        }
        return condition()
    }

    // MARK: 快照解码（健壮性）

    @Test func decodeFixturePreservesChainsOrderAndFields() throws {
        let snapshot = try decode(fixtureJSON)
        #expect(snapshot.downloadTotal == 1_024_000)
        #expect(snapshot.uploadTotal == 204_800)
        let connection = try #require(snapshot.connections?.first)
        #expect(connection.id == "abc")
        #expect(connection.metadata.network == "tcp")
        #expect(connection.metadata.type == "HTTP")
        #expect(connection.metadata.sourceIP == "127.0.0.1")
        #expect(connection.metadata.sourcePort == "51024")
        #expect(connection.metadata.host == "www.apple.com")
        #expect(connection.metadata.sniffHost == "") // fixture 无 sniffHost 键 → 缺省 ""
        #expect(connection.metadata.destinationIP == "17.253.144.10")
        #expect(connection.metadata.destinationPort == "443")
        #expect(connection.upload == 1234)
        #expect(connection.download == 567_890)
        // 数组序原样保留（chains[0]=实际出口节点，末位=规则命中策略组）
        #expect(connection.chains == ["HK-1", "Auto", "Proxy"])
        #expect(connection.rule == "Match")
    }

    @Test func decodeToleratesMissingFields() throws {
        // 帧级缺键：totals 归 0、connections 归 nil（≠空表语义由 ingest 层处理）
        let empty = try decode(#"{}"#)
        #expect(empty.downloadTotal == 0)
        #expect(empty.uploadTotal == 0)
        #expect(empty.connections == nil)
        // 连接级缺键：metadata 整体缺省、数值归 0、start 不可解析
        let minimal = try decode(#"{"connections":[{"id":"x"}]}"#)
        let connection = try #require(minimal.connections?.first)
        #expect(connection.metadata == ConnectionMetadata())
        #expect(connection.upload == 0 && connection.download == 0)
        #expect(connection.chains.isEmpty && connection.rule.isEmpty)
        #expect(connection.startDate == nil)
    }

    @Test func parseStartToleratesISO8601Variants() {
        #expect(Connection.parseStart("2026-11-20T01:02:03Z") != nil) // fixture 整秒 Z 形态
        #expect(Connection.parseStart("2026-11-20T09:02:03.456+08:00") != nil) // mihomo 毫秒+偏移
        #expect(Connection.parseStart("garbage") == nil)
        #expect(Connection.parseStart("") == nil)
    }

    // MARK: 入库（排序 / 上限 / 全量快照替换）

    @Test func ingestSortsByStartDescending() throws {
        let store = ConnectionsStore(bridge: nil)
        store.ingest(try decode("""
        {"connections":[
          {"id":"old","start":"2026-11-20T01:00:00Z"},
          {"id":"new","start":"2026-11-20T03:00:00Z"},
          {"id":"mid","start":"2026-11-20T02:00:00Z"}
        ]}
        """))
        #expect(store.connections.map(\.id) == ["new", "mid", "old"]) // 最新在前
    }

    @Test func ingestCapsAtMaxConnectionsKeepingNewest() {
        let store = ConnectionsStore(bridge: nil)
        let items = (0..<600).map { index in
            Connection(id: "c\(index)", start: stamp(index)) // 时间随下标递增
        }
        store.ingest(ConnectionsSnapshot(connections: items))
        #expect(store.connections.count == ConnectionsStore.maxConnections)
        #expect(store.connections.first?.id == "c599") // start desc → 最新居首
        #expect(store.connections.last?.id == "c100") // 最旧 100 条被裁
    }

    @Test func nullConnectionsClearsWholeTable() {
        let store = ConnectionsStore(bridge: nil)
        store.ingest(ConnectionsSnapshot(connections: [conn(id: "a", start: stamp(0)),
                                                       conn(id: "b", start: stamp(1))]))
        #expect(store.connections.count == 2)
        // mihomo 零连接形态（connections=null）= 全量快照整表替换，绝不留陈旧行
        store.ingest(ConnectionsSnapshot(downloadTotal: 9, uploadTotal: 9, connections: nil))
        #expect(store.connections.isEmpty)
    }

    // MARK: 搜索过滤

    @Test func filteredMatchesHostSniffChainsRuleCaseInsensitive() {
        let items = [
            conn(id: "1", start: stamp(0), host: "www.apple.com"),
            conn(id: "2", start: stamp(1), sniffHost: "www.YouTube.com", rule: "Geoip"),
            conn(id: "3", start: stamp(2), chains: ["HK-1", "Auto"]),
        ]
        #expect(ConnectionsStore.filtered(items, query: " APPLE ").count == 1) // 空白容忍+大小写不敏感
        #expect(ConnectionsStore.filtered(items, query: "youtube").map(\.id) == ["2"]) // sniffHost
        #expect(ConnectionsStore.filtered(items, query: "hk-1").map(\.id) == ["3"]) // chains
        #expect(ConnectionsStore.filtered(items, query: "match").count == 2) // rule（1/3 默认 Match）
        #expect(ConnectionsStore.filtered(items, query: "geoip").map(\.id) == ["2"]) // rule 命中 2
        #expect(ConnectionsStore.filtered(items, query: "zzz-not-found").isEmpty)
        #expect(ConnectionsStore.filtered(items, query: "   ").count == 3) // 空查询全量返回
        let store = ConnectionsStore(bridge: nil)
        store.ingest(ConnectionsSnapshot(connections: items))
        #expect(store.filtered(query: "apple").map(\.id) == ["1"]) // 实例入口同谓词
    }

    // MARK: 退避重连状态机（fake socket，绝不真连网络）

    @Test func backoffSequenceCapsAtSixty() {
        // 指数退避 1→2→4→…→60 封顶（TrafficStore 先例同值）
        var value: TimeInterval = 1
        var sequence = [value]
        while value < ConnectionsStore.backoffCap {
            value = ConnectionsStore.nextBackoff(after: value)
            sequence.append(value)
        }
        #expect(sequence == [1, 2, 4, 8, 16, 32, 60])
        #expect(ConnectionsStore.nextBackoff(after: 60) == 60) // 顶格不再翻倍
    }

    @Test func startWithUnavailableGatewaySchedulesBackoffRetry() async {
        let store = ConnectionsStore(bridge: nil) // 桥缺失降级 → 网关恒不可用
        await store.start()
        #expect(store.running)
        #expect(!store.connected)
        #expect(store.receiveTask == nil) // 未建流
        #expect(store.backoff == 2) // 首败推进（1→2）
        #expect(store.reconnectTask != nil) // 已安排退避重试（内核恢复自愈）
        store.stop()
        store.socketDidFail()
        #expect(store.backoff == 2) // stop 后状态机冻结
        #expect(!store.running)
    }

    /// 批⑪ c8（T16）：stop/start 清 activeCount（S6）——「活跃 N」与空表矛盾的
    /// 挂旧数根因（旧实现只在 ingest 写 activeCount：stop 清表不清计数）。
    @Test func stopAndStartClearActiveCount() async {
        let store = ConnectionsStore(bridge: nil)
        store.ingest(ConnectionsSnapshot(connections: [conn(id: "a", start: stamp(0))]))
        #expect(store.activeCount == 1)
        store.stop()
        #expect(store.activeCount == 0) // 断流即清零（旧实现红：仍挂着 1）
        await store.start()
        #expect(store.activeCount == 0) // start 复位：首帧前不显示旧数
        store.ingest(ConnectionsSnapshot(connections: [conn(id: "b", start: stamp(1))]))
        #expect(store.activeCount == 1) // 首帧后恢复真实计数
        store.stop()
    }

    @Test func startWithFailingSocketAdvancesBackoffAndSchedulesReconnect() async {
        let socket = FakeSocket()
        let store = ConnectionsStore(
            bridge: nil,
            gatewayProvider: { GatewayClient(panelURL: "http://127.0.0.1:1/ui/testtoken/") },
            socketFactory: { _ in socket })
        await store.start()
        #expect(await waitUntil { !store.connected && store.backoff == 2 }) // 首败已发生
        #expect(socket.resumed)
        #expect(store.reconnectTask != nil)
        // 直调推进状态机（免等退避定时）：2→4→8…封顶 60
        store.socketDidFail()
        #expect(store.backoff == 4)
        store.socketDidFail()
        #expect(store.backoff == 8)
        while store.backoff < ConnectionsStore.backoffCap {
            store.socketDidFail()
        }
        #expect(store.backoff == 60)
        store.stop()
    }

    @Test func startIsIdempotentWhileRunning() async {
        let counter = CallCounter()
        let store = ConnectionsStore(
            bridge: nil,
            gatewayProvider: { counter.increment(); return nil },
            socketFactory: { _ in FakeSocket() })
        await store.start()
        await store.start() // 重入被 running 守卫拒绝
        #expect(counter.value == 1) // 网关解析仅一次（未重置退避重来）
        store.stop()
    }

    @Test func stopCancelsSocketAndSuspendsLifecycle() async {
        let socket = FakeSocket()
        let store = ConnectionsStore(
            bridge: nil,
            gatewayProvider: { GatewayClient(panelURL: "http://127.0.0.1:1/ui/testtoken/") },
            socketFactory: { _ in socket })
        await store.start()
        _ = await waitUntil { store.backoff == 2 } // 首次断连已发生
        store.stop()
        #expect(!store.running)
        #expect(!store.connected)
        #expect(socket.cancelled) // stop 显式关闭 socket
        store.socketDidFail()
        #expect(store.backoff == 2) // 生命周期结束后状态机冻结
    }

    // MARK: WS 消息处理

    @Test func handleIgnoresMalformedFramesAndIngestsValid() async throws {
        let store = ConnectionsStore(bridge: nil)
        await store.handle(message: .string("not json"))
        #expect(!store.connected) // 非 JSON 帧忽略且不置建流标记
        await store.handle(message: .data(Data("{}".utf8))) // data 帧忽略（mihomo 恒 text，防御面）
        #expect(!store.connected)
        await store.handle(message: .string(#"{"downloadTotal":1,"uploadTotal":2}"#))
        #expect(store.connected) // 合法快照（缺 connections 键）→ 建流标记
        #expect(store.connections.isEmpty)
        await store.handle(message: .string(fixtureJSON))
        #expect(store.connections.count == 1)
        #expect(store.connections.first?.id == "abc")
    }

    // MARK: 行展示逻辑（demo 口径）

    @Test func rowLogicDisplayTextsFollowDemo() throws {
        // 主机列：host 空 → sniffHost（mihomo 直连/无 SNI 常态的回退链）
        let withSniff = ConnectionMetadata(network: "tcp", type: "HTTP", sourceIP: "127.0.0.1",
                                           sourcePort: "51024", sniffHost: "cdn.example.com",
                                           destinationIP: "1.2.3.4", destinationPort: "443")
        #expect(ConnectionsRowLogic.hostText(withSniff) == "cdn.example.com")
        let direct = ConnectionMetadata(destinationIP: "1.2.3.4", destinationPort: "443")
        #expect(ConnectionsRowLogic.hostText(direct) == "1.2.3.4:443") // 全空回退 IP:port
        #expect(ConnectionsRowLogic.hostText(ConnectionMetadata()) == "—")
        #expect(ConnectionsRowLogic.nodeText(["HK-1", "Auto", "Proxy"]) == "HK-1") // chains[0]=实际出口
        #expect(ConnectionsRowLogic.nodeText([]) == "—")
        #expect(ConnectionsRowLogic.trafficText(download: 567_890, upload: 1_234_000) == "568 KB / 1.2 MB")
        let formatter = ConnectionsRowLogic.makeTimeFormatter()
        formatter.timeZone = TimeZone(identifier: "UTC") // 锚定时区（生产用本地时区）
        let date = try #require(Connection.parseStart("2026-11-20T01:02:03Z"))
        #expect(ConnectionsRowLogic.timeText(from: date, formatter: formatter) == "01:02")
        #expect(ConnectionsRowLogic.timeText(from: nil, formatter: formatter) == "—")
    }
}

// MARK: - fake socket 与计数器（文件私有）

/// 立即断开的 fake socket：receive 抛错驱动退避路径（壳层测试绝不真连网络）。
private final class FakeSocket: ConnectionsSocket {
    enum StubError: Error { case disconnected }
    private(set) var resumed = false
    private(set) var cancelled = false

    func receive() async throws -> URLSessionWebSocketTask.Message {
        throw StubError.disconnected
    }

    func resume() { resumed = true }

    func cancel(with closeCode: URLSessionWebSocketTask.CloseCode, reason: Data?) {
        cancelled = true
    }
}

/// 网关解析调用计数（start 幂等性断言；MainActor 串行访问无竞争）。
private final class CallCounter: @unchecked Sendable {
    private(set) var value = 0
    func increment() { value += 1 }
}

/// 批⑪ c5（T10）：真指数退避状态机（fake socket 驱动，绝不真连网络）。
/// 重连休眠=真实 backoff 秒：使「观察到 backoff=N」与「已完成失败次数」确定性对应
/// （下一次重连在 N 秒后，窗口内计数稳定；TrafficStoreBackoffTests 同形）。
@Suite @MainActor struct ConnectionsBackoffTests {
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

    @Test func consecutiveFailuresAdvanceBackoffWithoutReceiveLoopReset() async {
        // 连续真实失败（经重连定时器）3 次：backoff 依次 1→2→4→8 且 socketFactory
        // 计数 == 已完成失败次数（旧实现红：receiveLoop 入口重置使 backoff 恒 ≈2，
        // 永远到不了 8）
        let counter = CallCounter()
        let store = ConnectionsStore(
            bridge: nil,
            gatewayProvider: { GatewayClient(panelURL: "http://127.0.0.1:1/ui/testtoken/") },
            socketFactory: { _ in counter.increment(); return FakeSocket() })
        await store.start()
        let reached = await waitUntil { store.backoff == 8 }
        #expect(reached)
        #expect(store.backoff == 8)
        #expect(!store.connected)
        #expect(counter.value == 3) // 首连 + 2 轮重连 == 已完成失败次数
        store.stop()
    }

    @Test func validFrameResetsBackoffButMalformedDoesNot() async {
        // 有效快照帧成功解码 → backoff 归 1；非 JSON 帧不重置（批⑪ c5 口径）
        let store = ConnectionsStore(
            bridge: nil,
            gatewayProvider: { GatewayClient(panelURL: "http://127.0.0.1:1/ui/testtoken/") },
            socketFactory: { _ in FakeSocket() })
        await store.start()
        _ = await waitUntil { store.backoff == 2 } // 首败已发生（毫秒级）
        #expect(store.backoff == 2)
        await store.handle(message: .string("not json"))
        #expect(store.backoff == 2) // 非 JSON 帧：不重置
        #expect(!store.connected)   // 也不置建流标记
        await store.handle(message: .string(#"{"downloadTotal":1,"uploadTotal":2}"#)) // 最小合法快照帧
        #expect(store.backoff == 1) // 有效帧成功解码 → 归 1
        #expect(store.connected)
        store.stop()
    }
}

/// 批⑪ c8：ConnectionsStore 看门狗（TrafficStoreWatchdogTests 同形；clock 注入
/// 快进判死窗口，watchdogTick 直调驱动，不依赖真实 1s 定时器）。
@Suite @MainActor struct ConnectionsWatchdogTests {
    /// 单帧后挂起的 fake socket：serve 一条快照帧后轮询 cancel 标志直至抛错
    /// （模拟真 socket：cancel 使 receive 失败——receiveLoop catch 异步感知）。
    private final class FrameThenParkSocket: ConnectionsSocket {
        enum StubError: Error { case cancelled }
        private(set) var resumed = false
        private(set) var cancelled = false
        private var servedFrame = false

        func receive() async throws -> URLSessionWebSocketTask.Message {
            if !servedFrame {
                servedFrame = true
                return .string(#"{"downloadTotal":1,"uploadTotal":2}"#)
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

    @Test func watchdogCancelsStaleConnectionAfterThreshold() async {
        // 帧已收 → 快进 6s（>staleTimeout 5s）→ watchdogTick 判死：cancel 记录；
        // connected == false 由 receiveLoop 的 catch 异步置位（waitUntil 轮询）
        var fakeNow = Date(timeIntervalSince1970: 2_000_000)
        let socket = FrameThenParkSocket()
        let store = ConnectionsStore(
            bridge: nil,
            gatewayProvider: { GatewayClient(panelURL: "http://127.0.0.1:1/ui/testtoken/") },
            socketFactory: { _ in socket },
            now: { fakeNow })
        await store.start()
        #expect(await waitUntil { store.connected }) // 帧已处理
        fakeNow = fakeNow.addingTimeInterval(6)
        store.watchdogTick()
        #expect(socket.cancelled)
        #expect(await waitUntil { !store.connected }) // catch 异步置位
        store.stop()
    }

    @Test func watchdogKeepsFreshConnection() async {
        // 快进 4s（<staleTimeout 5s）→ 不 cancel、连接保持
        var fakeNow = Date(timeIntervalSince1970: 2_000_000)
        let socket = FrameThenParkSocket()
        let store = ConnectionsStore(
            bridge: nil,
            gatewayProvider: { GatewayClient(panelURL: "http://127.0.0.1:1/ui/testtoken/") },
            socketFactory: { _ in socket },
            now: { fakeNow })
        await store.start()
        #expect(await waitUntil { store.connected })
        fakeNow = fakeNow.addingTimeInterval(4)
        store.watchdogTick()
        #expect(!socket.cancelled)
        #expect(store.connected)
        store.stop()
    }

    /// 建连后一帧都不来的假活（批⑪ 复验折入）：旧实现看门狗要求 connected，
    /// 而 connected 只在首帧置位 → 此形态 receiveLoop 永久挂起、永不判死。
    private final class NeverFrameSocket: ConnectionsSocket {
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
        var fakeNow = Date(timeIntervalSince1970: 2_000_000)
        let socket = NeverFrameSocket()
        let store = ConnectionsStore(
            bridge: nil,
            gatewayProvider: { GatewayClient(panelURL: "http://127.0.0.1:1/ui/testtoken/") },
            socketFactory: { _ in socket },
            now: { fakeNow })
        await store.start()
        #expect(!store.connected) // 从未收到帧
        fakeNow = fakeNow.addingTimeInterval(6)
        store.watchdogTick()
        #expect(socket.cancelled) // 旧实现红：connected 门槛使永不判死
        store.stop()
    }
}
