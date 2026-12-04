import SwiftUI
import Testing
@testable import TradewindKit

/// 图标三态映射与 v0.4.6 四态可视化（M2-plan §6 + 2026-11-19 拍板）。
@Suite struct StatusIconTests {
    @Test func stateMappingFollowsDemoSemantics() {
        // demo 口径：off = !running || !sysProxy → 停止/无接入区分状态枚举（编码交给色/点/透明度）
        #expect(StatusIcon.state(running: false, intake: false) == .stopped)
        #expect(StatusIcon.state(running: false, intake: true) == .stopped)
        #expect(StatusIcon.state(running: true, intake: true) == .active)
        #expect(StatusIcon.state(running: true, intake: false) == .idle)
    }

    /// v0.4.13 双色语义：运行态=设计资产原色（亮青标形），停止态=退灰可辨
    @Test func markFollowsRunStateBrightBrandForRunningGrayForStopped() throws {
        let active = try #require(StatusIcon.image(.active, scheme: .light))
        let stopped = try #require(StatusIcon.image(.stopped, scheme: .light))
        // 标形厚处（20pt 网格，位图 top-left 原点 y=canvasH−drawY−0.5 向下取整：
        // 标形厚处 draw (9.5,10.5)→位图 (9,9)）：运行=亮青（亮且绿主导），
        // 停止=中灰（灰且亮度显著低于亮青）
        let runningMark = try pixelColor(of: active, x: 9, y: 9)
        #expect(runningMark.alphaComponent > 0.9)
        #expect(runningMark.brightnessComponent > 0.5)
        let stoppedMark = try pixelColor(of: stopped, x: 9, y: 9)
        #expect(stoppedMark.alphaComponent > 0.9)
        #expect(stoppedMark.brightnessComponent < 0.75)
        #expect(abs(stoppedMark.redComponent - stoppedMark.greenComponent) < 0.1)
        #expect(abs(stoppedMark.greenComponent - stoppedMark.blueComponent) < 0.1)
        // 停止态双色结构锁点（审查 P3-4）：灰板/灰标仍分层，防未来误用同渐变
        // 板区 draw (2.5,11)→位图 (2,8)
        let stoppedPlate = try pixelColor(of: stopped, x: 2, y: 8)
        #expect(stoppedPlate.alphaComponent > 0.9)
        #expect(stoppedMark.brightnessComponent > stoppedPlate.brightnessComponent + 0.15)
    }

    /// v0.4.6：绿点跟代理走（仅 active）+ 停止态 0.5 淡化
    @Test func proxyDotAndAlphaEncodeIntakeAndLiveness() {
        #expect(StatusIcon.showsProxyDot(.active))
        #expect(!StatusIcon.showsProxyDot(.idle))
        #expect(!StatusIcon.showsProxyDot(.stopped))
        #expect(StatusIcon.alpha(.active) == 1)
        #expect(StatusIcon.alpha(.idle) == 1)
        #expect(StatusIcon.alpha(.stopped) == 0.5)
    }

    /// 合成图像：三态双主题均可构造、画布 20×20 point（v0.5.0 复测拍板再放大一号）、
    /// 非模板（绿点色彩独立于染色）+ active 像素含代理绿点（idle 同位无绿）
    @Test func composedImageRendersAllStatesAndSchemes() throws {
        for scheme in [ColorScheme.light, .dark] {
            for state in [StatusIconState.active, .idle, .stopped] {
                #expect(StatusIcon.image(state, scheme: scheme) != nil)
            }
        }
        let active = try #require(StatusIcon.image(.active, scheme: .light))
        let idle = try #require(StatusIcon.image(.idle, scheme: .light))
        #expect(active.size == idle.size) // 画布统一：点区有无不影响尺寸（菜单栏不跳动）
        // 画布=20×20 point（v0.5.0 用户复测拍板 20pt；菜单栏内容区 ~24pt 上探安全）
        #expect(active.size.width == 20)
        #expect(active.size.height == 20)
        #expect(!active.isTemplate) // template 画布会被 contentTintColor 单色染色
        // 像素验证：绿点落右下点区中心（点区 drawing 坐标 (12.5,1,6.5,6.5) 中心
        // (15.75,4.25)，位图 top-left 原点 y=20−4.25−0.5=15.25 向下取整=15）；
        // idle 同位无绿（主形仅品牌/灰烘焙）
        #expect(isProxyDotGreen(try pixelColor(of: active, x: 15, y: 15)))
        #expect(!isProxyDotGreen(try pixelColor(of: idle, x: 15, y: 15)))
    }

