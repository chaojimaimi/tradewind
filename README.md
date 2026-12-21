# Tradewind · 信风

<p align="center">
  <img src="apps/menubar/assets/brand-mark-mono.svg" width="120" alt="Tradewind 品牌标形">
</p>

<h1 align="center">Tradewind · 信风</h1>

<p align="center">
  <a href="#全部子命令"><img alt="status" src="https://img.shields.io/badge/status-M3%20%E4%BD%93%E9%AA%8C%E5%AE%8C%E5%96%84-2FB6DC"></a>
  <a href="https://github.com/chaojimaimi/tradewind/releases/latest"><img alt="release" src="https://img.shields.io/github/v/release/chaojimaimi/tradewind"></a>
  <img alt="platform" src="https://img.shields.io/badge/platform-macOS%2013%2B-lightgrey">
  <img alt="core" src="https://img.shields.io/badge/core-mihomo%20v1.19.34-4FDCE4">
  <a href="LICENSE"><img alt="license" src="https://img.shields.io/badge/license-MIT-blue"></a>
</p>

个人代理管理工具（macOS 优先）：Go 控制面 + 外挂 mihomo 内核 + Swift 菜单栏壳 + 特权服务（TUN 模式）。
设计哲学：不自研代理内核，自建控制面；所有变更走"改配置 → 合成 → 热重载"单一管线。

两种接管形态，可同时开启：**系统代理**（`tradewind sysproxy on`，用户态内核）与 **TUN 模式**
（`tradewind tun on`，内核由 root 特权服务托管，接管全部流量，不依赖系统代理设置）。

- 设计文档：`docs/DESIGN.md`（仅本地留存）
- 内核：mihomo（外挂进程，锁版本，随发布物携带，许可独立）
- 许可：本项目代码 MIT；捆绑 mihomo 时附其许可与上游源码 tag 指引

## 安装

```bash
# 构建单二进制（版本注入）
scripts/build.sh                      # → dist/tradewind
# 构建菜单栏壳（SPM；除 Sparkle 2.9.1 外零第三方依赖，自动嵌入 Sparkle.framework 并签名）
apps/menubar/build.sh                 # → apps/menubar/dist/Tradewind.app
```

### 发布物（GitHub Release）

每个正式版附六个资产（`<版本>` 形如 `v0.5.0-m3f13`）：

| 资产                                               | 用途                                                                                                                             |
| -------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------- |
| `tradewind-<版本>-darwin-arm64.dmg` + `.sha256`    | 一体化安装包（首选，打开即进入安装器）                                                                                           |
| `tradewind-<版本>-darwin-arm64.tar.gz` + `.sha256` | 命令行/脚本化安装的整包：`tradewind`、`Tradewind.app`、`bin/mihomo`、`ui/`（metacubexd）、`third_party/` 许可全文与 `NOTICE.txt` |
| `Tradewind.app.zip` + `appcast.xml`                | Sparkle 更新源（EdDSA 签名），供菜单栏壳「检查更新」使用                                                                         |

### 公开安装（Release 下载，免构建）

