#!/bin/bash
# build_rpath_test.sh（批⑯ B1）：strip-toolchain-rpath.sh 的七条 stub 单测。
# 手法与 release_test 同款：stub otool / install_name_tool 经 PATH 前置——测试不触真
# Mach-O 工具链。otool 应答由状态文件驱动（state/rpaths.txt、state/deps.txt），
# install_name_tool stub 逐参记录进 calls.log（每参一行 → 含空格的路径恰占一行，
# 可断言「整段路径作为单个参数到达」）并按参数改写 rpaths.txt；
# STUB_DELETE_NOOP=1 时假装删了但状态不动 = 闸一必红。
# 每条用例打印 PASS: <描述>；任一断言失败 → 打印 FAIL: <描述> 并 exit 1。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
STRIP="$DIR/strip-toolchain-rpath.sh"
WORK=""
CASE_NAME=""
STRIP_OUT=""
STRIP_CODE=0
STUB_NOOP=0
STUB_OTOOL_FAIL=0

fail() {
  echo "FAIL: $CASE_NAME — $*" >&2
  rm -rf "$WORK"
  exit 1
}

pass() {
  echo "PASS: $CASE_NAME"
  rm -rf "$WORK"
}

# otool stub：-l 按 rpaths.txt 合成 LC_RPATH 块（与真 otool 同形，含 ` (offset N)` 尾巴），
# -L 按 deps.txt 合成依赖列表（首列 @rpath/… 形态）。
write_otool_stub() {
  cat > "$WORK/bin/otool" <<'STUB'
#!/bin/bash
set -euo pipefail
STATE_DIR="${OT_STATE_DIR:?}"
case "${1:-}" in
  -l)
    if [ "${STUB_OTOOL_L_FAIL:-0}" = "1" ]; then
      echo "stub otool: simulated -l failure" >&2
      exit 1
    fi
    while IFS= read -r entry; do
      [ -n "$entry" ] || continue
      printf 'Load command 1\n          cmd LC_RPATH\n      cmdsize 56\n         path %s (offset 12)\n' "$entry"
    done < "$STATE_DIR/rpaths.txt"
    ;;
  -L)
    echo "/stage/Contents/MacOS/Tradewind:"
    while IFS= read -r dep; do
      [ -n "$dep" ] || continue
      printf '\t%s (compatibility version 1.0.0, current version 1.0.0)\n' "$dep"
    done < "$STATE_DIR/deps.txt"
    ;;
  *)
    echo "stub otool: unsupported flag: ${1:-}" >&2
    exit 1
    ;;
esac
STUB
}

# install_name_tool stub：逐参记录 + 非 noop 时从 rpaths.txt 删整行。
write_install_name_tool_stub() {
  cat > "$WORK/bin/install_name_tool" <<'STUB'
#!/bin/bash
set -euo pipefail
STATE_DIR="${OT_STATE_DIR:?}"
for arg in "$@"; do
  printf '%s\n' "$arg" >> "$STATE_DIR/calls.log"
done
if [ "${STUB_DELETE_NOOP:-0}" = "1" ]; then
  exit 0
fi
if [ "${1:-}" = "-delete_rpath" ]; then
  grep -Fxv "$2" "$STATE_DIR/rpaths.txt" > "$STATE_DIR/rpaths.txt.next" || true
  mv "$STATE_DIR/rpaths.txt.next" "$STATE_DIR/rpaths.txt"
fi
STUB
}

# 新开一个用例沙盒：stub bin + 状态文件 + 假 mach-o + 含 Sparkle 的假 Frameworks。
begin_case() {
  CASE_NAME="$1"
  WORK="$(mktemp -d "${TMPDIR:-/tmp}/tw-rpath-test.XXXXXX")"
  mkdir -p "$WORK/bin" "$WORK/state" "$WORK/Frameworks/Sparkle.framework/Versions/B"
  : > "$WORK/state/calls.log"
  printf '%s\n' "@rpath/Sparkle.framework/Versions/B/Sparkle" > "$WORK/state/deps.txt"
  printf 'placeholder\n' > "$WORK/Frameworks/Sparkle.framework/Versions/B/Sparkle"
  printf 'mach-o placeholder\n' > "$WORK/Tradewind"
  write_otool_stub
  write_install_name_tool_stub
  # WHY 必须可执行：否则 PATH 解析跳过 stub、静默落到真 otool（对占位文件也 exit 0），
  # 用例会以「什么都没发生」的假绿通过
  chmod +x "$WORK/bin/otool" "$WORK/bin/install_name_tool"
}

# 状态文件重置为给定 rpath 清单（每参一条）。
set_rpaths() {
  printf '%s\n' "$@" > "$WORK/state/rpaths.txt"
}

