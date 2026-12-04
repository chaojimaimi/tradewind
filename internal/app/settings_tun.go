// settings_tun.go：TUN × allow-lan 的两道用户侧闸（批⑰ G2）。
//
// 服务端归一化器对 TUN 形态硬拒 allow-lan: true（面向局域网的入站一律不收，见
// service 包 tunDeniedBoolKeys）。但 settings 写编排是「先落盘后 reload、失败不回滚」：
// TUN 开启时 `settings set allow_lan on` 会把 true 写进 settings.yaml，随后的 reload 被拒绝——
// 内核从未接受它，磁盘上却留着 true，之后的 `tun on` 也被归一化预检拦住。
//   - 写侧：翻开在落盘之前拒绝（applySettingsMutationWith → rejectAllowLanUnderTun）；
//   - 读侧：预检拒绝的键是 allow-lan 时，错误里直接给出修复命令（tunPrecheckHint）。
package app

import (
	"errors"

	"github.com/chaojimaimi/tradewind/internal/service"
	"github.com/chaojimaimi/tradewind/internal/store"
)

// errSettingsAllowLanUnderTun TUN 开启时把 allow_lan 翻到开的拒绝（落盘之前，设置未改动）。
var errSettingsAllowLanUnderTun = errors.New(
	"app: TUN 模式下不能开启 allow_lan（局域网入站一律不收）；需要局域网共享请先 `tradewind tun off`（未改动设置）")

// rejectAllowLanUnderTun 只拦「翻开」这一步转变：before 关、after 开、且 TUN 开启。
// WHY 不拦「TUN 开启且 allow_lan 已是 true」的其余写入：那是旧版本留下的半态，用户此时改别的键
// （如 mixed_port）应看到那个键自己的后果（reload 被归一化器拒），而不是一句与他无关的 allow_lan
// 报错；带他走出半态的两条路——关掉 allow_lan、settings reset——本函数都放行。
func rejectAllowLanUnderTun(before, after store.Settings) error {
	if after.TunEnabled && !before.AllowLan && after.AllowLan {
		return errSettingsAllowLanUnderTun
	}
	return nil
}

// tunPrecheckHint `tun on` 归一化预检的拒绝提示：拒绝键是 allow-lan 时给出修复命令（旧版本在
// TUN 开启时写下的 allow_lan: true 半态，只有这一条路能走出去）。其余键无提示。
func tunPrecheckHint(rej *service.Rejection) string {
	if rej != nil && rej.Key == "allow-lan" {
		return "；请执行 `tradewind settings set allow_lan off`"
	}
	return ""
}
