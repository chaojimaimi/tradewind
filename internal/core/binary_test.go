package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyBinarySidecarMatch(t *testing.T) {
	dir := t.TempDir()
	bin := writeTempFile(t, dir, "mihomo", "#!/bin/sh\nexit 0\n")
	sidecar := writeSidecar(t, dir, bin)
	if err := VerifyBinary(bin, sidecar); err != nil {
		t.Fatalf("VerifyBinary: %v", err)
	}
}

func TestVerifyBinarySidecarMissingFallsBack(t *testing.T) {
	// sidecar 缺失 → 回退内置常量；桩二进制哈希不等于常量 → 必须拒绝启动
	dir := t.TempDir()
	bin := writeTempFile(t, dir, "mihomo", "#!/bin/sh\nexit 0\n")
	err := VerifyBinary(bin, filepath.Join(dir, "missing.sha256"))
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("err = %v, want mismatch", err)
	}
}

func TestVerifyBinaryMismatchRefuses(t *testing.T) {
	// 发布物损坏/被篡改场景：sidecar 与二进制不一致 → 拒绝启动
	dir := t.TempDir()
	bin := writeTempFile(t, dir, "mihomo", "tampered\n")
	sidecar := writeTempFile(t, dir, "mihomo.sha256",
		"0000000000000000000000000000000000000000000000000000000000000000  /path/to/mihomo\n")
	err := VerifyBinary(bin, sidecar)
	if err == nil {
		t.Fatal("mismatched binary: want error")
	}
	if !strings.Contains(err.Error(), "refusing to start") {
		t.Fatalf("err = %v, want refuse wording", err)
	}
}

func TestVerifyBinaryMissingBinary(t *testing.T) {
	dir := t.TempDir()
	err := VerifyBinary(filepath.Join(dir, "no-such-bin"), filepath.Join(dir, "s.sha256"))
	if err == nil || !os.IsNotExist(err) && !strings.Contains(err.Error(), "no-such-bin") {
		t.Fatalf("err = %v, want missing binary error", err)
	}
}

// TestFallbackSHA256MatchesGolden 批⑫ E6：默认断言离线 golden（testdata），不再
// 读真实用户数据目录——此前「文件不存在 skip / 本机换核必红」，测试结果三态取决于
// 机器（干净机假绿、跑过 self-update --core 的机器必红），既不能稳定守护常量、
// 也不能作发布门禁。golden 与常量由换核提交同时改两处。
func TestFallbackSHA256MatchesGolden(t *testing.T) {
	data, err := os.ReadFile("testdata/mihomo.sha256")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	golden := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
	if FallbackSHA256 != golden {
		t.Fatalf("FallbackSHA256 = %s, golden = %s (update both when bumping the core)", FallbackSHA256, golden)
	}
}

// TestFallbackSHA256MatchesShippedBinary 真机核对改为显式 opt-in 集成测试：
// TRADEWIND_REAL_CORE=1 才跑（默认 skip，绝不触真实数据目录）。
func TestFallbackSHA256MatchesShippedBinary(t *testing.T) {
	if os.Getenv("TRADEWIND_REAL_CORE") != "1" {
		t.Skip("set TRADEWIND_REAL_CORE=1 to verify against the installed core (opt-in integration)")
	}
	home, err := os.UserConfigDir()
	if err != nil {
		t.Skipf("no user config dir: %v", err)
	}
	bin := filepath.Join(home, "tradewind", "bin", "mihomo")
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("shipped mihomo not found: %v", err)
	}
	out, err := exec.Command("shasum", "-a", "256", bin).Output()
	if err != nil {
		t.Skipf("shasum failed: %v", err)
	}
	actual := strings.Fields(string(out))[0]
	if actual != FallbackSHA256 {
		t.Fatalf("shipped mihomo sha256 = %s, code fallback = %s (update FallbackSHA256 or sidecar)",
			actual, FallbackSHA256)
	}
}