    /// v0.4.10 品牌资产：Bundle.module 两份 PNG 可加载（非 nil 且 16/32 像素尺寸），
    /// 双表示合成 16pt 品牌图像可用
    @Test func menubarBrandAssetsLoadAtBothScales() throws {
        for (name, pixels) in [("tradewind-menubar-16", 16), ("tradewind-menubar-32", 32)] {
            // WHY 不带 subdirectory：SPM 将资源平铺进 bundle 的 Contents/Resources/ 根
            let url = try #require(Bundle.module.url(forResource: name, withExtension: "png"))
            let rep = try #require(NSImageRep(contentsOf: url))
            #expect(rep.pixelsWide == pixels)
            #expect(rep.pixelsHigh == pixels)
        }
        #expect(StatusIcon.brandImage() != nil)
    }

    /// v0.4.13 双色徽章（用户复测否决单色镂空："T 与底色板分别有色"）：
    /// 深墨绿底板不透明、亮青标形不透明、四角圆弧外透明。位图 top-left 原点
    /// y=canvasH−drawY−0.5 向下取整（§12 c4 换算规则）。
    @Test func composedImageBakesTwoToneBadge() throws {
        let active = try #require(StatusIcon.image(.active, scheme: .light))
        // 板区（标形位图外，左缘中段 绘制 (2.5,11)→位图 (2,8)）：深墨绿=暗且不透明
        let platePixel = try pixelColor(of: active, x: 2, y: 8)
        #expect(platePixel.alphaComponent > 0.9)
        #expect(platePixel.brightnessComponent < 0.4)
        #expect(platePixel.blueComponent > platePixel.redComponent) // 深绿蓝调
        // 标形亮青（竖干厚处：16px 源资产插值 1.25x 到 20pt，示例落点为推导参考——
        // 标形厚处 draw (9.5,10.5)→位图 (9,9)；断言判据 alpha/亮度/green 主导不变）
        let markPixel = try pixelColor(of: active, x: 9, y: 9)
        #expect(markPixel.alphaComponent > 0.9)
        #expect(markPixel.brightnessComponent > 0.5)
        #expect(markPixel.greenComponent > markPixel.redComponent)
        // 板与标明暗对比（双色结构锁点）：标显著亮于板
        #expect(markPixel.brightnessComponent > platePixel.brightnessComponent + 0.15)
        // 圆弧外角（绘制 (0.5,0.5)→位图 (0,19) 底行）：板内缩 0.5pt+圆角，角点透明
        let cornerPixel = try pixelColor(of: active, x: 0, y: 19)
        #expect(cornerPixel.alphaComponent < 0.1)
    }

    /// 绿点判定：Theme.ok sRGB(0.196,0.816,0.455) 绿主导且蓝显著低于绿——
    /// 与品牌色区分（brand 双主题均蓝高于绿），避免主形青蓝误判为绿点。
    private func isProxyDotGreen(_ color: NSColor) -> Bool {
        color.alphaComponent > 0.9
            && color.greenComponent > 0.6
            && color.blueComponent < color.greenComponent - 0.15
    }

    // MARK: 像素取样辅助

