package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// subBody 造一份合法订阅体（marker 进节点名，供 runtime.yaml 重合成断言）。
func subBody(marker string, port int) []byte {
	return []byte("proxies:\n  - name: " + marker + "\n    type: socks5\n    server: 127.0.0.1\n    port: " +
		itoa(port) + "\n")
}

// seedThreeRemoteProfiles 写入三条 remote 订阅（URL 指向 httptest 各自路径），
// current 指向第一条（good-a），文件预置旧体（stale marker）。
func seedThreeRemoteProfiles(t *testing.T, home paths.Home, base string) {
	t.Helper()
	items := []store.ProfileItem{
		{UID: "good-a", Type: store.ProfileTypeRemote, Name: "sub a", File: "good-a.yaml",
			URL: base + "/good-a", Updated: 1763400000},
		{UID: "bad", Type: store.ProfileTypeRemote, Name: "sub bad", File: "bad.yaml",
			URL: base + "/missing", Updated: 1763400000},
		{UID: "good-b", Type: store.ProfileTypeRemote, Name: "sub b", File: "good-b.yaml",
			URL: base + "/good-b", Updated: 1763400000},
	}
	bodies := map[string][]byte{
		"good-a.yaml": subBody("stale-a", 1080),
		"bad.yaml":    subBody("stale-bad", 1081),
		"good-b.yaml": subBody("stale-c", 1082),
	}
	for file, body := range bodies {
		if err := store.SaveProfileFile(home, file, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveIndex(home, store.Index{Current: "good-a", Items: items}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsureSecret(home); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSettings(home, store.DefaultSettings()); err != nil {
		t.Fatal(err)
	}
}

// stubSubServer httptest loopback 订阅源：/good-a、/good-b 返回带新鲜 marker 的
// 合法订阅体；其余路径 404。绝不触外网。
func stubSubServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/good-a", func(w http.ResponseWriter, _ *http.Request) {
		w.Write(subBody("fresh-a", 2080))
	})
	mux.HandleFunc("/good-b", func(w http.ResponseWriter, _ *http.Request) {
		w.Write(subBody("fresh-b", 2081))
	})
	return httptest.NewServer(mux)
}

// TestUpdateAllPartialFailureSavesIndexAndReloads 批⑪ G2（T2，两臂）：
// update all 部分失败（1 条 404）时其余成功条目必须「文件已换血 → profiles.yaml
// 落盘 → runtime.yaml 重合成 → 热重载」，不得因单条失败把已换血的订阅留在
// 「索引仍旧值 + 内核旧配置」的永不自愈态。
func TestUpdateAllPartialFailureSavesIndexAndReloads(t *testing.T) {
	// 臂 a（桩核）：runtime.yaml 重合成 + PUT /configs 发生
	srv := stubSubServer(t)
	defer srv.Close()
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedThreeRemoteProfiles(t, home, srv.URL)
	withMihomoCheckStub(t, false) // 语义预检过桩（无真实 mihomo）

	err := Update(context.Background(), home, "all")
	if err == nil {
		t.Fatal("partial failure must return aggregated error")
	}
	if !strings.Contains(err.Error(), "update bad") {
		t.Fatalf("aggregated error must name the failed uid: %v", err)
	}
	idx, err := store.LoadIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{"good-a", "good-b"} {
		item, ok := idx.ByUID(uid)
		if !ok {
			t.Fatalf("uid %s missing", uid)
		}
		if item.Updated <= 1763400000 {
			t.Fatalf("uid %s Updated = %d, want refreshed after successful fetch", uid, item.Updated)
		}
	}
	if item, _ := idx.ByUID("bad"); item.Updated != 1763400000 {
		t.Fatalf("failed uid must keep old Updated; got %d", item.Updated)
	}
	// runtime.yaml 已按成功订阅重合成（current=good-a，新 marker 在场、旧 marker 退场）
	data, err := os.ReadFile(home.RuntimeFile())
	if err != nil || !strings.Contains(string(data), "fresh-a") || strings.Contains(string(data), "stale-a") {
		t.Fatalf("runtime.yaml not resynthesized from updated profile: %v\n%s", err, data)
	}
	if len(reloads) != 1 || reloads[0] != http.MethodPut {
		t.Fatalf("config calls = %v, want exactly one PUT despite partial failure", reloads)
	}

	// 臂 b（无核）：同输入下索引仍落盘；runtime.yaml 不变（reloadIfRunning 在
	// 内核不可达时先于 Synthesize 早退——不得断言重合成）
	home2 := paths.Home(stubSocketDir(t))
	seedThreeRemoteProfiles(t, home2, srv.URL)
	withMihomoCheckStub(t, false)
	if err := store.WriteFileRaw(home2.RuntimeFile(), []byte("sentinel: no-core-must-not-resynth\n")); err != nil {
		t.Fatal(err)
	}
	err = Update(context.Background(), home2, "all")
	if err == nil {
		t.Fatal("no-core arm must return aggregated error too")
	}
	idx2, err := store.LoadIndex(home2)
	if err != nil {
		t.Fatal(err)
	}
	if item, _ := idx2.ByUID("good-a"); item.Updated <= 1763400000 {
		t.Fatalf("no-core arm: profiles.yaml must persist refreshed Updated; got %d", item.Updated)
	}
	sentinel, err := os.ReadFile(home2.RuntimeFile())
	if err != nil || !strings.Contains(string(sentinel), "no-core-must-not-resynth") {
		t.Fatalf("no-core arm must not touch runtime.yaml: %v\n%s", err, sentinel)
	}
}

// TestUpdateAllAllFailKeepsIndex 批⑪ G2（T3）：全失败 → 聚合错误、索引不落盘
// （Updated 不变），也无热重载。
func TestUpdateAllAllFailKeepsIndex(t *testing.T) {
	srv := stubSubServer(t)
	defer srv.Close()
	var reloads []string
	home, cleanup := stubFullCore(t, &reloads)
	defer cleanup()
	seedThreeRemoteProfiles(t, home, srv.URL)
	// 三条全部指向 404 路径（全失败形态）
	idx, err := store.LoadIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	for i := range idx.Items {
		idx.Items[i].URL = srv.URL + "/missing"
	}
	if err := store.SaveIndex(home, idx); err != nil {
		t.Fatal(err)
	}
	withMihomoCheckStub(t, false)

	if err := Update(context.Background(), home, "all"); err == nil {
		t.Fatal("all-fail must return error")
	}
	idxAfter, err := store.LoadIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range idxAfter.Items {
		if item.Updated != 1763400000 {
			t.Fatalf("uid %s Updated = %d, want untouched on all-fail", item.UID, item.Updated)
		}
	}
	if len(reloads) != 0 {
		t.Fatalf("all-fail must not hot reload; reloads = %v", reloads)
	}
}
