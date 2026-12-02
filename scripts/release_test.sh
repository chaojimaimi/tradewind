#!/bin/bash
# release.sh 测试（batch5 §5；batch6b plan §4.7 验签自检扩展；batch7-plan §4.2 DMG
# 资产断言）：bash -n 语法门禁 + generate_appcast golden（占位签名）+ DRY_RUN 干跑
# 断言（无 --prerelease 默认 / 资产清单含 tarball+sidecar+dmg+dmg.sha256，Sparkle
# 工具在位时追加 zip+appcast / --upload 显式语义保持）+ Sparkle 链沙盒真跑（stub
# build/mihomo/git/hdiutil/security + 伪 sign_update/edpubkey 注入）：happy path 恰好
# "签名一次 + --verify 一次"且顺序正确，且恒产出 dmg+dmg.sha256；推导公钥≠内嵌公钥 /
# edpubkey 失败 → 签名前拦截（sign_update 零调用）；--verify 失败 → appcast 前拦截
# （无 appcast、资产清单不出现 zip+appcast）。
# 批⑨ P1-5 上传段扩展：伪 gh（GH_LOG 调用日志 + GH_FAKE 伪远端状态目录；--jq 一律经
# 真 jq 求值）沙盒 --upload --no-deploy 全链——正式版缺 Sparkle 资产链构建前拦截（零 gh
# 调用、零构建产物）/ --pre 放行 / create 草稿→逐资产核验→发布→终态复核 / 残留草稿
# 删除重建（绝不 release upload）/ GH_FAKE_DROP 模拟上传丢件 → 缺资产不发布 / 已发布
# 补传 + Latest 终态复核。jq 缺失 → 整段 gh 测试 SKIP（伪 gh 的 --jq 依赖真 jq）；
# 批⑪ E6 起 GATE_STRICT=1 可把该 SKIP 升级为 fail（防 m3f5 两次事故的防线被环境缺
# 依赖静默拆掉），默认 0 维持 SKIP + 末行明示「1 section skipped」（不再裸 ALL PASS）。
# 真私钥/真网络/真 deploy/真 gh 零接触：密钥全用临时占位（内容不被读取），HOME 指向
# mktemp 临时目录，--no-deploy 收尾。
# 用法：bash scripts/release_test.sh
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
SCRIPT="$HERE/release.sh"
GOLDEN="$HERE/testdata/appcast-golden.xml"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
fail() { echo "FAIL: $1" >&2; exit 1; }
pass() { echo "PASS: $1"; }
# 批⑪ E6：GATE_STRICT=1 时缺 jq 不再 SKIP 而是 fail（默认 0=SKIP 并在末行计数明示）
GATE_STRICT="${GATE_STRICT:-0}"
SKIPPED=0

# —— Sparkle 链沙盒（4b/5/6/7 共用）：以 stub 复刻 repo 形态，令 release.sh 真跑
# Sparkle 链段本身（zip→推导比对→签名→--verify→appcast）与 DMG 资产段（batch7：
# staging→身份探测→hdiutil→sidecar）。swift build/deploy/gh 绝不进测试：build 产物
# 与数据目录全用 stub；PATH 前置的 fakebin 含 git stub（BUILD_NUMBER=42，与断言无关）
# 与 hdiutil/security stub（不真打 DMG 卷、恒无签名身份——release.sh 走"缺身份→警告
# 跳过 DMG 签名"降级路径，行为确定）。沙盒都在 $TMP 下，由单一 trap 清理。
make_sandbox() {
  local s="$1"
  mkdir -p "$s/scripts" "$s/apps/menubar" "$s/fakebin" \
    "$s/home/.sparkle" "$s/data/bin" "$s/data/ui" "$s/log" "$s/third_party"
  cp "$SCRIPT" "$s/scripts/release.sh"
  # 批⑫ E10：release.sh 从仓内 third_party/ 拷许可证 → 沙盒同样落位。
  cp "$HERE/../third_party/mihomo-GPL-3.0.txt" \
     "$HERE/../third_party/metacubexd-LICENSE.txt" "$s/third_party/"
  cat > "$s/scripts/build.sh" <<EOF
#!/bin/sh
set -eu
mkdir -p "$s/dist"
: > "$s/dist/tradewind"
chmod +x "$s/dist/tradewind"
EOF
  cat > "$s/apps/menubar/build.sh" <<EOF
#!/bin/sh
set -eu
mkdir -p "$s/apps/menubar/dist/Tradewind.app/Contents/MacOS"
EOF
  cat > "$s/fakebin/hdiutil" <<'EOF'
#!/bin/sh
# 伪 hdiutil：识别 -o 后随的输出路径并落空文件（沙盒不真打 DMG 卷）
out=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-o" ]; then out="$a"; fi
  prev="$a"
done
if [ -n "$out" ]; then : > "$out"; fi
exit 0
EOF
  cat > "$s/fakebin/security" <<'EOF'
#!/bin/sh
# 伪 security：恒无可用签名身份（空清单+非零退出）→ release.sh 走"缺身份→
# 警告跳过 DMG 签名"降级路径（DMG 照常产出）
exit 1
EOF
  cat > "$s/fakebin/curl" <<'EOF'
#!/bin/sh
# 伪 curl（批⑫ E4）：默认 404=首次发布（无基线）；CURL_STUB_HTTP/CURL_STUB_BODY
# 覆盖响应码与 -o 落盘内容（200 臂验 build 单调）。
out=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-o" ]; then out="$a"; fi
  prev="$a"
done
if [ -n "$out" ]; then printf '%s' "${CURL_STUB_BODY:-}" > "$out"; fi
printf '%s' "${CURL_STUB_HTTP:-404}"
EOF
  cat > "$s/fakebin/gh" <<'GHEOF'
#!/bin/sh
# 伪 gh（批⑨ P1-5）：GH_LOG 逐行记录调用（子命令+关键参数）；GH_FAKE 充当远端状态
# 目录——releases/<id> 一行 tag=<tag> draft=<0|1> pre=<0|1>、releases/<id>.assets 每行
# 一个资产名、latest 文件=Latest tag；GH_FAKE_DROP=建草稿/补传时丢弃的资产名（空格
# 分隔，可空）。只建模 release.sh 实际使用的已证路径（R12）：gh api 对列表/按 id/
# latest 的 GET、PATCH（draft=false、make_latest=true）、DELETE，与 release create
# （--draft）/upload（--clobber，且绝不按 tag 传草稿——gh 对草稿的 tag 解析未经验证）。
# --jq 一律经真 jq -r 求值：release.sh 的 jq 表达式在伪远端数据上得到真求值；未知
# 子命令/路径/参数 → stderr 报 fake gh: unsupported ... 并 exit 2（测试变红，绝不假成功）。
set -eu
LOG="${GH_LOG:-/dev/null}"
FAKE="${GH_FAKE:?fake gh: GH_FAKE required}"
DROP="${GH_FAKE_DROP:-}"

log_line() {
  printf '%s\n' "$*" >> "$LOG"
}

# drop_asset <name>：命中 GH_FAKE_DROP → 退出码 0（该资产被远端丢弃）
drop_asset() {
  for w in $DROP; do
    if [ "$w" = "$1" ]; then return 0; fi
  done
  return 1
}

# read_rel <id>：解析 releases/<id> 到全局 R_TAG/R_DRAFT/R_PRE
R_TAG=""
R_DRAFT=0
R_PRE=0
read_rel() {
  R_TAG=""
  R_DRAFT=0
  R_PRE=0
  for kv in $(cat "$FAKE/releases/$1"); do
    case "$kv" in
      tag=*) R_TAG="${kv#tag=}" ;;
      draft=*) R_DRAFT="${kv#draft=}" ;;
      pre=*) R_PRE="${kv#pre=}" ;;
      *) echo "fake gh: corrupt release file $1" >&2; exit 2 ;;
    esac
  done
}

