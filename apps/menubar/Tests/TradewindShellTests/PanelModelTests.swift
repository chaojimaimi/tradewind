import Combine
import Foundation
import Testing
@testable import TradewindKit

/// URLProtocol 桩：网关 HTTP 响应脚本化（壳层单测不发真实网络请求）。
final class StubURLProtocol: URLProtocol {
    nonisolated(unsafe) static var handler: (@Sendable (URLRequest) -> (Int, String))?
    private static let lock = NSLock()

    static func install() -> URLSession {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubURLProtocol.self]
        return URLSession(configuration: config)
    }

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        guard let handler = Self.handler, let url = request.url else {
            client?.urlProtocol(self, didFailWithError: URLError(.badURL))
            return
        }
        let (code, body) = handler(request)
        let response = HTTPURLResponse(url: url, statusCode: code, httpVersion: nil, headerFields: nil)!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: body.data(using: .utf8) ?? Data())
        client?.urlProtocolDidFinishLoading(self)
    }

    override func stopLoading() {}
}

/// WHY .serialized：共享的 URLProtocol 全局桩在并行用例间互踩，必须串行。
@Suite(.serialized) @MainActor struct PanelModelTests {
    private nonisolated static let statusWithPanel = """
    {"core":{"running":true,"pid":2640,"version":"v1.19.34"},"mode":"rule","sys_proxy":{"applied":true,"services":1},"profile":{"uid":"u1","name":"sub"},"panel_url":"http://127.0.0.1:19097/ui/tok123/"}
    """

    /// v0.4.4 扩展：加 URLTest 嵌套组 "Auto" 并入 组A.all（真实订阅选择组内常嵌套组）
    private nonisolated static let proxiesJSON = """
    {"proxies":{
      "GLOBAL":{"name":"GLOBAL","type":"Selector","now":"组A"},
      "组A":{"name":"组A","type":"Selector","now":"HK-1","all":["HK-1","JP-1","US-1","Auto"]},
      "组B":{"name":"组B","type":"URLTest","now":"JP-1","all":["JP-1"]},
      "Auto":{"name":"Auto","type":"URLTest","now":"HK-1","all":["HK-1","JP-1","US-1"]},
      "HK-1":{"name":"HK-1","type":"Socks5","history":[{"delay":42}]},
      "JP-1":{"name":"JP-1","type":"Socks5","history":[{"delay":180}]},
      "US-1":{"name":"US-1","type":"Socks5","history":[]}
    }}
    """

    /// 防环 fixture（v0.4.10 ③ 引入；批⑮ T10b 复用为「无出口组」回退形态样本：
    /// 两 Selector 互引 → exitGroup nil）
    private nonisolated static let cyclicJSON = """
    {"proxies":{
      "组X":{"name":"组X","type":"Selector","now":"组Y","all":["组Y"]},
      "组Y":{"name":"组Y","type":"Selector","now":"组X","all":["组X"]},
      "HK-1":{"name":"HK-1","type":"Socks5","history":[{"delay":42}]}
    }}
    """

    private func makeModel(_ replies: [FakeRunner.Reply]) -> PanelModel {
        PanelModel(bridge: CoreBridge(runner: FakeRunner(replies)), session: StubURLProtocol.install())
    }

