#!/bin/bash
# Tradewind Info.plist 生成器（批⑪ E6：自 build.sh 内联 heredoc 迁出）——build.sh 与
# 单测（SparkleIntegrationTests）共用同一产物面：plist 键只在此定义一份，写坏/改键
# 不再出现「测试只锁 build.sh 文本、产物有盲区」的问题（批⑪ F18）。
# 用法：
#   gen-info-plist.sh --out <path> --version <v> --build <n> [--pub-key <key>]
#   --pub-key 缺失/空 → 跳过 SUPublicEDKey 注入（EdDSA 验签未生效——警告与降级决策
#   由调用方负责，本脚本不报错，与 build.sh「构建不失败」口径一致）。
# bash 3.2 兼容（macOS 系统 bash；无 mapfile/关联数组）。
set -euo pipefail

OUT=""
VERSION=""
BUILD_NUMBER=""
PUB_KEY=""

while [ $# -gt 0 ]; do
  case "$1" in
    --out)
      [ $# -ge 2 ] || { echo "error: --out requires a value" >&2; exit 2; }
      OUT="$2"; shift 2 ;;
    --version)
      [ $# -ge 2 ] || { echo "error: --version requires a value" >&2; exit 2; }
      VERSION="$2"; shift 2 ;;
    --build)
      [ $# -ge 2 ] || { echo "error: --build requires a value" >&2; exit 2; }
      BUILD_NUMBER="$2"; shift 2 ;;
    --pub-key)
      [ $# -ge 2 ] || { echo "error: --pub-key requires a value" >&2; exit 2; }
      PUB_KEY="$2"; shift 2 ;;
    *)
      echo "error: unknown argument '$1' (usage: gen-info-plist.sh --out <path> --version <v> --build <n> [--pub-key <key>])" >&2
      exit 2 ;;
  esac
done

# 必选参数与取值校验（CFBundleVersion 按 Apple 约定是整数）
if [ -z "$OUT" ]; then echo "error: --out is required" >&2; exit 2; fi
if [ -z "$VERSION" ]; then echo "error: --version is required" >&2; exit 2; fi
case "$BUILD_NUMBER" in
  ''|*[!0-9]*) echo "error: --build must be a non-negative integer, got '$BUILD_NUMBER'" >&2; exit 2 ;;
esac

# SUFeedURL 恒注入（F7 稳定 feed URL：公开仓 latest/download 匿名可达、自动指向
# Latest 资产；public 前私有仓 404 → Sparkle 标准错误窗不静默，README/报告注明）。
# SUPublicEDKey 由调用方经 --pub-key 注入（batch5 §3.4：generate_keys 的 stdout 捕获
# 公钥入仓 sparkle-eddsa-pub.txt；缺失/空 → 调用方警告 + 不注入，构建不失败，评审 P3）。
# 自动检查两键（批⑨ P1-3）：Sparkle 2 的 Info.plist 键——SUEnableAutomaticChecks 默认
# 开 + SUScheduledCheckInterval=86400s 每日，与关于页「自动检查已启用（每日）」文案
# 一致；用户 defaults 显式设置优先（不覆盖用户意图）。
SU_FEED_URL="https://github.com/chaojimaimi/tradewind/releases/latest/download/appcast.xml"
PUB_KEY_LINE=""
if [ -n "$PUB_KEY" ]; then
  PUB_KEY_LINE="	<key>SUPublicEDKey</key>
	<string>$PUB_KEY</string>"
fi

cat > "$OUT" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key>
	<string>Tradewind</string>
	<key>CFBundleDisplayName</key>
	<string>Tradewind</string>
	<key>CFBundleIdentifier</key>
	<string>io.github.chaojimaimi.tradewind</string>
	<key>CFBundleExecutable</key>
	<string>Tradewind</string>
	<key>CFBundleIconFile</key>
	<string>Tradewind</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleShortVersionString</key>
	<string>$VERSION</string>
	<key>CFBundleVersion</key>
	<string>$BUILD_NUMBER</string>
	<key>LSMinimumSystemVersion</key>
	<string>13.0</string>
	<key>LSUIElement</key>
	<true/>
	<key>NSHighResolutionCapable</key>
	<true/>
	<key>NSHumanReadableCopyright</key>
	<string>MIT License</string>
	<key>SUFeedURL</key>
	<string>$SU_FEED_URL</string>
	<key>SUEnableAutomaticChecks</key>
	<true/>
	<key>SUScheduledCheckInterval</key>
	<integer>86400</integer>
$PUB_KEY_LINE
	<key>CFBundleURLTypes</key>
	<array>
		<dict>
			<key>CFBundleURLName</key>
			<string>tradewind</string>
			<key>CFBundleURLSchemes</key>
			<array>
				<string>tradewind</string>
			</array>
		</dict>
	</array>
</dict>
</plist>
EOF
