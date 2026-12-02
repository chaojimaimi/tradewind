package app

// batch12_c4_test.go：批⑫ c4 的调度/拉取回归。
//   - B6：Validate 拒绝也刷新 Updated（防每 tick 重拉坏内容）
//   - P4：手动 update 内容未变时跳过合成+热重载

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/chaojimaimi/tradewind/internal/store"
)

func TestAutoUpdateValidateFailureRefreshesUpdated(t *testing.T) {
	var hits int
	srv := subServer(t, &hits, "<html>captive portal, not yaml</html>")
	defer srv.Close()
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	stale := time.Now().Add(-48 * time.Hour).Unix()
	seedRemoteProfile(t, home, srv.URL, stale)

	if err := autoUpdateRound(context.Background(), home); err != nil {
		t.Fatalf("autoUpdateRound: %v", err)
	}
	idx, err := store.LoadIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Items[0].Updated == stale {
		t.Fatal("Validate failure must refresh Updated (batch12 B6, prevent per-tick refetch)")
	}
	if idx.Items[0].LastError == "" {
		t.Fatal("Validate failure must surface LastError")
	}
	if len(reloads) != 0 {
		t.Fatalf("validation failure must not reload, reloads = %v", reloads)
	}
}

func TestUpdateUnchangedContentSkipsReload(t *testing.T) {
	var hits int
	// seedRemoteProfile 的初始文件是 "proxies: []\n"；首次拉取内容不同 → changed。
	body := "proxies:\n  - name: n1\n    type: socks5\n    server: 127.0.0.1\n    port: 1080\n"
	srv := subServer(t, &hits, body)
	defer srv.Close()
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedRemoteProfile(t, home, srv.URL, time.Now().Add(-48*time.Hour).Unix())
	withMihomoCheckStub(t, false)

	if err := Update(context.Background(), home, "all"); err != nil {
		t.Fatalf("first update: %v", err)
	}
	if len(reloads) != 1 || reloads[0] != http.MethodPut {
		t.Fatalf("changed content must reload exactly once, reloads = %v", reloads)
	}
	// 第二次：同内容 → 零新增热重载、Updated 仍刷新。
	if err := Update(context.Background(), home, "all"); err != nil {
		t.Fatalf("second update: %v", err)
	}
	if len(reloads) != 1 {
		t.Fatalf("unchanged content must skip reload, reloads = %v", reloads)
	}
	idx, err := store.LoadIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Items[0].Updated == 0 {
		t.Fatal("Updated must be refreshed on unchanged update")
	}
}
