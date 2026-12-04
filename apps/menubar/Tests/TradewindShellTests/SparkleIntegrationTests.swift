import Foundation
import Testing
@testable import TradewindKit

/// Sparkle 集成装配面（batch5 §3.2/§5）：Info.plist 键锁点 + UpdateService 装配 +
/// AboutPane 按钮接线 + 删除集零死代码审计。
/// WHY 锁产物而非 build.sh 文本（批⑪ E6/T21）：plist 生成已产物化到 gen-info-plist.sh
/// （build.sh 与本测试共用同一产物面），测试真跑该脚本到临时文件再 plutil 校验——
/// heredoc 写坏不再漏网；build.sh 文本断言锁两个脚本的调用行（行首锚定，注释里的脚本名与
/// 被注释掉的调用都不算），防回退内联。
/// Sparkle 网络/UI 行为不进单测（F11）。
@Suite struct SparkleIntegrationTests {
    /// 仓库根（测试文件位于 <root>/apps/menubar/Tests/TradewindShellTests/）
    private static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Tests/TradewindShellTests
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // apps/menubar
        .deletingLastPathComponent() // apps
        .deletingLastPathComponent() // repo root

    // MARK: Info.plist 键锁点（批⑪ E6/T21 产物校验面；batch5 §3.1 注入面语义不变）

    /// 调用行锁点（批⑰ S3）：脚本调用必须独占一行、自行首起（允许缩进）。只做子串匹配时，
    /// 注释里的脚本名乃至整行被注释掉的调用都能满足锁点——后者调用文本原样保留，正是子串
    /// 匹配会放过的回退形态。返回命中范围供顺序断言用；未命中返回 nil（由 #require 判红）。
    private func callLine(_ call: String, in text: String) throws -> Range<String.Index>? {
        let regex = try NSRegularExpression(
            pattern: #"(?m)^\s*"# + NSRegularExpression.escapedPattern(for: call))
        let range = NSRange(text.startIndex..., in: text)
        guard let match = regex.firstMatch(in: text, range: range) else { return nil }
        return Range(match.range, in: text)
    }

    /// 锁点自身语义（批⑰ S3）：行首（允许缩进）的调用才算接入；调用文本出现在注释里、或
    /// 整行调用被注释掉，都不算。
    @Test func callLineLockIgnoresCommentedOutCalls() throws {
        let call = #""$DIR/x.sh" --out "$STAGE/Info.plist""#
        let indented = "\nif true; then\n    " + call + " \\\n  --version 1\nfi\n"
        #expect(try callLine(call, in: indented) != nil, "缩进的调用行算接入")
        #expect(try callLine(call, in: "plutil -lint x\n") == nil, "没有调用行")
        #expect(try callLine(call, in: "# 见 " + call + "\n") == nil, "注释里的调用文本不算接入")
        #expect(try callLine(call, in: "# " + call + " \\\n  --version 1\n") == nil,
                "被注释掉的调用行不算接入")
    }