# 跑被测脚本：PATH 前置 stub bin；stdout/stderr/退出码落全局变量。
run_strip() {
  set +e
  STRIP_OUT="$(PATH="$WORK/bin:$PATH" OT_STATE_DIR="$WORK/state" \
    STUB_DELETE_NOOP="$STUB_NOOP" STUB_OTOOL_L_FAIL="$STUB_OTOOL_FAIL" \
    bash "$STRIP" "$WORK/Tradewind" "$WORK/Frameworks" 2>"$WORK/stderr")"
  STRIP_CODE=$?
  set -e
  STUB_NOOP=0
  STUB_OTOOL_FAIL=0
}

# 真机形态基线：工具链条目 + 三条正常 rpath。
set_realistic_rpaths() {
  set_rpaths \
    "/usr/lib/swift" \
    "@loader_path" \
    "/Applications/Xcode.app/Contents/Developer/Toolchains/XcodeDefault.xctoolchain/usr/lib/swift-6.2/macosx" \
    "@executable_path/../Frameworks"
}

# 用例 1：有工具链 rpath → 恰一次 -delete_rpath、其余 rpath 不动、exit 0、stdout 含 removed 行。
case_deletes_toolchain_rpath_exactly_once() {
  begin_case "toolchain rpath is deleted exactly once, others untouched"
  set_realistic_rpaths
  run_strip
  [ "$STRIP_CODE" -eq 0 ] || fail "exit=$STRIP_CODE, stderr: $(cat "$WORK/stderr")"
  grep -q "removed build-machine rpath" <<<"$STRIP_OUT" || fail "stdout lacks removed line: $STRIP_OUT"
  local deletes
  deletes="$(grep -cx -- "-delete_rpath" "$WORK/state/calls.log" || true)"
  [ "$deletes" -eq 1 ] || fail "expected exactly one -delete_rpath call, got $deletes"
  grep -Fxq "/Applications/Xcode.app/Contents/Developer/Toolchains/XcodeDefault.xctoolchain/usr/lib/swift-6.2/macosx" \
    "$WORK/state/calls.log" || fail "toolchain path never reached install_name_tool"
  local left
  left="$(grep -c . "$WORK/state/rpaths.txt" || true)"
  [ "$left" -eq 3 ] || fail "expected 3 non-toolchain rpaths to remain, got $left"
  pass
}

# 用例 2：无工具链 rpath → 零 install_name_tool 调用、exit 0。
case_skips_install_name_tool_without_toolchain_rpath() {
  begin_case "no toolchain rpath means install_name_tool is never called"
  set_rpaths "/usr/lib/swift" "@loader_path" "@executable_path/../Frameworks"
  run_strip
  [ "$STRIP_CODE" -eq 0 ] || fail "exit=$STRIP_CODE, stderr: $(cat "$WORK/stderr")"
  if [ -s "$WORK/state/calls.log" ]; then
    fail "install_name_tool was called: $(cat "$WORK/state/calls.log")"
  fi
  pass
}

# 用例 3：删除未生效（stub 不改状态）→ 闸一 exit 1。
case_aborts_when_deletion_does_not_take_effect() {
  begin_case "ineffective deletion aborts via gate 1"
  set_realistic_rpaths
  STUB_NOOP=1
  run_strip
  [ "$STRIP_CODE" -eq 1 ] || fail "expected exit 1, got $STRIP_CODE"
  grep -q "still present after deletion" "$WORK/stderr" || fail "stderr lacks gate-1 message: $(cat "$WORK/stderr")"
  # 删除确实被尝试过（恰一次）——「未生效」的前提是「尝试过」；M14（跳过
  # install_name_tool）在此转红，而非混同于闸一的兜底路径
  local deletes
  deletes="$(grep -cx -- "-delete_rpath" "$WORK/state/calls.log" || true)"
  [ "$deletes" -eq 1 ] || fail "expected the deletion to have been attempted once, got $deletes"
  pass
}

# 用例 4：@rpath 依赖在 Frameworks 无对应文件 → exit 1 且 stderr 含该项；补上文件后 → exit 0。
case_aborts_on_unresolved_rpath_dependency() {
  begin_case "unresolved @rpath dependency aborts via gate 2"
  set_realistic_rpaths
  printf '%s\n' "@rpath/Sparkle.framework/Versions/B/Sparkle" "@rpath/libMissing.dylib" > "$WORK/state/deps.txt"
  run_strip
  [ "$STRIP_CODE" -eq 1 ] || fail "expected exit 1, got $STRIP_CODE, stderr: $(cat "$WORK/stderr")"
  grep -q "libMissing.dylib" "$WORK/stderr" || fail "stderr lacks the unresolved item: $(cat "$WORK/stderr")"
  printf 'placeholder\n' > "$WORK/Frameworks/libMissing.dylib"
  run_strip
  [ "$STRIP_CODE" -eq 0 ] || fail "after adding the file expected exit 0, got $STRIP_CODE: $(cat "$WORK/stderr")"
  pass
}

