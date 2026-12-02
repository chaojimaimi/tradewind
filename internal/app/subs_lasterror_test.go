package app

// subs_lasterror_test.go：批⑩ P2-11 订阅自动更新失败可见（Go 侧，batch10-plan
// §2.9，F10）——调度失败写 ProfileItem.LastError（脱敏：不含 URL/token/内部路径，
// ≤200 字节，R11）+ LastErrorAt；成功轮清除；手动 updateOne 成功也清；
// subs list --json 显式字段表带出（JSON 键名钉死 last_error/last_error_at）。
// T14。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/store"
)

// TestAutoUpdateRoundRecordsAndClearsLastError 调度失败写 LastError（脱敏断言：
// 错误源含 URL/token 时落盘文案不得出现）→ 成功轮清除。
func TestAutoUpdateRoundRecordsAndClearsLastError(t *testing.T) {
	var hits int
	okBody := "proxies:\n  - name: n1\n    type: socks5\n    server: 127.0.0.1\n    port: 1080\n"
	// 首击 403、之后成功（失败→成功两轮形态）
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		if hits == 1 {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		w.Write([]byte(okBody))
	}))
	defer srv.Close()

	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	// 关掉 update_via_proxy：stubFullCore 使内核可达，默认代理层先打一发（403）后
	// 直连重试即成功——两层回退会吞掉本轮失败，须钉直连单发形态
	off := false
	settings := store.DefaultSettings()
	settings.UpdateViaProxy = &off
	settings.UpdateCheckEnabled = &off
	if err := store.SaveSettings(home, settings); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-48 * time.Hour).Unix()
	seedRemoteProfile(t, home, srv.URL+"/sub?token=supersecret", stale)

	// 第一轮：403 → 单条失败（round 本身 nil，后台尽力而为面）→ LastError 落盘
	if err := autoUpdateRound(context.Background(), home); err != nil {
		t.Fatalf("round1: %v", err)
	}
	idx, err := store.LoadIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	item := idx.Items[0]
	if item.LastError == "" || item.LastErrorAt == 0 {
		t.Fatalf("LastError=%q LastErrorAt=%d — 调度失败必须落 LastError（F10 无 UI 面）", item.LastError, item.LastErrorAt)
	}
	if strings.Contains(item.LastError, "supersecret") || strings.Contains(item.LastError, srv.URL) {
		t.Fatalf("LastError=%q — 脱敏红线：不得含 token 或 URL", item.LastError)
	}
	if len(item.LastError) > 200 {
		t.Fatalf("LastError len = %d, want <=200 bytes", len(item.LastError))
	}

	// 第二轮：成功 → 两字段清除
	idx.Items[0].Updated = stale // 重新置为到期
	if err := store.SaveIndex(home, idx); err != nil {
		t.Fatal(err)
	}
	if err := autoUpdateRound(context.Background(), home); err != nil {
		t.Fatalf("round2: %v", err)
	}
	idx2, _ := store.LoadIndex(home)
	if idx2.Items[0].LastError != "" || idx2.Items[0].LastErrorAt != 0 {
		t.Fatalf("LastError=%q LastErrorAt=%d — 成功轮必须清除", idx2.Items[0].LastError, idx2.Items[0].LastErrorAt)
	}
}

// TestUpdateOneSuccessClearsLastError 手动更新成功也清（失败靠 toast 不落盘）。
func TestUpdateOneSuccessClearsLastError(t *testing.T) {
	var hits int
	okBody := "proxies:\n  - name: n1\n    type: socks5\n    server: 127.0.0.1\n    port: 1080\n"
	srv := subServer(t, &hits, okBody)
	defer srv.Close()

	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	item := seedRemoteProfile(t, home, srv.URL, time.Now().Add(-48*time.Hour).Unix())
	item.LastError = "stale failure"
	item.LastErrorAt = 12345
	idx, _ := store.LoadIndex(home)
	idx.Items[0].LastError, idx.Items[0].LastErrorAt = item.LastError, item.LastErrorAt
	if err := store.SaveIndex(home, idx); err != nil {
		t.Fatal(err)
	}

	settings := store.DefaultSettings()
	if _, err := updateOne(context.Background(), home, settings, &idx.Items[0]); err != nil {
		t.Fatalf("updateOne: %v", err)
	}
	if idx.Items[0].LastError != "" || idx.Items[0].LastErrorAt != 0 {
		t.Fatalf("LastError=%q LastErrorAt=%d — 手动成功必须清除", idx.Items[0].LastError, idx.Items[0].LastErrorAt)
	}
}

// TestListReportCarriesLastError listReport/JSON 显式带出（键名钉死
// last_error/last_error_at，Swift 侧按此解码）。
func TestListReportCarriesLastError(t *testing.T) {
	idx := store.Index{Current: "rmt01", Items: []store.ProfileItem{{
		UID: "rmt01", Type: store.ProfileTypeRemote, Name: "remote", File: "rmt01.yaml",
		URL:         "https://example.com/sub",
		Updated:     1700000000,
		LastError:   "subscription: fetch [url]: status 403",
		LastErrorAt: 1700000100,
	}}}
	report := listReport(idx)
	if len(report) != 1 || report[0].LastError != "subscription: fetch [url]: status 403" || report[0].LastErrorAt != 1700000100 {
		t.Fatalf("listReport = %+v — LastError/LastErrorAt 未带出", report)
	}
	line, err := MarshalListJSON(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal([]byte(line), &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded[0]["last_error"]; !ok {
		t.Fatalf("json = %s — last_error 键缺失（键名钉死，勿改）", line)
	}
	if _, ok := decoded[0]["last_error_at"]; !ok {
		t.Fatalf("json = %s — last_error_at 键缺失（键名钉死，勿改）", line)
	}
}
