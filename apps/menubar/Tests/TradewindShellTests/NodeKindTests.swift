import Testing
@testable import TradewindKit

/// 批⑮ U1-c：机场信息伪节点判定（NodeKind.isInfoPseudo）。
/// 账户词 + 数值语境双条件（D6）：正例覆盖真机样本与中英文单位形态；反例集
/// 钉住误伤面（D11：账户词刻意不含「流量」；单位表大小写敏感、不含单字母 G/M）。
@Suite struct NodeKindTests {
    /// 正例：机场账户信息伪节点（§2 U1-c 样本对 ✓ 集）
    @Test func infoPseudoPositiveSamples() {
        let positives = [
            "到期时间 2029-07-02, 剩余流量 98.70 GB", // 真机样本（批⑮ 事故④）
            "有效期2029-07-02, 剩余 96.17 GB",       // v0.4.2 旗帜热修同源样本
            "Expire in 30 days",                     // 英文账户词 + 英文时间单位
            "套餐到期：3天",                          // 中文套餐词 + 中文时间单位
        ]
        for name in positives {
            #expect(NodeKind.isInfoPseudo(name), "正例: \(name)")
        }
    }

    /// 反例：真节点不得误杀（§2 U1-c 样本对 ✗ 集）
    @Test func infoPseudoNegativeSamples() {
        let negatives = [
            "日本-TY-5-流量倍率:0.6", // 真节点（账户词不含「流量」；0.6 无单位）
            "香港-100M-大流量",       // 真节点（100M：单字母 M 不入单位表）
            "日本-流量解锁-5GB",       // 真节点（数值语境命中但无账户词）
            "香港-剩余流量专线",        // 真节点（有账户词、无数值语境）
            "到期",                    // 边界（有账户词、无单位）
        ]
        for name in negatives {
            #expect(!NodeKind.isInfoPseudo(name), "反例: \(name)")
        }
    }

    /// 单位表对齐锁点：CountryFlag.trafficUnits 每个单位在「数字+单位」语境下均可
    /// 单独撑起数值语境（与旗帜扫描的流量单位守卫同源；批⑮ 起该表放宽为 internal）
    @Test func remainingTrafficUnitsRecognized() {
        for unit in CountryFlag.trafficUnits.sorted() {
            #expect(NodeKind.isInfoPseudo("剩余 1 \(unit)"), "单位: \(unit)")
        }
    }
}
