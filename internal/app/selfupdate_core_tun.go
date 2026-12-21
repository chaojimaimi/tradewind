// selfupdate_core_tun.go：SelfUpdateCore 的 TUN 形态分支（批⑱根因修复①）。
//
// 根因：TUN 形态下握手探的是特权服务托管的 root 内核副本（锚 core_bin，经 broker
// socket 服务于 TUN 会话），而旧实现只换用户侧 ~/Library/.../bin/mihomo 且沿用
// 「换盘 → 拉回 → /version 握手 → 不等 → 回滚」管线——版本永不等，必自动回滚。
// 修复：换盘用户侧后一键链 tunInstallWith(force=true)（reinstall：同步 root 副本 +
// 重收敛 TUN 会话，用户已拍板的一键链），全程不 stop / 不 kickstart / 不握手 /
// 不回滚——停核随 reinstall 提权脚本内的 bootout 发生在授权之后（批⑯ G1）。
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/chaojimaimi/tradewind/internal/paths"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// rootCoreCopyVersion 回读特权服务托管的 root 内核副本版本（锚 core_bin 路径，
// -v 首行取版本 token）。锚缺失/旧布局（loadTunAnchor ok=false）或回读失败 →
// ("", false)——调用方按「root 副本状态未知」处理（不早退，继续完整换盘链）。
// WHY 经 env.runBinaryVersion：与 user form 同一回读缝隙，测试按文件内容注入
// 版本（绝不 exec 真实 root 路径）。
func rootCoreCopyVersion(env selfUpdateEnv) (string, bool) {
	cfg, ok := loadTunAnchor()
	if !ok {
		return "", false
	}
	out, err := env.runBinaryVersion(cfg.CoreBin, "-v")
	if err != nil {
		return "", false
	}
	ver := extractCoreVersion(out)
	if strings.TrimSpace(ver) == "" {
		return "", false
	}
	return ver, true
}