    /// 合成图绘入 16×16 RGBA 位图后读指定点颜色（换算 sRGB 分量比对）。
    /// WHY 像素级验证：绿点合成是绘制管线的输出语义，仅断言非 nil 不足以锁定。
    private func pixelColor(of image: NSImage, x: Int, y: Int) throws -> NSColor {
        let rep = try #require(NSBitmapImageRep(
            bitmapDataPlanes: nil, pixelsWide: Int(image.size.width),
            pixelsHigh: Int(image.size.height), bitsPerSample: 8, samplesPerPixel: 4,
            hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB,
            bytesPerRow: 0, bitsPerPixel: 0))
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        image.draw(in: NSRect(origin: .zero, size: image.size))
        NSGraphicsContext.restoreGraphicsState()
        let color = try #require(rep.colorAt(x: x, y: y))
        return try #require(color.usingColorSpace(.sRGB))
    }

    /// 琥珀判定：Theme.warn sRGB(1.0,0.702,0.251)——红主导、绿中段、蓝低，
    /// 与绿点/主形青蓝/深色板均不重叠。
    private func isUpdateBadgeAmber(_ color: NSColor) -> Bool {
        color.alphaComponent > 0.9
            && color.redComponent > 0.85
            && color.greenComponent > 0.5 && color.greenComponent < 0.85
            && color.blueComponent < 0.5
    }

    // MARK: 批⑯ S1 更新徽标（右上琥珀点）

    /// 徽标像素：右上 NSRect(x:12.5, y:12.5, 6.5, 6.5) 中心 draw (15.75,15.75) →
    /// 位图 top-left 原点 y=20−15.75−0.5=3.75 向下取整=3、x=15 → (15,3) 为琥珀。
    @Test func updateBadgePaintsAmberDotAtTopRight() throws {
        let idle = try #require(StatusIcon.image(.idle, scheme: .light, updateBadge: true))
        #expect(isUpdateBadgeAmber(try pixelColor(of: idle, x: 15, y: 3)))
    }

    /// 默认参数（updateBadge: false）同位非琥珀——既有调用零改动的锁点。
    @Test func updateBadgeOffByDefaultLeavesSamePixelNonAmber() throws {
        let idle = try #require(StatusIcon.image(.idle, scheme: .light))
        #expect(!isUpdateBadgeAmber(try pixelColor(of: idle, x: 15, y: 3)))
    }

    /// active + updateBadge：右下绿点 (15,15) 与右上徽标 (15,3) 两点共存。
    @Test func updateBadgeCoexistsWithProxyDotOnActive() throws {
        let active = try #require(StatusIcon.image(.active, scheme: .light, updateBadge: true))
        #expect(isProxyDotGreen(try pixelColor(of: active, x: 15, y: 15)))
        #expect(isUpdateBadgeAmber(try pixelColor(of: active, x: 15, y: 3)))
    }

    // MARK: 批⑰ S1 状态栏项刷新决策提纯（Presentation）

    /// pending → 右上琥珀徽标 + tooltip 追加语 + 运行态不淡化（三值同源一次决策）。
    @Test func presentationPendingPaintsBadgeAndAppendsTooltip() throws {
        let presentation = StatusIcon.presentation(
            state: .active, scheme: .light, intake: .systemProxy, appUpdatePending: true)
        let image = try #require(presentation.image)
        #expect(isUpdateBadgeAmber(try pixelColor(of: image, x: 15, y: 3)))
        #expect(presentation.tooltip == "Tradewind · 运行中（系统代理已开启） · 有新版本可用")
        #expect(presentation.alpha == 1)
    }

    /// 无 pending：徽标位非琥珀、tooltip 无追加语（updateBadge 默认关的语义透传）。
    @Test func presentationNotPendingLeavesBadgePixelClear() throws {
        let presentation = StatusIcon.presentation(
            state: .active, scheme: .light, intake: .systemProxy, appUpdatePending: false)
        let image = try #require(presentation.image)
        #expect(!isUpdateBadgeAmber(try pixelColor(of: image, x: 15, y: 3)))
        #expect(presentation.tooltip == "Tradewind · 运行中（系统代理已开启）")
        #expect(presentation.alpha == 1)
    }

    /// stopped + pending：0.5 淡化照旧、徽标照画（批⑯ S1 D6 语义经 presentation 透传）。
    @Test func presentationStoppedKeepsHalfAlphaAndBadge() throws {
        let presentation = StatusIcon.presentation(
            state: .stopped, scheme: .light, intake: .none, appUpdatePending: true)
        let image = try #require(presentation.image)
        #expect(isUpdateBadgeAmber(try pixelColor(of: image, x: 15, y: 3)))
        #expect(presentation.tooltip == "Tradewind · 已停止 · 有新版本可用")
        #expect(presentation.alpha == 0.5)
    }

    /// TUN 接入：tooltip 点名 TUN，active 绿点（15,15）不随措辞分支变化。
    @Test func presentationCarriesTunIntake() throws {
        let presentation = StatusIcon.presentation(
            state: .active, scheme: .light, intake: .tun, appUpdatePending: false)
        let image = try #require(presentation.image)
        #expect(isProxyDotGreen(try pixelColor(of: image, x: 15, y: 15)))
        #expect(presentation.tooltip == "Tradewind · 运行中（TUN 已开启）")
        #expect(presentation.alpha == 1)
    }

    /// 三态 × pending 均产出图像且画布 20×20 point（合成管线不受决策入口影响）。
    @Test func presentationRendersImageInAllStatesAndPending() throws {
        for state in [StatusIconState.active, .idle, .stopped] {
            for pending in [false, true] {
                let presentation = StatusIcon.presentation(
                    state: state, scheme: .light, intake: .none, appUpdatePending: pending)
                let image = try #require(presentation.image)
                #expect(image.size.width == 20)
                #expect(image.size.height == 20)
            }
        }
    }
}

/// 速率文本（demo fmtB 口径 + status item 形态）。
@Suite struct RateTextTests {
    @Test func humanReadableBuckets() {
        #expect(RateText.bytes(0) == "0 B")
        #expect(RateText.bytes(512) == "512 B")
        #expect(RateText.bytes(1024) == "1 KB")
        #expect(RateText.bytes(42_000_000) == "42.0 MB")
        #expect(RateText.bytes(1_820_000_000) == "1.8 GB")
    }