    @Test func refreshPopulatesGroupsSortedWithoutGlobal() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        #expect(!model.degraded)
        #expect(model.groups.map(\.id) == ["Auto", "组A", "组B"]) // GLOBAL 排除 + 字典序（Auto ASCII 在前）
        #expect(model.activeGroupID == "Auto")
        let groupA = model.groups.first { $0.id == "组A" }!
        #expect(groupA.currentNode == "HK-1")
        // 批⑮ U1-b：嵌套组置顶（D7）——「自动模式入口」是用户主动切换的语义位，
        // 无 history 排尾违反"选中项可见"；其后沿用延迟升序（HK-1 42 → JP-1 180 →
        // US-1 未测排尾）；currentNode 仍按名匹配 ✓ 不受排序影响
        #expect(groupA.nodes.map(\.name) == ["Auto", "HK-1", "JP-1", "US-1"])
        // 置顶使下标漂移，延迟断言改按名取（HK-1 42）；US-1 未测排尾
        #expect(groupA.nodes.first { $0.name == "HK-1" }?.delay == 42)
        #expect(groupA.nodes.last?.name == "US-1")
        #expect(groupA.nodes.last?.delay == nil)
    }

    /// 批⑮ T14：嵌套组置顶锁点——Auto（URLTest 嵌套组，无 history）置顶，其后
    /// HK-1(42)/JP-1(180)/US-1(nil 未测排尾)；旧实现（无 isGroup 主键）会把 Auto 排尾
    @Test func nestedGroupPinnedTopWithNodesSortedByDelay() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        let groupA = model.groups.first { $0.id == "组A" }!
        #expect(groupA.nodes.first?.isGroup == true) // Auto 置顶
        #expect(groupA.nodes.map(\.name) == ["Auto", "HK-1", "JP-1", "US-1"])
        #expect(groupA.nodes.map(\.delay) == [nil, 42, 180, nil])
    }

    /// v0.4.15：延迟动态排序锁点——内核序故意乱序（300/100/100/未测），
    /// 刷新后升序 + 同延迟稳定 + 未测排尾
    @Test func nodesSortedByDelayAscending() async {
        let json = """
        {"proxies":{
          "GLOBAL":{"name":"GLOBAL","type":"Selector","now":"G"},
          "G":{"name":"G","type":"Selector","now":"B","all":["B","C","A","D"]},
          "A":{"name":"A","type":"Socks5","history":[{"delay":100}]},
          "B":{"name":"B","type":"Socks5","history":[{"delay":300}]},
          "C":{"name":"C","type":"Socks5","history":[{"delay":100}]},
          "D":{"name":"D","type":"Socks5","history":[]}
        }}
        """
        StubURLProtocol.handler = { _ in (200, json) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        let g = model.groups.first { $0.id == "G" }!
        #expect(g.nodes.map(\.name) == ["C", "A", "B", "D"]) // C/A 同 100ms 按内核稳定序
        #expect(g.currentNode == "B") // 选中标记按名匹配，排序不改变语义
    }

    /// 批⑩ U-1（v0.4.15 映射的反转）：组名恒真名 + 图标按类型——显示名与内核
    /// API/CLI/网页面板四方一致防错；旧"中文名映射表"（Proxy→节点选择 等）整体删除
    @Test func groupDisplayKeepsTrueNameWithTypedIcon() {
        func group(_ name: String, _ type: String) -> ProxyGroup {
            ProxyGroup(id: name, name: name, type: type, nodes: [], currentNode: nil, fixed: nil)
        }
        // 名字恒真名（不再改写为中文语义名）
        #expect(group("Proxy", "Selector").display == ("🚀", "Proxy"))
        #expect(group("Auto", "URLTest").display == ("♻️", "Auto"))
        #expect(group("DIRECT", "Direct").display == ("🎯", "DIRECT"))
        // 中文命名的订阅组：真名原样输出（仅按类型配图标）
        #expect(group("节点选择", "Selector").display == ("🚀", "节点选择"))
        #expect(group("手动选择", "Selector").display == ("🚀", "手动选择"))
        #expect(group("自动选择", "URLTest").display == ("♻️", "自动选择"))
        // 旧名字表别名不再改写：真名 + 类型图标
        #expect(group("自动", "URLTest").display == ("♻️", "自动"))
        #expect(group("全球直连", "Direct").display == ("🎯", "全球直连"))
        #expect(group("直连", "Direct").display == ("🎯", "直连"))
        #expect(group("手动切换", "Selector").display == ("🚀", "手动切换"))
        // 类型图标矩阵（Relay/Fallback/LoadBalance + 内置项 GLOBAL/REJECT）
        #expect(group("香港IEPL", "Selector").display == ("🚀", "香港IEPL"))
        #expect(group("Custom", "LoadBalance").display == ("⚖️", "Custom"))
        #expect(group("Custom", "Fallback").display == ("🪂", "Custom"))
        #expect(group("Custom", "Relay").display == ("🔗", "Custom"))
        #expect(group("GLOBAL", "GLOBAL").display == ("🌐", "GLOBAL"))
        #expect(group("REJECT", "REJECT").display == ("⛔", "REJECT"))
        // 未知类型：原名无图标（区分度不丢）
        #expect(group("Custom", "Unknown").display == ("", "Custom"))
    }

    @Test func degradedWhenPanelURLMissing() async {
        // 降级契约（M2-plan §5 v1.1）：panel_url 空 → degraded，控制面仍可用
        let noPanel = Self.statusWithPanel.replacingOccurrences(
            of: "\"panel_url\":\"http://127.0.0.1:19097/ui/tok123/\"",
            with: "\"panel_url\":\"\""
        )
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([FakeRunner.Reply(output: noPanel, exitCode: 0)])
        await model.refresh()
        #expect(model.degraded)
        #expect(model.groups.isEmpty)
        #expect(model.report != nil) // 控制面状态仍上报
    }

    @Test func degradedWhenGatewayRespondsError() async {
        StubURLProtocol.handler = { _ in (502, "gateway error") }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        #expect(model.degraded)
        #expect(model.groups.isEmpty)
    }

    /// v0.4.16：模式徽标三态（用户拍板"全自动/手动固定可视化"）——
    /// Selector 出口落嵌套组=自动、落节点=手动；URLTest 看 fixed 字段
    @Test func modeBadgeFollowsExitSemantics() {
        func node(_ name: String, delay: Int? = nil, isGroup: Bool = false) -> ProxyGroup.Node {
            .init(id: name, name: name, delay: delay, isGroup: isGroup,
                  flag: CountryFlag.flag(for: name))
        }
        // Selector：出口=嵌套组 → 自动；出口=节点 → 手动
        let selectorToGroup = ProxyGroup(id: "Proxy", name: "Proxy", type: "Selector",
                                         nodes: [node("Auto", isGroup: true)], currentNode: "Auto", fixed: nil)
        #expect(selectorToGroup.modeBadge == "自动")
        let selectorToNode = ProxyGroup(id: "Proxy", name: "Proxy", type: "Selector",
                                        nodes: [node("HK-1")], currentNode: "HK-1", fixed: nil)
        #expect(selectorToNode.modeBadge == "手动")
        // URLTest：fixed 非空=已固定；空=自动
        let urlTestPinned = ProxyGroup(id: "Auto", name: "Auto", type: "URLTest",
                                       nodes: [node("HK-1")], currentNode: "HK-1", fixed: "HK-1")
        #expect(urlTestPinned.modeBadge == "已固定")
        let urlTestFree = ProxyGroup(id: "Auto", name: "Auto", type: "URLTest",
                                     nodes: [node("HK-1")], currentNode: "HK-1", fixed: nil)
        #expect(urlTestFree.modeBadge == "自动")
        // 其他类型无此语义
        #expect(ProxyGroup(id: "X", name: "X", type: "Relay", nodes: [], currentNode: nil, fixed: nil).modeBadge == nil)
    }

    /// v0.4.16：恢复自动动作——CLI unpin 调用后重拉 /proxies，fixed 权威值落地
    @Test func unpinFixedResumesAuto() async {
        let pinnedJSON = """
        {"proxies":{
          "GLOBAL":{"name":"GLOBAL","type":"Selector","now":"Auto"},
          "Auto":{"name":"Auto","type":"URLTest","now":"HK-1","all":["HK-1"],"fixed":"HK-1"},
          "HK-1":{"name":"HK-1","type":"Socks5","history":[{"delay":42}]}
        }}
        """
        // 真实 mihomo 线格式（审查 P1）：未固定态是 "fixed":"" 而非字段缺省
        // （MarshalJSON 无 omitempty）——空串必须归一化为 nil 才能判定"自动"
        let freeJSON = pinnedJSON.replacingOccurrences(of: "\"fixed\":\"HK-1\"", with: "\"fixed\":\"\"")
        StubURLProtocol.handler = { _ in (200, pinnedJSON) }
        let fake = FakeRunner(FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0))
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        await model.refresh()
        let pinned = model.groups.first { $0.id == "Auto" }
        #expect(pinned?.fixed == "HK-1")
        #expect(pinned?.modeBadge == "已固定")

        // 解除：unpin 成功 → 网关侧 fixed 消失 → 权威值落地（返回值=true 实际清除，
        // §13.2 c3 Bool 契约）
        StubURLProtocol.handler = { _ in (200, freeJSON) }
        let cleared = await model.unpinFixed()
        #expect(cleared)
        let freed = model.groups.first { $0.id == "Auto" }
        #expect(freed?.fixed == nil)
        #expect(freed?.modeBadge == "自动")
        #expect(fake.calls.contains(["unpin", "Auto"]))
    }

    /// v0.4.16（审查 P3-4）：fixed==nil 时恢复自动为 no-op（不发起 CLI 调用）；
    /// §13.2 c3：返回值 false=未实际清除
    @Test func unpinSkipsWhenNotFixed() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let fake = FakeRunner(FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0))
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        await model.refresh()
        let before = fake.calls.count
        let cleared = await model.unpinFixed() // 共享 mock 的组均无 fixed → no-op
        #expect(!cleared)
        #expect(fake.calls.count == before)
    }

    // MARK: 批③ B3 toast 正路径补口（m3b4 备忘）

    /// testLatency 成功路径：URLTest 组带 fixed → delay 成功 + unpin 实际清除
    /// → toast 文案发出（m3b4 备忘的正路径断言）
    @Test func testLatencySuccessEmitsAutoResumeToast() async {
        let pinnedJSON = """
        {"proxies":{
          "GLOBAL":{"name":"GLOBAL","type":"Selector","now":"Auto"},
          "Auto":{"name":"Auto","type":"URLTest","now":"HK-1","all":["HK-1"],"fixed":"HK-1"},
          "HK-1":{"name":"HK-1","type":"Socks5","history":[{"delay":42}]}
        }}
        """
        let freeJSON = pinnedJSON.replacingOccurrences(
            of: "\"fixed\":\"HK-1\"", with: "\"fixed\":\"\"")
        // 网关侧按 /proxies 调用序应答：首拉 pinned（refresh）→ unpin 后 refreshGroups 拉 free
        //（/traffic 等其余路径不计数——TrafficStore attach 期请求勿污染序号）
        var proxiesCalls = 0
        StubURLProtocol.handler = { request in
            if request.url?.path.hasSuffix("/proxies") == true {
                proxiesCalls += 1
                return (200, proxiesCalls == 1 ? pinnedJSON : freeJSON)
            }
            return (200, freeJSON)
        }
        let fake = FakeRunner([
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // 初始 status
            FakeRunner.Reply(output: "", exitCode: 0),                   // delay
            FakeRunner.Reply(output: "", exitCode: 0),                   // unpin
        ])
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        await model.refresh()
        await model.testLatency()
        #expect(model.toast == "已恢复自动切换，内核将在测速周期内选中最低延迟")
        #expect(fake.calls.contains(["delay", "Auto"]))
        #expect(fake.calls.contains(["unpin", "Auto"]))
    }

    /// testLatency 无 fixed（cleared=false 分支）：URLTest 未固定 → 不发 toast
    ///（Fallback 清固定静默语义的镜像；状态变化经 refreshGroups 徽标呈现）
    @Test func testLatencyWithoutFixedEmitsNoToast() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) } // 共享 fixture 均无 fixed
        let fake = FakeRunner([
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // 初始 status
            FakeRunner.Reply(output: "", exitCode: 0),                   // delay
        ])
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        await model.refresh()
        await model.testLatency()
        #expect(model.toast == nil)
        #expect(fake.calls.contains(["delay", "Auto"]))
        #expect(!fake.calls.contains(["unpin", "Auto"])) // cleared=false：无 CLI 调用
    }

    @Test func iconStateFollowsReportSemantics() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        #expect(model.iconState == .active) // running + sysproxy applied

        let offProxy = Self.statusWithPanel.replacingOccurrences(
            of: "\"applied\":true", with: "\"applied\":false"
        )
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model2 = makeModel([FakeRunner.Reply(output: offProxy, exitCode: 0)])
        await model2.refresh()
        #expect(model2.iconState == .idle) // 运行但无接入
    }

    @Test func selectNodeFailureKeepsGroupsUntouched() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // status
            FakeRunner.Reply(output: "", exitCode: 1), // select 失败
        ])
        await model.refresh()
        let before = model.groups
        await model.selectNode("JP-1")
        #expect(model.groups == before) // 内核失败不落盘（乐观更新不发生）
        #expect(model.toast != nil) // 用户可读提示
    }

    /// v0.4.2 热修：openPanel 的 CLI 失败路径走 catch 分支提示（不触发 NSWorkspace.open，
    /// 该路径可单测；open 成功/剪贴板路径真开浏览器，维持不测口径）。
    @Test func openPanelCliFailureShowsToast() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // status
            FakeRunner.Reply(output: "", exitCode: 1), // panel --url 失败
        ])
        await model.refresh()
        await model.openPanel()
        #expect(model.toast != nil) // "面板不可用"用户可读提示
    }

    @Test func setModeAndTestLatencyPassExactArgs() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let fake = FakeRunner(
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // status
            FakeRunner.Reply(output: "", exitCode: 0), // mode
            FakeRunner.Reply(output: "", exitCode: 0), // delay
            FakeRunner.Reply(output: "", exitCode: 0)  // 测速后的刷新 status
        )
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        await model.refresh()
        await model.setMode("global")
        await model.testLatency()
        let calls = fake.calls
        #expect(calls.contains(["mode", "global"]))
        #expect(calls.contains(["delay", "Auto"])) // 测速作用于 activeGroup（字典序首个=Auto）
    }

    // MARK: 当前节点卡数据路径（M3-plan §3.2；批⑮ U1-d 起顶部卡读出口归属）

    /// 批⑮ T19③ 承接用例：顶部延迟解析自出口组（组A.now=HK-1 → 42）。
    /// 旧 currentNodeDelayResolvesFromMatchedNode（正在查看组口径）随 currentNodeDelay
    /// 删除（D12），延迟源由 exitPresentation.tailDelay 取代
    @Test func exitPresentationTailDelayResolvesFromMatchedNode() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        #expect(model.exitGroup?.id == "组A")
        #expect(model.exitPresentation.tailDelay == 42)
    }

    /// 批⑮ T19③ 承接用例：出口组 now 指向"成员在列但 history 空"的节点 → tailDelay
    /// nil（卡片显示"—"灰）。替换目标锚定组A整段前缀（code-reviewer P3：组A 与 Auto
    /// 的 now 同值，全局替换会双双命中——曾致断言经"US-1 非成员查找失败"而非本意的
    /// "成员在列但 history 空"路径通过）。旧 currentNodeDelayNilWithoutLatencyRecord
    /// 随 currentNodeDelay 删除（D12）
    @Test func exitPresentationTailDelayNilWithoutLatencyRecord() async {
        let noDelay = Self.proxiesJSON.replacingOccurrences(
            of: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"HK-1\"",
            with: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"US-1\""
        )
        StubURLProtocol.handler = { _ in (200, noDelay) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        #expect(model.groups.first { $0.id == "组A" }?.currentNode == "US-1")
        #expect(model.exitPresentation.tailDelay == nil)
    }

    @Test func flagDataPathResolvesCurrentNodeName() async {
        // 旗帜注入 CurrentNodeCard 数据路径：卡片按 CountryFlag.flag(for: currentNode) 取旗帜
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        let currentNode = model.groups[0].currentNode ?? ""
        #expect(CountryFlag.flag(for: currentNode) == "🇭🇰") // HK-1 → 🇭🇰（非兜底）
    }

    /// v0.4.4 嵌套组识别：组内成员若本身是策略组 → isGroup=true，普通节点 false。
    @Test func nestedGroupMemberMarkedAsGroup() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        let groupA = model.groups.first { $0.id == "组A" }!
        #expect(groupA.nodes.first { $0.name == "Auto" }?.isGroup == true) // URLTest 嵌套组
        #expect(groupA.nodes.first { $0.name == "HK-1" }?.isGroup == false) // 普通节点
        #expect(model.groups.first { $0.id == "组B" }!.nodes[0].isGroup == false) // 顶层组成员也是普通节点
    }

    // MARK: v0.4.10 链式解析（方案 B，2026-11-19 拍板）

    /// ① 嵌套组链：组A.now=Auto、Auto.now=HK-1 → names=[组A,Auto,HK-1]、tailDelay=42
    ///（替换锚定组A前缀：组A 与 Auto 的 now 同值，全局替换会双双命中——同既有 P3 口径）
    @Test func exitChainResolvesNestedGroupToTailNode() async throws {
        let nested = Self.proxiesJSON.replacingOccurrences(
            of: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"HK-1\"",
            with: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"Auto\""
        )
        StubURLProtocol.handler = { _ in (200, nested) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        model.activeGroupID = "组A"
        let chain = try #require(model.exitChain())
        #expect(chain.names == ["组A", "Auto", "HK-1"]) // 深度与 fixture 链一致（上限 3）
        #expect(chain.tailDelay == 42) // 尾节点 HK-1 的延迟采样
    }

    /// ② 普通直选组（now=普通节点）→ nil：卡片维持单节点形态。
    /// 批⑮：exitChain() 缺省起点已是出口组（组A.now=HK-1 普通节点）→ 仍 nil
    @Test func exitChainNilWhenCurrentNodeIsPlainNode() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        model.activeGroupID = "组B" // URLTest 组但 now=JP-1（普通节点）
        #expect(model.exitChain() == nil)
        // 批⑮ 方案甲（T19②）：顶部跟随出口组 组A→HK-1（42），不再跟随正在查看的
        // 组B→JP-1（180）——旧断言 currentNodeDelay == 180 随 D12 删除
        #expect(model.exitPresentation.tailDelay == 42)
    }

    /// ③ 防环：组X.now=组Y、组Y.now=组X 互指 → names 封顶（≤3）、有界终止不死循环
    @Test func exitChainBreaksReferenceCycleWithBoundedDepth() async throws {
        StubURLProtocol.handler = { _ in (200, Self.cyclicJSON) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        model.activeGroupID = "组X"
        let chain = try #require(model.exitChain())
        #expect((chain.names.count) <= 3) // 深度封顶
        #expect(chain.names.first == "组X") // 首位恒为当前组名
        #expect(chain.tailDelay == nil) // 链尾仍是组：无尾节点延迟语义
    }

    // MARK: 批⑮ U1-d 顶部按出口归属渲染（方案甲）+ U1-b 嵌套组置顶 + U1-c 信息伪节点

    /// T9：出口组 = 未被 groups 内任何组引用的顶层 Selector（顺序取首）。
    /// 变体①：GLOBAL 带 all（贴近真机）仍为 组A——「被引用」只数 groups 成员，
    /// GLOBAL 已被 refreshGroups 剔除、其 all 不参与（若按原始载荷计引用则恒 nil）；
    /// 变体②：两 Selector 互引（组A↔Auto）→ 无未被引用者 → nil（回退形态）
    @Test func exitGroupIsUnreferencedSelector() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        #expect(model.exitGroup?.id == "组A")

        let withGlobalAll = Self.proxiesJSON.replacingOccurrences(
            of: "\"GLOBAL\":{\"name\":\"GLOBAL\",\"type\":\"Selector\",\"now\":\"组A\"}",
            with: "\"GLOBAL\":{\"name\":\"GLOBAL\",\"type\":\"Selector\",\"now\":\"组A\","
                + "\"all\":[\"组A\",\"Auto\",\"HK-1\",\"JP-1\",\"US-1\"]}"
        )
        StubURLProtocol.handler = { _ in (200, withGlobalAll) }
        let globalModel = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await globalModel.refresh()
        #expect(globalModel.exitGroup?.id == "组A") // GLOBAL.all 引用不计入

        let mutual = Self.proxiesJSON.replacingOccurrences(
            of: "\"Auto\":{\"name\":\"Auto\",\"type\":\"URLTest\",\"now\":\"HK-1\",\"all\":[\"HK-1\",\"JP-1\",\"US-1\"]}",
            with: "\"Auto\":{\"name\":\"Auto\",\"type\":\"Selector\",\"now\":\"HK-1\",\"all\":[\"组A\"]}"
        )
        StubURLProtocol.handler = { _ in (200, mutual) }
        let mutualModel = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await mutualModel.refresh()
        #expect(mutualModel.exitGroup == nil) // 组A↔Auto 互引：无未被引用的顶层 Selector
    }

    /// T10：无顶层 Selector（组A 改 URLTest）→ exitGroup nil，顶部回落正在查看的组
    /// （owner = activeGroup）；usesChainForm 与现状链式判定同臂（无链即单节点）
    @Test func exitGroupNilFallsBackToActiveGroup() async {
        let noSelector = Self.proxiesJSON.replacingOccurrences(
            of: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"HK-1\"",
            with: "\"组A\":{\"name\":\"组A\",\"type\":\"URLTest\",\"now\":\"HK-1\""
        )
        StubURLProtocol.handler = { _ in (200, noSelector) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        #expect(model.exitGroup == nil)
        #expect(model.exitPresentation.owner?.id == model.activeGroupID)
        #expect(model.usesChainForm == (model.exitChain() != nil)) // 形态判定与链式口径一致
    }

    /// T10b（D13）：usesChainForm 仅在无出口组时为真——出口组存在恒单节点形态
    /// （方案甲），即使出口组 now 指向嵌套组（exitChain() 能解析出链也不走链式）
    @Test func usesChainFormOnlyWithoutExitGroup() async {
        let nested = Self.proxiesJSON.replacingOccurrences(
            of: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"HK-1\"",
            with: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"Auto\""
        )
        StubURLProtocol.handler = { _ in (200, nested) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        model.activeGroupID = "组A"
        #expect(model.exitGroup?.id == "组A")
        #expect(model.usesChainForm == false) // 有出口组：恒单节点形态
        #expect(model.exitPresentation.tailName == "HK-1")

        StubURLProtocol.handler = { _ in (200, Self.cyclicJSON) }
        let cyclicModel = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await cyclicModel.refresh()
        cyclicModel.activeGroupID = "组X"
        #expect(cyclicModel.exitGroup == nil) // 两 Selector 互引 → 无出口组
        #expect(cyclicModel.usesChainForm == true) // 回退形态：链式行
    }

    /// T11：出口落嵌套组 → owner=该嵌套组（Auto 为 URLTest 且未固定 → 徽标「自动」，
    /// 展示名含「Auto」——截图一「显示 Auto 自动代理」语义）
    @Test func exitPresentationOwnerIsNestedGroupWhenNowIsGroup() async {
        let nested = Self.proxiesJSON.replacingOccurrences(
            of: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"HK-1\"",
            with: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"Auto\""
        )
        StubURLProtocol.handler = { _ in (200, nested) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        let presentation = model.exitPresentation
        #expect(presentation.tailName == "HK-1")
        #expect(presentation.owner?.id == "Auto")
        #expect(presentation.owner?.modeBadge == "自动")
        let displayName = presentation.owner.map {
            $0.display.icon.isEmpty ? $0.display.name : "\($0.display.icon) \($0.display.name)"
        }
        #expect(displayName?.contains("Auto") == true)
    }

    /// T12：出口组直选普通节点 → owner=出口组本身（Selector now=节点 → 徽标「手动」）
    @Test func exitPresentationOwnerIsExitGroupWhenNowIsNode() async {
        let toJP = Self.proxiesJSON.replacingOccurrences(
            of: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"HK-1\"",
            with: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"JP-1\""
        )
        StubURLProtocol.handler = { _ in (200, toJP) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        let presentation = model.exitPresentation
        #expect(presentation.tailName == "JP-1")
        #expect(presentation.tailDelay == 180)
        #expect(presentation.owner?.id == "组A")
        #expect(presentation.owner?.modeBadge == "手动")
    }

    /// T12b（D4）：组A→组B(Selector)→Auto→HK-1 → owner=最深层裁决组 Auto（非中间组 组B）
    @Test func exitPresentationOwnerIsDeepestGroup() async {
        let deep = """
        {"proxies":{
          "GLOBAL":{"name":"GLOBAL","type":"Selector","now":"组A"},
          "组A":{"name":"组A","type":"Selector","now":"组B","all":["组B"]},
          "组B":{"name":"组B","type":"Selector","now":"Auto","all":["Auto"]},
          "Auto":{"name":"Auto","type":"URLTest","now":"HK-1","all":["HK-1","JP-1","US-1"]},
          "HK-1":{"name":"HK-1","type":"Socks5","history":[{"delay":42}]},
          "JP-1":{"name":"JP-1","type":"Socks5","history":[{"delay":180}]},
          "US-1":{"name":"US-1","type":"Socks5","history":[]}
        }}
        """
        StubURLProtocol.handler = { _ in (200, deep) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        let presentation = model.exitPresentation
        #expect(presentation.tailName == "HK-1")
        #expect(presentation.tailDelay == 42)
        #expect(presentation.owner?.id == "Auto") // 最深层裁决组，非中间组 组B
        #expect(presentation.owner?.modeBadge == "自动")
    }

    /// T13：exitChain(from:) 起点参数化——显式传组即从该组起跳；缺省 = 出口组 ??
    /// 正在查看的组（组A.now=Auto 时无参调用与显式传出口组同链）
    @Test func exitChainFromGroupParameterized() async throws {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        // 组B.now=JP-1 普通节点 → 从组B 起跳无链
        #expect(model.exitChain(from: model.groups.first { $0.id == "组B" }) == nil)

        let nestedB = Self.proxiesJSON.replacingOccurrences(
            of: "\"组B\":{\"name\":\"组B\",\"type\":\"URLTest\",\"now\":\"JP-1\"",
            with: "\"组B\":{\"name\":\"组B\",\"type\":\"URLTest\",\"now\":\"Auto\""
        )
        StubURLProtocol.handler = { _ in (200, nestedB) }
        let nestedBModel = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await nestedBModel.refresh()
        let chain = try #require(nestedBModel.exitChain(from: nestedBModel.groups.first { $0.id == "组B" }))
        #expect(chain.names == ["组B", "Auto", "HK-1"]) // 以显式起点组B 开头
        #expect(chain.tailDelay == 42)

        // 缺省起点 = exitGroup ?? activeGroup：与显式传出口组同链
        let nestedA = Self.proxiesJSON.replacingOccurrences(
            of: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"HK-1\"",
            with: "\"组A\":{\"name\":\"组A\",\"type\":\"Selector\",\"now\":\"Auto\""
        )
        StubURLProtocol.handler = { _ in (200, nestedA) }
        let nestedAModel = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await nestedAModel.refresh()
        #expect(nestedAModel.exitChain()?.names == ["组A", "Auto", "HK-1"])
        #expect(nestedAModel.exitChain(from: nestedAModel.exitGroup)?.names
                == nestedAModel.exitChain()?.names)
    }

    /// T16：refreshGroups 构建期标记信息伪节点（isInfo），普通节点 false。
    /// 伪节点入组A.all（真机样本「到期时间 … 剩余流量 … GB」）
    @Test func refreshGroupsMarksInfoPseudoNodes() async {
        let infoNode = "到期时间 2029-07-02, 剩余流量 98.70 GB"
        let withInfo = Self.proxiesJSON.replacingOccurrences(
            of: "\"all\":[\"HK-1\",\"JP-1\",\"US-1\",\"Auto\"]}",
            with: "\"all\":[\"HK-1\",\"JP-1\",\"US-1\",\"Auto\",\"\(infoNode)\"]},"
                + "\"\(infoNode)\":{\"name\":\"\(infoNode)\",\"type\":\"Socks5\",\"history\":[]}"
        )
        StubURLProtocol.handler = { _ in (200, withInfo) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        let groupA = model.groups.first { $0.id == "组A" }!
        #expect(groupA.nodes.first { $0.name == infoNode }?.isInfo == true)
        #expect(groupA.nodes.first { $0.name == "HK-1" }?.isInfo == false)
    }

    /// T17：对 isInfo 伪节点调 selectNode → 模型侧 guard 拦截，bridge 零调用
    ///（脚本仅初始 status 一条应答，任何多余调用都会暴露）
    @Test func selectNodeIgnoresInfoPseudoNode() async {
        let infoNode = "到期时间 2029-07-02, 剩余流量 98.70 GB"
        let withInfo = Self.proxiesJSON.replacingOccurrences(
            of: "\"all\":[\"HK-1\",\"JP-1\",\"US-1\",\"Auto\"]}",
            with: "\"all\":[\"HK-1\",\"JP-1\",\"US-1\",\"Auto\",\"\(infoNode)\"]},"
                + "\"\(infoNode)\":{\"name\":\"\(infoNode)\",\"type\":\"Socks5\",\"history\":[]}"
        )
        StubURLProtocol.handler = { _ in (200, withInfo) }
        let fake = FakeRunner([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        await model.refresh()
        model.activeGroupID = "组A"
        await model.selectNode(infoNode)
        #expect(fake.calls == [["status", "--json"]]) // 零 select 调用
    }

    // MARK: v0.4.7 乐观更新（方案 B）：动作发起即翻转 UI，权威值落地/失败后清除

    /// ① CLI 失败 → 乐观值清除（UI 视觉回退）+ toast 用户可读提示
    @Test func sysProxyOptimisticRevertsOnCliFailure() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // 初始 status（applied=true）
            FakeRunner.Reply(output: "", exitCode: 1),                   // sys-proxy off CLI 失败
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // 失败后的刷新 status
        ])
        await model.refresh()
        await model.setSysProxy(on: false)
        #expect(model.pendingSysProxy == nil) // 失败回退：乐观值已清除
        #expect(model.toast != nil)           // 用户可读提示
        #expect(model.effectiveSysProxy == true) // 权威值未变，effective 仍为 applied=true
    }

    /// ② 成功路径：乐观值清除，refresh 权威值落地并接管 effective 口径
    @Test func sysProxyOptimisticClearsOnSuccessAndReportTakesOver() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let appliedOff = Self.statusWithPanel.replacingOccurrences(
            of: "\"applied\":true", with: "\"applied\":false"
        )
        let model = makeModel([
            FakeRunner.Reply(output: appliedOff, exitCode: 0),           // 初始 status（applied=false）
            FakeRunner.Reply(output: "", exitCode: 0),                   // sys-proxy on CLI 成功
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // 刷新 status（applied=true）
        ])
        await model.refresh()
        #expect(model.effectiveSysProxy == false) // 初始权威值 off
        await model.setSysProxy(on: true)
        #expect(model.pendingSysProxy == nil)            // 成功后乐观值清除
        #expect(model.report?.sysProxy.applied == true)  // report 权威值已落地
        #expect(model.effectiveSysProxy == true)         // effective 由权威值接管
    }

    // MARK: P3-3（审查折入）：toggleMaster 开启路径 pendingRunning 生命周期（P2 有界轮询）

    /// start 走注入缝隙的模型构造：startDetached 注入 no-op（单测绝不 spawn 真 CLI），
    /// 其余 CLI 调用仍走 FakeRunner 脚本；实际调用序列 = 初始 status → start（不耗脚本）→
    /// 轮询 refresh 的 status × N。
    private func makeStartModel(_ replies: [FakeRunner.Reply]) -> PanelModel {
        let bridge = CoreBridge(runner: FakeRunner(replies))
        bridge.startDetached = {}
        return PanelModel(bridge: bridge, session: StubURLProtocol.install())
    }

    /// ① start 后内核未即时就绪（纯 spawn，socket 就绪晚于首个 status 探测）：
    /// 轮询探测两轮 false、第三轮 true → break；终态 pendingRunning==nil 且权威值接管
    @Test func masterStartPollsUntilKernelReadyThenHandsOver() async {
        let stopped = Self.statusWithPanel.replacingOccurrences(
            of: "\"running\":true", with: "\"running\":false"
        )
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeStartModel([
            FakeRunner.Reply(output: stopped, exitCode: 0),              // 初始 status：未运行
            FakeRunner.Reply(output: stopped, exitCode: 0),              // 轮询探测 1：false
            FakeRunner.Reply(output: stopped, exitCode: 0),              // 轮询探测 2：false
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // 轮询探测 3：true → break
        ])
        await model.refresh()
        await model.toggleMaster(on: true)
        #expect(model.pendingRunning == nil)     // 内核就绪后清除（权威值接管）
        #expect(model.report?.core.running == true)
        #expect(model.effectiveRunning == true)  // 无"绿→灰→绿"闪回：乐观值撑到真就绪
    }

    /// ② start 后内核持续未起：5 轮有界轮询耗尽仍未 true → pendingRunning==nil、
    /// effectiveRunning==false（乐观值被权威值否定，回落实名停止态，不无限乐观）
    @Test func masterStartBoundedPollingFallsBackToStopped() async {
        let stopped = Self.statusWithPanel.replacingOccurrences(
            of: "\"running\":true", with: "\"running\":false"
        )
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        var replies = [
            FakeRunner.Reply(output: stopped, exitCode: 0), // 初始 status：未运行
        ]
        for _ in 0..<5 {
            replies.append(FakeRunner.Reply(output: stopped, exitCode: 0)) // 探测 1..5：均 false
        }
        let model = makeStartModel(replies)
        await model.refresh()
        await model.toggleMaster(on: true)
        #expect(model.pendingRunning == nil)
        #expect(model.report?.core.running == false)
        #expect(model.effectiveRunning == false)
    }

    /// ③ 入口 busy 守卫（批② c5）：busy 在途时 toggleMaster 拒绝重入——popover 开关
    /// 视图层本就 .disabled(busy)，此处锁模型层契约（快捷键路径无视图，全靠此守卫）
    @Test func toggleMasterRejectedWhileBusy() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let fake = FakeRunner()
        let bridge = CoreBridge(runner: fake)
        var spawns = 0
        bridge.startDetached = { spawns += 1 }
        let model = PanelModel(bridge: bridge, session: StubURLProtocol.install())
        model.busy = true
        await model.toggleMaster(on: true)
        #expect(spawns == 0)
        #expect(fake.calls.isEmpty)
    }

    // MARK: 批② c5 快捷键 toggle（M3-plan §11.2-7：现场 status 探测定向 + busy 防抖共享）

    /// ① 探测报告 stopped → start：即使 model.report 为 nil/陈旧也以现场探测为准
    /// （评审 P2：收起态 report 30s 刷新，缓存判定会在 stale 窗口双 start）
    @Test func hotkeyToggleStartsWhenFreshProbeReportsStopped() async {
        let stopped = Self.statusWithPanel.replacingOccurrences(
            of: "\"running\":true", with: "\"running\":false"
        )
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let fake = FakeRunner([
            FakeRunner.Reply(output: stopped, exitCode: 0),              // 现场探测：未运行
            FakeRunner.Reply(output: stopped, exitCode: 0),              // 轮询探测 1：false
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // 轮询探测 2：true → break
        ])
        let bridge = CoreBridge(runner: fake)
        var spawns = 0
        bridge.startDetached = { spawns += 1 }
        let model = PanelModel(bridge: bridge, session: StubURLProtocol.install())
        await model.toggleFromHotkey()
        #expect(spawns == 1) // detached start 已触发（不误 stop：无 ["stop"] 调用）
        #expect(!fake.calls.contains(["stop"]))
        #expect(model.effectiveRunning)
    }

    /// ② 探测报告 running → stop：调用序列 = 现场探测 → stop → 权威值刷新
    @Test func hotkeyToggleStopsWhenFreshProbeReportsRunning() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let fake = FakeRunner([
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // 现场探测：运行中
            FakeRunner.Reply(output: "", exitCode: 0),                   // stop
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // stop 后刷新 status
        ])
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        await model.toggleFromHotkey()
        #expect(fake.calls == [["status", "--json"], ["stop"], ["status", "--json"]])
    }

    /// ③ busy 在途快捷键整体拒绝：不探测、不 toggle（与 popover 共享 busy 防抖）
    @Test func hotkeyToggleRejectedWhileBusy() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let fake = FakeRunner()
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        model.busy = true
        await model.toggleFromHotkey()
        #expect(fake.calls.isEmpty) // 连现场探测都不发起
    }

    /// ④ 现场探测失败：toast 显式提示（不静默），不进入 toggle
    @Test func hotkeyToggleShowsToastWhenProbeFails() async {
        let fake = FakeRunner(FakeRunner.Reply(output: "", exitCode: 2)) // 非契约退出码
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        await model.toggleFromHotkey()
        #expect(model.toast != nil)
        #expect(fake.calls == [["status", "--json"]]) // 仅探测，无启停调用
    }

    // MARK: 批⑪ c7：refresh 合流 / 相等短路 / 收起态跳过

    /// 合流（T12）：并发 3 个 refresh() → status 只执行 1 次（旧实现红：3 条并发
    /// 探测，脚本仅 1 条应答后两者降级）。组数据仍完整落地（等待者复用首飞结果）。
    @Test func concurrentRefreshesCoalesceIntoSingleStatusCall() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let fake = FakeRunner([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        async let r1: Void = model.refresh()
        async let r2: Void = model.refresh()
        async let r3: Void = model.refresh()
        _ = await (r1, r2, r3)
        let statusCalls = fake.calls.filter { $0 == ["status", "--json"] }
        #expect(statusCalls.count == 1)
        #expect(!model.groups.isEmpty)
        #expect(!model.degraded)
    }

    /// 相等短路（T12）：连续两次相同 report → $report 只发 1 次（初值 nil 之外），
    /// 慢 status 旧结果覆盖新结果的窗口与无谓图标重绘一并消除。
    @Test func identicalReportDoesNotRepublish() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let fake = FakeRunner([
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0),
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0),
        ])
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        var emissions: [StatusReport?] = []
        let cancellable = model.$report.sink { emissions.append($0) }
        await model.refresh()
        let countAfterFirst = emissions.count
        #expect(countAfterFirst == 2) // 初值 nil + 首次权威值
        await model.refresh()
        #expect(emissions.count == countAfterFirst) // 相同 report 不重发（旧实现红：+1）
        cancellable.cancel()
    }

    /// 收起态跳过（T13）：refresh(includeGroups: false) → /proxies 0 次（旧实现红：
    /// 30s timer 全量拉组）；status 权威值仍落地（图标/控制面不受影响）。
    @Test func collapsedRefreshSkipsProxiesFetch() async {
        let proxiesCalls = CallCounterBox()
        StubURLProtocol.handler = { request in
            if request.url?.path.hasSuffix("/proxies") == true {
                proxiesCalls.increment()
            }
            return (200, Self.proxiesJSON)
        }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh(includeGroups: false)
        #expect(proxiesCalls.value == 0)
        #expect(model.report != nil)
        #expect(model.groups.isEmpty)
    }

    // MARK: 批⑪ c9：mixed_port 副注 / 出站模式乐观值 / 错误分类文案

    /// S7：系统代理行副注端口透传——p>0 才渲染地址；缺键/0（Go 读 settings 失败）
    /// 回落通用文案（旧硬编码 "127.0.0.1:7897" 在可改端口下会显示错误事实）。
    @Test func sysProxyNoteRendersPortOnlyWhenPositive() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let withPort = Self.statusWithPanel.replacingOccurrences(
            of: "\"mode\":\"rule\"",
            with: "\"mode\":\"rule\",\"mixed_port\":7898")
        let model = makeModel([FakeRunner.Reply(output: withPort, exitCode: 0)])
        await model.refresh()
        #expect(model.sysProxyNote == "127.0.0.1:7898")

        let zeroPort = Self.statusWithPanel.replacingOccurrences(
            of: "\"mode\":\"rule\"",
            with: "\"mode\":\"rule\",\"mixed_port\":0")
        let model2 = makeModel([FakeRunner.Reply(output: zeroPort, exitCode: 0)])
        await model2.refresh()
        #expect(model2.sysProxyNote == "本机混合端口") // 0 不渲染地址

        let model3 = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model3.refresh()
        #expect(model3.sysProxyNote == "本机混合端口") // 旧 CLI 缺键
    }

    /// T18①：出站模式乐观翻转 → refresh 权威值追上后交接（旧实现红：65s 档等待期
    /// 点击立即回弹）。WHY 慢 mode 桩：FakeRunner 应答 µs 级，在途窗口过短轮询赶不上
    /// ——200ms 延迟模拟 CLI 65s 档的等待期。WHY mode 后 status 变体（域审 P3-1 折入）：
    /// pending 现在只在权威值追上时清除——恒 rule 的桩会让 pending 保留（真实语义），
    /// 必须让 mode 命令后的 status 返回 global 才能验证交接。
    @Test func setModeOptimisticFlipThenAuthoritativeHandover() async throws {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let globalStatus = Self.statusWithPanel.replacingOccurrences(
            of: "\"mode\":\"rule\"", with: "\"mode\":\"global\"")
        let fake = SlowModeRunner(statusJSON: Self.statusWithPanel,
                                  statusJSONAfterMode: globalStatus,
                                  modeDelayNanos: 200_000_000)
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        await model.refresh()
        #expect(model.effectiveMode == "rule")
        async let apply: Void = model.setMode("global")
        let deadline = Date().addingTimeInterval(2)
        while Date() < deadline, model.pendingMode == nil {
            try? await Task.sleep(nanoseconds: 5_000_000)
        }
        #expect(model.effectiveMode == "global") // 乐观值撑住在途窗口
        await apply
        #expect(model.pendingMode == nil)        // 权威值追上后清除
        #expect(model.effectiveMode == "global") // effective 交接给权威口径
        #expect(fake.calls.contains(["mode", "global"]))
    }

    /// T18②：CLI 失败 → 乐观值回退 + 分类文案（fallback + 退出码，S9）。
    @Test func setModeFailureRevertsAndSurfacesExitCode() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let fake = FakeRunner([
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // 初始 status
            FakeRunner.Reply(output: "", exitCode: 1),                   // mode 失败（退出码 1）
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // 失败后的刷新 status
        ])
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        await model.refresh()
        await model.setMode("global")
        #expect(model.pendingMode == nil)       // 失败回退
        #expect(model.effectiveMode == "rule")  // 视觉回落权威值
        #expect(model.toast?.contains("模式切换失败") == true)
        #expect(model.toast?.contains("退出码 1") == true) // S9 分类文案（退出码透传）
    }

    /// T18③：连点只发一次 mode 命令（modeInFlight 在途守卫；旧实现红：并发双写 2 次）。
    @Test func concurrentSetModeIssuesSingleCommand() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let fake = FakeRunner([
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // 初始 status
            FakeRunner.Reply(output: "", exitCode: 0),                   // mode（唯一一次）
            FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0), // 刷新 status
        ])
        let model = PanelModel(bridge: CoreBridge(runner: fake), session: StubURLProtocol.install())
        await model.refresh()
        async let a: Void = model.setMode("global")
        async let b: Void = model.setMode("global")
        _ = await (a, b)
        let modeCalls = fake.calls.filter { $0 == ["mode", "global"] }
        #expect(modeCalls.count == 1)
    }

    // MARK: 批⑪ c10：Node.flag 预计算（P4）

    /// T20：旗帜在 Node 构建期一次算好（视图逐行扫描改读缓存值；日本/美国样例）。
    @Test func nodeFlagPrecomputedAtConstruction() async {
        StubURLProtocol.handler = { _ in (200, Self.proxiesJSON) }
        let model = makeModel([FakeRunner.Reply(output: Self.statusWithPanel, exitCode: 0)])
        await model.refresh()
        let groupA = model.groups.first { $0.id == "组A" }!
        #expect(groupA.nodes.first { $0.name == "JP-1" }?.flag == "🇯🇵")
        #expect(groupA.nodes.first { $0.name == "US-1" }?.flag == "🇺🇸")
        #expect(groupA.nodes.first { $0.name == "HK-1" }?.flag == "🇭🇰")
        #expect(groupA.nodes.first { $0.name == "Auto" }?.flag == "🌐") // 组名兜底旗帜
    }
}

