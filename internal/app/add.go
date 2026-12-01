package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
	"github.com/chaojimaimi/tradewind/internal/subscription"
)

// AddSource 是 add 子命令的输入：URL 与本地文件二选一。
type AddSource struct {
	URL      string
	FilePath string
	Name     string
}

// Add 导入订阅（含校验），写入 profiles/<uid>.yaml 并成为 current。
// URL 拉取失败或校验不过 → 不落盘、返回错误（M0-plan §4）。
// 订阅校验通过后、落盘前过内核语义预检（批⑨ P1-1，同 Use/update 先例收口 -t
// 绕过窗口）：新内容与增强层合成后过不了 mihomo -t → 显式报错不落盘、索引
// 零变化（新 uid 无增强层无妨，全局层照常参与合成——校验的正是导入后生效的东西）。
// mutation.lock 覆盖 fetch→SaveIndex→Synthesize→PUT 全程（M2-plan §2.2）。
func Add(ctx context.Context, home paths.Home, src AddSource) error {
	if (src.URL == "") == (src.FilePath == "") {
		return fmt.Errorf("app: provide either <url> or --file <path>, not both/neither")
	}
	lock, err := AcquireMutationLock(home)
	if err != nil {
		return err
	}
	defer lock.Release()
	body, url, name, err := loadSource(ctx, src)
	if err != nil {
		return err
	}
	if err := subscription.Validate(body); err != nil {
		return err // 校验不过不落盘
	}
	uid, err := store.NewUID()
	if err != nil {
		return err
	}
	if err := precheckCandidateBytes(home, uid, body); err != nil {
		return err // 预检拒绝零落盘（profiles/索引/current 均不变）
	}
	item := store.ProfileItem{
		UID:     uid,
		Type:    store.ProfileTypeFile,
		Name:    name,
		File:    uid + ".yaml",
		Updated: time.Now().Unix(),
	}
	if url != "" {
		item.Type = store.ProfileTypeRemote
		item.URL = url
	}
	if err := store.SaveProfileFile(home, item.File, body); err != nil {
		return err
	}
	idx, err := store.LoadIndex(home)
	if err != nil {
		return err
	}
	// 触发三（M1-plan §4.3）：切换 current 前对旧订阅快照回写（内核可达时）；
	// 此刻内核仍运行旧配置，快照归属旧订阅
	if err := snapshotBeforeSwitch(ctx, home, &idx); err != nil {
		return err
	}
	idx.Items = append(idx.Items, item)
	// 导入即切换 current（同一管线是 M1 多订阅管理的正确基础，M0-plan §4）
	idx.Current = uid
	if err := store.SaveIndex(home, idx); err != nil {
		return err
	}
	fmt.Printf("added %q (uid %s, %s) as current\n", item.Name, uid, item.Type)
	return ReloadIfRunning(ctx, home)
}

// maxSourceReadSize 是 add 本地文件路径的读入上限（33MiB 档 = Validate 的 32MiB
// 闸门 + 余量，批⑩ P2-12）：io.LimitReader 把闸门前置到读入内存之前——截断后的
// 超大文件仍会被 subscription.Validate 按体积显式拒绝（报错带明确数值）。
const maxSourceReadSize = 33 << 20

// loadSource 拉取 URL 或读取本地文件，并推导默认名称。
func loadSource(ctx context.Context, src AddSource) (body []byte, url, name string, err error) {
	if src.FilePath != "" {
		f, err := os.Open(src.FilePath)
		if err != nil {
			return nil, "", "", fmt.Errorf("app: read file: %w", err)
		}
		defer f.Close()
		// 批⑩ P2-12：无界 os.ReadFile 换 LimitReader 有界读——病态超大文件绝不
		// 整体进内存（>33MiB 部分被截断，Validate 随后按 >32MiB 显式拒绝）
		body, err = io.ReadAll(io.LimitReader(f, maxSourceReadSize))
		if err != nil {
			return nil, "", "", fmt.Errorf("app: read file: %w", err)
		}
		name = src.Name
		if name == "" {
			base := filepath.Base(src.FilePath)
			name = strings.TrimSuffix(base, filepath.Ext(base))
		}
		return body, "", name, nil
	}
	res, err := subscription.Fetch(ctx, nil, src.URL)
	if err != nil {
		return nil, "", "", err
	}
	name = src.Name
	if name == "" {
		name = hostOf(src.URL)
	}
	return res.Body, src.URL, name, nil
}

// hostOf 从 URL 提取 host 作为默认订阅名（不含查询串，避免泄露 token）。
func hostOf(rawURL string) string {
	s := rawURL
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	return s
}
