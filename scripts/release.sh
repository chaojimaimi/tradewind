#!/bin/bash
# Tradewind 发版脚本（批③ B3-2，batch3-plan §4.2；batch5 §3.3 Sparkle 资产链；
# batch7-plan §4.1 DMG 资产；批⑨ P1-5 资产不齐不发布）：
# 构建 → 打包（m3b5 形态）→ sha256 sidecar → Sparkle 资产链（zip + EdDSA 签名 +
# appcast 单条目快照；工具/密钥缺失 → 警告跳过）→ DMG 一体化安装包（不依赖
# Sparkle 工具，恒产出；签名身份缺失 → 警告跳过签名）→（--upload）GitHub Release
# （批⑨ P1-5：恒建草稿、逐资产核验齐全才发布并终态复核；正式版缺 Sparkle 资产链
# 在构建前即拒——两事故：Latest 缺 appcast=Sparkle feed 404、草稿残留只传不发假成功）→
# （默认）本机守护换装 + app 重启。
#
# 用法：
#   scripts/release.sh v0.5.0-m3e1                  # 构建+打包+本机换装（默认正式版，无 Pre-release 标签）
#   scripts/release.sh v0.5.0-m3e1 --upload         # 另上传 Release + 资产（含 Sparkle 链产出）
#   scripts/release.sh v0.5.0-m3e1 --upload --no-deploy  # 纯打包+上传，不动本机
#   scripts/release.sh v0.5.0-m3e1 --pre            # 观察期小版本：重带 prerelease 标签
#                                                    #（配合 Go 侧两级过滤 F12：--pre 版不推普通 CLI 用户）
#   DRY_RUN=1 scripts/release.sh v0.5.0-m3e1 --upload   # 干跑：只打印计划，零副作用
#
# Sparkle 资产链（batch5 §3.3）：SPARKLE_BIN=Sparkle 预编译 zip 的 bin 目录（一次性
# 下载不入仓）；EdDSA 私钥 $HOME/.sparkle/tradewind.ed25519.priv（600）——任一缺失
# → 警告跳过整段链，tarball/sidecar 照常发。签名经 sign_update --ed-key-file
# （私钥不经 argv 红线）；appcast 单条目快照 + enclosure 钉 tag URL（壳内 feed 用
# latest/download 稳定 URL，分工防"feed 拉取与 zip 下载之间发布新版"竞态错配，评审 P2-2）。
#
# 打包形态（与 m3b5 tarball 逐条目同构，flat 根）：
#   ./tradewind  ./Tradewind.app/  ./ui/  ./bin/{mihomo,mihomo.sha256}  ./NOTICE.txt
# sidecar 资产名 = tradewind-<ver>-darwin-arm64.tar.gz.sha256，
# 内容 = <hex>  <tarball 文件名>（sha256sum 两空格；与 B1 self-update 消费端对齐）。
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LAUNCH_AGENT_LABEL="io.github.chaojimaimi.tradewind.agent"

usage() {
  echo "usage: scripts/release.sh <version> [--upload] [--no-deploy] [--pre]（DRY_RUN=1 干跑）" >&2
  exit 2
}

# generate_appcast 组装单条目 appcast.xml（batch5 §3.3）：签名值由调用方注入——
# 生产取官方 sign_update 输出，测试用占位（真私钥绝不进测试）。抽为独立函数供
# golden 测试直接调用（source 本脚本即得；main 仅 $0 直跑时执行）。
generate_appcast() {
  # WHY minimumSystemVersion 恒带 sparkle: 前缀（批⑤ code-reviewer P2-1）：
  # Sparkle 2.9.1 只按 sparkle:minimumSystemVersion 键取值（SUAppcastItem.m:644），
  # 裸元素静默失效=版本门槛不生效。XML 内不加注释——golden 逐字节对比。
  local version="$1" build="$2" ed_sig="$3" zip_len="$4" pubdate="$5" out="$6"
  cat > "$out" <<EOF
<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0" xmlns:sparkle="http://www.andymatuschak.org/xml-namespaces/sparkle" xmlns:dc="http://purl.org/dc/elements/1.1/">
  <channel>
    <title>Tradewind</title>
    <link>https://github.com/chaojimaimi/tradewind</link>
    <description>Tradewind macOS app 自动更新 feed</description>
    <language>en</language>
    <item>
      <title>Tradewind $version</title>
      <pubDate>$pubdate</pubDate>
      <sparkle:version>$build</sparkle:version>
      <sparkle:shortVersionString>$version</sparkle:shortVersionString>
      <sparkle:minimumSystemVersion>13.0</sparkle:minimumSystemVersion>
      <enclosure url="https://github.com/chaojimaimi/tradewind/releases/download/$version/Tradewind.app.zip" sparkle:edSignature="$ed_sig" length="$zip_len" type="application/octet-stream" />
    </item>
  </channel>
</rss>
EOF
}

# ---- 批⑫ E1/E2：部署段可测 helper（抽为纯函数供 release_test source 驱动）----------
# resolve_install_path：解析本机 tradewind 落点——PATH 优先，其次 LaunchAgent plist 的
# ProgramArguments[0]（autostart on 时钉的路径）。解析不到输出空串（调用方拒绝部署）。
resolve_install_path() {
  local path
  path="$(command -v tradewind || true)"
  if [ -z "$path" ]; then
    local agent_plist="$HOME/Library/LaunchAgents/$LAUNCH_AGENT_LABEL.plist"
    if [ -f "$agent_plist" ]; then
      path="$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:0' "$agent_plist" 2>/dev/null || true)"
    fi
  fi
  printf '%s\n' "$path"
}

