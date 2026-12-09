# Pandora 风控与内鬼排查系统重构设计（Guard v2）

> 关联任务：`pandora-guard/001-guard-redesign` | 状态：设计 + 两轮对抗自查 + 离线回放验证  
> 本文所有对现网代码行为的描述均标注 `已验证（文件:行号）` 或 `推测`；仓库公开，所有示例 IP、域名与账号均已脱敏。

---

## 一、现状总览与根因诊断：为什么「条件多但抓不到真坏人、还误伤正常人」

当前安全体系由 **5 套彼此割裂的子系统**组成，各自独立采数、缺少统一基础设施上下文与证据去重：

1. **离线行为规则引擎**（`panel/internal/module/security/service/behavior_job.go`、`panel/internal/module/security/service/behavior_rules.go`）：10 分钟调度一次，回看 `behaviorWindow = 7 * 24 * time.Hour` 最多 300,000 条订阅拉取日志，加上节点侧 3 条规则与入口侧 2 条规则，共 **17 条规则**线性累加；`Score >= 50 && Rules >= 2` 进 `watch`，再有至少 1 条 `Strong: true` 且 `Score >= 80` 进 `would_ban`（已验证：`panel/internal/module/security/service/behavior_rules.go:25-34`、`panel/internal/module/security/service/behavior_rules.go:131-149`）。
2. **订阅/网站实时风控路径**（`panel/internal/module/security/service/check.go`、`panel/internal/module/security/service/score.go`、`panel/internal/module/security/service/enum.go`、`panel/internal/module/security/service/autoban.go`）：实时拦截、Redis HLL 24 小时不同 IP 计数、每日拉取额度与自动临时封禁，迁移后缺省全关/`0`（已验证：`panel/db/migrations/00127_guard_quota_autoban.sql:13-18`、`panel/internal/module/security/service/score.go:14`）。
3. **节点 L3–L7 防御画像**（`panel/internal/pkg/defprofile/profile.go`、`panel/internal/pkg/defprofile/score.go`、`panel/internal/pkg/defprofile/decide.go`）：根据节点上上报的扫描/探测小时汇总生成 0–100 画像并做 L4/L5 决策；但通过 `ScannerSources` 把任何 ≥3 次扫描事件的来源反查关联给在线账号（已验证：`panel/internal/module/security/service/defense_scanner_sources.go:13-35`）。
4. **内鬼库与隔离工具链**（`panel/internal/module/security/service/insiders.go`、`panel/internal/module/security/service/insider_accounts.go`、`panel/internal/module/security/service/watch_groups.go`、`panel/internal/module/subscription/service/insider_group.go`）：
   - `guard_insiders` 仅增不删存放风险情报邮箱与 IP，但代码明确注明「名单不参与任何防御判定」（已验证：`panel/internal/module/security/service/insiders.go:105`、`panel/db/migrations/00165_guard_insiders.sql:2-3`）。
   - `guard_insider_account_events`（假线路 + 轮换 `proxy_uuid` / 专用 SNI）与 `guard_watch_groups`（分组下发诱饵 host）完全依赖人工操作，不接入行为评估与自动入/退组候选（已验证：`panel/internal/module/security/service/insider_accounts.go:16-18`、`panel/internal/module/security/service/watch_groups.go:20-23`）。
5. **审计同源 IP 聚类**（`panel/internal/module/audit/service/ops.go`、`panel/internal/module/audit/service/ops_types.go`、`panel/internal/module/audit/repo/ops.go`）：独立按 90 天审计 `ip_hash` 做注册聚类并内置 `SharedEgressRegistrations = 20` 识别共用出口（已验证：`panel/internal/module/audit/service/ops_types.go:14-22`），与 `security` 规则互不共享。

### 导致「误伤正常人 + 漏放真坏人」的五大结构性缺陷

1. **行为规则与节点在线统计盲视「自家机器 / 中转 / 出口」**：
   `Service.OwnAddrs`（合并 `nodes.DefenseInfraAddrs` 与 `node_defense_own_sources`）已存在（已验证：`panel/internal/module/security/service/defense_own.go:75-110`），`access` 模块的 `relay.go` 也用 `ownAmong` + `relayMinUsers = 20` 合并中转（已验证：`panel/internal/module/access/service/relay.go:20-22`、`panel/internal/module/access/service/relay.go:103-132`），`autoban.go` 也用 `IsOwnAddr` 防止封自家（已验证：`panel/internal/module/security/service/autoban.go:187-193`）。但 **`behavior_job.go`、`behavior_rules.go`、`check.go`、`score.go` 与 `usage` 节点在线统计完全没有调用 `OwnAddrs` 或排除自家出口/中转**。用户只要开着代理/TUN 模式更新订阅或登录面板，自家出口 IP 就会直接触发跨国并发（40 分强证据）、多国 ASN（20 分）、共享 IP（10 分）、节点共享设备（10 分）。
2. **`isDCLike` 只认高把握 `ConfHigh`，放走中等把握机房与未收录 VPS**：
   `isDCLike` 要求 `Confidence == ConfHigh`（已验证：`panel/internal/module/security/service/behavior_rules.go:153-155`、`panel/internal/module/security/service/check.go:245-249`、`panel/internal/module/security/service/score.go:62-64`）。而在 IP 情报分类中，`ip2region` 机房、云厂商前缀清单（`aws` 等）以及 ASN 名包含 `IDC/HOSTING/CLOUD/VPS/DATA CENTER` 的小机房全部分为 `ConfMedium`，大量海外中小机房与未登记自有落地机甚至分为 `KindUnknown`（已验证：`panel/internal/pkg/ipintel/classify.go:107-139`）。于是第三方云中转、`ConfMedium` VPS 与自有出口全部绕过 `!isDCLike` 保护，直接引爆 **`cross_country_concurrency_10m`（40 分强证据）** 与 **`shared_ip_weak_signal`（10 分）**，同时导致 `browser_ua_datacenter_pull` 形同虚设（全库仅 2 例）。
3. **节点在线设备键实质上是「来源地址」，而非物理设备**：
   `node_usage_daily` 每日按 `DeviceKey` 聚合（IPv4 `/32`、IPv6 `/64`），既不排除自家/中转/CDN，也把节点上的连通性检测与中转转发混在一起（已验证：`panel/internal/module/usage/service/profile.go:157-161`）。同时 `app/guard_node.go` 对同一用户多订阅直接取 `max()`，且 `ScannerSources` 在连接查询时**刻意不排除已认证用户与多人共享出口**（已验证：`panel/internal/app/guard_node.go:128-180`、`panel/internal/module/security/repo/scanner_sources.go:19-31`），导致只要 19 人共用出口里有一人扫码/乱发包，其余 18 名付费用户全吃 30 分 `node_scanner_link`。
4. **同一根因被 4–7 条规则严重重复计分**：
   一组自家出口 IP（例如用户开启全局代理更新订阅）可同时触发 `cross_country_concurrency_10m`（40）+ `shared_token_pattern`（35）+ `multi_ip_country_asn`（20）+ `shared_ip_weak_signal`（10）+ `datacenter_vpn_tor_proxy`（15）+ `entry_ip_change_subscription_correlation`（15）+ `node_shared_device`（10），最高 **145 分**，全部源自同一个用户行为。且 `behavior_rules.go:178` 数 `pulls[hi].ip` 原串、未如 `check.go:64` 对 IPv6 取前缀，同一设备 IPv6 隐私扩展换址直接把 `shared_token_pattern` 刷满。
