package service

import (
	"strings"
	"testing"
)

// TestFakeLaunchctlRejectsEmptyArgs 空 args 先记录后显式拒绝（批⑰ G4）：空调用要
// 记进 calls（序列断言里现形），返回错误而不是越界 panic——panic 的栈底是测试
// 辅助本身，会把失败伪装成被测代码的崩溃。
func TestFakeLaunchctlRejectsEmptyArgs(t *testing.T) {
	lc := &fakeLaunchctl{}
	err := lc.Run()
	if err == nil || !strings.Contains(err.Error(), "empty args") {
		t.Fatalf("err = %v, want the empty-args refusal", err)
	}
	if len(lc.calls) != 1 || len(lc.calls[0]) != 0 {
		t.Fatalf("calls = %v, want the empty call recorded once", lc.calls)
	}
}