# atomic_swap SRC DEST：同目录 tmp + rename 原子换装；失败清理 tmp、DEST 保持旧文件。
atomic_swap() {
  local src="$1" dest="$2" tmp="$2.tmp.$$"
  if ! cp "$src" "$tmp" || ! chmod 0755 "$tmp" || ! mv -f "$tmp" "$dest"; then
    rm -f "$tmp"
    return 1
  fi
}

# core_is_running：stdin 读 status --json，断言 core.running && pid>0。
core_is_running() {
  python3 -c 'import json,sys; d=json.load(sys.stdin); c=d.get("core",{}); sys.exit(0 if c.get("running") and c.get("pid",0) > 0 else 1)'
}

# ---- 批⑨ P1-5（资产不齐不发布）：Sparkle 在位性判定 + 远端 release 探测/复核 ----------

# sparkle_preflight_error：前置拦截与 DRY_RUN 镜像共用的拒绝文案（保持两处一字不差）
sparkle_preflight_error() {
  echo "error: 正式版 --upload 必须带 Sparkle 资产（SUFeedURL 指向 releases/latest/download/appcast.xml，缺=全体 Sparkle 用户 feed 404）：请设 SPARKLE_BIN（如 ~/tools/sparkle-2.9.1/bin）并确认 EdDSA 私钥在位；预发布可用 --pre 跳过" >&2
}

# sparkle_ready：Sparkle 资产链三前提（SPARKLE_BIN 非空 / sign_update 可执行 / EdDSA
# 私钥在位）——与下方 3.5 段的三态判断同源同语义，DRY_RUN/前置拦截/权威复核共用，
# 避免多处手写判断漂移。
sparkle_ready() {
  [ -n "${SPARKLE_BIN:-}" ] && [ -x "${SPARKLE_BIN:-}/sign_update" ] \
    && [ -f "${EDDSA_PRIV:-$HOME/.sparkle/tradewind.ed25519.priv}" ]
}

# sparkle_required：仅「正式版 --upload」强制 Sparkle 资产链——正式版占 Latest 而
# SUFeedURL 恒指 releases/latest/download/appcast.xml（缺 appcast=全体 Sparkle 用户
# feed 404，m3f5 事故）；--pre 不占 Latest，放行。读写全局 UPLOAD/PRE（与脚本既有
# 全局风格一致）。
sparkle_required() {
  [ "$UPLOAD" -eq 1 ] && [ "$PRE" -eq 0 ]
}

# remote_release_probe：单次探测，打印 "<id> draft|published"，远端无则空串。
# WHY 列表端点：草稿对具 push 权限者可见，/releases/tags/<tag>（gh release view 的
# 路径）看不到草稿；per_page=100——仓库 release 数远低于此（超过时 create 会因
# tag 已占而失败，不会假成功，R11）。
remote_release_probe() {
  gh api "repos/$REPO_SLUG/releases?per_page=100" \
    --jq '[.[] | select(.tag_name == "'"$VERSION"'")] | first | if . == null then "" else "\(.id) \(if .draft then "draft" else "published" end)" end'
}

# remote_release_id：重新解析 id（create/DELETE 之后用）；空=远端无
remote_release_id() {
  gh api "repos/$REPO_SLUG/releases?per_page=100" \
    --jq '[.[] | select(.tag_name == "'"$VERSION"'")] | first | .id // empty'
}

# verify_remote_assets：$1=id；逐个资产名在远端列齐才算齐——「上传命令成功」不等于
# 「资产都到了」（gh 逐资产上传可中途失败），缺一件就不发布。
# 注意：本函数经 `|| exit 1` 调用，函数体内 set -e 不生效，每条 gh api 显式 || return 1。
verify_remote_assets() { # $1=id
  local id="$1" remote name
  remote="$(gh api "repos/$REPO_SLUG/releases/$id" --jq '.assets[].name')" || return 1
  for name in "${ASSET_NAMES[@]}"; do
    grep -qx -- "$name" <<<"$remote" || {
      echo "error: release $VERSION is missing asset $name after upload — not published" >&2
      return 1
    }
  done
}

# publish_release：$1=id；草稿→发布（非 --pre 显式标 Latest——否则 GitHub 取「最新
# 创建」语义，补发旧版本时 Latest 会指错）
publish_release() { # $1=id
  local id="$1"
  echo "==> publish release $VERSION (id $id)"
  if [ "$PRE" -eq 1 ]; then
    gh api -X PATCH "repos/$REPO_SLUG/releases/$id" -F draft=false || return 1
  else
    gh api -X PATCH "repos/$REPO_SLUG/releases/$id" -F draft=false -f make_latest=true || return 1
  fi
}

# verify_published：$1=id；.draft 必须 false；正式版还须 GitHub Latest==VERSION，
# 否则显式报错并给出修复命令（m3f5 补齐场景，R15）——绝不假成功。
verify_published() { # $1=id
  local id="$1" draft latest
  draft="$(gh api "repos/$REPO_SLUG/releases/$id" --jq .draft)" || return 1
  [ "$draft" = "false" ] || {
    echo "error: release $VERSION is still a draft after publish" >&2
    return 1
  }
  # 预发布不参与 Latest，到此即可（if 形态而非 `&& return 0`：后者在裸调用的 set -e
  # 上下文里 PRE=0 会静默中止脚本——防御式写法，code-reviewer P3-3）
  if [ "$PRE" -eq 1 ]; then
    return 0
  fi
  latest="$(gh api "repos/$REPO_SLUG/releases/latest" --jq .tag_name)" || return 1
  [ "$latest" = "$VERSION" ] || {
    echo "error: GitHub Latest is $latest, expected $VERSION — run: gh release edit $VERSION --latest" >&2
    return 1
  }
}