// selfUpdateCoreTunForm 是 SelfUpdateCore 的 TUN 形态分支（批⑱）：换盘用户侧 →
// 一键链 tun reinstall 同步 root 副本。返回 (updated_to, note, err)；note 是漂移
// 态（服务未安装）下的指引；链 reinstall 失败 → 返回空 tag/note 与带指引的错误
// （用户侧新副本保留，不回滚）。
func selfUpdateCoreTunForm(ctx context.Context, home paths.Home, env selfUpdateEnv) (string, string, error) {
	// 步 1：上游 latest + asset 定位（与 user form 步 1 相同）
	client := env.newUpstreamClient()
	rel, err := client.UpstreamLatestRelease(ctx)
	if err != nil {
		return "", "", err
	}
	tag := rel.Tag
	asset, ok := rel.AssetByName(coreAssetName(tag))
	if !ok {
		return "", "", fmt.Errorf("app: 上游 %s 缺资产 %s（名字不符中止）", tag, coreAssetName(tag))
	}
	// 步 2：本地早退判定（全本地读，不出网探针）
	//   a) root 副本已是 tag 且用户侧 bin/sidecar 一致 → nothing to do。WHY 要求用户
	//      侧一致：链 reinstall 拷的是用户侧 bin——root 已新而用户侧陈旧时，reinstall
	//      反而会把 root 副本降级回旧版，宁可早退不动。
	if rv, rok := rootCoreCopyVersion(env); rok && rv == tag && coreBinSidecarConsistent(home) {
		fmt.Fprintf(env.progress, "内核已是最新（root 副本 %s），nothing to do\n", tag)
		refreshUpdatesSlotWarn(home, env.progress, updateSlotCore, tag, tag)
		return tag, "", nil
	}
	//   b) 用户侧副本已是 tag 且 bin/sidecar 一致（上次换盘后链 reinstall 失败的
	//      重试暂存态）→ 快路径：跳过下载换盘，直接链 reinstall 同步 root 副本。
	if uout, uerr := env.runBinaryVersion(home.Bin(), "-v"); uerr == nil &&
		strings.Contains(strings.SplitN(uout, "\n", 2)[0], tag) && coreBinSidecarConsistent(home) {
		fmt.Fprintf(env.progress, "用户侧副本已是 %s，跳过下载，直接同步 root 副本\n", tag)
		note, chainErr := chainTunReinstallOrNote(home, env, tag)
		if chainErr != nil {
			return "", "", chainErr
		}
		return tag, note, nil
	}
	// 步 3：下载 → digest 优先校验（缺失降级）→ gunzip → 试运行 -v 回读（照抄 user form 步 3）
	gzPath := home.Join("mihomo-update.gz")
	defer os.Remove(gzPath)
	fmt.Fprintf(env.progress, "downloading %s ...\n", asset.Name)
	if err := downloadUpstreamAssetToFile(ctx, client, asset, gzPath); err != nil {
		return "", "", err
	}
	if err := verifyUpstreamDigest(asset, gzPath); err != nil {
		return "", "", err
	}
	candidate := home.Join("mihomo-update.bin")
	defer os.Remove(candidate)
	if err := gunzipFile(gzPath, candidate); err != nil {
		return "", "", err
	}
	if err := os.Chmod(candidate, 0o755); err != nil {
		return "", "", fmt.Errorf("app: chmod candidate: %w", err)
	}
	if out, err := env.runBinaryVersion(candidate, "-v"); err != nil ||
		!strings.Contains(strings.SplitN(out, "\n", 2)[0], tag) {
		return "", "", fmt.Errorf("app: 候选内核 -v 回读不含 %s；中止不动盘", tag)
	}
	// 换盘锁段（照抄 user form：prev 轮换 → swap → sidecar 重写，acquireDaemonLock
	// 有界 35s；段内失败先收敛/还原再显式 Release——禁 defer，锁只在调用层加）。
	// TUN 分支收窄：锁外既不 reachable/stopCore/waitReady/kickstart、无握手、也无
	// 回滚——停核由链内 reinstall 的提权脚本负责（bootout 在授权之后）。
	lock, err := acquireDaemonLock(home)
	if err != nil {
		return "", "", err
	}
	prev, prevSidecar := home.Bin()+".prev", home.Sidecar()+".prev.sha256"
	hasPrev := false
	if _, err := os.Stat(home.Bin()); err == nil {
		if err := os.Rename(home.Bin(), prev); err != nil {
			lock.Release()
			return "", "", fmt.Errorf("app: keep prev core: %w", err)
		}
		if err := os.Rename(home.Sidecar(), prevSidecar); err != nil {
			_ = os.Rename(prev, home.Bin()) // 收敛半途态
			lock.Release()
			return "", "", fmt.Errorf("app: keep prev sidecar: %w", err)
		}
		hasPrev = true
	} else if !errors.Is(err, os.ErrNotExist) {
		lock.Release()
		return "", "", err
	}
	if err := replaceBinary(candidate, home.Bin()); err != nil {
		restorePrevCore(home, hasPrev, prev, prevSidecar)
		lock.Release()
		return "", "", err
	}
	// 重写 mihomo.sha256 sidecar（F6 格式 <hex>  <绝对路径>，crypto/sha256 本地算）
	sum, err := sha256SumFile(home.Bin())
	if err != nil {
		restorePrevCore(home, hasPrev, prev, prevSidecar)
		lock.Release()
		return "", "", err
	}
	if err := store.WriteFileRaw(home.Sidecar(), []byte(fmt.Sprintf("%s  %s\n", sum, home.Bin()))); err != nil {
		restorePrevCore(home, hasPrev, prev, prevSidecar)
		lock.Release()
		return "", "", err
	}
	lock.Release()
	// 步 4：链 reinstall（锁外）——同步 root 副本 + 重收敛 TUN 会话
	note, chainErr := chainTunReinstallOrNote(home, env, tag)
	if chainErr != nil {
		return "", "", chainErr
	}
	return tag, note, nil
}

// chainTunReinstallOrNote 是 TUN 分支换盘（或快路径）后的共同收尾：服务已安装 →
// 链 env.chainTunReinstall（一键 tunInstallWith(force=true)）；未安装（漂移态：
// settings 说 TUN 开而服务不在）→ 仅保留用户侧新副本，note 给出指引。返回
// (note, err)：链失败 → 不回滚用户盘（新副本保留为重试暂存——下次运行走快路径 b
// 不再下载），err 带「重试/手动 reinstall」指引；漂移态 → note 非空、err nil。
func chainTunReinstallOrNote(home paths.Home, env selfUpdateEnv, tag string) (string, error) {
	if !serviceConfigInstalled() {
		const note = "特权服务未安装：已仅更新用户侧内核副本；请执行 tradewind tun install（或 tradewind tun off 关闭 TUN 形态）"
		refreshUpdatesSlotWarn(home, env.progress, updateSlotCore, tag, tag)
		return note, nil
	}
	fmt.Fprintln(env.progress, "chaining tun reinstall...")
	if err := env.chainTunReinstall(home); err != nil {
		return "", fmt.Errorf("app: 内核已换盘（用户侧 %s），但 tun reinstall 失败：%w；可重试升级，或手动执行 tradewind tun reinstall", tag, err)
	}
	fmt.Fprintf(env.progress, "core self-updated -> %s (root copy synced, TUN session reconverged)\n", tag)
	refreshUpdatesSlotWarn(home, env.progress, updateSlotCore, tag, tag)
	return "", nil
}
