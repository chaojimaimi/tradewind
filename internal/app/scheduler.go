package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
	"github.com/chaojimaimi/tradewind/internal/subscription"
)

// 调度器周期（M2-plan §2.2/§2.4）：30 分钟巡检订阅到期；日志清理每日一次复用同一循环。
const (
	schedulerInterval = 30 * time.Minute
	cleanupInterval   = 24 * time.Hour
	// updateCheckInterval 统一更新中心的检查间隔（批⑧：每日一次，可配置关停）。
	updateCheckInterval = 24 * time.Hour
)

// schedulerTickInterval 调度器 tick 周期（变量缝：测试缩短以触发在途轮——生产恒
// schedulerInterval 30min）。
var schedulerTickInterval = schedulerInterval

// startScheduler 在 start 运行循环内拉起单 goroutine 调度器（ctx 取消即退出）。
// wg 由 Run 传入——关停收敛（批⑩ c2 convergeScheduler）经 cancel+Wait 先于
// fullShutdown 等待调度轮退出，杜绝调度轮与关停持久化段交错。
func startScheduler(ctx context.Context, home paths.Home, wg *sync.WaitGroup) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		schedulerLoop(ctx, home)
	}()
}

// schedulerLoop 巡检循环：每 tick 跑一轮自动更新；距上次日志清理满一天再清理。
// 所有失败仅记日志——调度器是后台尽力而为面，绝不因自身错误拖垮 start。
func schedulerLoop(ctx context.Context, home paths.Home) {
	ticker := time.NewTicker(schedulerTickInterval)
	defer ticker.Stop()
	lastCleanup := time.Now() // start 启动时已执行过一次（Run 内）
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := autoUpdateRound(ctx, home); err != nil {
			fmt.Printf("scheduler: auto update round: %v\n", err)
		}
		if err := updateCheckRound(ctx, home); err != nil {
			fmt.Printf("scheduler: update check: %v\n", err)
		}
		if time.Since(lastCleanup) >= cleanupInterval {
			lastCleanup = time.Now()
			if err := cleanupLogs(home); err != nil {
				fmt.Printf("scheduler: log cleanup: %v\n", err)
			}
		}
	}
}

// autoUpdateRound 单轮自动更新：持 mutation.lock 遍历到期 remote 订阅。
// 成功拉取即刷新 Updated（无论内容是否变更，v1.2 语义）；内容 sha256 变更才热重载。
// 锁竞争/单条失败不 panic：锁超时本轮放弃，单条失败记日志继续其余条目。
func autoUpdateRound(ctx context.Context, home paths.Home) error {
	lock, err := AcquireMutationLock(home)
	if err != nil {
		return err
	}
	defer lock.Release()
	idx, err := store.LoadIndex(home)
	if err != nil {
		return err
	}
	settings, err := store.LoadSettings(home)
	if err != nil {
		return err
	}
	now := time.Now()
	processed, changed := 0, 0
	for i := range idx.Items {
		item := &idx.Items[i]
		if !dueForUpdate(*item, now) {
			continue
		}
		processed++
		didChange, err := autoUpdateItem(ctx, home, settings, item)
		if err != nil {
			fmt.Printf("scheduler: update %s (%s): %v\n", item.UID, item.Name, err)
			// 关停取消（context canceled）非订阅故障，不写 LastError（code-reviewer
			// P3-4：否则下一次成功轮前 UI 显示一次假性失败）
			if ctx.Err() == nil {
				// 批⑩ P2-11（F10）：调度失败此前零 UI 面——精简脱敏原因落 LastError
				// （fetch/Validate/预检任一，含批⑨预检拒绝分支），经 subs list --json 带出
				item.LastError = sanitizeUpdateError(err, home, item.URL)
				item.LastErrorAt = time.Now().Unix()
			}
			continue
		}
		// 成功轮清除（可再生数据；上次失败后恢复即净面）
		item.LastError, item.LastErrorAt = "", 0
		if didChange {
			changed++
			fmt.Printf("scheduler: %s (%s) content changed\n", item.UID, item.Name)
		}
	}
	if processed == 0 {
		return nil
	}
	if err := store.SaveIndex(home, idx); err != nil {
		return err
	}
	fmt.Printf("scheduler: %d profile(s) fetched, %d changed\n", processed, changed)
	if changed == 0 {
		return nil
	}
	// 关停收敛（批⑩ c2/R14）：ctx 已取消（信号/giveup 收敛中，convergeScheduler 已在
	// 等待本轮退出）→ 到此快速收尾，绝不下游 ReloadIfRunning——取消后的 PUT 必败且会
	// 误触 degrade 重启（杀核）与关停序列互踩。
	if ctx.Err() != nil {
		return nil
	}
	return ReloadIfRunning(ctx, home)
}