5. **内鬼信号断连 + 死阈值失灵，真内鬼大面积漏判**：
   - 风险库 `guard_insiders` 命中不加分、不入重点队列；
   - `RulePullWithoutUse` 硬卡 `UsedBytes == 0 && len(pulls) >= 20 && age >= 72h`（已验证：`panel/internal/module/security/service/behavior_rules.go:300`）：内鬼只要顺手测试 5 MB 流量（`UsedBytes > 0`），或用脚本按低频拉取几次（如 4 次 `< 20`），这条 20 分规则直接 0 分放过；
   - `RuleUAAnomaly` 要求 `badUA >= 3`（1–2 次 `curl` 拉取 0 分），且 `score.go` 的 `clientKeywords` 与 `ua_kind.go` 的 `clientUAs` 脱节（缺失常见合法客户端关键词却把正常小众客户端判 `ua_unknown` 扣 15 分）（已验证：`panel/internal/module/security/service/score.go:32-58` 与 `panel/internal/module/security/service/ua_kind.go:84-96` 对比）。
   - `evidence.go` 仅存抽象计数（如 `{"countries": 4, "asns": 7}`），隐藏了 IP、自有机器剔除明细与真实流量上下文，人工难以 1 分钟内判清误伤（已验证：`panel/internal/module/security/service/evidence.go`）。

---

## 二、现网规则逐条审计表

> 注：`[B]` 行为引擎离线规则（17 条）；`[R]` 实时订阅/网站守卫（`check.go`/`score.go`/`autoban.go`）；`[D/A]` 节点侧防御与审计聚类（作为对比与关联边界）。