/// /proxies 调用计数（@Sendable handler 内累加；锁互斥防并发捕获告警）。
private final class CallCounterBox: @unchecked Sendable {
    private let lock = NSLock()
    private(set) var value = 0
    func increment() { lock.withLock { value += 1 } }
}

/// 慢 mode 桩（批⑪ c9 T18①专用）：status 秒回基线 JSON，mode 命令延迟返回——
/// 撑住 setMode 乐观窗口供轮询观察（壳层单测不真拉进程）。域审 P3-1 折入：
/// mode 命令完成后 status 切到 `statusJSONAfterMode`（权威值追上），验证 pending 交接。
private final class SlowModeRunner: CommandLineRunning, @unchecked Sendable {
    private let statusJSON: String
    private let statusJSONAfterMode: String
    private let modeDelayNanos: UInt64
    private let lock = NSLock()
    private(set) var calls: [[String]] = []
    private var modeApplied = false

    init(statusJSON: String, statusJSONAfterMode: String, modeDelayNanos: UInt64) {
        self.statusJSON = statusJSON
        self.statusJSONAfterMode = statusJSONAfterMode
        self.modeDelayNanos = modeDelayNanos
    }

    func run(_ args: [String], tolerate: Set<Int32>) async throws -> String {
        if args.first == "mode" {
            lock.withLock { calls.append(args) }
            try? await Task.sleep(nanoseconds: modeDelayNanos)
            lock.withLock { modeApplied = true }
            return ""
        }
        let applied = lock.withLock { () -> Bool in
            calls.append(args)
            return modeApplied
        }
        return args.first == "status" ? (applied ? statusJSONAfterMode : statusJSON) : ""
    }

    func runWithTimeout(_ args: [String], timeout: TimeInterval, tolerate: Set<Int32>) async throws -> String {
        try await run(args, tolerate: tolerate)
    }
}