main() {
  [ $# -ge 1 ] || usage
  VERSION="$1"
  shift || true
  # 批⑫ E8：版本白名单收紧——只允许 vX.Y.Z 与 -suffix，杜绝 `/`、`..`、XML 元字符
  # 进入 dist 暂存路径（rm -rf）与 appcast/plist 文本。
  if ! printf '%s' "$VERSION" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+([-.][A-Za-z0-9.]+)?$'; then
    echo "error: version must look like v0.5.0-m3e1, got '$VERSION'" >&2
    exit 2
  fi
  # 真构建/发布前 tag 必须存在（DRY_RUN 是打 tag 前的预检，不校验）。
  if [ "${DRY_RUN:-0}" != "1" ] && ! git -C "$REPO_ROOT" rev-parse --verify --quiet "refs/tags/$VERSION" > /dev/null; then
    echo "error: tag $VERSION does not exist in the repo (create and push it first)" >&2
    exit 2
  fi

  UPLOAD=0
  NO_DEPLOY=0
  PRE=0
  for arg in "$@"; do
    case "$arg" in
      --upload) UPLOAD=1 ;;
      --no-deploy) NO_DEPLOY=1 ;;
      --pre) PRE=1 ;;
      *) usage ;;
    esac
  done

  # DRY_RUN 干跑（batch5 §5）：零副作用打印计划——flag 语义与资产清单可测
  #（无 --prerelease 默认 / 资产清单含 tarball+sidecar+dmg（DMG 不依赖 SPARKLE_BIN，
  # batch7-plan §4.1）/ Sparkle 工具在位时追加 zip+appcast / --upload 显式语义保持）
  if [ "${DRY_RUN:-0}" = "1" ]; then
    local assets="tradewind-$VERSION-darwin-arm64.tar.gz tradewind-$VERSION-darwin-arm64.tar.gz.sha256 tradewind-$VERSION-darwin-arm64.dmg tradewind-$VERSION-darwin-arm64.dmg.sha256"
    if sparkle_ready; then
      assets="$assets Tradewind.app.zip appcast.xml"
    else
      assets="$assets (Sparkle 资产链跳过：SPARKLE_BIN/EdDSA 密钥缺失)"
    fi
    echo "DRY_RUN: plan for $VERSION"
    echo "  prerelease: $([ "$PRE" -eq 1 ] && echo yes || echo no)（默认正式版，--pre 可选重带）"
    echo "  upload: $([ "$UPLOAD" -eq 1 ] && echo yes || echo no)（须显式 --upload）"
    echo "  deploy: $([ "$NO_DEPLOY" -eq 1 ] && echo no || echo yes)"
    echo "  assets: $assets"
    # sparkle 在位性一行（批⑨ P1-5）：放行原因按真实条件命名（code-reviewer P3-1）——
    # 「无 --upload 不发布」与「--pre 不占 Latest」是两回事，不能都写成 --pre 放行
    if sparkle_ready; then
      echo "  sparkle: ready"
    elif [ "$UPLOAD" -eq 0 ]; then
      echo "  sparkle: missing（无 --upload，不发布）"
    elif [ "$PRE" -eq 1 ]; then
      echo "  sparkle: missing（--pre 放行：预发布不占 Latest）"
    else
      echo "  sparkle: missing（正式版 --upload 将在此中止）"
    fi
    # 同规则镜像（干跑=真预检）：打印完整计划后，以与真实运行相同的中止收场
    if sparkle_required && ! sparkle_ready; then
      sparkle_preflight_error
      exit 1
    fi
    exit 0
  fi

  # 前置拦截（批⑨ P1-5，构建之前）：正式版 --upload 缺 Sparkle 资产链三前提 → 拒绝。
  # m3f5 即此事故：后台跑发版没带 SPARKLE_BIN，正式版照发但 Latest 缺 zip/appcast。
  if sparkle_required && ! sparkle_ready; then
    sparkle_preflight_error
    exit 1
  fi

  # 批⑫ E4：build 号只算一次并显式传给 build.sh（与 appcast sparkle:version 同源）；
  # 浅克隆/历史重写会让 rev-list --count 变小或恒 1 → Sparkle 静默不更新，故非
  # DRY_RUN 必须拒绝浅克隆。
  if [ "${DRY_RUN:-0}" != "1" ]; then
    if [ "$(git -C "$REPO_ROOT" rev-parse --is-shallow-repository)" = "true" ]; then
      echo "error: shallow clone; git rev-list --count is not monotonic — fetch the full history before releasing" >&2
      exit 1
    fi
  fi
  BUILD_NUMBER="$(git -C "$REPO_ROOT" rev-list --count HEAD)"
  export BUILD_NUMBER

  # --- 1. 构建（CLI + app；版本注入单一来源，build.sh 同款 VERSION 语义） ----------
  echo "==> build (CLI + app, version $VERSION)"
  VERSION="$VERSION" "$REPO_ROOT/scripts/build.sh"
  VERSION="$VERSION" "$REPO_ROOT/apps/menubar/build.sh"

  # --- 2. 打包（staging；ui/ 与内核取本机数据目录已部署副本——known-good 且 sidecar 已验）---
  STAGE="$REPO_ROOT/dist/pkg-$VERSION"
  DATA_DIR="${TRADEDWIND_HOME:-$HOME/Library/Application Support/tradewind}"
  echo "==> stage $STAGE (ui/bin from $DATA_DIR)"
  rm -rf "$STAGE"
  mkdir -p "$STAGE/bin" "$STAGE/ui"
  cp "$REPO_ROOT/dist/tradewind" "$STAGE/tradewind"
  cp -R "$REPO_ROOT/apps/menubar/dist/Tradewind.app" "$STAGE/Tradewind.app"
  [ -f "$DATA_DIR/bin/mihomo" ] || { echo "error: $DATA_DIR/bin/mihomo missing" >&2; exit 1; }
  [ -d "$DATA_DIR/ui" ] || { echo "error: $DATA_DIR/ui missing" >&2; exit 1; }
  cp "$DATA_DIR/bin/mihomo" "$DATA_DIR/bin/mihomo.sha256" "$STAGE/bin/"
  cp -R "$DATA_DIR/ui/." "$STAGE/ui/"
  # 批⑫ E10：再分发的 mihomo（GPLv3）与 metacubexd（MIT）必须随产物交付许可证
  # 副本（GPLv3 再分发要求）；仓内 third_party/ 为唯一来源。
  mkdir -p "$STAGE/third_party"
  cp "$REPO_ROOT/third_party/mihomo-GPL-3.0.txt" "$REPO_ROOT/third_party/metacubexd-LICENSE.txt" "$STAGE/third_party/"

  # 内核版本探测（NOTICE 用；-v 首行取 vX.Y.Z）
  # 批⑫ E5：打包前校验 bin 与 sidecar 匹配（sidecar 首 64 字符是 hex），且 -v 必须
  # 可解析——此前不校验（「known-good」只是注释）且 -v 失败静默猜 v1.19.34。
  BIN_SHA="$(shasum -a 256 "$STAGE/bin/mihomo" | awk '{print $1}')"
  SIDECAR_SHA="$(cut -c1-64 "$STAGE/bin/mihomo.sha256")"
  if [ "$BIN_SHA" != "$SIDECAR_SHA" ]; then
    echo "error: staged mihomo ($BIN_SHA) does not match its sidecar ($SIDECAR_SHA)" >&2
    exit 1
  fi
  MIHOMO_VER="$("$STAGE/bin/mihomo" -v 2>/dev/null | head -1 | grep -o 'v[0-9][0-9.]*' | head -1 || true)"
  if [ -z "$MIHOMO_VER" ]; then
    echo "error: cannot determine staged mihomo version (bin/mihomo -v failed); refusing to guess" >&2
    exit 1
  fi
  cat > "$STAGE/NOTICE.txt" <<EOF