| 分类 / 规则名 (`code`) | 实际量的是什么 | 数据来源 | 正常用户误伤场景 | 坏人如何绕过 | 重复计分关系 |
|---|---|---|---|---|---|
| `[B]` `shared_token_pattern`（权重 35，强） | 任一 24h 滑窗内**原始 `IP` 字符串** `>= 8` 且非 0 `ASN >= 4`（已验证：`behavior_rules.go:65,174-199`） | 7d `subscription_fetch_log` 仅 `ok/expired` | 开代理/机场出口切换、蜂窝网基站 IPv4 CGNAT 轮换、**IPv6 隐私扩展未折叠 `/64`**、iOS 小组件频繁刷新 | 把分销/爬取控制在每个子时段 `<8` IP 或分散到多个账号/代理池中转，或全部经少数高容错出口拉取 | 与 `multi_ip_country_asn`、`cross_country_concurrency_10m`、`shared_ip_weak_signal` 共享同一批拉取 IP |
| `[B]` `cross_country_concurrency_10m`（权重 40，强） | 相邻两次成功拉取间隔 `<= 10m`、`Country != ""` 且不同、**两边都不是 `ConfHigh` DC/Tor/Scanner** 累计 `>= 2` 次（已验证：`behavior_rules.go:66,153-155,205-218`） | 7d `subscription_fetch_log` + `ipintel` | **误伤头号元凶**：自家出口多数为 `unknown`/`ConfMedium`，国内直连与代理节点切换/双通道并发 10m 内交替拉取直接中 40 分强证据；CN/HK/MO 跨境或国际漫游同样命中 | 全程走任意可信高把握 AWS/GCP 等 `ConfHigh` 机房即可自动跳过本规则；或把多地拉取间隔拉开到 11 分钟 | 与 `multi_ip_country_asn`、`entry_ip_change_subscription_correlation`、`datacenter_vpn_tor_proxy` 严重重叠 |
| `[B]` `shared_ip_weak_signal`（权重 10） | 非 `ConfHigh` DC/Tor/Scanner 的拉取 IP，在全量非分销用户拉取日志中（**含 `revoked`/`rate_limited` 失败行**）出现过 `>= 4` 个不同账号（`other >= 3`）（已验证：`behavior_rules.go:67,273-285`、`behavior_job.go:82-122`） | 全站 7d `subscription_fetch_log`（无 `OwnAddrs` 排除） | **最大污染源之一**：自家未进 `ConfHigh` 的出口、高校/企业 NAT、公共机场落地出口、移动宽带大 NAT；老版本客户端刷新失败也会写入共现集合 | 使用独享住宅家宽代理或冷门 IPv6 `/64` 池（与每账号绑定 1 个 IP） | 与 `node_shared_device`、`cross_country`、`multi_ip_country_asn` 重复惩罚同一共享出口 |
| `[B]` `high_subscription_high_anomaly`（权重 25） | 24h 滑窗内成功拉取 `>= 200` 次且原始 `IP >= 5`（已验证：`behavior_rules.go:68,174-202`） | 7d `subscription_fetch_log` | 少数客户端卡死/断网重连循环并在双栈/代理下重试（全库仅 3 例）；未剔除自家 IP 与 IPv6 扩展 | 日拉 100 次以下或只用 1–4 个固定代理 IP 即可规避（例如每 10 分钟拉 1 次仅 144 次/天） | 与 `shared_token_pattern`、`pull_without_use` 共享拉取计数 |
| `[B]` `purchase_day_subscription_burst`（权重 15） | 订阅创建时间起 24h 内拉取 `>= 50` 次（已验证：`behavior_rules.go:69,289-298`） | `subscriptions.created_at` + 拉取日志 | 新购折腾导入多个本地客户端/反复调试分流规则 | 注册购买静置 24 小时后再暴力拉取，或首日控制在 49 次以内 | 与 `high_subscription_high_anomaly`、`pull_without_use` 重叠 |
| `[B]` `fixed_interval_fetch`（权重 5） | `pulls >= 12`、平均间隔在 `[5m, 24h]` 且间隔变异系数 `cv < 0.03`（已验证：`behavior_rules.go:70,245-249`） | 7d `subscription_fetch_log` | Clash/Shadowrocket 开启整点自动更新（文档已承认所以降为 5 分） | 爬虫间隔加 `±10%` 随机抖动即失效（已验证全库仅 3 例） | 弱补充，易被混合多客户端拉取稀释间隔统计 |
| `[B]` `independent_ua_anomaly`（权重 15） | `uaPoints(ua) >= 15 && != 25`（即 `empty`/`script`/`unknown`）`>= 3` 次（已验证：`behavior_rules.go:71,223-236`、`score.go:45-59`） | 拉取日志 UA + `score.uaPoints` | 真实冷门客户端未进 `score.go` 白名单被当 `ua_unknown`（如部分第三方改版包名、缺少 `nextin`/`sparkle`/`rocket` 等 `ua_kind.go` 已收词条） | 1）伪造 `clash-verge/v2.5.10` 等常见 UA；2）用 `curl` 只拉 1–2 次不达 3 次阈值 | 与 `scoreReason` 复用同一过时 `uaPoints`；与 `browser_ua_datacenter_pull` 互斥但遗漏无头浏览器 |
| `[B]` `browser_ua_datacenter_pull`（权重 15） | `uaPoints == 25`（含 `mozilla/` 非预览非已知）且 `isDCLike`（仅 `ConfHigh`）`>= 3` 次（已验证：`behavior_rules.go:72,227-239`） | 拉取日志 UA + `ipintel` | 管理员/重度用户用自有云桌面、海外远程浏览器或开浏览器全局代理复制调试订阅 | 用默认 `clash` UA 或从 `ConfMedium` 云商/家宽代理用无头浏览器抓取（全库仅 2 例） | 与 `datacenter_vpn_tor_proxy` 完全重用同一批 `ConfHigh` 机房拉取行 |
| `[B]` `multi_ua_client_family`（权重 15） | 7d 成功拉取里非空非 `unknown` 的客户端家族 `>= 4` 种（已验证：`behavior_rules.go:73,230-242`） | 拉取日志解析 `family` | 重度用户同时在 Win/Mac/iOS/Android/路由器尝试 `Clash + Shadowrocket + Stash + Sing-box + Loon` | 固定统一伪造为 `clash` 单一家族（现网实测绝大部分内鬼样本只用 `clash` 家族） | 与 `shared_token_pattern`、`node_multi_device` 伴生 |
| `[B]` `multi_ip_country_asn`（权重 20） | 7d 成功拉取 `Country >= 3` 或 `ASN >= 6`（已验证：`behavior_rules.go:74,252-267`） | 7d `subscription_fetch_log` + `ipintel` | **极高频误伤**：挂自有不同地区（HK/SG/JP/US/GB）落地节点更新订阅即满 3 国 6 ASN | 仅固定单个云机房或同省运营商拉取 1–2 个出口转发内部分发 | 与 `cross_country_concurrency_10m`、`shared_token_pattern`、`datacenter_vpn_tor_proxy` 重叠同一套网络特征 |
| `[B]` `datacenter_vpn_tor_proxy`（权重 15） | `isDCLike`（仅 `ConfHigh`）拉取 `>= 3` 次且占总拉取 `>= 30%`（已验证：`behavior_rules.go:75,261-270`） | 7d `subscription_fetch_log` + `ipintel` | 正常用户开启全局代理或自建前置代理更新订阅；同时漏掉自家及小云商 `ConfMedium` 机房 | 低流量内鬼只命中这一条（15分）加 `pull_without_use`（20分）= 35分 < 50分，安全过关 | 与 `browser_ua_datacenter_pull`、`multi_ip_country_asn` 重叠 |
| `[B]` `pull_without_use`（权重 20） | `Active && Created >= 72h && pulls >= 20 && UsedBytes == 0`（已验证：`behavior_rules.go:76,300-302`） | `subscription_usage_daily` + `subscriptions` + 拉取日志 | 刚买好号配置完自动刷新但出差/忙暂时未用真实节点流量 | **最致命绕过**：1）用节点测试跑 **1–50 MB** 流量（`UsedBytes > 0` 即失效）；2）新购 `< 72h` 或拉取 `< 20` 次；3）仅依赖 30d/全期累计而非近 7 天真实活跃度 | 与 `foreign_paid_no_activity_48h` 目标重叠但条件互补漏斗大 |
| `[B]` `node_multi_device`（权重 20） | 7d 内 `>= 2` 天在单日出现 `>= 10` 个不同 `node_usage_daily` 设备键（IPv4 `/32` 或 IPv6 `/64` 哈希），多订阅取 `max`（已验证：`node_side.go:170,179-181`、`usage/service/profile.go:158-211`、`guard_node.go:171-179`） | `node_usage_daily`（未排自有中转/CDN/连通性检测） | 手机 Wi-Fi/蜂窝切换、宽带拨号重连、IPv6 动态前段变动、**自建中转或链式/CDN 跳转被计为设备地址**（现网真实误伤案例高达 441/日）（已验证：`usage/service/profile.go:157`） | 共享账号集中在单一路由器出口或少量代理网关之后 | 与 `node_shared_device`、`shared_token_pattern` 同源衡量“来源基数大” |
| `[B]` `node_shared_device`（权重 10） | 账号在节点用过的某设备键近 7 天被 `>= 3` 个不同订阅使用过（已验证：`node_side.go:171,182-184`、`usage/service/profile.go:161,212-218`） | `node_usage_daily` 全站聚合（未排 `OwnAddrs`/共用出口） | 公司/校园 NAT、运营商 CGNAT、公共机场中转/合用出口，同一 IP 可关联到 800+ 正常账号 | 各自使用独享家宽/4G IP 即不被共享聚集捕获 | 与 `shared_ip_weak_signal` 跨端双重处罚同一共享 IP |
| `[B]` `node_scanner_link`（权重 30） | 账号在节点用过的设备键同时在 `node_defense_hourly` 出现 `scenario IN (9,11,12)` 累计 `>= 3` 次（已验证：`node_side.go:172,185-187`、`defense_scanner_sources.go:15-25`、`repo/scanner_sources.go:19-31`） | `node_defense_hourly` JOIN `node_usage_daily` | **严重株连**：未排除 `OwnAddrs`、未排除多用户共用出口（19 人共用出口里 1 人 BT/端口扫描即全员连坐 30 分）；真实客户端异常抖动多端口也会混入 | 专号专机扫码，用独立扫描 IP 扫、不用该账号连节点（扫码和拉订阅隔离） | 与 `node_shared_device` 往往在同一共用出口上同时触发 |
| `[B]` `foreign_paid_no_activity_48h`（权重 25） | 注册 `Domain == false && Country != ""` + 已付费 + 满 48h + 近 7d 无成功拉取 + `UsedBytes == 0`（已验证：`login_source_rules.go:15-37`） | `guard_login_sources`（内存 2000 缓冲/每号最多 8 条）+ 订单 + 使用日志 | 真实海外华人/留学生付款后忘了导入、代理挂着注册、或换了小号未使用 | 拉一次订阅即可立即逃脱本规则（且国内注册代理被记海外则仅 25 分不进判定） | 与 `pull_without_use` 覆盖不同漏斗段 |
| `[B]` `entry_ip_change_subscription_correlation`（权重 15） | 近 7d 登录国家集合与拉取国家集合（`ok` 且至少 3 次）无交集（已验证：`login_source_rules.go:16,40-69`） | `guard_login_sources` + `subscription_fetch_log` | 官网直连登录（CN）、客户端全局代理拉订阅（SG/JP），或反过来挂节点登官网、客户端直连拉订阅 | 同时通过同一台本地前置节点/海外 VPS 既登官网又拉订阅，国家完全重合即绕过 | 与 `cross_country_concurrency_10m`、`multi_ip_country_asn`、`datacenter_vpn_tor_proxy` 本质都在测「代理开没开」 |
| `[R]` 实时评分 `score`（观察/蜜罐/拦截） | `uaPoints` (0/15/25/40/50) + `classPoints` (`ConfHigh` DC 40 / Tor 25 / Scanner 80) + `distinctIPs >= 6` (40)（已验证：`score.go:17-100`、`check.go:124-129,173-175`） | Redis HLL 24h (`IPv4/32, IPv6/64`) + `ipintel` + 订阅请求 | 若开启：同样没有排除 `OwnAddrs`，正常多端挂节点拉取易踩 `distinctIPs >= 6` + `datacenter` = 80 分；部分合法客户端未收录误加 15 分 | 伪装白名单 UA + 控制单令牌 24h 来源 `< 6` IP + 用 `ConfMedium` VPS 出口即拿 0 分 | 与离线 `shared_token_pattern`、`datacenter_vpn_tor_proxy`、`independent_ua_anomaly` 结构高度同构 |
| `[R]` `token_enum` / `rate_ip` / `auto_ban` | 10m 内未知/失效令牌数达阈值 / 每分钟来源超限；`autoBan` 对 10m 坏请求达标且 7d 无成功拉取的公网非自家 IP 写临时 deny（已验证：`enum.go:16-86`、`check.go:160-172`、`autoban.go:30-222`） | 进程内追踪器 + Redis + `OwnAddrs` + 7d 拉取日志 | 共享出口若有人同时扫无效链接可能踩限流/猜链；不过 `autoBan` 正确排除了 `IsOwnAddr` 与 7 天有过成功拉取的来源（已验证：`autoban.go:187-202`） | 慢速换 IP 爆破、用真实有效付费令牌做合法拉取（`autoban` 跳过有 `ok` 记录来源） | 若误触发进 `guard_rules`，`score` 无冲突联动，独立阻断 |
| `[D/A]` `defprofile` / `audit.IPClusters`（边界参照） | 节点 12 场景防御画像（带 `-60` 节点认证减分，严格禁止对 ISP/Mobile/Edu 共享出口自动封禁）（已验证：`defprofile/score.go:200-208`、`defprofile/decide.go:64-84`）；审计 90 天同源聚类含 `SharedEgressRegistrations = 20`（已验证：`ops_types.go:20-22`） | `node_defense_hourly`、`audit_events` | **参考价值高**：它证明了项目内部已有成熟「减分佐证 + 共享出口保护 + 渐进升级」范式，但未同步给 `behavior_rules` 与 `ScannerSources` | `panel_shared` 限制在 `> 4` 账后失效；恶意探测借自有或合法账号认证混 `-60` 免死金牌 | `node_scanner_link` 正是绕过了 `defprofile/decide` 的共享出口保护把惩罚直接传导给了用户 |

