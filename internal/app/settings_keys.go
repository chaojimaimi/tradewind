package app

// SettingsKeys 返回 `settings set` 白名单键（副本）。cmd 的 usage 文本与「unknown key」报错
// 同源于 settingsKeys——此前 usage 手写的列表漂移到只剩 5 个键（批⑰ G3）。
func SettingsKeys() []string {
	return append([]string(nil), settingsKeys...)
}