无需克隆与构建，直接从 [Releases](https://github.com/chaojimaimi/tradewind/releases/latest) 下载。

**首选：DMG 一体化安装包** —— 下载 `tradewind-<版本>-darwin-arm64.dmg` 并双击挂载：

1. **打开 DMG 里的 Tradewind**（不是拖拽——打开即进入安装器：应用本体落「应用程序」，
   内核/网页面板/命令行工具落 Tradewind 数据目录）。
2. 点「开始安装」。
3. 可选勾选「在终端可用 tradewind 命令」：创建指向 Tradewind 管理副本的 `tradewind`
   链接并接管该命令（需输入一次管理员密码；之后 `self-update` 只升级数据目录真身，
   链接自动跟随）。
4. **首次打开 Gatekeeper 放行**：签名无公证，直接双击会被拦截——到**系统设置 →
   隐私与安全性 → 仍要打开**（macOS 15 起右键「打开」已不能绕过，见 DESIGN §7.7）。
5. 启动：点击菜单栏 Tradewind 图标，或终端 `tradewind start`（Ctrl+C 优雅退出并还原系统代理）。
6. 升级：壳自身更新由 Sparkle 托管——每日自动检查，发现新版本时只在菜单栏图标右上挂琥珀色
   小圆点、右键菜单首项出现「有新版本 vX 可用…」（不弹窗），点击该项或关于页「检查更新」
   才进入升级窗。CLI+内核 `tradewind self-update`（自动回滚）；网页面板
   `tradewind self-update --panel`；TUN 模式下升级 CLI/内核后须执行一次
   `tradewind tun reinstall`（见「TUN 模式与特权服务」）。守护每日自动检查三组件
   （CLI/内核/面板），有新版本时系统通知一次，右键菜单出现「组件更新可用…」，关于页
   「组件更新」区块可手动逐项升级（也可关检查：`tradewind settings set update_check_enabled off`）。

注：重跑**旧版** DMG 会把数据目录里的 CLI 换回旧版（恢复：`tradewind self-update`）；
「应用程序」里的 app 副本不会被降级（已装版本更新时安装器跳过）。习惯性拖拽到
「应用程序」只装 app 本体——数据面（内核/面板/CLI）仍需打开 DMG 里的 Tradewind 安装。

**命令行/脚本化安装：tarball** —— 下载 `tradewind-<版本>-darwin-arm64.tar.gz` 并解压安装：

```bash
tar -xzf tradewind-<版本>-darwin-arm64.tar.gz
mkdir -p /opt/homebrew/bin && cp tradewind /opt/homebrew/bin/   # 或 /usr/local/bin（PATH 内即可）
cp -R Tradewind.app /Applications/
mkdir -p ~/Library/Application\ Support/tradewind
cp -R bin ui ~/Library/Application\ Support/tradewind/          # 内核（含 sha256 sidecar）+ 面板资源落数据目录
```

1. **首次打开 Gatekeeper 放行**：签名无公证，直接双击会被拦截——到**系统设置 →
   隐私与安全性 → 仍要打开**（macOS 15 起右键「打开」已不能绕过，见 DESIGN §7.7）。
2. 启动：点击菜单栏 Tradewind 图标，或终端 `tradewind start`（Ctrl+C 优雅退出并还原系统代理）。
3. 升级：`tradewind self-update`（CLI+内核自动回滚）；网页面板 `tradewind self-update --panel`；
   app 内关于页"检查更新"由 Sparkle 托管。每日自动检查见上文「升级」段的更新中心说明。

注：`version --check` / `self-update` 公开仓匿名可用（60 req/h/IP）；私有仓场景配置
`release_token`：`gh auth token > ~/Library/Application\ Support/tradewind/release_token && chmod 600 ~/Library/Application\ Support/tradewind/release_token`。

### 数据目录

`~/Library/Application Support/tradewind/`（测试/隔离用 `TRADEDWIND_HOME` 覆盖）：设置、订阅与
运行状态，`bin/`（内核）与 `ui/`（面板资源），以及 CLI 托管副本 `tradewind`（菜单栏壳定位
CLI 的兜底位置，DMG 安装器默认装在这里）。

## 快速上手（CLI）

```bash
tradewind add <订阅URL> | --file <path> [--name NAME]   # 导入订阅（校验通过才落盘）
tradewind start                                          # 前台运行；Ctrl+C 优雅退出（还原系统代理）
tradewind status                                         # 内核/系统代理/订阅概览
tradewind stop                                           # SIGTERM 运行实例
tradewind autostart on                                   # LaunchAgent：登录自启 + 崩溃拉回
tradewind tun on                                         # TUN 模式（首次自动安装特权服务，弹管理员授权）
```

## 全部子命令

| 命令                                                    | 说明                                                                                             |
| ------------------------------------------------------- | ------------------------------------------------------------------------------------------------ |
| `add <url> \| --file <path> [--name NAME]`              | 导入订阅（校验通过才落盘）并置为当前                                                             |
| `update [UID\|current\|all]`                            | 手动更新订阅（remote 型）；运行中热重载                                                          |
| `update check [--json]`                                 | 检查三组件（CLI / 内核 / 面板）更新                                                              |
| `list [--json]`                                         | 订阅表（uid/名称/类型/更新时间/流量/到期）                                                       |
| `use <UID\|NAME>`                                       | 切换当前订阅（快照回写 + 热重载）                                                                |
| `subs delete <UID\|NAME> [--force]`                     | 删除订阅（当前订阅需 `--force`，删除后落裸内核态）                                               |
| `subs interval <UID\|NAME> <off\|1\|12\|24>`            | 按订阅设置自动更新间隔（小时；`off` 为真实关闭）                                                 |
| `subs rename <UID\|NAME> <NEW_NAME>`                    | 订阅别名                                                                                         |
| `enhance show\|set\|clear <slot> [--json]`              | 增强链四槽（global-merge / rules / proxies / groups）；`set` / `clear` 先过 `mihomo -t` 语义校验 |
| `start [--no-sysproxy]`                                 | 前台运行（冒烟/开发用 no-sysproxy 隔离）                                                         |
| `stop`                                                  | 停止并精确还原系统代理                                                                           |
| `status [--json]`                                       | 概览；`--json` 机器可读（壳专用）；内核异常时退出码 1                                            |
| `nodes [GROUP]` / `select <GROUP> <NODE>`               | 节点查看/切换                                                                                    |
| `unpin <GROUP>`                                         | 清除 URLTest 组的手动固定，恢复自动选择                                                          |
| `delay [GROUP]`                                         | 延迟测试（并发 ≤8）                                                                              |
| `mode [rule\|global\|direct]`                           | 出站模式查看/热切换（崩溃重启不回退）                                                            |
| `sysproxy on\|off`                                      | 系统代理开关（幂等；on 需内核运行）                                                              |
| `tun on\|off\|status`                                   | TUN 模式开关与诊断（经特权服务，见「TUN 模式与特权服务」）                                       |
| `tun install\|reinstall` / `tun uninstall`              | 特权服务安装 / 重装 / 卸载（首次 `tun on` 自动安装）                                             |
| `settings [get [--json]] \| set <key> <value> \| reset` | 应用设置（白名单键见下）；写后热重载                                                             |
| `autostart on\|off\|status [--json]`                    | LaunchAgent 登录自启（崩溃自动拉起）                                                             |
| `panel [--url]`                                         | metacubexd 面板；`--url` 仅打印入口                                                              |
| `self-update [--core\|--panel] [--json]`                | 升级 CLI / 内核 / 网页面板（自动回滚）                                                           |
| `version [--check] [--json]`                            | 版本；`--check` 与 GitHub 最新 release 比对                                                      |

退出码：`0` 成功；`1` 命令失败（含 `tun on|off` 回滚成功——回滚不等于成功）；`2` 用法错误。
`update check` / `version --check` / `self-update` / `enhance` / `autostart status` 的 `--json`
形态恒退出 `0`、错误折进单行 JSON；`status` 的内核异常退出码 `1` 在 `--json` 下不变。

**`settings` 白名单键**（`settings get` 不带参数即查看；布尔值写 `on|off`）：`mixed_port`（默认
7897）、`gateway_port`（面板网关，默认 39097）、`panel_enabled`、`allow_lan`（TUN 模式下不可开，
见「已知限制」）、`pac_mode`（系统代理改用 PAC 形态）、`bypass_domains`（逗号分隔，空串恢复
缺省集）、`update_check_enabled`、`log_retention_days`（默认 14）。多数键写后热重载；
`mixed_port` 变更且系统代理已应用时自动迁移到新端口；`gateway_port` / `panel_enabled` 重启后
生效。`tun_enabled` 不可经 `settings set` 直写，只由 `tradewind tun on|off` 编排管理。
`list --json`、`autostart status --json` 与 `settings get --json` 输出机器可读单行 JSON，
是菜单栏壳的数据源。

## TUN 模式与特权服务

TUN 模式下内核以 root 运行、接管全部流量（不依赖系统代理设置）。root 内核由常驻特权服务
`tradewind-service`（launchd 系统级守护 `io.github.chaojimaimi.tradewind.service`）托管：

```bash
tradewind tun on          # 开启；服务未安装时自动安装（弹一次管理员授权）
tradewind tun status      # 服务状态 / helper 与内核副本是否陈旧 / core.sock 健康
tradewind tun off         # 关闭，回到用户态内核
tradewind tun reinstall   # 重装特权服务（self-update 或 self-update --core 之后需要）
tradewind tun uninstall   # 卸载特权服务（任何时候可用）
```

- `tun install|reinstall|uninstall` 以普通用户运行，CLI 经系统弹窗自提权——**不要加 `sudo`**
  （root 下直接拒绝）。
- `self-update` / `self-update --core` 之后服务里的 helper / 内核副本会陈旧：`tun status` 显示
  `stale` 并提示，此时 `tun on` 与 `tun install` 都会被拦——执行 `tradewind tun reinstall`（`tun install`
  只做首次安装与幂等检查，不重装已安装的服务）。重装需在授权弹窗点「好」（批准后数秒内断流；
  取消则零改动）。
- TUN 形态（`tun_enabled: true`）下 `self-update --core` 会一键完成两步：换盘用户侧副本后自动链
  `tun reinstall` 同步 root 内核副本并重收敛会话（授权弹窗 + 数秒断流一次到位；取消授权则用户侧
  新副本保留，重试升级不再重复下载，直接补弹授权）。用户态（TUN 关）升级成功后特权服务副本仍
  陈旧，需手动 `tun reinstall`；TUN 形态的更新检查以 root 副本版本为准。
- TUN 开启时 `tradewind start`（含开机自启）仍是用户态守护，内核由服务以 root 托管；系统代理
  开关与 TUN 相互独立、可同时开启。
- `tun on|off` 任一步失败会自动回滚，并以非零退出码如实报告。

## 菜单栏壳（Tradewind.app）

功能：菜单栏图标三态（品牌色+右下绿点 = 运行且已接管〔系统代理或 TUN 任一开启〕/ 品牌色 =
运行但未接管 / 灰色半透明 = 已停止），右上琥珀色小圆点 = 有新版本可用；popover 主面板（状态卡
与主开关、当前节点按真实出口归属渲染、出站模式切换、系统代理与 TUN 开关、速率图与今日流量、
策略组与节点切换、测速/恢复自动）；全局启停快捷键 ⌥⇧T（可关）；右键菜单（「有新版本
可用…」/「组件更新可用…」/「退出壳」——只退壳，内核继续运行；面板底部 ⏻ 才是停内核并还原
代理）。设置窗口五页：订阅管理（增删改、更新、`tradewind://import` 一键导入确认）、连接与流量
（连接表与大速率图）、通用（主题、菜单栏速率、端口与入站、TUN/PAC/绕过域名、订阅自动更新
间隔、开机自启、日志保留）、增强链（四槽编辑，保存即 `mihomo -t` 校验）、关于（Sparkle
「检查更新」+ 组件更新中心 + 版本信息）。

**节点旗帜映射**（M3 批①）：节点名旁的国旗 emoji 由 `CountryFlag` 四级匹配生成——
① 名称已含旗帜 emoji → 直通；② 中文区名最长匹配（含 印尼/沙特 等短形别名）；
③ 英文：两字码仅整 token 匹配（`US-01`→🇺🇸，但 `AUSTIN-01`→🌐 禁子串误判）+
英文城市名精确大小写子串（`Tokyo-01`→🇯🇵）；④ 兜底 🌐。误匹配仅为观感层面，无功能影响。

**视觉保真②**（M3 批①.5）：popover 底色改显式双主题 tokens（冷白 `#F2F6F8` / 冷黑
`#26292E`，近似 demo 半透明+blur 合成）；出站模式分段与底部按钮自绘对齐 demo
（胶囊分段容器/选中钮三层色阶、底部等宽按钮、红⏻——⏻ 保留 SF Symbol 防字体回退）；
节点列表修复确定性高度（≤5 行全显、>5 行固定 168pt 滚动——修复 NSPopover
fittingSize 路径下 maxHeight 收缩为 0 致整块不渲染）；延迟徽标按四档延迟色阶着色
（≤200 绿 / ≤500 黄 / >500 红 / 未测灰）；速率符号改 ▼▲ 文本、今日流量加 ↓ 前缀。

### 安装与启动

1. 将 `Tradewind.app` 拷入 `/Applications`（或任意位置）。
2. **Gatekeeper 放行**：首次打开请到**系统设置 → 隐私与安全性 → 仍要打开**
   （自签身份无公证，直接双击会被拦截；macOS 15 起右键「打开」已不能绕过 Gatekeeper；
   自用可接受，见 DESIGN §7.7）。
3. 壳按 `TRADEDWIND_CLI` 环境变量 → `/opt/homebrew/bin/tradewind` → `/usr/local/bin/tradewind`
   → 数据目录托管副本的顺序定位 CLI（DMG 安装器默认装最后一种，不装终端命令也能用）；
   都找不到时面板降级并给出引导。
4. 数据面凭据来自 `tradewind status --json` 的 `panel_url`（面板网关 token 入口）。

## 已知限制

- 壳关闭期间今日流量欠计（mihomo 无聚合端点）。
- TUN 模式下面向局域网的入站一律不收：`allow_lan` 开启时归一化器拒绝加载，内核不会监听
  局域网。TUN 开启期间 `settings set allow_lan on` 会被直接拒绝、不落盘（需要局域网共享请先
  `tun off`）。若设置里遗留了 `allow_lan: on`（旧版本留下的），`tun on` 会被预检拦住，按提示
  执行 `tradewind settings set allow_lan off` 即可。
- URLTest 组在壳内不可手动选点（按延迟自动切换）；经 CLI `select` 或网页面板固定过后，
  `tradewind unpin <GROUP>` 或面板「恢复自动」可解除。
- 增强链的 Script.js 槽为占位（后续版本）。
- 签名无公证：每台新机器首次打开都需手动放行 Gatekeeper。

## 安全说明

- 订阅 URL 与 secret 均以 600 权限存储，目录 700。
- 内核控制面仅 unix socket + 随机 secret；浏览器面板经网关 token 入口 + 会话 cookie。
- 系统代理写入前按网络服务备份，退出/崩溃后精确还原（绝不留指向死端口的代理）。
- 特权服务（仅 TUN 模式安装）：root 常驻进程 `tradewind-service`。唯一认证闸是 unix socket
  对端 uid 白名单（`service.json` 锚定，root 属主）；协议只有 `{action, generation}`、不带任何
  路径；内核工作目录 root 专属（`/Library/Application Support/Tradewind/service-data`，
  root:wheel 0700）；服务对用户数据目录只做「属主校验 + 不跟随符号链接 + 大小上限」的只读
  访问，零写入。
- 壳与面板访问内核 API 只经白名单代理（29 条路由；`PATCH /configs` 仅放行 `mode` 键）——
  端口、TUN 等配置不可经面板改动；TUN 形态的配置先过归一化器（白名单键面，拒绝
  `external-controller`、`allow-lan` 等监听面）。
- 特权服务的安装/卸载经系统授权弹窗自提权，提权脚本经标准输入交付、不落盘、不进 argv。

## 开发

```bash
scripts/check.sh                   # 统一门禁：gofmt / vet / go test / -race 6 包 / 脚本语法 / release_test
scripts/check.sh --with-swift      # 追加壳门禁（swift build + swift test 全量；勿 --filter）
scripts/smoke.sh                   # 六阶段 E2E（阶段③实接管系统代理并精确还原）
scripts/release.sh <版本> --upload  # 发版：须先打 tag；DRY_RUN=1 预检，--no-deploy 跳过本机换装
```

- Go 测试不连真实的特权服务（`internal/app` 的 TestMain 护栏）；壳测试的 `UpdateService`
  一律 `startsUpdater: false`，不触发真实的 Sparkle 检查。
- `apps/menubar/build.sh` 会重写 `apps/menubar/dist/Tradewind.app`：有旧壳正从该路径运行时
  默认不杀，需要换装时设 `TRADEWIND_KILL_RUNNING=1`。