    @Test func statusItemTextShowsWhileRunningHidesWhenStopped() {
        let text = RateText.statusItem(down: 6_000_000, up: 800_000)
        #expect(text == "↓6.0 MB/s ↑800 KB/s")
        #expect(RateText.statusItem(down: nil, up: nil) == nil)
    }
}

// MARK: - 批④ P3-1（RateTitle 提纯：两态断言）

@Suite struct RateTitleTests {
    private static let down = 42.0 * 1024 * 1024
    private static let up = 0.8 * 1024 * 1024

    /// 开 + 运行态 → 文本（↓↑ 同 RateText.statusItem 契约）。
    @Test func enabledRunningShowsText() {
        let text = RateTitle.forModel(enabled: true, running: true,
                                      down: Self.down, up: Self.up)
        #expect(text == RateText.statusItem(down: Self.down, up: Self.up))
        #expect(text?.contains("↓") == true && text?.contains("↑") == true)
    }

    /// 开关关 → nil（清空 title，热清空语义）。
    @Test func disabledClearsTitle() {
        #expect(RateTitle.forModel(enabled: false, running: true,
                                   down: Self.down, up: Self.up) == nil)
    }

    /// 停止态 → nil（隐藏文本）。
    @Test func stoppedClearsTitle() {
        #expect(RateTitle.forModel(enabled: true, running: false,
                                   down: Self.down, up: Self.up) == nil)
        #expect(RateTitle.forModel(enabled: false, running: false,
                                   down: nil, up: nil) == nil)
    }

    /// 速率缺失（WS 未推送）→ nil（RateText 既有契约透传）。
    @Test func missingRatesYieldNil() {
        #expect(RateTitle.forModel(enabled: true, running: true,
                                   down: nil, up: Self.up) == nil)
    }
}

// MARK: - 批⑯ S1（StatusTooltip 提纯：三态文案 + 更新提醒追加语）

/// tooltip 文案自 AppDelegate.statusTooltip 原样搬入：三态基文案不变、pending 追加。
@Suite struct StatusTooltipTests {
    @Test func threeStateBaseTextsUnchanged() {
        #expect(StatusTooltip.text(.active, intake: .systemProxy, appUpdatePending: false)
            == "Tradewind · 运行中（系统代理已开启）")
        #expect(StatusTooltip.text(.idle, intake: .none, appUpdatePending: false)
            == "Tradewind · 运行中（系统代理已关闭）")
        #expect(StatusTooltip.text(.stopped, intake: .none, appUpdatePending: false)
            == "Tradewind · 已停止")
    }

    @Test func pendingAppendsUpdateNotice() {
        #expect(StatusTooltip.text(.active, intake: .systemProxy, appUpdatePending: true)
            == "Tradewind · 运行中（系统代理已开启） · 有新版本可用")
        #expect(StatusTooltip.text(.idle, intake: .none, appUpdatePending: true)
            == "Tradewind · 运行中（系统代理已关闭） · 有新版本可用")
        #expect(StatusTooltip.text(.stopped, intake: .none, appUpdatePending: true)
            == "Tradewind · 已停止 · 有新版本可用")
    }

    /// 批⑰ S1：active 按接入来源措辞——纯 TUN、双开、以及来源缺失时的中性文案；
    /// pending 追加语照常拼接。
    @Test func activeTextNamesTheIntakeSource() {
        #expect(StatusTooltip.text(.active, intake: .tun, appUpdatePending: false)
            == "Tradewind · 运行中（TUN 已开启）")
        #expect(StatusTooltip.text(.active, intake: .both, appUpdatePending: false)
            == "Tradewind · 运行中（系统代理与 TUN 已开启）")
        #expect(StatusTooltip.text(.active, intake: .none, appUpdatePending: false)
            == "Tradewind · 运行中")
        #expect(StatusTooltip.text(.active, intake: .tun, appUpdatePending: true)
            == "Tradewind · 运行中（TUN 已开启） · 有新版本可用")
        // idle / stopped 与接入来源无关，文案不随来源值变化
        #expect(StatusTooltip.text(.idle, intake: .tun, appUpdatePending: false)
            == "Tradewind · 运行中（系统代理已关闭）")
        #expect(StatusTooltip.text(.stopped, intake: .both, appUpdatePending: false)
            == "Tradewind · 已停止")
    }

    /// 双开关 → 来源的完整映射（与 PanelModel.intake「任一开即 active」同口径）。
    @Test func intakeInitMapsTheTwoSwitches() {
        #expect(StatusIntake(systemProxy: true, tun: true) == .both)
        #expect(StatusIntake(systemProxy: true, tun: false) == .systemProxy)
        #expect(StatusIntake(systemProxy: false, tun: true) == .tun)
        #expect(StatusIntake(systemProxy: false, tun: false) == .none)
    }
}
