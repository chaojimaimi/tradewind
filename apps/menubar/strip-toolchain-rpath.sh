#!/bin/bash
# strip-toolchain-rpath.sh（批⑯ B1）：删除构建机 Xcode 工具链注入的 LC_RPATH 条目。
#
# WHY：swift build 给产物注入指向构建机 Xcode 工具链的 LC_RPATH——用户机没有该路径；
# dyld 要逐项试到 @executable_path/../Frameworks 才解析到 Sparkle，XProtect 每次扫描
# 还会记一条 failed on rPathCmd。壳的 Swift 运行库全是 /usr/lib/swift 绝对路径，删之安全。
#
# 用法：strip-toolchain-rpath.sh <mach-o> <frameworks_dir>
# 两道闸（任一触发即 exit 1，调用方 build.sh 中止构建）：
#   闸一：删除后重列仍有工具链条目 = 删除未生效，不许往下走；
#   闸二：每个 @rpath/ 依赖必须能在 frameworks_dir 里找到对应文件——防「只在构建机
#        能跑」的产物出厂（未来 Swift 工具链若开始经 rpath 引用 compat 库而缺文件）。
set -euo pipefail

[ $# -eq 2 ] || { echo "usage: $0 <mach-o> <frameworks_dir>" >&2; exit 2; }
BIN="$1"
FW_DIR="$2"
[ -f "$BIN" ] || { echo "strip-toolchain-rpath: mach-o not found: $BIN" >&2; exit 2; }
[ -d "$FW_DIR" ] || { echo "strip-toolchain-rpath: frameworks dir not found: $FW_DIR" >&2; exit 2; }

# 1) 列出全部 LC_RPATH 的 path：`cmd LC_RPATH` 之后首个 path 行，取 `path ` 之后到
#    ` (offset N)` 之前的整段。WHY 按 `(offset` 截取而非取第二列（评审 P3）：Xcode 安装
#    路径可能含空格（如 /Applications/Xcode 16.app/…），空格分词会截断 → 删错目标。
list_rpaths() {
  otool -l "$BIN" | awk '
    /cmd LC_RPATH/ { want = 1; next }
    want && $1 == "path" { want = 0; line = $0
      sub(/^[ \t]*path /, "", line); sub(/ \(offset [0-9]+\)[ \t]*$/, "", line); print line }'
}

# 构建机工具链条目（swift build 注入形如
# /Applications/Xcode.app/…/XcodeDefault.xctoolchain/usr/lib/swift-6.2/macosx）。
# 每次调用都现列（闸一要复核删除后的真实状态，不能读删除前的快照）。
# WHY 先落局部变量再 `|| return`（域审 P3）：`|| true` 会把 otool/awk 的失败连同
# grep 的「无匹配」一起吞成「没有工具链条目」→ 以 exit 0 放行未清理的产物；拆开
# 之后工具失败原样上抛（调用方的赋值语句失败 → set -e 中止），`|| true` 只吞
# grep 的退出码 1（无匹配）。`|| return $?` 是承重墙、不是风格：bash 3.2 下 set -e
# 不继承进 `$(...)` 子 shell（域审实测），函数末尾的 `grep || true` 又恒返回 0——
# 去掉它，中间的失败就一去不回。`local` 与赋值分行写同理（`local x="$(…)"` 吞状态）。
toolchain_rpaths() {
  local rpaths
  rpaths="$(list_rpaths)" || return $?
  printf '%s\n' "$rpaths" | grep -E '/Toolchains/[^/]+\.xctoolchain/' || true
}

# 2) 逐条删除工具链条目（其余 rpath 不动）；无匹配 → 不调 install_name_tool。
#    路径按行读取（可能含空格），绝不空格分词。
TOOLCHAIN_RPATHS="$(toolchain_rpaths)"
if [ -n "$TOOLCHAIN_RPATHS" ]; then
  while IFS= read -r rpath; do
    [ -n "$rpath" ] || continue
    install_name_tool -delete_rpath "$rpath" "$BIN"
    echo "==> removed build-machine rpath: $rpath"
  done <<EOF
$TOOLCHAIN_RPATHS
EOF
fi

# 3) 闸一：重列仍有匹配 = 删除没生效（工具版本/格式变化），不许往下走。
REMAINING="$(toolchain_rpaths)"
if [ -n "$REMAINING" ]; then
  echo "strip-toolchain-rpath: toolchain rpath entries still present after deletion:" >&2
  printf '%s\n' "$REMAINING" >&2
  exit 1
fi

# 4) 闸二：otool -L 里每个 @rpath/<rest> 依赖必须存在于 <frameworks_dir>/<rest>，
#    否则列出未解析项并 exit 1。同样按行读取。依赖名取整行到 ` (compatibility
#    version` 之前（与 list_rpaths 同款手法，域审 P3：`$1` 空格分词会把含空格的
#    install name 截断成查不到的路径——方向虽是 fail-closed，但会误杀构建）；
#    NR>1 跳过首行的二进制自身路径。otool -L 失败同样直接中止（无 `|| true`）。
RPATH_DEPS="$(otool -L "$BIN" | awk '
  NR > 1 && /[ \t]@rpath\// { line = $0; sub(/^[ \t]*/, "", line)
    sub(/ \(compatibility version.*$/, "", line); print line }')"
UNRESOLVED=0
if [ -n "$RPATH_DEPS" ]; then
  while IFS= read -r dep; do
    [ -n "$dep" ] || continue
    if [ ! -e "$FW_DIR/${dep#@rpath/}" ]; then
      echo "strip-toolchain-rpath: unresolved @rpath dependency: $dep (not found under $FW_DIR)" >&2
      UNRESOLVED=1
    fi
  done <<EOF
$RPATH_DEPS
EOF
fi
if [ "$UNRESOLVED" -ne 0 ]; then
  echo "strip-toolchain-rpath: bundle would only run on the build machine; aborting" >&2
  exit 1
fi