# append_asset <id> <name>：追加资产（去重；DROP 命中即丢弃——模拟 gh 上传中途丢件）
append_asset() {
  if drop_asset "$2"; then return 0; fi
  grep -Fxq -- "$2" "$FAKE/releases/$1.assets" || printf '%s\n' "$2" >> "$FAKE/releases/$1.assets"
}

# emit_object <id>：单个 release 的 JSON 对象（供 jq 求值）
emit_object() {
  read_rel "$1"
  aj=""
  if [ -f "$FAKE/releases/$1.assets" ]; then
    while IFS= read -r n; do
      [ -n "$n" ] || continue
      if [ -n "$aj" ]; then aj="$aj,"; fi
      aj="$aj{\"name\":\"$n\"}"
    done < "$FAKE/releases/$1.assets"
  fi
  if [ "$R_DRAFT" = "1" ]; then d=true; else d=false; fi
  if [ "$R_PRE" = "1" ]; then p=true; else p=false; fi
  printf '{"id":%s,"tag_name":"%s","draft":%s,"prerelease":%s,"assets":[%s]}' \
    "$1" "$R_TAG" "$d" "$p" "$aj"
}

# emit_list：全部 release 的 JSON 数组（按 id 数字序）
emit_list() {
  sep=""
  printf '['
  if [ -d "$FAKE/releases" ]; then
    for f in $(ls "$FAKE/releases" | sort -n); do
      case "$f" in *.assets) continue ;; *[!0-9]*) continue ;; esac
      printf '%s' "$sep"
      sep=","
      emit_object "$f"
    done
  fi
  printf ']'
}

# next_id：现有最大数字 id + 1（无=1）；删除后不复用 id
next_id() {
  max=0
  if [ -d "$FAKE/releases" ]; then
    for f in $(ls "$FAKE/releases" | sort -n); do
      case "$f" in *.assets) continue ;; *[!0-9]*) continue ;; esac
      if [ "$f" -gt "$max" ]; then max="$f"; fi
    done
  fi
  printf '%s\n' $((max + 1))
}

# find_id_by_tag <tag>：按 tag 解析 id；无 → 空串
find_id_by_tag() {
  if [ -d "$FAKE/releases" ]; then
    for f in $(ls "$FAKE/releases" | sort -n); do
      case "$f" in *.assets) continue ;; *[!0-9]*) continue ;; esac
      read_rel "$f"
      if [ "$R_TAG" = "$1" ]; then printf '%s\n' "$f"; return 0; fi
    done
  fi
  return 0
}