Tradewind $VERSION (darwin arm64)

内容：
  tradewind          CLI 控制面
  Tradewind.app      菜单栏壳（原生设置窗口/连接面板/快捷键/主题/Dock 集成）
  bin/mihomo         ${MIHOMO_VER}（该 tag 源码 GPLv3；主分支已转 MIT）
  ui/                metacubexd v1.275.2（MIT）
  third_party/       mihomo GPLv3 与 metacubexd MIT 许可证全文
对应源码：
  mihomo: https://github.com/MetaCubeX/mihomo/releases/tag/${MIHOMO_VER}
  metacubexd: https://github.com/MetaCubeX/metacubexd/releases/tag/v1.275.2
本项目代码为 MIT（仓库 LICENSE）。
EOF

  # --- 3. tarball + sha256 sidecar -------------------------------------------------
  TARBALL="$REPO_ROOT/dist/tradewind-$VERSION-darwin-arm64.tar.gz"
  TARBALL_NAME="$(basename "$TARBALL")"
  SIDECAR="$TARBALL.sha256"
  echo "==> tarball $TARBALL"
  tar -czf "$TARBALL" -C "$STAGE" .
  HEX="$(shasum -a 256 "$TARBALL" | awk '{print $1}')"
  printf '%s  %s\n' "$HEX" "$TARBALL_NAME" > "$SIDECAR"
  echo "==> sidecar $SIDECAR"
  # 自检不经 shasum -c（其按 CWD 解析内容里的裸文件名，dist/ 以外调用必败——
  # code-reviewer P1-2）：直接复算比对十六进制值
  ACTUAL_HEX="$(shasum -a 256 "$TARBALL" | awk '{print $1}')"
  if [ "$ACTUAL_HEX" != "$HEX" ]; then
    echo "error: sidecar checksum mismatch (expected $HEX, got $ACTUAL_HEX)" >&2
    exit 1
  fi
  echo "    sidecar verified ($HEX)"

  # --- 3.5 Sparkle 资产链（batch5 §3.3）：zip + EdDSA 签名 + appcast 单条目快照 ----
  # SPARKLE_BIN / 私钥任一缺失 → 警告跳过整段链（tarball/sidecar 照常发）；
  # 签名输出解析失败 = 工具在位却产出不可解析 → fail fast（发布半残比失败更糟）。
  # 密钥双闸自检（batch6b plan §4.7 验签自检）：签名前推导公钥=壳内嵌公钥、签名后 --verify 复验。
  ZIP="$REPO_ROOT/dist/Tradewind.app.zip"
  APPCAST="$REPO_ROOT/dist/appcast.xml"
  SPARKLE_ASSETS=()
  SPARKLE_BIN="${SPARKLE_BIN:-}"
  # 覆盖点（测试注 stub 用，默认=既有约定）；EDPUBKEY_CMD 以私钥路径收尾调用，
  # 取值不得含空格与通配符（下方不加引号展开，按词切分是其工作方式；不合规的值
  # 以 command not found 失败，方向安全）
  EDDSA_PRIV="${EDDSA_PRIV:-$HOME/.sparkle/tradewind.ed25519.priv}"
  EDDSA_PUB_FILE="${EDDSA_PUB_FILE:-$REPO_ROOT/apps/menubar/sparkle-eddsa-pub.txt}"
  EDPUBKEY_CMD="${EDPUBKEY_CMD:-go run ./tools/edpubkey --key-file}"
  if [ -z "$SPARKLE_BIN" ]; then
    echo "warning: SPARKLE_BIN unset; skipping Sparkle asset chain (zip/appcast) — tarball/sidecar 照常" >&2
  elif [ ! -x "$SPARKLE_BIN/sign_update" ]; then
    echo "warning: sign_update not found under SPARKLE_BIN=$SPARKLE_BIN; skipping Sparkle asset chain" >&2
  elif [ ! -f "$EDDSA_PRIV" ]; then
    echo "warning: EdDSA private key $EDDSA_PRIV missing; skipping Sparkle asset chain（前置动作 batch5 §3.4）" >&2
  else
    # 覆盖点被改动时在发布记录里留一行：闸 1 的可信度取决于"推导公钥的命令"没被
    # 调包——EDPUBKEY_CMD 是三者里唯一能把"校验的键"与"签名的键"解耦的，环境里
    # 残留的调试值不该悄悄让闸 1 变成恒真。只提示不拒绝：能往这个 shell 注入环境
    # 的人本来就能经 PATH/SPARKLE_BIN 调包 sign_update。
    [ "$EDDSA_PRIV" = "$HOME/.sparkle/tradewind.ed25519.priv" ] || echo "==> note: EDDSA_PRIV overridden: $EDDSA_PRIV"
    [ "$EDDSA_PUB_FILE" = "$REPO_ROOT/apps/menubar/sparkle-eddsa-pub.txt" ] || echo "==> note: EDDSA_PUB_FILE overridden: $EDDSA_PUB_FILE"
    [ "$EDPUBKEY_CMD" = "go run ./tools/edpubkey --key-file" ] || echo "==> note: EDPUBKEY_CMD overridden: $EDPUBKEY_CMD"
    # 双闸自检·闸 1（签名前；batch6b plan §4.7）：私钥推导公钥 ≠ 壳内嵌公钥 → 拦截。
    # WHY：错私钥签出的发布装得上、appcast 照发，但每个客户端都在 Sparkle 验签处拒绝
    # （半残发布比失败更糟）；apps/menubar/sparkle-eddsa-pub.txt 就是壳实际信任的键。
    # 推导经 edpubkey（唯一允许读私钥文件的东西，只吐公钥；--ed-key-file 红线不变）。
    # 威胁模型：两道闸防的是"拿错钥匙"这类诚实的失误（陈旧私钥、检出错的公钥文件），
    # 不是签名机上的攻击者——私钥文件在闸 1、签名、复验三处各读一次，能在其间换掉
    # 它的人本来就能调包 sign_update 或改 app 包，且仍改不了仓库里的内嵌公钥。
    DERIVED_PUB="$(cd "$REPO_ROOT" && $EDPUBKEY_CMD "$EDDSA_PRIV")" || {
      echo "error: cannot derive public key from $EDDSA_PRIV (edpubkey failed); app trusts $EDDSA_PUB_FILE" >&2
      exit 1
    }
    DERIVED_PUB="$(printf '%s' "$DERIVED_PUB" | tr -d '[:space:]')"
    if [ -z "$DERIVED_PUB" ]; then
      echo "error: empty public key derived from $EDDSA_PRIV; app trusts $EDDSA_PUB_FILE" >&2
      exit 1
    fi
    if [ ! -f "$EDDSA_PUB_FILE" ]; then
      echo "error: embedded pub key file $EDDSA_PUB_FILE missing (signing key $EDDSA_PRIV)" >&2
      exit 1
    fi
    EMBEDDED_PUB="$(tr -d '[:space:]' < "$EDDSA_PUB_FILE")" || {
      echo "error: cannot read embedded pub key file $EDDSA_PUB_FILE (signing key $EDDSA_PRIV)" >&2
      exit 1
    }
    if [ "$DERIVED_PUB" != "$EMBEDDED_PUB" ]; then
      echo "error: $EDDSA_PRIV does not match app-embedded pub $EDDSA_PUB_FILE — abort before signing" >&2
      exit 1
    fi
    echo "==> zip Tradewind.app.zip"
    ditto -c -k --keepParent "$REPO_ROOT/apps/menubar/dist/Tradewind.app" "$ZIP"
    echo "==> sign_update (EdDSA；私钥经 --ed-key-file，不经 argv)"
    SIGN_OUT="$("$SPARKLE_BIN/sign_update" --ed-key-file "$EDDSA_PRIV" "$ZIP")"
    ED_SIG="$(printf '%s\n' "$SIGN_OUT" | sed -n 's/.*sparkle:edSignature="\([^"]*\)".*/\1/p')"
    ZIP_LEN="$(printf '%s\n' "$SIGN_OUT" | sed -n 's/.*[^a-zA-Z]length="\([0-9]*\)".*/\1/p')"
    if [ -z "$ED_SIG" ] || [ -z "$ZIP_LEN" ]; then
      # 不原样回显：sign_update 解码 key 失败时会把整个 key 字符串打进错误信息
      # （sign_update/main.swift）——≥16 个 base64 字符的连续串一律打码后再回显
      echo "error: cannot parse sign_update output: $(printf '%s\n' "$SIGN_OUT" | sed -E 's#[A-Za-z0-9+/=]{16,}#<redacted>#g' | cut -c1-400)" >&2
      exit 1
    fi
    # 双闸自检·闸 2（签名后；batch6b plan §4.7）：--verify 复验不过 → 不写 appcast、不入资产
    "$SPARKLE_BIN/sign_update" --verify --ed-key-file "$EDDSA_PRIV" "$ZIP" "$ED_SIG" || {
      echo "error: signature verification failed for $ZIP — abort before writing appcast" >&2
      exit 1
    }
    # sparkle:version = build 号（批⑫ E4：main 顶部一次计算并 export，与 build.sh 的
    # CFBundleVersion 同源；单调递增保证 Sparkle 版本比较方向正确）
    echo "==> appcast.xml (sparkle:version=$BUILD_NUMBER)"
    # pubDate RFC 2822（BSD date 无 -R，手动格式 + LC_ALL 锁定星期/月份拼写）
    generate_appcast "$VERSION" "$BUILD_NUMBER" "$ED_SIG" "$ZIP_LEN" \
      "$(LC_ALL=en_US.UTF-8 date -u '+%a, %d %b %Y %H:%M:%S +0000')" "$APPCAST"
    SPARKLE_ASSETS=("$ZIP" "$APPCAST")
  fi

  # --- 3.6 DMG 一体化安装包（batch7-plan §2.1/§4.1）：tarball staging 同源四件 + NOTICE +
  # /Applications 符号链接 → UDZO 只读卷（壳端安装器模式判据前提：bundlePath 恒 /Volumes/）。
  # DMG 不依赖 SPARKLE_BIN——无 Sparkle 工具也照产；上传并入统一资产清单，随 §4 流程
  # （草稿→资产核验→发布），仅已发布补传分支走 gh release upload。
  DMG="$REPO_ROOT/dist/tradewind-$VERSION-darwin-arm64.dmg"
  DMG_NAME="$(basename "$DMG")"
  DMG_STAGE="$REPO_ROOT/dist/dmg-stage-$VERSION"
  echo "==> dmg stage $DMG_STAGE"
  rm -rf "$DMG_STAGE"
  mkdir -p "$DMG_STAGE"
  cp -R "$STAGE/Tradewind.app" "$DMG_STAGE/Tradewind.app"
  cp "$STAGE/tradewind" "$STAGE/NOTICE.txt" "$DMG_STAGE/"
  cp -R "$STAGE/bin" "$STAGE/ui" "$STAGE/third_party" "$DMG_STAGE/"
  ln -s /Applications "$DMG_STAGE/Applications"

  # DMG 签名身份探测（batch7-plan §4.1）：语义复刻 apps/menubar/build.sh 的签名探测段
  #（同名变量同默认值 + 钥匙串解锁/find-identity 参数拼装，release.sh 原无此机制）。
  # 身份在 → codesign 签 DMG；缺 → 警告跳过签名，DMG 照常产出（build.sh"构建不失败"
  # 降级哲学；ad-hoc 对 DMG 无验证意义，直接跳过而非降级"-"）。
  SIGN_IDENTITY="${SIGN_IDENTITY:-Tradewind Developer}"
  SIGN_KEYCHAIN="${SIGN_KEYCHAIN:-$HOME/.sparkle/tradewind-signing.keychain-db}"
  SIGN_KEYCHAIN_PASS_FILE="${SIGN_KEYCHAIN_PASS_FILE:-$HOME/.sparkle/tradewind-signing.pass}"
  SIGN_KC_SIGN=() # codesign 的 --keychain 参数（空 = 不指定钥匙串）
  IDENTITY_FIND=(-v -p codesigning)
  IDENTITY_SOURCE="default keychain search list"
  if [ -f "$SIGN_KEYCHAIN" ] && [ -f "$SIGN_KEYCHAIN_PASS_FILE" ]; then
    if security unlock-keychain -p "$(cat "$SIGN_KEYCHAIN_PASS_FILE")" "$SIGN_KEYCHAIN" 2>/dev/null; then
      IDENTITY_FIND=(-p codesigning "$SIGN_KEYCHAIN")
      SIGN_KC_SIGN=(--keychain "$SIGN_KEYCHAIN")
      IDENTITY_SOURCE="keychain $SIGN_KEYCHAIN"
    else
      echo "warning: cannot unlock signing keychain $SIGN_KEYCHAIN with $SIGN_KEYCHAIN_PASS_FILE (mismatched password?) — keychain ignored" >&2
    fi
  fi
  IDENTITY_LISTING="$(security find-identity "${IDENTITY_FIND[@]}" 2>/dev/null || true)"
  DMG_SIGN_IDENTITY=""
  if grep -v EXPIRED <<<"$IDENTITY_LISTING" | grep -qF "\"$SIGN_IDENTITY\""; then
    echo "==> codesign identity: $SIGN_IDENTITY ($IDENTITY_SOURCE)"
    DMG_SIGN_IDENTITY="$SIGN_IDENTITY"
  else
    echo "warning: codesign identity \"$SIGN_IDENTITY\" not found — skipping DMG signing（DMG 照常产出）" >&2
  fi
  echo "==> hdiutil create $DMG"
  hdiutil create -volname "Tradewind" -srcfolder "$DMG_STAGE" -ov -format UDZO -o "$DMG"
  if [ -n "$DMG_SIGN_IDENTITY" ]; then
    echo "==> codesign $DMG_NAME"
    codesign --sign "$DMG_SIGN_IDENTITY" ${SIGN_KC_SIGN[@]+"${SIGN_KC_SIGN[@]}"} "$DMG"
  fi

  # sha256 sidecar（与 tarball sidecar 同格式：<hex>  <文件名>，sha256sum 两空格）
  DMG_SIDECAR="$DMG.sha256"
  DMG_HEX="$(shasum -a 256 "$DMG" | awk '{print $1}')"
  printf '%s  %s\n' "$DMG_HEX" "$DMG_NAME" > "$DMG_SIDECAR"
  echo "==> dmg sidecar $DMG_SIDECAR"
  DMG_ASSETS=("$DMG" "$DMG_SIDECAR")

  # --- 4. --upload：探测远端状态 → 建草稿/删残留草稿重建/已发布补传 → 资产完整性复核
  # → 发布 → 终态复核（批⑨ P1-5：资产不齐不发布）。两起真实事故的教训：①正式版 Latest
  # 缺 zip/appcast（m3f5）——SUFeedURL 恒指 releases/latest/download/appcast.xml，缺
  # appcast=全体 Sparkle 用户 feed 404；②gh 中途失败留草稿，旧逻辑「已存在只补传不发」
  # 重跑即假成功。远端状态一律走 gh api 列表端点（草稿对具 push 权限者可见；不依赖
  # gh release view/upload 对草稿的 tag 解析）。
  if [ "$UPLOAD" -eq 1 ]; then
    # 批⑫ E4：build 号必须严格大于线上 appcast 的 sparkle:version（Sparkle 只认
    # 单调递增；浅克隆/历史重写会让 rev-list --count 倒退）。404=首次发布无基线。
    APPCAST_FEED_URL="https://github.com/chaojimaimi/tradewind/releases/latest/download/appcast.xml"
    REMOTE_APPCAST="$REPO_ROOT/dist/.remote-appcast.xml"
    # WHY -L：SUFeedURL 是 releases/latest/download/appcast.xml，GitHub 先回 302
    # 再指向实际资产——不跟随会把 302 当失败（m3f9 首次真跑暴露）。
    APPCAST_HTTP="$(curl -sSL -o "$REMOTE_APPCAST" -w '%{http_code}' "$APPCAST_FEED_URL" 2>/dev/null || true)"
    case "$APPCAST_HTTP" in
      200)
        REMOTE_BUILD="$(grep -o '<sparkle:version>[0-9][0-9]*</sparkle:version>' "$REMOTE_APPCAST" | head -1 | grep -o '[0-9][0-9]*' || true)"
        if [ -n "$REMOTE_BUILD" ] && [ "$BUILD_NUMBER" -le "$REMOTE_BUILD" ]; then
          echo "error: build number $BUILD_NUMBER <= published $REMOTE_BUILD ($APPCAST_FEED_URL); Sparkle would ignore this release" >&2
          exit 1
        fi
        ;;
      404) : ;; # 首次发布：无基线
      *)
        echo "error: cannot read remote appcast (HTTP ${APPCAST_HTTP:-none}); refusing to publish" >&2
        exit 1
        ;;
    esac
    rm -f "$REMOTE_APPCAST"
    # 权威复核（任何 gh 调用之前）：前置拦截看的是「工具在位」，这里看的是「资产真产出」
    # ——3.5 段任何环节之后清单为空都不许进 gh。
    if sparkle_required && [ "${#SPARKLE_ASSETS[@]}" -eq 0 ]; then
      echo "error: 正式版 --upload 但 Sparkle 资产链未产出（见上方 warning）— 不发布" >&2
      exit 1
    fi
    NOTES="${VERSION}。