---

## 三、三类真坏人画像 vs 正常高活跃用户对比矩阵

| 维度 / 信号特征 | 倒卖分享 / 一号多卖（Reseller / Mass-Share） | 内鬼 / 泄密给审查方或对手（Insider / Leak） | 扫描探测器（Scanner / Prober） | **正常：家庭合用 / 多设备重度使用** | **正常：出差 / 挂自家或第三方代理更新订阅** |
|---|---|---|---|---|---|
| **订阅拉取量级与流量比** | 拉取多 **且** 总流量很大（数十至数百 GB），多个真实客户端并发使用 | **拉取与真实流量高度背离**：频繁/持续拉取或链接泄露，但 **30d/7d 流量极低（0–1.5 GB）甚至 0 节点真实目标访问** | 几乎无正常流量或只连 `gstatic` 等握手试探；可能并发大量节点端口/SNI 异常或猜订阅链接 | 流量大、连续活跃天数长（7–30 天稳定消费），设备集中 | 流量正常或极高（10–1000 GB），连续活跃天数多 |
| **剔除自家/共用出口后的真实拉取拓扑** | **多个互相隔离的国内家宽/移动 ASN 与省份**在 24h/7d 内并发拉取，且长期持续扩展 | 拉取源呈**多国云主机/代理池轮转**（AWS/Linode/DO 等且含 `ConfMedium`/IPv6 云段），或集中于**特定风险情报来源 `insider_src` / `blacklist`** | 来自研究型扫描网段或单/批量海外 VPS，常伴 `empty`/脚本 `UA`（`curl`/`python`/`zgrab`）或异常 `404/401` 猜链 | 1–3 个固定同省家宽/手机移动网段（或极少数相邻城市通勤，≤3 省），固定家族客户端 | 剔除 `<OWN-EXIT>` 与共用公共出口后，真实入口收束到 **1–2 个家宽/办公 ISP 网段** |
| **节点侧真实访问 (`node_usage` / `access`)** | 同日出现多个不同**非机房、跨省家宽/移动**子网在线消费大流量（去除 `Own`/中转/`dst_check` 后） | 无或极少真实业务目标访问（要么 0 会话，要么仅极少量连通性探活、无多样真实目的站浏览） | 节点防御 `scenario IN (9,11,12)`、`reality_not_tls`、多端口/高失败率、且来源 IP 非共享出口 | 1–4 个国内居民/移动 `/24` 或 `/48`，大量多样真实目标站访问，几乎无独占探测告警 | 大量来自自家或知名云 CDN 跳转日志，去掉后真实终端只有 1–2 个家宽/移动网段 |
| **凭据与 UA 稳定性** | 多客户端家族混杂且随时间增殖，高频 `revoked`（用户换链接导致旧买家断联狂刷） | 出现脚本 UA（`curl/python/headless`）即使仅 1 次；或者大量**未知外部独立 IP 持续抓取同一固定订阅链** | 空 UA、命令行工具、`link_preview` 或伪造老版本浏览器 UA 从机房发起 | 客户端类型长期稳定（1–3 个自有设备族，如 Clash Verge + Shadowrocket） | 单一或 2 个合法客户端族，常见版本随系统代理切换产生大量 `<OWN-EXIT>` 痕迹 |
| **账号关联图谱 (`AccountGraph`)** | 同批购买/同收款/跨账号共享相同非公开家宽外多台设备 | **同批次同云商 IPv6 `/48` 或小众云段用脚本连续测试多个账号** | 单一来源关联大量失效令牌试探或集中攻击多台节点 | 无异常关联，或仅与 1 个常用家庭 IP 重合 | 与几十上百正常用户在 `<OWN-EXIT>` 上重合，但在家宽源上完全独立（重合度 1–2） |

---

## 四、重构设计方案（Guard v2）

### 4.1 架构分层总览

```
  [原始信号] 订阅拉取 / 登录源 / 节点Usage&Access / 节点Defense / guard_insiders / 黑名单
        │
        ▼
  [Layer 0] 上下文清洗与边界规一化
    ├─ 合并 OwnAddrs (servers + node_defense_own_sources + relay>=20) ──▶ 标记 own
    ├─ 共用出口识别 (全站同IP >= sharedExitMinUsers / 审计注册 >= 20 / 移动大NAT) ──▶ 标记 shared_exit
    ├─ 修正 IP 分类置信度：ConfHigh + ConfMedium 机房/Tor/扫描器 + 未分类公网VPS中转 全部识别为 non_direct
    ├─ IPv6 前缀归一化：拉取/计数统一折叠至 /64（移动/云端同机并发可再聚合 /48）
    └─ 节点 Usage 清洗：排除 own、机房/中转跃点与 dst_check 纯探活，只保留干净非机房消费特征
        │
        ▼
  [Layer 1] 原子证据抽取与同源家族去重（杜绝一条行为加 4 次分）
    ├─ Group A：自有/共用代理上下文 (0 负分，仅做行为解释与防清洗逃逸审计)
    ├─ Group B：干净直连扩散与并发 (按「时间扩散」「并发」「多客户端」家族内取强代表不叠加)
    ├─ Group C：拉流比失衡与风险情报（insider_src/net 精确/网段 + 低使用分级 + 脚本UA）
    └─ Group D：独占式节点探测 & 跨账号关联（含关联同段脚本号群 + 换链后旧端失效拉取）
        │
        ▼
  [Layer 2] 三维正交评分与分轨结论（彻底拆开「内鬼/泄露」「扫描/破坏」「合用/倒卖」）
    ├─ TrackLeak   (0..100)：内鬼 / 订阅外泄 / 自动化收割  ──▶ Observe / WatchGroup诱饵组 / InsiderFakeLines
    ├─ TrackAbuse  (0..100)：节点主动探测 / 猜链 / 爆破     ──▶ 封攻击IP(defprofile) / 停用恶意账号
    ├─ TrackResell (0..100)：多人合用 vs 商业倒卖           ──▶ 「合用观察/限设备」vs「高置信倒卖处置」
    └─ 真实使用覆盖阻尼 (RealUsageDamping)：高活跃单一住宅用户的孤立单次误报自动降级防误杀
        │
        ▼
  [Layer 3] 可人工复核证据链 + 闭环处置/回滚
```

