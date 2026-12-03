#!/bin/bash
# check.sh：单批验收门禁（批⑫ E7）——README「验证」节的唯一入口。
#
# 覆盖：gofmt / go vet / go test 全量 / go test -race（批⑪同款 6 包）/
#      全部 shell 语法 / release_test（GATE_STRICT=1）；--with-swift 追加 swift test 全量。
# 不触真机系统代理/launchd/真实数据目录（release_test 全沙盒、Go 测试用 TempDir）。
set -euo pipefail
cd "$(dirname "$0")/.."

fail() { echo "check: FAIL: $*" >&2; exit 1; }

echo "== [1/7] gofmt"
UNFORMATTED="$(gofmt -l . | grep -v '^\.build/' || true)"
[ -z "$UNFORMATTED" ] || fail "unformatted files: $UNFORMATTED"

echo "== [2/7] go vet"
go vet ./...

echo "== [3/7] go test ./... (json log: /tmp/tradewind-check-go-test.json)"
if ! go test ./... -json > /tmp/tradewind-check-go-test.json; then
  grep '"Action":"fail"' /tmp/tradewind-check-go-test.json | head -20 || true
  fail "go test failed (full json log: /tmp/tradewind-check-go-test.json)"
fi

echo "== [4/7] go test -race (core packages)"
go test -race ./internal/app ./internal/core ./internal/service ./internal/panel ./internal/subscription ./internal/synth

echo "== [5/7] shell syntax"
for s in scripts/*.sh apps/menubar/*.sh; do
  bash -n "$s"
done

echo "== [6/7] release chain tests (GATE_STRICT=1)"
GATE_STRICT=1 bash scripts/release_test.sh

echo "== [7/7] menubar build rpath tests (批⑯ B1：strip-toolchain-rpath.sh stub 单测)"
bash apps/menubar/build_rpath_test.sh

if [ "${1:-}" = "--with-swift" ]; then
  echo "== swift test (full)"
  (cd apps/menubar && swift test)
fi

echo "check: ALL PASS"