# 用例 5：工具链 rpath 路径含空格 → -delete_rpath 收到整段路径（M16 锁点：rpath 解析
# 退回空格分词会截断 → 闸一拦下 exit 1）。
case_deletes_spaced_toolchain_rpath_whole() {
  begin_case "toolchain rpath containing spaces is deleted as one whole path"
  set_rpaths \
    "/usr/lib/swift" \
    "/Applications/Xcode 16.app/Contents/Developer/Toolchains/XcodeDefault.xctoolchain/usr/lib/swift-6.2/macosx" \
    "@executable_path/../Frameworks"
  run_strip
  [ "$STRIP_CODE" -eq 0 ] || fail "exit=$STRIP_CODE, stderr: $(cat "$WORK/stderr")"
  grep -Fxq "/Applications/Xcode 16.app/Contents/Developer/Toolchains/XcodeDefault.xctoolchain/usr/lib/swift-6.2/macosx" \
    "$WORK/state/calls.log" || fail "install_name_tool did not receive the whole spaced path"
  if grep -Fxq "/Applications/Xcode 16.app/Contents/Developer/Toolchains/XcodeDefault.xctoolchain/usr/lib/swift-6.2/macosx" \
    "$WORK/state/rpaths.txt"; then
    fail "spaced toolchain rpath still present in state"
  fi
  pass
}

# 用例 6：@rpath 依赖名含空格 → 按整段解析（域审 P3：`$1` 截断会查不到而误杀）：
# Frameworks 里没有该文件 → exit 1 且 stderr 列出整段名；补上含空格的文件后 → exit 0。
case_resolves_spaced_rpath_dependency_whole() {
  begin_case "@rpath dependency containing spaces is resolved as one whole path"
  set_realistic_rpaths
  printf '%s\n' "@rpath/Sparkle.framework/Versions/B/Sparkle" "@rpath/My Lib.framework/Versions/A/My Lib" > "$WORK/state/deps.txt"
  run_strip
  [ "$STRIP_CODE" -eq 1 ] || fail "expected exit 1, got $STRIP_CODE, stderr: $(cat "$WORK/stderr")"
  grep -Fq "@rpath/My Lib.framework/Versions/A/My Lib" "$WORK/stderr" \
    || fail "stderr must list the whole spaced dependency: $(cat "$WORK/stderr")"
  if grep -Fq "@rpath/My" "$WORK/stderr" && ! grep -Fq "@rpath/My Lib.framework/Versions/A/My Lib" "$WORK/stderr"; then
    fail "dependency was truncated at the first space: $(cat "$WORK/stderr")"
  fi
  mkdir -p "$WORK/Frameworks/My Lib.framework/Versions/A"
  printf 'placeholder\n' > "$WORK/Frameworks/My Lib.framework/Versions/A/My Lib"
  run_strip
  [ "$STRIP_CODE" -eq 0 ] || fail "after adding the spaced file expected exit 0, got $STRIP_CODE: $(cat "$WORK/stderr")"
  pass
}

# 用例 7：otool -l 自身失败 ≠ 「没有工具链 rpath」——脚本必须非零退出，且不得尝试
# 删除（域审 P3：`|| true` 把工具失败吞成无匹配 = 以 exit 0 放行未清理的产物）。
case_aborts_when_otool_listing_fails() {
  begin_case "otool -l failure aborts instead of passing as no-match"
  set_realistic_rpaths
  STUB_OTOOL_FAIL=1
  run_strip
  [ "$STRIP_CODE" -ne 0 ] || fail "expected a non-zero exit when otool -l fails, got 0 (stdout: $STRIP_OUT)"
  [ -s "$WORK/state/calls.log" ] && fail "install_name_tool must not run when listing failed: $(cat "$WORK/state/calls.log")"
  grep -q "removed build-machine rpath" <<<"$STRIP_OUT" && fail "must not claim a removal when listing failed"
  pass
}

case_deletes_toolchain_rpath_exactly_once
case_skips_install_name_tool_without_toolchain_rpath
case_aborts_when_deletion_does_not_take_effect
case_aborts_on_unresolved_rpath_dependency
case_deletes_spaced_toolchain_rpath_whole
case_resolves_spaced_rpath_dependency_whole
case_aborts_when_otool_listing_fails
echo "build_rpath_test: 7/7 PASS"