### 4.2 关键机制设计细则

#### 1. 自家出口 / CDN / 共用出口与 IPv6 清洗（Layer 0）
- **统一自有源目录**：行为评估批任务（`RunBehavior`）、实时 `Check/CheckPull`（加载入内存不可变快照 `snapshot` 热路径 O(1) 比对，避免热路径查库）和节点 `ScannerSources` 均接入 `Service.OwnAddrs` 口径（`nodes.DefenseInfraAddrs` + `node_defense_own_sources`），并吸收 `access` 的动态高频共用出口特征（服务 `>= 20` 个独立账号的非家宽出口自动标注为 `relay_shared`）。
- **自有出口实时边界（只免地点加分、不留行为后门）**：在实时 `Check`/`CheckPull`（`check.go`、`score.go`）中，命中 `OwnAddrs` **仅豁免地点/多源类信号**（不再把自身机房 IP 记入 Redis HLL、不再按 `datacenter_ip` 拦节点、实时评分跳过 `classPoints` 与 `ips_>=6`），**枚举、限速与行为 UA 检查照常保留**：`enumLimit` 仍执行（对自家出口放宽至 `2x` 阈值防共享节点误封）、`ipPerMin` 在带有效令牌时改为按 `ownExit + token[:16]` 隔离限速、`scoreReason` 中的脚本/空 UA 异常分（`ua_script=50` 等）仍照常计分，彻底封死挂自家节点爆破或高频猜链的后门。
- **修补 `isDCLike` 与新增 `isDirectResidential`**：
  - 将 `isDCLike` 定义修订为 **非住宅直连网络判定 (`isProxyOrDCLike`)**：覆盖所有 `KindDatacenter`（含 `ConfHigh` 与 `ConfMedium`）、`KindTor`、`KindScanner`，以及在全站日志中出现 `>= 10` 个账号共享的 `Unknown` 境外机房/出口 IP；
  - 仅在 **两端均满足 `isDirectClientSource`（非 `Own`、非 `SharedExit`、非高/中把握 DC/Tor/Scanner）** 且明确属不同物理辖区（CN 大陆 / 海外国家，不把 CN 与 HK/TW/MO 跨境或常规代理切换直接视作分身）时，才计入物理跨国并发。
- **拉取 IP 与节点设备归一化**：
  - 订阅拉取滑动窗口（对标 `check.go:64` `sourceNet`）：IPv4 精确计数同时计算 `/24` 网段独立数；IPv6 折叠到 `/64`（并在跨云商/移动段并发检查时以 `/48` 折叠防移动隐私地址膨胀）。
  - 节点侧消费信号区分「真实非机房终端网段 (`residential/mobile`)」与「中转/机房出口 (`datacenter/cdn/relay`)」，不因 Clash/节点内部规则探测导致 `node_multi_device` 暴涨。

#### 2. 证据去重逻辑（Layer 1）
将原 17 条线性叠分拆为 **同源不复计的 4 个独立证据簇**（任一簇内部按最高置信项或受控上限封顶，不允许同批 IP 刷高多条同类分）：
1. **拉取来源扩散簇 (`PullOriginCluster`)**：合并原 `shared_token_pattern`、`multi_ip_country_asn`、`cross_country_concurrency_10m`、`shared_ip_weak_signal`。仅在剔除 `Own + SharedExit + DC/Proxy` 后的 **干净非自家拉取集合** 上计算，同一组干净 IP 只贡献一次扩散分 + 一次真实同时并发验证加权（而非 40+35+20+10 = 105 连环叠分）。
2. **拉流背离与情报簇 (`LeakAndIntelCluster`)**：
   - 接入 `guard_insiders`（精确 IP 与 `/24`/`/48` 同段 `insider_src_net`）、`guard_rules` 命中 (`blacklist`)、脚本/空/异常 UA；
   - 以 **近 7 天及 30 天实际流量 + 有效节点活跃天数** 替代死板的 `UsedBytes == 0` 阈值，形成阶梯级低流量背离度量：极低（`< 0.25 GB` 或近 7d `< 0.05 GB`）、偏低（`< 1.5 GB && node_access == 0`）。
3. **倒卖/多终端物理拓扑簇 (`TopologyCluster`)**：
   - 以 **去除了自家/机房/中转后的国内家宽/移动子网数（`res_mob_nets`）**、跨省数（`distinct_provinces`）、多客户端族（`multi_client_families`，按统一 `ua_kind` 家族去重）及换链后旧端 `revoked` 持续拉取数作为结构性共享证据。
4. **节点探测与同源号群簇 (`ProbeAndCluster`)**：
   - `node_scanner_link` 只认「非 `Own`、非 `SharedExit`（关联账号 `<= 3` 且节点防御评分达高风险档）」的独占来源，彻底切断公共出口连坐；
   - 新增「跨账号云段脚本并发」（`CoordinatedCloudPull`）：同一非自有非共享云段 `/24` 或 `/48` 在短窗口内用脚本/异常低流拉取 `>= 2` 个账号。

#### 3. 三维分轨结论、真实使用阻尼与对应处置（Layer 2）

1. **`TrackLeak`（内鬼 / 外泄与脚本采集）**：
   - 分数构成：`insider_src` 精确匹配 (+55) / `insider_src_net` 同段 (+35) / `blacklist` 匹配 (+35) + 脚本UA/无头机房拉取（无门槛哪怕 1 次 `+35`，高频 `+45`）+ 极低流量高拉取（`< 0.25 GB` `+35`，`< 1.5 GB && node_access == 0` 且干净多端/多源/大量 `revoked` `+30..45`）+ 关联多号云端脚本拉取 (+35)。
   - **真实使用阻尼 (`RealUsageDamping`)**：若账号近期**持续且正常地消费流量**（例如 `usage_30d >= 5 GB`、近 7 天 `usage_7d >= 0.5 GB`、有效消费天数 `>= 5` 天且有非机房家宽访问），偶发孤立的黑名单/DC/异地命中会被阻尼清零并禁止进入内鬼隔离——**偶发黑名单命中仅保留只读证据留档（`BlacklistHits` 与 `ArchiveOnlyNote`），不弹窗提醒用户、不做任何处置**。
   - **处置映射**：
     - `35–54`：`observe`（仅队列低危观察）；
     - `55–74`（或无独立实锤的灰区）：`watch_group` 候补——**先进人工审核清单（`ManualReviewRequired = true`），操作员点击确认后才调用 `AssignCanary` 入观察组并下发唯一诱饵，禁止定时任务自动入组**；
     - `>= 75`（且至少 2 类独立证据簇，或精确 `insider_src` 命中）：`insider_candidate` / 高置信内鬼（人工审核确认后进内鬼组并轮换 `proxy_uuid`）。