    @Test func buildScriptInjectsSparkleInfoPlistKeys() throws {
        let menubar = Self.repoRoot.appendingPathComponent("apps/menubar")
        let buildSh = try String(contentsOf: menubar.appendingPathComponent("build.sh"),
                                 encoding: .utf8)
        // 批⑯ B1 防回退锁点：构建机工具链 rpath 清理必须在签名前跑（build.sh 经
        // strip-toolchain-rpath.sh 删 Xcode 工具链 LC_RPATH + 两道闸，F11 XProtect 实录）。
        // WHY 锁调用行而非脚本名：上方注释里也出现了脚本名，只匹配名字时「删调用、
        // 留注释」的回退不会转红（主代理变异复验 M12 实录）。两处锁点都经 callLine
        // 行首锚定（批⑰ S3）：被注释掉的调用行同样不算接入。
        let stripCall = try #require(
            try callLine(#""$DIR/strip-toolchain-rpath.sh" "$STAGE/Contents/MacOS/Tradewind""#, in: buildSh),
            "build.sh 必须经调用行接入 strip-toolchain-rpath.sh（注释里的脚本名、被注释掉的调用都不算）")
        // 顺序锁点：install_name_tool 改写 Mach-O 会作废签名，清理必须先于首个 codesign。
        let firstSign = try #require(try callLine("codesign --force", in: buildSh))
        #expect(stripCall.lowerBound < firstSign.lowerBound,
                "strip-toolchain-rpath.sh 必须先于 codesign 调用")
        // 批⑰ S3 同型锁点：plist 生成也必须经调用行接入——注释里同样出现了脚本名，
        // 「删调用、留注释」（回退成内联 heredoc）此前不会转红。
        let genCall = try #require(
            try callLine(#""$DIR/gen-info-plist.sh" --out "$STAGE/Contents/Info.plist""#, in: buildSh),
            "build.sh 必须经调用行接入 gen-info-plist.sh（注释里的脚本名、被注释掉的调用都不算）")
        // 顺序锁点：Info.plist 必须先于任何 codesign 生成（首个 codesign 是 framework
        // 签名，早于 app 本体签名），否则签名覆盖不到它。
        #expect(genCall.lowerBound < firstSign.lowerBound,
                "gen-info-plist.sh 必须先于 codesign 调用")

        // 产物校验：真跑 gen-info-plist.sh 到临时文件（进程外，与 build.sh 同一入口）
        // → plutil -lint → 逐键 plutil -extract raw 断言值。
        let fm = FileManager.default
        let work = fm.temporaryDirectory
            .appendingPathComponent("tw-gen-info-plist-\(UUID().uuidString)")
        try fm.createDirectory(at: work, withIntermediateDirectories: true)
        defer { try? fm.removeItem(at: work) }
        let plist = work.appendingPathComponent("Info.plist")
        let testPubKey = "TEST-EDDSA-PUBKEY-base64=="
        let gen = try Self.runCommand(menubar.appendingPathComponent("gen-info-plist.sh"),
                                      ["--out", plist.path,
                                       "--version", "v9.9.9-test",
                                       "--build", "42",
                                       "--pub-key", testPubKey])
        #expect(gen.status == 0, "gen-info-plist.sh failed: \(gen.stderr)\(gen.stdout)")
        let lint = try Self.runCommand(URL(fileURLWithPath: "/usr/bin/plutil"),
                                       ["-lint", plist.path])
        #expect(lint.status == 0, "plutil -lint rejected generated plist: \(lint.stderr)\(lint.stdout)")

        // SUFeedURL：F7 稳定 feed URL（latest/download，公开仓匿名可达）
        #expect(try Self.extractRaw("SUFeedURL", from: plist) ==
            "https://github.com/chaojimaimi/tradewind/releases/latest/download/appcast.xml")
        // 自动检查两键（批⑨ P1-3）：Sparkle 2 的 Info.plist 键钉进产物——自动检查默认开、
        // 间隔 86400s=每日，与关于页「自动检查已启用（每日）」文案一致；plutil raw 对
        // 布尔输出 true（非 1）。
        #expect(try Self.extractRaw("SUEnableAutomaticChecks", from: plist) == "true")
        #expect(try Self.extractRaw("SUScheduledCheckInterval", from: plist) == "86400")
        // SUPublicEDKey：传 --pub-key 时必须原样落盘（Sparkle EdDSA 验签的根）
        #expect(try Self.extractRaw("SUPublicEDKey", from: plist) == testPubKey)
    }

    /// 跑一条命令行工具并返回 (退出码, stdout, stderr)。只触 /usr/bin/plutil 与仓内
    /// gen-info-plist.sh——零网络、零真实系统状态。
    private static func runCommand(_ executable: URL, _ arguments: [String]) throws
        -> (status: Int32, stdout: String, stderr: String) {
        let process = Process()
        process.executableURL = executable
        process.arguments = arguments
        let outPipe = Pipe()
        let errPipe = Pipe()
        process.standardOutput = outPipe
        process.standardError = errPipe
        try process.run()
        process.waitUntilExit()
        // 输出量级为几字节（plist 键值），先等退出再读不会撑爆 pipe 缓冲
        let out = String(decoding: outPipe.fileHandleForReading.readDataToEndOfFile(),
                         as: UTF8.self)
        let err = String(decoding: errPipe.fileHandleForReading.readDataToEndOfFile(),
                         as: UTF8.self)
        return (process.terminationStatus, out, err)
    }

    /// plutil -extract <key> raw：plist 顶层键的标量值（去尾部换行）
    private static func extractRaw(_ key: String, from plist: URL) throws -> String {
        let result = try runCommand(URL(fileURLWithPath: "/usr/bin/plutil"),
                                    ["-extract", key, "raw", plist.path])
        try #require(result.status == 0, "plutil -extract \(key) failed: \(result.stderr)")
        return result.stdout.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    // MARK: 最低系统版本三处一致性（批⑫ E9）

    /// Package.swift `.macOS(.vNN)`、gen-info-plist 产物 `LSMinimumSystemVersion`、
    /// release.sh appcast `sparkle:minimumSystemVersion` 必须同值——抬版本时漏改任一
    /// 处，Sparkle 会把更新推给不兼容系统（装后打不开）或应用直接无法启动。
    @Test func minimumSystemVersionConsistentAcrossArtifacts() throws {
        let menubar = Self.repoRoot.appendingPathComponent("apps/menubar")
        let fm = FileManager.default
        let work = fm.temporaryDirectory
            .appendingPathComponent("tw-min-macos-\(UUID().uuidString)")
        try fm.createDirectory(at: work, withIntermediateDirectories: true)
        defer { try? fm.removeItem(at: work) }
        let plist = work.appendingPathComponent("Info.plist")
        let gen = try Self.runCommand(menubar.appendingPathComponent("gen-info-plist.sh"),
                                      ["--out", plist.path,
                                       "--version", "v9.9.9-test",
                                       "--build", "42",
                                       "--pub-key", "TEST-EDDSA-PUBKEY"])
        #expect(gen.status == 0, "gen-info-plist.sh failed: \(gen.stderr)\(gen.stdout)")
        let plistMin = try Self.extractRaw("LSMinimumSystemVersion", from: plist)

        let package = try String(contentsOf: menubar.appendingPathComponent("Package.swift"),
                                 encoding: .utf8)
        let packageMin = try #require(Self.macOSPlatformVersion(from: package),
                                      "Package.swift must declare .macOS(.vNN)")
        let releaseSh = try String(contentsOf: Self.repoRoot.appendingPathComponent("scripts/release.sh"),
                                   encoding: .utf8)
        let appcastMin = try #require(Self.appcastMinimumSystemVersion(from: releaseSh),
                                      "release.sh must declare sparkle:minimumSystemVersion")
        #expect(plistMin == packageMin,
                "plist LSMinimumSystemVersion \(plistMin) != Package.swift \(packageMin)")
        #expect(plistMin == appcastMin,
                "plist \(plistMin) != appcast \(appcastMin)")
    }

    /// `.macOS(.v13)` → "13.0"。
    private static func macOSPlatformVersion(from source: String) -> String? {
        let pattern = #"\.macOS\(\.v([0-9]+)\)"#
        guard let regex = try? NSRegularExpression(pattern: pattern),
              let match = regex.firstMatch(in: source, range: NSRange(source.startIndex..., in: source)),
              let range = Range(match.range(at: 1), in: source) else { return nil }
        return "\(source[range]).0"
    }

    /// appcast heredoc 的 `<sparkle:minimumSystemVersion>X</sparkle:minimumSystemVersion>`。
    private static func appcastMinimumSystemVersion(from source: String) -> String? {
        let pattern = #"<sparkle:minimumSystemVersion>([0-9]+\.[0-9]+)</sparkle:minimumSystemVersion>"#
        guard let regex = try? NSRegularExpression(pattern: pattern),
              let match = regex.firstMatch(in: source, range: NSRange(source.startIndex..., in: source)),
              let range = Range(match.range(at: 1), in: source) else { return nil }
        return String(source[range])
    }

    // MARK: UpdateService 装配（startsUpdater=false：不触网、不启动自动检查，F11）

    @MainActor
    @Test func updateServiceAssemblesWithoutStarting() {
        let service = UpdateService(startsUpdater: false)
        // 未启动 → canCheckForUpdates 恒 false（按钮禁用降级面）
        #expect(!service.canCheckForUpdates)
        // 未就绪时 checkForUpdates no-op：无崩溃、无 Sparkle 弹窗（装配面防御）
        service.checkForUpdates()
    }

    @MainActor
    @Test func aboutPaneAcceptsInjectedUpdateService() {
        // 按钮接线锁点：AboutPane 的 updateService 必填注入（批⑨ P1-3 后唯一构造方式，
        // 不再是「注入可选」——默认装配已删，装配点收敛到 App 层进程级单例经
        // SettingsWindowController 透传）；测试注入 startsUpdater=false 实例
        //（F11 壳测试不触网），视觉接线由目验清单覆盖（batch5 §7-3：点按走 Sparkle 标准窗）。
        let pane = AboutPane(model: SettingsModel(bridge: nil),
                             updateService: UpdateService(startsUpdater: false))
        _ = pane // 构造成功即装配面成立
    }

    // MARK: 删除集零死代码审计（终审 P2-1：UpdateModel/CLI 三态区块退役）

    @Test func retiredUpdateModelLeavesNoDeadCode() throws {
        let fm = FileManager.default
        let menubar = Self.repoRoot.appendingPathComponent("apps/menubar")
        // 删除集文件不存在
        #expect(!fm.fileExists(atPath: menubar
            .appendingPathComponent("Sources/TradewindKit/UpdateModel.swift").path))
        #expect(!fm.fileExists(atPath: menubar
            .appendingPathComponent("Tests/TradewindShellTests/UpdateModelTests.swift").path))
        // CoreBridge 退役面删除（漏删即编译断链或无消费面死代码）。
        // 批⑧ §2.6 注记：self-update 桥复活 + update check 桥新增（统一更新中心），
        // "selfUpdate" 自本批起不再入删除集——其超时档（120s/180s）与参数拼装契约
        // 由 UpdateCenterBridgeTests 锁定；仍退役的是 version --check 桥（壳不消费，
        // 守护/CLI 场景 fallback 定位不变，DESIGN #22）与批⑤专用超时档 updateTimeout。
        let coreBridge = try String(contentsOf: menubar
            .appendingPathComponent("Sources/TradewindKit/CoreBridge.swift"), encoding: .utf8)
        for token in ["versionCheckJSON", "updateTimeout"] {
            #expect(!coreBridge.contains(token), "CoreBridge retains \(token)")
        }
        // 壳源码零残留（UpdateCheckReport/SelfUpdateReport 定义在 UpdateModel.swift
        // 内，类型与消费面须一并退役）
        let enumerator = fm.enumerator(at: menubar.appendingPathComponent("Sources"),
                                       includingPropertiesForKeys: nil)
        while let file = enumerator?.nextObject() as? URL {
            guard file.pathExtension == "swift" else { continue }
            let content = try String(contentsOf: file, encoding: .utf8)
            for token in ["UpdateModel", "UpdateCheckReport", "SelfUpdateReport",
                          "UpdateCheckState"] {
                #expect(!content.contains(token),
                        "\(file.lastPathComponent) retains \(token)")
            }
        }
    }
}