cmd="${1:-}"
if [ $# -gt 0 ]; then shift; fi
case "$cmd" in
  api)
    method="GET"; path=""; expr=""; params=""
    while [ $# -gt 0 ]; do
      case "$1" in
        -X) [ $# -ge 2 ] || { echo "fake gh: -X requires a value" >&2; exit 2; }; method="$2"; shift 2 ;;
        --jq) [ $# -ge 2 ] || { echo "fake gh: --jq requires a value" >&2; exit 2; }; expr="$2"; shift 2 ;;
        -F|-f) [ $# -ge 2 ] || { echo "fake gh: $1 requires a value" >&2; exit 2; }; params="$params $2"; shift 2 ;;
        -*) echo "fake gh: unsupported api flag '$1'" >&2; exit 2 ;;
        *) if [ -n "$path" ]; then echo "fake gh: unsupported extra api arg '$1'" >&2; exit 2; fi
           path="$1"; shift ;;
      esac
    done
    if [ -z "$path" ]; then echo "fake gh: api path required" >&2; exit 2; fi
    log_line "api $method $path$params"
    p="$path"
    case "$p" in *\?*) p="${p%%\?*}" ;; esac
    base="repos/chaojimaimi/tradewind/releases"
    case "$p" in
      "$base")
        if [ "$method" != "GET" ]; then echo "fake gh: unsupported $method on release list" >&2; exit 2; fi
        if [ -z "$expr" ]; then echo "fake gh: unsupported api without --jq" >&2; exit 2; fi
        emit_list | jq -r "$expr"
        ;;
      "$base/latest")
        if [ "$method" != "GET" ]; then echo "fake gh: unsupported $method on releases/latest" >&2; exit 2; fi
        if [ -z "$expr" ]; then echo "fake gh: unsupported api without --jq" >&2; exit 2; fi
        lat=""
        if [ -f "$FAKE/latest" ]; then lat="$(cat "$FAKE/latest")"; fi
        printf '{"tag_name":"%s"}' "$lat" | jq -r "$expr"
        ;;
      "$base"/*)
        id="${p#$base/}"
        case "$id" in *[!0-9]*) echo "fake gh: unsupported api path '$path'" >&2; exit 2 ;; esac
        if [ ! -f "$FAKE/releases/$id" ]; then echo "fake gh: no release id $id" >&2; exit 1; fi
        if [ "$method" = "GET" ]; then
          if [ -z "$expr" ]; then echo "fake gh: unsupported api without --jq" >&2; exit 2; fi
          emit_object "$id" | jq -r "$expr"
        elif [ "$method" = "PATCH" ]; then
          read_rel "$id"
          newdraft="$R_DRAFT"
          for kv in $params; do
            case "$kv" in
              draft=false) newdraft=0 ;;
              draft=true) newdraft=1 ;;
              make_latest=true) printf '%s\n' "$R_TAG" > "$FAKE/latest" ;;
              *) echo "fake gh: unsupported PATCH field '$kv'" >&2; exit 2 ;;
            esac
          done
          printf 'tag=%s draft=%s pre=%s\n' "$R_TAG" "$newdraft" "$R_PRE" > "$FAKE/releases/$id"
        elif [ "$method" = "DELETE" ]; then
          rm -f "$FAKE/releases/$id" "$FAKE/releases/$id.assets"
        else
          echo "fake gh: unsupported api method $method" >&2; exit 2
        fi
        ;;
      *)
        echo "fake gh: unsupported api path '$path'" >&2
        exit 2
        ;;
    esac
    ;;
  release)
    sub="${1:-}"
    if [ $# -gt 0 ]; then shift; fi
    case "$sub" in
      create)
        tag=""; flags_log=""; files=""; f_draft=0; f_pre=0; f_verify=0
        while [ $# -gt 0 ]; do
          case "$1" in
            --draft) f_draft=1; flags_log="$flags_log --draft"; shift ;;
            --verify-tag) f_verify=1; flags_log="$flags_log --verify-tag"; shift ;;
            --prerelease) f_pre=1; flags_log="$flags_log --prerelease"; shift ;;
            --repo|--title|--notes)
              if [ $# -lt 2 ]; then echo "fake gh: $1 requires a value" >&2; exit 2; fi
              shift 2 ;;
            --*) echo "fake gh: unsupported create flag '$1'" >&2; exit 2 ;;
            *) if [ -n "$tag" ]; then files="$files $1"; else tag="$1"; fi; shift ;;
          esac
        done
        if [ -z "$tag" ]; then echo "fake gh: create requires a tag" >&2; exit 2; fi
        log_line "release create $tag$flags_log"
        if [ -n "$(find_id_by_tag "$tag")" ]; then
          echo "fake gh: tag $tag already exists on the remote" >&2
          exit 1
        fi
        id="$(next_id)"
        mkdir -p "$FAKE/releases"
        printf 'tag=%s draft=%s pre=%s\n' "$tag" "$f_draft" "$f_pre" > "$FAKE/releases/$id"
        : > "$FAKE/releases/$id.assets"
        for fpath in $files; do
          append_asset "$id" "$(basename "$fpath")"
        done
        ;;
      upload)
        tag=""; files=""; clobber=0
        while [ $# -gt 0 ]; do
          case "$1" in
            --repo) [ $# -ge 2 ] || { echo "fake gh: --repo requires a value" >&2; exit 2; }; shift 2 ;;
            --clobber) clobber=1; shift ;;
            --*) echo "fake gh: unsupported upload flag '$1'" >&2; exit 2 ;;
            *) if [ -n "$tag" ]; then files="$files $1"; else tag="$1"; fi; shift ;;
          esac
        done
        if [ -z "$tag" ] || [ "$clobber" -ne 1 ]; then
          echo "fake gh: upload requires a tag and --clobber" >&2
          exit 2
        fi
        log_line "release upload $tag --clobber"
        id="$(find_id_by_tag "$tag")"
        if [ -z "$id" ]; then echo "fake gh: no release with tag $tag" >&2; exit 1; fi
        read_rel "$id"
        if [ "$R_DRAFT" = "1" ]; then
          echo "fake gh: unsupported upload to a draft release by tag (unproven gh path, R12)" >&2
          exit 2
        fi
        for fpath in $files; do
          append_asset "$id" "$(basename "$fpath")"
        done
        ;;
      *)
        echo "fake gh: unsupported release subcommand '$sub'" >&2
        exit 2
        ;;
    esac
    ;;
  *)
    echo "fake gh: unsupported subcommand '${cmd:-<none>}'" >&2
    exit 2
    ;;
esac
GHEOF
  cat > "$s/data/bin/mihomo" <<'EOF'
#!/bin/sh
echo "stub mihomo v1.19.34"
EOF
  # 批⑫ E5：sidecar 必须与 bin 匹配（release.sh 打包前校验）；不再留空文件。
  shasum -a 256 "$s/data/bin/mihomo" | awk '{print $1}' > "$s/data/bin/mihomo.sha256"
  : > "$s/data/ui/index.html"
  printf '#!/bin/sh\nif [ "${GIT_STUB_SHALLOW:-0}" = "1" ]; then echo true; else echo 42; fi\n' > "$s/fakebin/git"
  cp "$TMP/fakebin/sign_update" "$s/fakebin/sign_update"
  printf '#!/bin/sh\necho TESTEDPUBKEY\n' > "$s/fakebin/edpubkey" # EDPUBKEY_CMD stub
  printf '#!/bin/sh\necho "stub edpubkey failure" >&2\nexit 1\n' > "$s/fakebin/edpubkey-fail"
  chmod +x "$s/scripts/build.sh" "$s/apps/menubar/build.sh" "$s/data/bin/mihomo" \
    "$s/fakebin/git" "$s/fakebin/sign_update" "$s/fakebin/edpubkey" "$s/fakebin/edpubkey-fail" \
    "$s/fakebin/hdiutil" "$s/fakebin/security" "$s/fakebin/gh" "$s/fakebin/curl"
  : > "$s/home/.sparkle/tradewind.ed25519.priv" # 占位空文件：内容经 stub 间接化，绝不被读取
}

# 沙盒真跑 release.sh（--no-deploy 收尾零副作用）；$2 可覆盖 EDPUBKEY_CMD
run_chain() {
  local s="$1" edpubkey="${2:-$1/fakebin/edpubkey}"
  HOME="$s/home" \
    TRADEDWIND_HOME="$s/data" \
    SPARKLE_BIN="$s/fakebin" \
    EDDSA_PRIV="$s/home/.sparkle/tradewind.ed25519.priv" \
    EDDSA_PUB_FILE="$s/pub.txt" \
    EDPUBKEY_CMD="$edpubkey" \
    PATH="$s/fakebin:$PATH" \
    SIGN_UPDATE_LOG="$s/log/sign_update.log" \
    GIT_STUB_SHALLOW="${GIT_STUB_SHALLOW:-0}" \
    bash "$s/scripts/release.sh" v9.9.9-test --no-deploy
}

# 上传段沙盒真跑（批⑨ P1-5）：环境同 run_chain，另加伪 gh 的 GH_LOG/GH_FAKE；第 2 参
# 选 sparkle|nosparkle——nosparkle 时 SPARKLE_BIN 指向空目录（Sparkle 链三前提不成立，
# 等价「没带 Sparkle 工具」的 m3f5 跑法）；第 3 参起为追加 flag（如 --pre）。恒
# --upload --no-deploy（真 gh/真网络零接触）。
run_upload() {
  # bash 3.2 坑：同一条 local 语句里后面的变量引用不到前面刚赋值的（RHS 先整体展开），
  # 故 s/mode 与 sparkle_bin 必须分两条 local（run_chain 同款约束）
  local s="$1" mode="$2"
  shift 2
  local sparkle_bin="$s/fakebin"
  if [ "$mode" = "nosparkle" ]; then
    sparkle_bin="$s/nosparkle"
    mkdir -p "$sparkle_bin"
  fi
  HOME="$s/home" \
    TRADEDWIND_HOME="$s/data" \
    SPARKLE_BIN="$sparkle_bin" \
    EDDSA_PRIV="$s/home/.sparkle/tradewind.ed25519.priv" \
    EDDSA_PUB_FILE="$s/pub.txt" \
    EDPUBKEY_CMD="$s/fakebin/edpubkey" \
    PATH="$s/fakebin:$PATH" \
    SIGN_UPDATE_LOG="$s/log/sign_update.log" \
    GH_LOG="$s/log/gh.log" \
    GH_FAKE="$s/ghfake" \
    GIT_STUB_SHALLOW="${GIT_STUB_SHALLOW:-0}" \
    CURL_STUB_HTTP="${CURL_STUB_HTTP:-404}" \
    CURL_STUB_BODY="${CURL_STUB_BODY:-}" \
    bash "$s/scripts/release.sh" v9.9.9-test --upload --no-deploy "$@"
}

# seed_release <sandbox> <id> <tag> <draft 0|1> <pre 0|1> <资产名（空格分隔）>：
# 在伪远端预置一个 release（残留草稿/已发布补传用例的种子）；latest 文件由用例另设。
seed_release() {
  local s="$1" id="$2" tag="$3" draft="$4" pre="$5" assets="$6"
  mkdir -p "$s/ghfake/releases"
  printf 'tag=%s draft=%s pre=%s\n' "$tag" "$draft" "$pre" > "$s/ghfake/releases/$id"
  : > "$s/ghfake/releases/$id.assets"
  for a in $assets; do printf '%s\n' "$a" >> "$s/ghfake/releases/$id.assets"; done
}

# 1. 语法门禁
bash -n "$SCRIPT" || fail "bash -n release.sh"
pass "bash -n release.sh"

# 2. generate_appcast golden（source 直调函数；签名占位注入——真私钥不进测试）
# shellcheck source=/dev/null
source "$SCRIPT"
generate_appcast "v9.9.9-test" 42 "PLACEHOLDER_EDDSA_SIG" 12345 \
  "Fri, 20 Nov 2026 12:00:00 +0000" "$TMP/appcast.xml"
diff "$GOLDEN" "$TMP/appcast.xml" > /dev/null || fail "appcast golden mismatch"
# 锁点复核：enclosure 钉 tag URL（评审 P2-2）/ build 号 / 占位签名 / minimumSystemVersion
grep -q 'releases/download/v9.9.9-test/Tradewind.app.zip' "$TMP/appcast.xml" || fail "enclosure not pinned to tag URL"
grep -q '<sparkle:version>42</sparkle:version>' "$TMP/appcast.xml" || fail "sparkle:version != build number"
grep -q 'sparkle:edSignature="PLACEHOLDER_EDDSA_SIG"' "$TMP/appcast.xml" || fail "placeholder signature missing"
grep -q '<sparkle:minimumSystemVersion>13.0</sparkle:minimumSystemVersion>' "$TMP/appcast.xml" || fail "minimumSystemVersion != 13.0"
pass "generate_appcast golden + lockpoints"

# 3. DRY_RUN 默认（无 Sparkle 工具）：正式版默认（无 --prerelease）、不 upload、链跳过；
#    资产断言含 tarball+sidecar+dmg+dmg.sha256（DMG 不依赖 SPARKLE_BIN，batch7-plan §4.2）
OUT="$(HOME="$TMP/fakehome" DRY_RUN=1 bash "$SCRIPT" v9.9.9-dry)"
echo "$OUT" | grep -q "prerelease: no" || fail "default must not be prerelease (m3e1 正式版)"
echo "$OUT" | grep -q "upload: no" || fail "default must not upload (--upload 显式语义保持)"
echo "$OUT" | grep -q "Sparkle 资产链跳过" || fail "sparkle chain must be skipped without tools"
echo "$OUT" | grep -q "sparkle: missing（无 --upload，不发布）" || fail "dry run without --upload must name the real reason (not --pre)"
echo "$OUT" | grep -q "darwin-arm64.dmg " || fail "dmg must be listed without Sparkle tools (DMG 不依赖 SPARKLE_BIN)"
echo "$OUT" | grep -q "darwin-arm64.dmg.sha256" || fail "dmg sidecar must be listed without Sparkle tools"
if echo "$OUT" | grep -q "Tradewind.app.zip appcast.xml$"; then
  fail "asset list must not contain zip+appcast when tools missing"
fi
pass "DRY_RUN default: 正式版 / no upload / sparkle skipped / dmg+dmg.sha256 always"

# 4. DRY_RUN --upload + --pre + 伪 Sparkle 工具：资产清单含 zip+appcast；
#    伪 sign_update 每次调用把首个参数追加进日志（调用次数/顺序断言用），--verify 恒过
mkdir -p "$TMP/fakehome/.sparkle" "$TMP/fakebin"
touch "$TMP/fakehome/.sparkle/tradewind.ed25519.priv" # 占位空文件：干跑不读取内容
cat > "$TMP/fakebin/sign_update" <<'EOF'
#!/bin/sh
# POSIX sh 伪 sign_update：日志追加首个参数；--verify 恒过；签名调用答占位行（真私钥绝不进测试）
printf '%s\n' "$1" >> "${SIGN_UPDATE_LOG:-/dev/null}"
if [ "$1" = "--verify" ]; then
  exit 0
fi
echo 'sparkle:edSignature="DRYRUN_PLACEHOLDER_SIG" length="42"'
EOF
chmod +x "$TMP/fakebin/sign_update"
OUT="$(HOME="$TMP/fakehome" SPARKLE_BIN="$TMP/fakebin" DRY_RUN=1 bash "$SCRIPT" v9.9.9-dry --upload --pre)"
echo "$OUT" | grep -q "prerelease: yes" || fail "--pre must request prerelease"
echo "$OUT" | grep -q "upload: yes" || fail "--upload flag must show upload"
echo "$OUT" | grep -q "Tradewind.app.zip appcast.xml" || fail "asset list must contain zip+appcast"
echo "$OUT" | grep -q "darwin-arm64.dmg " || fail "asset list must contain dmg (batch7 六资产)"
echo "$OUT" | grep -q "darwin-arm64.dmg.sha256" || fail "asset list must contain dmg.sha256 (batch7 六资产)"
pass "DRY_RUN --upload --pre: prerelease / opt-in upload / zip+appcast+dmg+dmg.sha256 assets"

# 4b. Sparkle 链沙盒真跑（happy path，batch6b plan §4.7）：EDPUBKEY_CMD stub 输出与
#     内嵌 pub 文件同串 → 链走通；sign_update 恰好两次：先签名（--ed-key-file）后 --verify
S4="$(mktemp -d "$TMP/sandbox.XXXXXX")"
make_sandbox "$S4"
printf 'TESTEDPUBKEY\n' > "$S4/pub.txt"
OUT="$(run_chain "$S4")" || fail "happy path: full chain must succeed"
LOG="$S4/log/sign_update.log"
[ "$(wc -l < "$LOG" | tr -d '[:space:]')" -eq 2 ] || fail "sign_update must be called exactly twice"
[ "$(sed -n '1p' "$LOG")" = "--ed-key-file" ] || fail "first sign_update call must be the signing call (--ed-key-file)"
[ "$(sed -n '2p' "$LOG")" = "--verify" ] || fail "second sign_update call must be --verify"
[ -f "$S4/dist/Tradewind.app.zip" ] || fail "zip must be produced on happy path"
[ -f "$S4/dist/appcast.xml" ] || fail "appcast.xml must be written on happy path"
# DMG 资产段（batch7-plan §4.2）：不依赖 SPARKLE_BIN，沙盒链里恒产出 dmg+sidecar
[ -f "$S4/dist/tradewind-v9.9.9-test-darwin-arm64.dmg" ] || fail "dmg must be produced on happy path"
[ -f "$S4/dist/tradewind-v9.9.9-test-darwin-arm64.dmg.sha256" ] || fail "dmg sidecar must be produced on happy path"
# 覆盖点被改动 → 发布记录里必须看得见（沙盒里 EDPUBKEY_CMD 与 EDDSA_PUB_FILE 真被
# 改了；EDDSA_PRIV 等于沙盒 HOME 下的默认路径，不算覆盖，不得出现提示）
echo "$OUT" | grep -q "^==> note: EDPUBKEY_CMD overridden:" || fail "an overridden EDPUBKEY_CMD must be visible in the release transcript"
echo "$OUT" | grep -q "^==> note: EDDSA_PUB_FILE overridden:" || fail "an overridden EDDSA_PUB_FILE must be visible in the release transcript"
if echo "$OUT" | grep -q "EDDSA_PRIV overridden"; then
  fail "EDDSA_PRIV at its default path must not be reported as overridden"
fi
pass "Sparkle chain happy path: sign once then --verify once, appcast+dmg written; overrides visible"

# 5. 双闸·闸 1（签名前）：推导公钥 ≠ 内嵌公钥 → 拦截（sign_update 零调用；stderr 点名两份文件）
S5="$(mktemp -d "$TMP/sandbox.XXXXXX")"
make_sandbox "$S5"
printf 'MISMATCHEDPUB\n' > "$S5/pub.txt" # 与 edpubkey stub 输出（TESTEDPUBKEY）不同
if run_chain "$S5" >/dev/null 2>"$S5/err.txt"; then
  fail "key mismatch must abort the release"
fi
if [ -s "$S5/log/sign_update.log" ]; then
  fail "sign_update must not be called when keys mismatch"
fi
grep -qF "$S5/home/.sparkle/tradewind.ed25519.priv" "$S5/err.txt" || fail "stderr must name the private key path"
grep -qF "$S5/pub.txt" "$S5/err.txt" || fail "stderr must name the embedded pub file path"
pass "key mismatch: abort before signing (sign_update untouched)"

# 6. 双闸·闸 1：edpubkey 推导命令失败 → 拦截（sign_update 零调用）
S6="$(mktemp -d "$TMP/sandbox.XXXXXX")"
make_sandbox "$S6"
if run_chain "$S6" "$S6/fakebin/edpubkey-fail" >/dev/null 2>"$S6/err.txt"; then
  fail "edpubkey failure must abort the release"
fi
if [ -s "$S6/log/sign_update.log" ]; then
  fail "sign_update must not be called when derivation fails"
fi
pass "edpubkey failure: abort before signing"

# 7. 双闸·闸 2（签名后）：sign_update --verify 失败 → 拦截（无 appcast；stdout 不列 zip+appcast 资产）
S7="$(mktemp -d "$TMP/sandbox.XXXXXX")"
make_sandbox "$S7"
cat > "$S7/fakebin/sign_update" <<'EOF'
#!/bin/sh
printf '%s\n' "$1" >> "${SIGN_UPDATE_LOG:-/dev/null}"
if [ "$1" = "--verify" ]; then
  exit 1
fi
echo 'sparkle:edSignature="DRYRUN_PLACEHOLDER_SIG" length="42"'
EOF
chmod +x "$S7/fakebin/sign_update"
printf 'TESTEDPUBKEY\n' > "$S7/pub.txt"
if OUT="$(run_chain "$S7" 2>"$S7/err.txt")"; then
  fail "--verify failure must abort the release"
fi
if [ -f "$S7/dist/appcast.xml" ]; then
  fail "appcast.xml must not be written when --verify fails"
fi
# 签名已经发生（zip 在），appcast 一步不得开始
[ -f "$S7/dist/Tradewind.app.zip" ] || fail "zip must exist by the time --verify runs"
if echo "$OUT" | grep -q "^==> appcast.xml"; then
  fail "the appcast step must not start when --verify fails"
fi
LOG="$S7/log/sign_update.log"
[ "$(sed -n '2p' "$LOG" 2>/dev/null)" = "--verify" ] || fail "abort must happen at the --verify stage"
pass "--verify failure: abort before appcast"

# —— 批⑨ P1-5 上传段（T14-T19）：伪 gh 沙盒，每条独立 sandbox ——
# 断言基准：伪远端 6 资产全集（tarball/tarball.sha256/dmg/dmg.sha256/zip/appcast）。
# 伪 gh 的 --jq 依赖真 jq：缺失则整段 SKIP 而非 fail。
if command -v jq > /dev/null 2>&1; then
  cat > "$TMP/assets6.expected" <<'EOF'
Tradewind.app.zip
appcast.xml
tradewind-v9.9.9-test-darwin-arm64.dmg
tradewind-v9.9.9-test-darwin-arm64.dmg.sha256
tradewind-v9.9.9-test-darwin-arm64.tar.gz
tradewind-v9.9.9-test-darwin-arm64.tar.gz.sha256
EOF

  # 8. T14 正式版 --upload 缺 Sparkle 工具 → 构建前拦截：退出非 0、零 gh 调用、零构建
  #    产物、stderr 点名 Sparkle；DRY_RUN 同组合 → exit 1（干跑=真预检）并标注将中止
  S="$(mktemp -d "$TMP/sandbox.XXXXXX")"
  make_sandbox "$S"
  if run_upload "$S" nosparkle > "$S/out.txt" 2> "$S/err.txt"; then
    fail "T14: formal --upload without Sparkle tools must be rejected"
  fi
  if [ -s "$S/log/gh.log" ]; then
    fail "T14: rejection must happen before any gh call (GH_LOG must be empty)"
  fi
  if [ -e "$S/dist/tradewind" ]; then
    fail "T14: rejection must happen before the build step"
  fi
  grep -q "Sparkle" "$S/err.txt" || fail "T14: stderr must mention Sparkle"
  if HOME="$S/home" SPARKLE_BIN="$S/nosparkle" DRY_RUN=1 \
    bash "$S/scripts/release.sh" v9.9.9-test --upload > "$S/dry.out" 2> "$S/dry.err"; then
    fail "T14: DRY_RUN with the same combo must exit 1"
  fi
  grep -q "sparkle: missing（正式版 --upload 将在此中止）" "$S/dry.out" \
    || fail "T14: DRY_RUN must mark sparkle missing as fatal"
  pass "T14: formal --upload w/o Sparkle tools rejected before build (zero gh calls); DRY_RUN exits 1"

  # 9. T15 --pre --upload 缺 Sparkle 工具 → 放行全链；gh 调用恰为 create(--draft
  #    --verify-tag --prerelease) → PATCH draft=false（无 make_latest、无 releases/latest、
  #    无 upload/DELETE）；DRY_RUN 同组合放行并标注 --pre 放行
  S="$(mktemp -d "$TMP/sandbox.XXXXXX")"
  make_sandbox "$S"
  if ! run_upload "$S" nosparkle --pre > "$S/out.txt" 2> "$S/err.txt"; then
    fail "T15: --pre --upload without Sparkle tools must pass"
  fi
  LOG="$S/log/gh.log"
  [ "$(grep -c '^release create v9.9.9-test --draft --verify-tag --prerelease$' "$LOG")" -eq 1 ] \
    || fail "T15: expected exactly one 'release create --draft --verify-tag --prerelease'"
  [ "$(grep -cE '^api PATCH repos/chaojimaimi/tradewind/releases/[0-9]+ draft=false$' "$LOG")" -eq 1 ] \
    || fail "T15: expected exactly one 'api PATCH ... draft=false'"
  if grep -q 'make_latest' "$LOG"; then fail "T15: --pre must not send make_latest"; fi
  if grep -q 'releases/latest' "$LOG"; then fail "T15: --pre must not query releases/latest"; fi
  if grep -q 'release upload' "$LOG"; then fail "T15: fresh create path must not upload"; fi
  if grep -q 'api DELETE' "$LOG"; then fail "T15: fresh create path must not delete"; fi
  grep -q 'draft=0 pre=1' "$S/ghfake/releases/1" \
    || fail "T15: fake remote release must end published+prerelease"
  if ! HOME="$S/home" SPARKLE_BIN="$S/nosparkle" DRY_RUN=1 \
    bash "$S/scripts/release.sh" v9.9.9-test --upload --pre > "$S/dry.out" 2>/dev/null; then
    fail "T15: DRY_RUN --upload --pre must pass"
  fi
  grep -q "sparkle: missing（--pre 放行" "$S/dry.out" \
    || fail "T15: DRY_RUN must mark sparkle missing as allowed for --pre"
  pass "T15: --pre --upload w/o tools passes; create(--draft --verify-tag --prerelease) then PATCH draft=false only"

  # 10. T16 正式版全链（Sparkle 工具齐）：create(--draft --verify-tag，无 --prerelease)
  #     → 资产核验 → PATCH draft=false make_latest=true → 终态核验 → releases/latest；
  #     伪远端终态：6 资产齐、draft=0、latest=v9.9.9-test；DRY_RUN 标注 sparkle: ready
  S="$(mktemp -d "$TMP/sandbox.XXXXXX")"
  make_sandbox "$S"
  printf 'TESTEDPUBKEY\n' > "$S/pub.txt"
  if ! run_upload "$S" sparkle > "$S/out.txt" 2> "$S/err.txt"; then
    fail "T16: formal full chain must succeed"
  fi
  cat > "$S/expected.log" <<'EOF'
api GET repos/chaojimaimi/tradewind/releases?per_page=100
release create v9.9.9-test --draft --verify-tag
api GET repos/chaojimaimi/tradewind/releases?per_page=100
api GET repos/chaojimaimi/tradewind/releases/1
api PATCH repos/chaojimaimi/tradewind/releases/1 draft=false make_latest=true
api GET repos/chaojimaimi/tradewind/releases/1
api GET repos/chaojimaimi/tradewind/releases/latest
EOF
  diff "$S/expected.log" "$S/log/gh.log" > /dev/null || fail "T16: gh call sequence mismatch"
  grep -q 'tag=v9.9.9-test draft=0 pre=0' "$S/ghfake/releases/1" \
    || fail "T16: fake remote release must end published, non-prerelease"
  [ "$(cat "$S/ghfake/latest")" = "v9.9.9-test" ] || fail "T16: fake remote latest must be the new tag"
  LC_ALL=C sort "$S/ghfake/releases/1.assets" > "$S/assets.sorted"
  diff "$TMP/assets6.expected" "$S/assets.sorted" > /dev/null || fail "T16: fake remote must hold all 6 assets"
  if ! HOME="$S/home" SPARKLE_BIN="$S/fakebin" EDDSA_PRIV="$S/home/.sparkle/tradewind.ed25519.priv" \
    DRY_RUN=1 bash "$S/scripts/release.sh" v9.9.9-test --upload > "$S/dry.out" 2>/dev/null; then
    fail "T16: DRY_RUN with Sparkle tools must pass"
  fi
  grep -q "sparkle: ready" "$S/dry.out" || fail "T16: DRY_RUN must report sparkle ready"
  pass "T16: formal full chain: draft -> verify assets -> publish(make_latest) -> verify Latest; 6 assets"

  # 11. T17 预置残留草稿（id 7，仅 tarball 一件）→ DELETE 7 紧随 create 重建；全程
  #     不得出现 release upload；终态 draft=0、6 资产齐
  S="$(mktemp -d "$TMP/sandbox.XXXXXX")"
  make_sandbox "$S"
  printf 'TESTEDPUBKEY\n' > "$S/pub.txt"
  seed_release "$S" 7 v9.9.9-test 1 0 "tradewind-v9.9.9-test-darwin-arm64.tar.gz"
  if ! run_upload "$S" sparkle > "$S/out.txt" 2> "$S/err.txt"; then
    fail "T17: stale-draft recreate path must succeed"
  fi
  LOG="$S/log/gh.log"
  grep -q '^api DELETE repos/chaojimaimi/tradewind/releases/7$' "$LOG" \
    || fail "T17: log must contain the DELETE of stale draft id 7"
  NXT="$(grep -A1 '^api DELETE repos/chaojimaimi/tradewind/releases/7$' "$LOG" | sed -n '2p' | cut -d: -f2-)"
  [ "$NXT" = "release create v9.9.9-test --draft --verify-tag" ] \
    || fail "T17: DELETE must be immediately followed by draft recreate"
  if grep -q 'release upload' "$LOG"; then fail "T17: recreate path must never use release upload"; fi
  if [ -e "$S/ghfake/releases/7" ] || [ -e "$S/ghfake/releases/7.assets" ]; then
    fail "T17: stale draft id 7 must be deleted"
  fi
  grep -q 'tag=v9.9.9-test draft=0 pre=0' "$S/ghfake/releases/1" \
    || fail "T17: recreated release must end published"
  [ "$(cat "$S/ghfake/latest")" = "v9.9.9-test" ] || fail "T17: latest must be the new tag"
  LC_ALL=C sort "$S/ghfake/releases/1.assets" > "$S/assets.sorted"
  diff "$TMP/assets6.expected" "$S/assets.sorted" > /dev/null || fail "T17: recreated release must hold all 6 assets"
  pass "T17: stale draft deleted and recreated as draft, assets verified, then published"

  # 12. T18 GH_FAKE_DROP=appcast.xml（模拟 gh 上传中途丢件）→ 资产核验点名缺失 →
  #     不发布：退出非 0、日志无 PATCH/DELETE、伪远端仍是 draft、stderr 点名 appcast.xml
  S="$(mktemp -d "$TMP/sandbox.XXXXXX")"
  make_sandbox "$S"
  printf 'TESTEDPUBKEY\n' > "$S/pub.txt"
  if GH_FAKE_DROP=appcast.xml run_upload "$S" sparkle > "$S/out.txt" 2> "$S/err.txt"; then
    fail "T18: missing remote asset must fail the release"
  fi
  LOG="$S/log/gh.log"
  if grep -q 'api PATCH' "$LOG"; then fail "T18: must not publish when an asset is missing"; fi
  if grep -q 'api DELETE' "$LOG"; then fail "T18: must not delete when an asset is missing"; fi
  grep -q 'draft=1' "$S/ghfake/releases/1" || fail "T18: fake remote must still be a draft"
  grep -q 'missing asset appcast.xml' "$S/err.txt" \
    || fail "T18: stderr must name the missing asset appcast.xml"
  pass "T18: dropped appcast.xml -> verify fails, release stays draft, nothing published"

  # 13. T19 预置已发布 release（draft=0，latest=旧 tag，仅 tarball 两件）→ 已发布补传
  #     路径：release upload --clobber 起步（无 create/DELETE/PATCH）→ 补传后核资产
  #     通过 → latest≠VERSION → 退出非 0 并提示 gh release edit --latest；
  #     latest 已对时的变体 → exit 0（幂等补传）
  S="$(mktemp -d "$TMP/sandbox.XXXXXX")"
  make_sandbox "$S"
  printf 'TESTEDPUBKEY\n' > "$S/pub.txt"
  seed_release "$S" 9 v9.9.9-test 0 0 \
    "tradewind-v9.9.9-test-darwin-arm64.tar.gz tradewind-v9.9.9-test-darwin-arm64.tar.gz.sha256"
  printf 'v0.0.0-old\n' > "$S/ghfake/latest"
  if run_upload "$S" sparkle > "$S/out.txt" 2> "$S/err.txt"; then
    fail "T19: stale Latest must fail the final verification"
  fi
  LOG="$S/log/gh.log"
  [ "$(sed -n '2p' "$LOG")" = "release upload v9.9.9-test --clobber" ] \
    || fail "T19: published path must start with release upload --clobber"
  if grep -q 'release create' "$LOG"; then fail "T19: published path must not create"; fi
  if grep -q 'api DELETE' "$LOG"; then fail "T19: published path must not delete"; fi
  if grep -q 'api PATCH' "$LOG"; then fail "T19: published path must not patch"; fi
  grep -q 'gh release edit v9.9.9-test --latest' "$S/err.txt" \
    || fail "T19: stderr must suggest gh release edit --latest"
  LC_ALL=C sort "$S/ghfake/releases/9.assets" > "$S/assets.sorted"
  diff "$TMP/assets6.expected" "$S/assets.sorted" > /dev/null \
    || fail "T19: re-upload must complete the 6-asset set"
  # 变体：latest 已等于本 tag → 同路径 exit 0
  S="$(mktemp -d "$TMP/sandbox.XXXXXX")"
  make_sandbox "$S"
  printf 'TESTEDPUBKEY\n' > "$S/pub.txt"
  seed_release "$S" 9 v9.9.9-test 0 0 \
    "tradewind-v9.9.9-test-darwin-arm64.tar.gz tradewind-v9.9.9-test-darwin-arm64.tar.gz.sha256"
  printf 'v9.9.9-test\n' > "$S/ghfake/latest"
  if ! run_upload "$S" sparkle > "$S/out.txt" 2> "$S/err.txt"; then
    fail "T19: idempotent re-upload with correct Latest must succeed"
  fi
  if grep -Eq 'release create|api DELETE|api PATCH' "$S/log/gh.log"; then
    fail "T19: variant must not create/delete/patch"
  fi
  LC_ALL=C sort "$S/ghfake/releases/9.assets" > "$S/assets.sorted"
  diff "$TMP/assets6.expected" "$S/assets.sorted" > /dev/null \
    || fail "T19: variant must keep the 6-asset set"
  pass "T19: published re-upload completes assets; stale Latest fails with edit hint; correct Latest passes"

else
  if [ "$GATE_STRICT" = "1" ]; then
    fail "GATE_STRICT=1: jq missing — T14-T19 gh 上传链（m3f5 两次事故的防线）不得静默跳过，请安装 jq 后重跑"
  fi
  SKIPPED=1
  echo "SKIP: T14-T19 gh 上传链测试 (jq missing)"
fi

# —— 批⑫ E1/E2/E4/E5/E8/E10：部署 helper / 版本白名单 / build 单调 / 打包校验 / 许可证 ——
# helper 单测：source release.sh（main 不跑）后直调纯函数。
H="$(mktemp -d "$TMP/helper.XXXXXX")"
mkdir -p "$H/bin" "$H/home/Library/LaunchAgents"
printf '#!/bin/sh\nexit 0\n' > "$H/bin/tradewind"
chmod +x "$H/bin/tradewind"
got="$(HOME="$H/home" PATH="$H/bin:/usr/bin:/bin" bash -c 'source "$1"; resolve_install_path' _ "$SCRIPT")"
[ "$got" = "$H/bin/tradewind" ] || fail "E1: resolve_install_path PATH arm = $got"
cat > "$H/home/Library/LaunchAgents/io.github.chaojimaimi.tradewind.agent.plist" <<'PLEOF'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>ProgramArguments</key><array><string>/opt/custom/bin/tradewind</string></array></dict></plist>
PLEOF
got="$(HOME="$H/home" PATH="/usr/bin:/bin" bash -c 'source "$1"; resolve_install_path' _ "$SCRIPT")"
[ "$got" = "/opt/custom/bin/tradewind" ] || fail "E1: resolve_install_path plist arm = $got"
got="$(HOME="$H/nohome" PATH="/usr/bin:/bin" bash -c 'source "$1"; resolve_install_path' _ "$SCRIPT")"
[ -z "$got" ] || fail "E1: resolve_install_path empty arm = $got"
pass "E1: resolve_install_path PATH/plist/empty 三臂"

printf 'new' > "$H/newbin"
printf 'old' > "$H/dest"
bash -c 'source "$1"; atomic_swap "$2" "$3"' _ "$SCRIPT" "$H/newbin" "$H/dest"
[ "$(cat "$H/dest")" = "new" ] || fail "E1: atomic_swap must replace dest"
if bash -c 'source "$1"; atomic_swap "$2" "$3"' _ "$SCRIPT" "$H/newbin" "$H/missing/dest"; then
  fail "E1: atomic_swap must fail when dest parent missing"
fi
pass "E1: atomic_swap 成功/失败"

if ! echo '{"core":{"running":true,"pid":7}}' \
    | bash -c 'source "$1"; core_is_running' _ "$SCRIPT"; then
  fail "E2: core_is_running must accept running+pid"
fi
if echo '{"core":{"running":false,"pid":0}}' \
    | bash -c 'source "$1"; core_is_running' _ "$SCRIPT"; then
  fail "E2: core_is_running must reject stopped"
fi
if echo '{"core":{"running":true,"pid":0}}' \
    | bash -c 'source "$1"; core_is_running' _ "$SCRIPT"; then
  fail "E2: core_is_running must reject pid=0"
fi
pass "E2: core_is_running 三臂（stopped/pid=0 不再假绿）"

B="$(mktemp -d "$TMP/ver.XXXXXX")"
for bad in 'v0/../../x' 'v1.2.3&x' 'v1.2'; do
  if HOME="$B" TRADEDWIND_HOME="$B/data" PATH="/usr/bin:/bin" \
      bash "$SCRIPT" "$bad" --no-deploy > "$B/out" 2>&1; then
    fail "E8: version '$bad' must be rejected"
  fi
  grep -q 'version must look like' "$B/out" || fail "E8: version '$bad' missing message"
done
[ ! -e "$B/dist" ] || fail "E8: rejected version must not create dist"
pass "E8: 版本白名单拒绝 / .. XML 元字符（exit 2 无副作用）"

[ -f "$S4/dist/pkg-v9.9.9-test/third_party/mihomo-GPL-3.0.txt" ] \
  || fail "E10: GPL text not staged"
[ -f "$S4/dist/pkg-v9.9.9-test/third_party/metacubexd-LICENSE.txt" ] \
  || fail "E10: metacubexd license not staged"
pass "E10: third_party 许可证随 staging 打包"

S9="$(mktemp -d "$TMP/sandbox.XXXXXX")"
make_sandbox "$S9"
printf '%064d\n' 0 > "$S9/data/bin/mihomo.sha256"
if run_chain "$S9" > "$S9/out" 2>&1; then
  fail "E5: mismatched sidecar must fail packaging"
fi
grep -q 'does not match its sidecar' "$S9/out" || fail "E5: missing mismatch message"
pass "E5: sidecar/bin 不匹配 → 打包前拒绝"

S10="$(mktemp -d "$TMP/sandbox.XXXXXX")"
make_sandbox "$S10"
printf 'TESTEDPUBKEY\n' > "$S10/pub.txt"
# m3f9 首次真跑暴露：latest/download 是 302，curl 必须 -L 跟随（静态锁防回退）。
grep -q 'curl -sSL' "$SCRIPT" || fail "E4: remote appcast curl must follow redirects (-L)"
if CURL_STUB_HTTP=200 CURL_STUB_BODY='<sparkle:version>43</sparkle:version>' \
    run_upload "$S10" sparkle > "$S10/out" 2>&1; then
  fail "E4: local build 42 must be rejected against published 43"
fi
grep -q 'build number 42 <= published 43' "$S10/out" || fail "E4: missing monotonic error"
if [ -s "$S10/log/gh.log" ]; then
  fail "E4: monotonic check must abort before any gh call"
fi
pass "E4: 线上 appcast 43 > 本地 42 → 拒绝且 gh 零调用"

S11="$(mktemp -d "$TMP/sandbox.XXXXXX")"
make_sandbox "$S11"
if GIT_STUB_SHALLOW=1 run_chain "$S11" > "$S11/out" 2>&1; then
  fail "E4: shallow clone must be rejected before build"
fi
grep -q 'shallow clone' "$S11/out" || fail "E4: missing shallow-clone message"
pass "E4: 浅克隆拒绝（build 号不单调）"

if [ "$SKIPPED" -eq 1 ]; then
  echo "ALL PASS (release.sh tests; 1 section skipped)"
else
  echo "ALL PASS (release.sh tests)"
fi