2. **`TrackAbuse`（主动探测 / 攻击行为）**：
   - 分数构成：独占来源 `node_scanner_link` (+60) + 实名猜链/高频恶意请求 (`enum`/`auto_ban`) (+50) + 批量注册异常。
   - **处置**：优先调用现有 `defprofile.Decide` 对攻击来源 IP 实施节点 L4/L5 精准隔离，对高分账号单独冻结，严禁波及共享出口的其余付费账号。
3. **`TrackResell`（合用 vs 商业倒卖）**：
   - 分数构成：干净 24h 非自有/非共用拉取网段并发（`>= 6` 起步、`>= 10` 强证据）+ 节点单日真实 `residential/mobile` 网段数（`>= 4` 起步、`>= 6` 强证据）+ 跨多省家宽并发（`>= 3` 省）+ `>= 4` 种干净客户端族 + 换链后多源持续拉 `revoked` 订阅。
   - **两档分流**：
     - **`co_use_watch`（疑似家庭/熟人合用，>= 45 分且未达强商业倒卖）**：如 1–2 个省、≤3 条干净宽带、客户端有限；**绝不当内鬼处置，仅提醒用户与引导加购设备额度 / 柔和设备上限**；
     - **`resell_strong`（高置信倒卖/一号多卖，>= 70 分且有强多省节点并发或大规模干净直连并发）**：建议强制按订阅 `device_limit` 限流、轮换订阅令牌或封禁。

#### 4. 人工复核证据链结构（Layer 3）
升级 `guard_verdicts` / 复核证据卡片输出字段（脱敏不泄隐私），做到审阅员 **30 秒可决策**：
- **排除上下文计数**：明确显示「本次总拉取 `N` 次，其中自家出口 `<OWN-EXIT>` 占比 `X` 次、共用公共出口 `Y` 次（均已剔除不计分），有效净直连来源仅 `Z` 个网段 / `M` 天」。
- **三维分轨得分与原子证据清单**：分开展示 `Leak` / `Abuse` / `Resell` 各得分、触发家族与阻尼状态，明确注明是否存在 `RealUsageDamping`。
- **关键行为对比对照**：近 30d 与近 7d 流量（GB + 有流量天数）、节点真实居民子网与覆盖省份数、`node_access` 仅测活 (`dst_check`) 占比、风险情报命中的时间分布与频次（如「仅单次命中 vs 30 天持续大流量使用」）。
- **闭环复核反馈与回滚**：
  - 标为「误判 / 正常」：写入可配置冷却期（如 14 天不重推同类低/中分预警）并允许一键把误伤中转加入 `node_defense_own_sources`；但若后续新增高确定性新证据（如新的 `insider_src` + 0 流量或高危独占扫描），自动打破冷却告警。
  - **自动处置门槛与熔断（Layer 4）**：所有自动处置开关缺省关闭（影/观察模式先跑），正式启用需满足：① 双重独立证据家族命中；② 不在近 14 天已人工放行（`dismissed`）冷却且未命中真实使用阻尼；③ 全局每小时/每日自动处置熔断上限（超过配额立即停止自动封禁并推送告警待人工审批）；④ 一键按批次回滚内鬼组/规则记录。

#### 5. 观察组唯一诱饵「坐实与清白自动退出」闭环（Canary Attribution / `canary_v2.go`）
现有 `guard_watch_groups` 以「组」为单位下发诱饵（已验证：`panel/internal/module/security/service/watch_groups.go:20-23`），一旦组内诱饵被封锁只能二分缩圈，无法一锤坐实单号，且缺少长期无触发自动退组机制。重构后将**经过人工审核清单由操作员点击确认入组**的灰区账号推进单号唯一定向诱饵闭环（当前以纯状态机及单测实现在 `panel/internal/module/security/service/canary_v2.go`，暂不动库表迁移）：
1. **人工确认前置 + 唯一样本分配（`AssignCanary`）**：强制要求传入非空审核人标识 `approvedBy`（`ApprovedBy` / `ApprovedAt` 留痕，未获人工点击确认直接报错拒绝入组）；随后基于 `HMAC-SHA256(key, "canary/v1|group|sub|user|epoch")` 为每个进组账号签发唯一、不可猜测的复合诱饵 **`(BaitIP, BaitPort, BaitHost, BaitSNI)`**，同时覆盖 DNS/域名污染（唯一 `BaitHost`）、TLS SNI 探测（唯一 `BaitSNI`）及无 SNI 的 IP:Port SYN/端口直扫（专属 `BaitPort`，默认区间 `[20000, 59999]`）。
2. **数据记录契约**：不依赖业务表结构即定义清晰记录视图——① `CanaryBinding`（绑定标识、四维诱饵、状态 `observing / confirmed_insider / cleared / rolled_back`、轮次 `Epoch`、`Retired` 废止标志）；② 下发先验水位（`DeliveredPulls`、`FirstDeliveredAt`——未在绑定后实际拉取领走诱饵的账号绝不归因）；③ `CanaryTriggerEvent`（非自测外部探针、情报匹配或确认阻断事件）；④ `CanaryRollbackRecord`（只增不删的误伤撤回单）。
3. **坐实条件与防客户端自测误杀（`EvaluateCanaryEvent`）**：
   - 仅当 `DeliveredPulls >= 1 && OccurredAt >= FirstDeliveredAt` 时才纳入因果归因；
   - **自测防误杀保护**：若触发源带有用户本人认证，或为用户自身已知家宽 IP 对该诱饵做延迟探活/常规重连（未携带敌意 SNI/情报匹配），只记入 `SelfCheckHits`（证明用户活跃在使用），**绝不判定为敌意**；
   - 只有唯一随机 `BaitHost`/`BaitSNI` 出现在风险库/外部抓包样本，或非自身未知外部扫描器对独占 `(BaitIP, BaitPort, BaitSNI)` 发起非认证恶意探测/被确认阻断，才准确坐实到单一账号 **`confirmed_insider`**。
4. **清白退组与误伤回滚（`AdvanceCanaryLifecycle` / `RollbackCanary`）**：
   - 领走诱饵后 **满 `ClearanceWindow = 14 天` 且期间具备 `>= 5` 天真实节点消费活动、`HostileHits == 0`**，状态自动流转为 **`cleared`**（废止旧诱饵并退组恢复全量真节点，附加 30 天同类防重打扰冷却）；长期从未领走诱饵的僵尸绑定满 30 天自动回收槽位；
   - 误伤后管理员触发一键回滚：写不可变 `CanaryRollbackRecord`、即时废止旧 `BaitHost/BaitSNI/BaitPort`（置 `Retired = true` 防历史余波再触发）、轮换 `Epoch` 恢复真节点身份。

---

## 五、对抗自查（红蓝对抗两轮演练）

> 方法：先以红队（专业倒卖号贩子、恶意内鬼、分布式扫描器）视角攻击上述 Guard v2 初版设计；针对每项可行的绕过、致盲或栽赃手法打上补丁；随后在第二轮以更狡猾的攻击方式继续攻击补丁后方案，确保闭环。

### 第一轮对抗自查（针对初始 Guard v2 设计）

