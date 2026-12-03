import Foundation

/// 机场信息伪节点判定（批⑮ U1-c）。纯函数、零依赖。
/// 「到期时间 2029-07-02, 剩余流量 98.70 GB」类伪节点与普通节点在 /proxies 载荷上
/// 无 type 区分（F18），只能按名字启发式识别；过滤只在壳展示层（CLI 仍可选，选了
/// 也无害——指向无效服务器）。误杀真节点（该行不可点）比漏判（维持现状）代价高
/// ——双条件取交集收紧误伤面（D6/D11）：
/// ① 账户词（大小写不敏感）：到期/有效期/剩余/过期/套餐/expire。刻意**不含**「流量」：
///   真节点名里「流量」高频（流量倍率/大流量/流量解锁），误杀真节点代价更高；
///   伪节点几乎必带前述词之一；
/// ② 数值语境（大小写敏感）：数字 + 流量/时间单位——流量单位与 CountryFlag.trafficUnits
///   同表（GB/MB/KB/TB/PB），时间单位 天/days；不含单字母 G/M（(?i) 宽松形态会误伤
///   「香港-100M-大流量」的 100M）。
enum NodeKind {
    /// 账户词（中文不受大小写影响；expire 经 lowercased 比对实现大小写不敏感）
    private static let accountWords = ["到期", "有效期", "剩余", "过期", "套餐"]

    /// 数值语境：数字 + 单位（单位区分大小写，与 CountryFlag.trafficUnits 同源）
    private static let numericPattern = "\\d+(\\.\\d+)?\\s*(GB|MB|KB|TB|PB|天|days?)"

    /// 正则字面量常量：编译失败只可能是本文件写错，fail-fast 合理
    private static let numericRegex = try! NSRegularExpression(pattern: numericPattern)

    /// 名字同时命中账户词与数值语境才判真（两道防线都严，见类型注释）
    static func isInfoPseudo(_ name: String) -> Bool {
        let lowered = name.lowercased()
        let hasAccountWord = lowered.contains("expire")
            || accountWords.contains { lowered.contains($0) }
        guard hasAccountWord else { return false }
        let range = NSRange(name.startIndex..., in: name)
        return numericRegex.firstMatch(in: name, range: range) != nil
    }
}