// updateCheckRound 统一更新中心的调度轮（批⑧ §2.3）：每 tick 读 state（只读不锁，
// atomic rename 写保证无撕裂读）→ 开关关闭跳过 → 满 24h 才 CheckAllUpdates(notify=true)。
// 失败仅记日志（调度环尽力而为面，绝不拖垮 start）。
func updateCheckRound(ctx context.Context, home paths.Home) error {
	st, err := store.LoadState(home)
	if err != nil {
		return err
	}
	settings, err := store.LoadSettings(home)
	if err != nil {
		return err
	}
	if !settings.UpdateCheckEnabledOn() {
		return nil
	}
	if !dueForUpdateCheck(&st, time.Now()) {
		return nil
	}
	_, err = CheckAllUpdates(ctx, home, true)
	return err
}

// dueForUpdateCheck 更新检查闸门纯函数（now 显式传参，无时钟缝依赖）：
// 无记录或 CheckedAt=0（首装）或距上次检查 ≥ 24h 即到期。
// WHY 锚在 state 的 CheckedAt（持久）而非内存变量：守护重启不重查——区别于
// 日志清理的内存闸门（F5）。
func dueForUpdateCheck(st *store.State, now time.Time) bool {
	if st.Updates == nil || st.Updates.CheckedAt == 0 {
		return true
	}
	return now.Unix()-st.Updates.CheckedAt >= int64(updateCheckInterval/time.Second)
}

// maxLastErrorMessageBytes 是 LastError 落盘文案的字节上限（≤200，脱敏后截断——R11）。
const maxLastErrorMessageBytes = 200

// sanitizeUpdateError 把自动更新失败原因压成可落盘的精简脱敏文案（批⑩ P2-11，R11）：
// 替换订阅 URL（含宿主/路径与查询串 token——fetch 错误内嵌的是 sanitizeURL 打码后的
// 形态 host?***，一并替换）与数据目录内部路径，超长截断到 200 字节。
func sanitizeUpdateError(err error, home paths.Home, rawURL string) string {
	s := err.Error()
	if rawURL != "" {
		base := rawURL
		if i := strings.IndexByte(rawURL, '?'); i >= 0 {
			base = rawURL[:i]
		}
		s = strings.ReplaceAll(s, base+"?***", "[url]")
		s = strings.ReplaceAll(s, rawURL, "[url]")
		s = strings.ReplaceAll(s, base, "[url]")
	}
	if home != "" {
		s = strings.ReplaceAll(s, home.String(), "[home]")
	}
	if len(s) > maxLastErrorMessageBytes {
		s = s[:maxLastErrorMessageBytes]
		// rune 边界收口（code-reviewer P3-1）：字节截断可能切出半个多字节字符——
		// yaml 会退化为 base64 块、json 出 U+FFFD（均无数据损坏，纯观感收口）
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

// autoUpdateItem 拉取单个到期订阅：内容 sha256 变更检测。
// 订阅校验通过后、落盘前过内核语义预检（批⑨ P1-1，同 updateOne 先例收口 -t 绕过
// 窗口）：合成候选过不了 mihomo -t → 不落盘不 reload（旧订阅文件原样），但仍刷新
// Updated——拉取已成功，不刷新会因 now-updated ≥ interval 持续为真变成每 tick
// 端点轰击（§2.1 决策 2），用户可 `tradewind update` 立即重试。
// 返回内容是否变更。成功拉取（无论变更与否）都刷新 Updated——否则
// now-updated ≥ interval 持续为真，端点轰击从另一扇门回来（M2-plan §2.2 v1.2）。
func autoUpdateItem(ctx context.Context, home paths.Home, settings store.Settings, item *store.ProfileItem) (bool, error) {
	before := fileSHA256(home.ProfileFile(item.File))
	res, err := fetchForUpdate(ctx, home, settings, item.URL)
	if err != nil {
		return false, err
	}
	changed := before != fmt.Sprintf("%x", sha256.Sum256(res.Body))
	if err := subscription.Validate(res.Body); err != nil {
		// 批⑫ B6：拉取已成功（200 + 已读流量），Validate 拒绝同样刷新 Updated——
		// 与下方 precheck 分支对齐，否则坏内容（如 HTML 拦截页）每 tick 被重拉。
		item.Updated = time.Now().Unix()
		return false, err
	}
	if changed {
		if err := precheckCandidateBytes(home, item.UID, res.Body); err != nil {
			item.Updated = time.Now().Unix() // 拒绝仍刷新：防坏内容变成每 tick 重拉（§2.1 决策 2）
			return false, err
		}
		if err := store.SaveProfileFile(home, item.File, res.Body); err != nil {
			return false, err
		}
	}
	item.Updated = time.Now().Unix()
	if res.HasExtra {
		item.Extra = store.ExtraInfo{
			Upload: res.Extra.Upload, Download: res.Extra.Download,
			Total: res.Extra.Total, Expire: res.Extra.Expire,
		}
	}
	return changed, nil
}

// fileSHA256 文件内容摘要；文件缺失/读失败返回占位串（调用方视作"内容未知"→ 有变更）。
func fileSHA256(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "(unreadable)"
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