| 攻击编号 | 攻击者假设与绕过手法（红队视角） | 初版设计漏洞分析 | 修复补丁（已融入终版方案） |
|---|---|---|---|
| **R1-A：自有出口「洗白」信道** | 已知 Guard v2 会把 `Own == true` 出口剔除且计 0 分；内鬼拿一个高信誉或小号代理节点做跳板，把所有订阅爬取流量全部经由 Pandora 自己的落地/出口节点转发回来拉取订阅；此时 `clean_nets == 0`，`TrackLeak` 降成 0 分，成功隐身！ | 单纯「剔除 `Own`」会在内鬼仅使用自家节点反复抓取订阅而不真实浏览网页（类似现网低流纯靠自节点拉取情形）时产生盲区。 | **补丁 R1-A**：引入 **`own_only_zero_usage_pull` 状态异常**。虽然常规正常用户也会 100% 走 `Own` 节点拉订阅，但真用户必然同时伴随**真实节点消费流量（> 0.25 GB/30d 且 `node_access > 0`）**；若「全部拉取走 `Own/Shared` 且高频更新（≥10次），同时长期零真实流量」，不直接判封，而是**推入 `watch_group` 人工审核清单（待人点击确认后再进观察组下发唯一诱饵）**，既不误伤正常用户，也不漏放利用自有节点洗白的内鬼。 |
| **R1-B：首日刷流逃避「低流死线」+ 慢滴拉取** | 内鬼购买月付号后，第一天故意跑 2–3 GB YouTube/测速流量抬高 `usage_30d`，突破 `< 1.5 GB` 门槛甚至触发「真实使用阻尼」；随后接下来 25 天不再消费节点流量，只用一个冷门 VPS 每 3 天拉一次订阅（远低于高频与 24h 并发）。 | 仅看 30 天累计总流量 (`UsedBytes`) 会被第一天的一次性注水彻底欺骗，后续静默偷窥 20 多天无法发现。 | **补丁 R1-B**：1）将流量活性由单看「30d 累计总量」升级为 **时间维度联合指标**：同时考核 **近 7d 流量 (`usage_7d`)** 与 **30d 有流量活跃天数 (`active_usage_days`)**（一次注水只有 1–2 天有流量且 `usage_7d ≈ 0`）；2）新增 **「近 7 天活跃拉取却近 7 天无对应流量 (`stale_usage_pull`)」** 检测；3）对 `script_ua` + 机房来源与 `insider_src` 命中，只要近 7 天无真实节点活跃即便历史有过 2 GB 注水仍不予阻尼豁免。 |
| **R1-C：借共用出口隐藏与小批量分散多号（`号群型内鬼`）** | 审查方或对手不在同一账号里高频拉取，而是用**同一段 AWS/云主机 IPv6 `/48` 网段搭配 `curl`**，每个账号每 3 天只买/拉 4 次订阅，分散成 10 个账号，单账号行为分几乎全是 0！同时若藏身于 ≥10 人共用公共出口，还可能被标记为 `shared_exit` 豁免。 | 单账号阈值防刷漏掉了「极低频多号联动采集」与「躲在共用出口后的异常超额并发」。 | **补丁 R1-C**：1）增加 **跨账号同云段协同规则 (`CrossAccountCloudCluster`)**：若同一个非 `Own`、非大型住宅 CGNAT 的机房前缀（`/24` 或 IPv6 `/48`）在 72 小时内以**脚本/空 UA 或 `low-usage` 状态**跨 `>= 2` 个账号拉取过订阅，直接向关联全组账号的 `TrackLeak` 施加高权证据；2）即使某 IP 被标为 `shared_exit`，若**单账号对该共用出口的 24h 拉取率超过基准分位 10 倍以上**或伴随多 UA 切换，仍保留超额部分异常记录，不给无条件豁免。 |

---

### 第二轮对抗自查（针对打完 Round 1 补丁后的方案）

| 攻击编号 | 更隐蔽的红队高级攻击手法（针对 Round 1 补丁） | 补丁后仍存在的残留风险 | 第二轮加固补丁 |
|---|---|---|---|
| **R2-A：住宅代理 + 完整模拟 `clash-verge` UA + 定期发送轻量心跳 (`gstatic`)** | 红队弃用 `curl` 与海外机房，购买干净中国家宽/移动动态代理 IP，在脚本里严格伪装常见客户端 `UA = clash-verge/v2.5.10`，甚至每周自动通过某真节点跑 3 天共 300 MB 的 `connectivity_check` (`gstatic`/DNS) 来制造「活跃天数 ≥ 3 天且非机房」的假象，再把拿到的真实节点配置离线交给封锁/采集设备。 | **纯拉取与总字节规则面对「少量真实家宽 + 稳定伪装 UA + 少量背景心跳」时接近信息论极限**，单纯调高拉取规则敏感度必然重新误伤出差党/家庭合用。 | **补丁 R2-A**：1）利用 `access_daily` 的 **`dst_check` vs 真实非测活目标站点基数** 识别「假活跃真探活」（真用户每天访问几十个多样业务域名；伪活跃内鬼 80%–100% 为 `dst_check` 连通性测试或单域名握手）；2）**打通观察组（Watch Group）与节点封锁事件闭环**：将 `TrackLeak` 中档灰区账号（如 `probe_only_node_traffic` / 零真实流量持续刷新）**送入人工审核清单，经操作员点确认后进观察组按单号轮转下发唯一诱饵**，一旦唯一诱饵 IP/端口/SNI 被阻断或外部探测，立即按 `canary_v2` 精确因果归因单号，禁止未经人手自动入组。 |
| **R2-B：慢滴跨城路由器倒卖 + 误判冷却「免疫洗白」** | 1）号贩子在 5 个城市各买 1 台固定路由器合用，每个路由器仅固定 1 条宽带且每天只自动更新 1 次订阅（低于 `24h` 并发与单一省界突发）；2）更阴险的攻击者先假装正常用 2 周故意踩轻度共用规则诱发客服点「正常/误判」，趁着 14 天冷却窗口放飞倒卖 50 人。 | 1）短窗 24h 会遗漏「低频但长期跨 4+ 省并发在线」的分销集群；2）全局静默冷却如果对全部规则一刀切免检，会变成攻击者的护身符。 | **补丁 R2-B**：1）在 `TrackResell` 补充 **7 日维度节点跨省基数 + 日均在线家宽网段持久性**（例如连续 `>= 3` 天存在 `>= 3` 个互相遥远省份的家宽子网同时活跃且高连接数），不靠单日拉取爆发即可精准捕捉缓慢分布式共享；2）**误判冷却严格限定作用域与硬信号击穿机制**：人工标记误判仅抑制**先前完全相同的同质上下文（例如仅抑同一组自家或同省通勤）**，一旦出现任意新发硬证据（新风险库命中、`TrackLeak` 脚本采集、节点跨省并发骤增 ≥2 倍），立即**击穿冷却重新触发分流告警**；并在审阅队列中按 **`Track 置信度 × 危害等级`** 排序，防止低危噪声耗尽审核注意力。 |

---

## 六、设计交付覆盖范围与阶段 B 衔接

- 设计落地点：
  - `panel/internal/module/security/service/` 行为评估核心重构（多维证据去重与三轨评分、自家出口/共用出口抑制、`isDCLike` 修复、`guard_insiders` 联动、可复核证据输出与单元测试）；
  - `panel/cmd/guard-replay/` 离线双轨回放对比工具（读取脱敏 JSON 数据集，全量对比旧 17 规则模型与 Guard v2 在 5 类弱标注样本上的命中/误伤及不一致归因）。