资产：
  tradewind-${VERSION}-darwin-arm64.tar.gz（整包：CLI + Tradewind.app + bin/mihomo + ui/ + NOTICE）
  ${TARBALL_NAME}.sha256（sha256 sidecar；self-update 消费）
  ${DMG_NAME}（一体化安装包：挂载后打开 DMG 里的 Tradewind 点安装）
  ${DMG_NAME}.sha256（sha256 sidecar）"
    if [ "${#SPARKLE_ASSETS[@]}" -gt 0 ]; then
      NOTES="$NOTES
  Tradewind.app.zip + appcast.xml（app 自动更新；EdDSA 签名单条目快照）"
    fi
    NOTES="$NOTES

升级：\`tradewind version --check\` → \`tradewind self-update\`（CLI）；\`self-update --core\` 升级内核（失败自动回滚）。"
    REPO_SLUG="chaojimaimi/tradewind"
    ASSETS=("$TARBALL" "$SIDECAR" ${SPARKLE_ASSETS[@]+"${SPARKLE_ASSETS[@]}"} ${DMG_ASSETS[@]+"${DMG_ASSETS[@]}"})
    ASSET_NAMES=()
    for a in "${ASSETS[@]}"; do ASSET_NAMES+=("$(basename "$a")"); done
    PUBLISH_NEEDED=0
    PROBE_OUT="$(remote_release_probe)" || exit 1 # 探测失败以 gh 原始错误中止，不得被读成「远端无」
    read -r REL_ID REL_STATE <<<"$PROBE_OUT"
    CREATE_FLAGS=(--repo "$REPO_SLUG" --title "Tradewind $VERSION" --draft --verify-tag)
    if [ "$PRE" -eq 1 ]; then
      CREATE_FLAGS+=(--prerelease) # 观察期小版本；Go 两级过滤（F12）保证 --pre 不推普通 CLI 用户
    fi
    if [ -z "$REL_ID" ]; then
      echo "==> gh release create $VERSION (draft → 资产核验后发布；$([ "$PRE" -eq 1 ] && echo 'prerelease（--pre）' || echo '正式版'))"
      gh release create "$VERSION" "${ASSETS[@]}" "${CREATE_FLAGS[@]}" --notes "$NOTES"
      PUBLISH_NEEDED=1
    elif [ "$REL_STATE" = "draft" ]; then
      # 草稿=上次 create 中途失败的残留（gh 先建草稿再逐资产上传，全成才发布）。不按
      # tag 补传：gh 对草稿按 tag 解析的行为未经验证，删除重建只走已证路径（评审 P2）。
      echo "==> deleting stale draft release for $VERSION (id $REL_ID) before recreating"
      gh api -X DELETE "repos/$REPO_SLUG/releases/$REL_ID"
      gh release create "$VERSION" "${ASSETS[@]}" "${CREATE_FLAGS[@]}" --notes "$NOTES"
      PUBLISH_NEEDED=1
    else
      echo "==> release $VERSION already published; uploading assets (--clobber)"
      gh release upload "$VERSION" "${ASSETS[@]}" --repo "$REPO_SLUG" --clobber
    fi
    REL_ID="$(remote_release_id)" || exit 1
    [ -n "$REL_ID" ] || { echo "error: cannot resolve release id for $VERSION after upload — not published" >&2; exit 1; }
    verify_remote_assets "$REL_ID" || exit 1
    if [ "$PUBLISH_NEEDED" -eq 1 ]; then publish_release "$REL_ID" || exit 1; fi
    verify_published "$REL_ID" || exit 1
  fi

  # --- 5. 本机换装（--no-deploy 跳过；两坑铁律：rm+cp 新 inode、kickstart 无 -k）----
  if [ "$NO_DEPLOY" -eq 1 ]; then
    echo "==> --no-deploy: skip daemon swap (本机保持旧版；可立即 tradewind version --check 验证远端可见)"
    exit 0
  fi

  echo "==> deploy: stop → atomic swap → kickstart → health probe"
  tradewind stop || true
  # 批⑫ E1：安装路径不硬编码——resolve_install_path（PATH → LaunchAgent plist）。
  INSTALL_PATH="$(resolve_install_path)"
  if [ -z "$INSTALL_PATH" ]; then
    echo "error: cannot resolve installed tradewind path (not on PATH, no LaunchAgent plist); deploy skipped" >&2
    exit 1
  fi
  # 相邻 tmp + rename 原子换装（同目录 rename；严禁 cp 原地覆写运行中二进制——SIGKILL 137）。
  # 失败时旧文件原样（tmp 清理），不再有「旧文件已 rm、新文件没到」的窗口。
  if ! atomic_swap "$REPO_ROOT/dist/tradewind" "$INSTALL_PATH"; then
    echo "error: atomic swap to $INSTALL_PATH failed; old binary untouched" >&2
    exit 1
  fi
  # 换装后版本自证（防拷错产物）
  INSTALLED_VER="$("$INSTALL_PATH" version | head -1 | awk '{print $2}')"
  if [ "$INSTALLED_VER" != "$VERSION" ]; then
    echo "error: installed binary reports $INSTALLED_VER, want $VERSION" >&2
    exit 1
  fi
  # kickstart 仅当 agent 已加载；未加载只警告并跳过（CLI 换装已完成）。无 -k
  # （对 wrapper 模式 -k 是 no-op）
  if launchctl print "gui/$(id -u)/$LAUNCH_AGENT_LABEL" > /dev/null 2>&1; then
    launchctl kickstart "gui/$(id -u)/$LAUNCH_AGENT_LABEL"
  else
    echo "warning: LaunchAgent $LAUNCH_AGENT_LABEL not loaded; core not restarted (run autostart on / tradewind start)"
  fi
  # health 探测（批⑫ E2）：必须断言 core.running && pid>0——status 的退出码在
  # desired=stopped 时也是 0（刚 stop 过），换装后首帧 stopped 会假绿。
  echo "==> health probe"
  probe=0
  while [ "$probe" -lt 30 ]; do
    if "$INSTALL_PATH" status --json 2>/dev/null | core_is_running; then
      echo "==> deployed $VERSION; core healthy"
      break
    fi
    probe=$((probe + 1))
    if [ "$probe" -ge 30 ]; then
      echo "error: core did not become running within 30s (check launchd.err.log)" >&2
      exit 1
    fi
    sleep 1
  done
  # app 重启（批⑪ E1：build.sh 默认不再杀进程——部署段自己按本次 dist bundle 的可执行
  # 路径收旧壳，再 open 新产物。TERM → 等 3s → 仍活则 KILL；pgrep -f 只匹配本 bundle
  # 路径，绝不扩大到按进程名全杀。ERE 局限与取舍登记见 apps/menubar/build.sh 同款注释）
  APP_BIN="$REPO_ROOT/apps/menubar/dist/Tradewind.app/Contents/MacOS/Tradewind"
  for pid in $(pgrep -f -- "^$APP_BIN" || true); do
    kill -TERM "$pid" 2>/dev/null || true
  done
  sleep 3
  for pid in $(pgrep -f -- "^$APP_BIN" || true); do
    kill -KILL "$pid" 2>/dev/null || true
  done
  open "$REPO_ROOT/apps/menubar/dist/Tradewind.app"
  echo "==> release $VERSION done (tarball+sidecar+dmg+dmg.sha256 in dist/)"
}

# 仅 $0 直跑时执行 main（source 供 golden 测试直接调用 generate_appcast，
# batch5 §3.3"XML 组装抽为可独立调用的函数"）
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  main "$@"
fi