- **已拍板产品取舍与后续模块拆分边界（含 2026-12-09 18:30 口径更新）**：
  1. **家庭合用超限断连（2026-12-09 18:30 用户更新）**：同时在线并发出口 IP 数超过订阅 `device_limit` 时触发短时断连租约（默认 **5 分钟**，`guard_co_use_disconnects`，到期自动恢复；**绝不封号、绝不进内鬼组**）。并发严格按出口 IP（IPv4 `/32`、IPv6 `/64` `DeviceKey`）计数：同一出口 IP 后（路由器/NAT）多终端仅计 1 个并发，并剔除 `own`（自有出口）与 `relay`（共用中转）。断连动作复用 `node.RecheckStrictDevices` / `subscription.AdminSetSpeedOverride` 能力，设置项 `guard_settings.couse_disconnect` 默认关闭（`false`），随时关闭可立即恢复全部活跃租约。
  2. **观察组灰区 (`watch_group`)**：行为评估结果先进**人工审核清单**（`ManualReviewRequired = true`），必须操作员点击确认并提供 `approvedBy` 才可由 `AssignCanary` 签发唯一诱饵入组（落库 `guard_canary_bindings`），禁止自动入组。
  3. **大流量真实用户偶发黑名单拉取**：仅留档 `BlacklistHits` / `ArchiveOnlyNote` 供后台事后翻查，评分阻尼清零、不弹窗、不进待处理、不处置。
  4. **`usage` 节点在线设备清洗、扫描关联清洗与后台审核 UI（`pandora-guard/002-usage-scan-cleanup` 已落地范围）**：`panel/internal/module/usage/`（`source_kind` 分类、住宅与机房分离、`scannerLinks` 共用出口抑制）、`panel/internal/module/security/`（`ScannerSources` 清洗、Guard v2 落库、唯一诱饵持久化与人工审核 API、合用 5 分钟断连判定与任务）、`panel/internal/app/` 接线、`panel/db/migrations/00221_guard_v2_cleanup.sql` 可回滚迁移与后台前端界面；未改动 `node/`、`subscription/`、`settings/` 模块代码。

---

## 七、还能怎么更准（准确率迭代与边界对照）

> 依据实际业务与 `002-usage-scan-cleanup` 落地状态整理，仅列出可观测数字与可验证机制，不使用主观形容词。

### 1. 影子模式（新旧引擎并跑与周级准确率核算）

- **并跑方式**：`RunBehavior`（`panel/internal/module/security/service/behavior_job.go`）按周期同时计算旧 17 规则命中（`guard_rule_hits` + `verdict` 兼容列）与 Guard v2 三轨模型（`disposition` / `leak_score` / `abuse_score` / `resell_score` / `v2_evidence`），仅记录日志与审核队列，不自动封号、不自动移入内鬼组、不自动下发观察组诱饵。
- **周报核对指标（按 7 天滑动窗统计）**：
  1. 候选产出数：`flagged_v2`（进入 `watch_group` 或 `insider_candidate` 账号数）与 `approved_watch`（经人工点击确认入观察组并下发唯一诱饵的 `guard_canary_bindings` 记录数）；
  2. 先验过滤数：`delivered_count`（满足 `delivered_pulls >= 1` 且事件晚于 `first_delivered_at` 的有效样本数）；
  3. 诱饵结局精确率：`CanaryPrecision = confirmed_insider / (confirmed_insider + cleared + rolled_back)`；

### 2. 真标签回流（诱饵坐实闭环 + 用户确认漏判迭代）

- **替换弱标签的原因**：人工按「低流量 + 频拉订阅」批量筛选出的标签与 `micro_usage_active_fetch` / `low_usage_pull_divergence` 语义相近，直接拿来校准阈值存在循环论证偏差。
- **诱饵结局回流闭环字段（已落库 `guard_canary_bindings`）**：
  - **真阳性样本（True Positive）**：`status = 'confirmed_insider'` 且 `delivered_pulls >= 1`、`hostile_hits >= 1`（已经 `EvaluateCanaryEvent` 排除用户认证测活 `self_check_hits` 与自有 IP 访问）；
  - **真阴性样本（True Negative）**：`status = 'cleared'`（领走后持续 `ClearanceWindow = 14 天`、实际消费 `>= 5 天` 且 `hostile_hits == 0` 自动退组）或 `status = 'rolled_back'`（人工误伤一键回滚）；
  - **迭代阈值机制**：每周积累至少 `30` 个带诱饵结局的真实样本后，按最小化 `false_positive_rate`（目标 `<= 5%`）与最大化 `confirmed_insider` 召回率，校准 `V2Config` 中 `LeakWatchGroupThreshold`（当前 `55`）、`LeakInsiderThreshold`（当前 `75`）与 `DampingMin30dGB`（当前 `5.0 GB`），以真因果标签替代历史人工弱标签。
- **真标签回流实例与换链失效外源拉取规则（`003-revoked-link-leak`）**：

### 3. 目前最容易误判的 3 类场景及数值化补法

| 误判场景 | 当前量化表现 / 触发机制 | 对应数值化补法 |
|---|---|---|
| **1. 低流量稳定正常用户被推入灰区审核** | 回放中少量低流量正常账号会进 `watch_group`。 | 对缺失正交证据（`insider_intel_exact = 0`、`script_ua = 0`、`cloud_cluster = 0`）的低流量账号，将人工审核清单触发门槛由单 `7 天` 窗收敛为：连续 `14 天` 累计拉取 `>= 20` 次、清洁直连网段 `>= 8` 个且 近 `7 天` 有流量 `== 0 GB`；已入观察组者 `ClearanceWindow = 14 天`（`>= 5` 消费天）自动退组。 |
| **2. 伪装正常客户端的低频内鬼躲避高置信直判**（家宽动态代理 + 伪造 `clash-verge` UA + 每月 `0.3–1.0 GB` 仅 `gstatic` 探活） | 无脚本 UA、情报命中时仅得 `Leak = 55` 落在灰区；真实使用阻尼仅按总 GB 与活跃天判断时易被少量测活流量迷惑。 | 接入 `access_daily` 真实业务目标域名基数：若连续 `7 天` 日均访问非测活独立域名 `< 5` 个且 `dst_check` 事件占比 `>= 80%`，叠加 `+20` 分使其必达人工审核线并签发唯一诱饵（`BaitPort` 区间 `20000–59999` + 48-bit 随机 `BaitHost`/`BaitSNI`），依赖外部探测事件一锤坐实。 |
| **3. 未录入自有的 `2–3` 人小众共享 NAT 与跨城通勤触发合用/扫描误伤** | `ScannerSources` 与 `scannerLinks` 目前以 `>= 3` 不同订阅共用为抑制阈值，仅有 `2` 个用户合用同一未录入出口时仍存在少量 `scanner` 漏过风险；单分钟切换网络抖动也可能瞬间超过 `device_limit`。 | ① 将共用出口抑制计数从单 `7 天` 窗扩充到 `30 天` 窗口内 `>= 3` 不同订阅；② 将家庭合用 5 分钟断连（当前 `couse_disconnect` 默认 `false`）增加连续 `2` 个 `1 分钟` 采样周期去抖门槛，仅当连续两次均 `clean_exit_ips > device_limit` 时才写入 `5 分钟` 断连租约，减少切网瞬时误断。 |
