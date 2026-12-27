---
globs:
  - "panel/internal/module/security/**"
  - "panel/internal/pkg/defprofile/**"
---

# 安全模块（security）：站点风控、节点防御、行为判定

## 属主与边界
- 属主表：站点风控与行为判定的 `guard_*`（settings、rules、events、hourly、probe_daily、login_sources、pull_daily、rule_hits、verdicts、sub_rule_hits、sub_verdicts、cases、case_snapshots、insiders、insider_account_events、watch_groups、watch_group_baits、watch_member_events、gateway_history），节点防御的 `node_defense_*`（settings、group_settings、policies、rules、bundle、signing_key、status、watermarks、hourly、daily、exemptions、own_sources、auth_sources、chain_sources、observation）。节点防御的任务类型名沿用 `node:defense_*`，表只归 security。
- 别的模块的数据都经端口拿，repo 不连别人的表：服务器、节点、权限组、ASN 表与前缀名单、自家地址、配置纪元经 `DefenseNodes`（`service/defense_ports.go`，node 实现，在 MissingPorts 里）；拉取日志与行为事实经 `UseFetchSource` / `UseBehavior`（subscription、identity）；节点侧在线与设备经可选端口 `NodeSide`（`service/node_side.go`，app 的 `guardNode` 适配 node、usage、subscription；只有「明文 IP → 用过它的账号」这一个方向）；人机验证经 `Challenger`（identity，必需端口）。依赖方向 node → security → usage：node 经自己的 `Defense` 端口（`node/service/defense_port.go`）交上报、取开关与规则包、委托保留期清理，security 不 import node；security 直接 import usage 只为 `DeviceKey`（防御上报的来源按它归并：IPv4 按地址、IPv6 按 /64，与在线历史同口径）和 `ScannerSource` / `ScannerLinkDays`（`service/defense_scanner_sources.go`）。
- 反向给别人的：`IsInsiderAccount`（subscription 的 `InsiderGroup`）、`WatchBait`（subscription 的 `WatchGroups`）、`OwnAddrs`（access 的自家中转合并）、订阅水印（subscription 的 `UseWatermark`）、登录与注册来源观察（auth、identity）。

## 站点风控与订阅拉取判定（guard）
- 热路径 `Check` / `CheckPull`（`service/check.go`）只读进程内快照与内存计数（外加 Redis 里的不同来源 HLL 与每日额度计数，出错不挡请求），不查库、不写库：快照由 `Run` 每 30 秒重读（`SaveSettings` 后立即换），事件、小时计数、探测路径、登录来源在后台循环里每 10 秒批量落库。`Run` 只在 serve 里跑（`app/serve.go`）。带对运维令牌的请求（`reqmeta.Ops`）不判不计。
- 看板窗口「最近 N 小时」（`Overview`，`GET /v1/guard/overview?hours=`）与防御总览（`DefenseOverview`）同一个口径 `windowStart`：起点 = (现在 − N 小时) 落到整点，盖住最近 N×60 分钟；趋势从起点那一小时排到当前小时共 N+1 根，首尾两根是不满一小时的部分。不要改成从当前整点往回数 N−1 小时：整点刚过时 `hours=1` 只剩几秒、看不到上一小时末尾的请求。守卫 `service/overview_pg_test.go`；假后端 `dev/mock/admin/guard.ts` 同口径。
- 判定顺序：任一 allow 命中放行 → 令牌、IP、UA 的 deny → 按来源网络 → 按来源 IP 每分钟上限 → （只订阅）风险评分。空 UA、链接预览这类只对拉取（`CheckPull`）生效，私有 DoH 走 `Check` 不看 UA。
- 模式缺省 monitor（只记「本应拦」），拦了自己人时在服务器上 `pandora admin guard-reset` 回到监控模式（`ResetToMonitor`）。网站入口命中按量与按来源网络的几类、开了 `site_challenge` 且人机验证配好时回 `captcha_required`，名单命中照样直接拦（`service/challenge.go`）。
- 人机验证交令牌 `POST /v1/guard/challenge` 除了按来源 IP 每分钟限次，还按来源网段（IPv4 /24、IPv6 /48）每 10 分钟 60 次（严格模式）：同一网段的所有人共用这份额度，是为了 IPv6 换地址换不出新额度而有意接受的取舍，不按单个地址放宽。
- `guard_settings` 里缺省关的项：每日额度 `sub_daily_pull_limit`（计数在 Redis，Redis 不可用不计不拦）与自动封禁 `auto_ban`（00127，用户定「开关不开，不然会误杀很多人」）、拦截报告 `block_report`、`site_challenge`、`site_require_ipv4`、`sub_watermark`、`sub_enum_limit`。
- 订阅防御告警（`service/alerts*.go`，进告警中心并发管理员群）：聊天软件链接预览照拦、事件 `detail` 记软件名（微信 / QQ / 钉钉……），不告警；拦截名单 IP（`ip_deny`）命中已经拦下的不告、只记访问日志，只有监控模式下没拦的按同一来源 30 天告一次、文案写明「监控模式未拦，本应拦截」（`noteListHit` 只登记 `decision == pass`，xiaobai 12-25 定，PR #314；Redis `guard:listhit:<ip>` 跨重启去重，没 Redis 用内存表）；阿里云 / 腾讯云 / 华为云机房拉到订阅、没命中任何规则（含只记观察的脚本 UA）时按 IP 每天告一次（`alerts_cloud.go`，按 AS 名认厂商）；后台手动往拦截名单加 deny 条目后告一次（`AddRules`）。名单命中与云厂商两类各自每天最多逐个告 50 个来源，超出发一条汇总（名单命中的计数与汇总只算没拦的）。云厂商来源告警（`noteCloudPull`）跳过 `ownExact` 里的自家精确地址（用户挂着自家节点更新订阅，来源就是它），同网段的其他地址照告。
- 名单按网段拉黑只放过自家精确地址（xiaobai 12-19 定，PR #281 重做）：IP 黑名单经 `snapshot.ipDenied` 判，`ownExact`（`loadOwnIPSet`：服务器的实际地址，经 `DefenseInfraExactAddrs`，填了 DDNS 的只用解析结果、解析不出来不退回库里的旧 IP；加「自己的机器」里的单地址标记）只认精确写到这个地址的拦截，同网段的其他地址照拦。「自己的机器」的网段标记和服务器 IPv6 扩出的 /64 不放过网段拉黑（里面可能有别人）。裸 IP 与 `/32`、`/128` 同存在单地址表里（`ipSet.add`），是同一条精确规则；`::ffff:a.b.c.d/128` 不 Unmap，照旧谁也不命中。读自家地址失败的那一轮 `ownExact` 留空、不沿用旧的（宽的 `ownIPs` 照旧沿用）。线上判定、模拟（沿用线上快照的 `ownExact`）、IP 画像同口径；自动封禁与令牌拦截不受影响；行为判定本来就把自家来源整个排除在名单证据外，不变。
- 自动封禁不封自己：非公网来源一律跳过，判断用 `safehttp.IsPublicAddr`（与出网拦截同一张表，含 100.64/10、198.18/15），不另写一份。这张表把 Teredo（2001::/32）和 6to4（2002::/16）也判为非公网，这类隧道来源不会被自动封禁；再排除登记的自家服务器与「自己的机器」网段。7 天内成功拉过订阅的来源不封；封禁在后台循环里做，热路径只计数入队。
- 隐私：探测路径只留净化后的路径与客户端类别，登录来源只留运营商号、国家、网络性质等，库里都不存 IP 与 IP 哈希（探测的不同来源数只在 Redis HLL 里估；`service/probe.go`、`service/login_source.go`）；令牌只用来算哈希。

## 行为判定、案件、内鬼
- 行为判定由 `RunBehavior` 每 10 分钟重算近 7 天（`behaviorWindow`）；分销订阅按订阅单独算，落 `guard_sub_*` 两张表（00161），不并进分销商账号。
- 行为判定重算 `ReplaceRuleHits` 与分销订阅的 `ReplaceSubRuleHits` 要在事务里调：旧判定行读时 `FOR UPDATE`（分别按 user_id、subscription_id 排序），重算期间管理员写的复核不会被覆盖丢掉。后台重作业（`startJob`）超时被取消单独记一条带耗时与时限的警告。
- 案件（`service/cases.go`）：建案、备注、快照、结论都不动账号；停用与恢复走 identity。快照不可改（库里拒绝 UPDATE）。结论误报会让账号 30 天内不再进待处理。
- 内鬼名单 `guard_insiders` 与内鬼组事件 `guard_insider_account_events` 都只追加（库里触发器拒绝改与删）；账号在不在组看他最后一条事件。发布开关 `release.security.insider_group`（00167 种为关，读出错按关）：关着时组内账号照旧拿真订阅、不能入组，移出照常。
- 入组锁序（`AddInsiderAccount`）：账号咨询锁 `guard:insider:<用户 id>` → 追加事件 → 提交前先标进快照（`markInsider` pending）→ subscription `RotateNodeIdentities` 换掉他全部订阅的节点身份 → 审计；失败撤下。移出提交后才从快照撤下。不能把自己加进去。
- 观察组（00217）：给有嫌疑的订阅下发诱饵地址，按组分开，哪组诱饵被封就缩到哪组。组 `guard_watch_groups` 只能关不能删、有成员不能关；诱饵 `guard_watch_group_baits` 每组按真地址整体替换；成员事件 `guard_watch_member_events` 只追加，订阅在哪组看最后一条事件。发布开关 `release.security.watch_groups`（种为关，读出错按关）：关着不下发诱饵、不能入组，放回照常。
- 观察组按订阅（不按账号），候选订阅经 `WatchSource`（app 接 subscription 的拉取日志读）取；内鬼组账号优先：入组跳过、渲染不换诱饵。升内鬼组走 `AddInsiderAccount` 再移出观察组，分销订阅拒绝。均分用 crypto/rand 洗牌、一个事务建组入组。审计不记诱饵地址。

## 节点防御
- 会留下行踪或主动拦人的功能新装缺省不工作（迁移 00209）：节点防御全局 `mode` 列缺省 off，三个降级开关见迁移注释；用过的部署升级后保持原样。策略 `greylist` 缺省 off（旧版节点不认识 Grey 操作会整包拒收，先升级节点再开），`cn_datacenter` 种为 monitor。
- 生效档位：全局与权限组覆盖逐级取最保守的一档；节点本机 `defense.json` 的总开关是上限。改全局开关与池覆盖推进修订号并 `MarkConfigChanged`（node 在提交后推配置纪元）；规则（建、确认、撤销、决策引擎新建）、策略、「自己的机器」改动提交后由 `publishQuietly` 当场重新签发，失败只记日志、等每分钟的签发任务重试；人工豁免增删不当场签，等下一轮签发任务。
- 签发（`PublishDefenseRules`，任务 `node:defense_publish` 每分钟）：事务级咨询锁 `LockDefenseCompile` → 清到期规则 → 编译 → 内容没变且 6 小时内签过就不发 → 写 `node_defense_bundle`（序号被别的实例推进回 409）→ `MarkConfigChanged`。任何一步出错旧包不动。
- 封禁前缀一律过 `FilterDenyPrefixes`（`service/defense_exempt.go`）：与自家服务器（实时推导）、人工豁免重叠的整条剔掉；读豁免失败整次编译放弃。「自己的机器」（`node_defense_own_sources`）只是标记、不是豁免。灰名单级别只有 L2 / L3，永远不丢弃连接。
- 永久规则（xiaobai 12-19 定，PR #254，迁移 00238）：只有管理员手工建的 L5 能选永久，库里 `permanent` 为真、`expires_at` 记 9999-12-31（`DefensePermanentExpiry`），节点包里仍按最长 30 天下发（`defrules.MaxTTL`），每 6 小时重签续满。签发指纹里永久规则只记「永久」，不记「现在 + 30 天」，否则每次编译都重签整包；规则列表的在途规则不截断（历史另限 500 条），永久规则总能在后台找到并撤销。守卫 `service/defense_rules_permanent_pg_test.go`。
- 决策引擎（`DecideDefense`，每 5 分钟）：总开关或 L4 开关 off 时不跑；共享出口类网络不自动处置；一轮最多新建 50 条（L4 与 L5 提议合计），在途规则不超过 `DefenseRuleMax`（2000），同时建 L4 与 L5 的来源按两条算、放不下整个跳过。
- 近 7 个自然日（北京时间，usage 在线历史的口径）在任一节点上有用户在线过的来源不自动封 L4（xiaobai 12-19 定，PR #250：中转出口背后是真用户）。「在线过」看 usage 的在线历史（经 `SharedExitChecker`，按设备键归并），不看防御小时表的 `authenticated`：那是节点端 7 天认证保护期的标记，不是认证时刻，成功连接也不产生防御事件。重犯够数的 L5 提议照出、等人确认；在线记录查询失败整轮报错不封。守卫 `service/defense_decide_pg_test.go`。
- 链式组入口同样近 7 天（从最近一次在线上报里出现它的时刻往回 7×24 小时，与节点端认证记录 `sourceGoodTTL` 同长；在线上报是连接快照，短于上报间隔的连接可能没记上）不自动封 L4（PR #309 重做，迁移 00245）：入口用链路服务账号（uid −1）连落地，不进在线历史，落地的断路器却记得它认证过、封了会整包拒收规则。IPv6 入口靠 wire 的 `OnlineFromProto` 认节点报的 /64 设备键（之前整条丢掉，IPv6 用户的在线历史同样没记上）。node 的 `IngestOnline` 只把「本服务器的节点、名单里有 uid −1」（只有链路节点的名单带它）的条目地址经 `RecordChainSources` 交来，记进 `node_defense_chain_sources`（来源键同防御上报，`last_seen` 只往后走，只由在线上报写，防御事件不碰它，所以保护期内的异常事件不能续期）；普通账号的地址不进这张表。只影响自动 L4，不是豁免：L5 提议、人工规则、签发照旧。表归核心备份（落地节点的认证记忆不随面板恢复清空），保留 7 天。守卫 `TestDecideSparesChainEntriesWithin7DaysPG`、node 的 `TestIngestOnlinePassesChainSourcesPG`。
- 上报入账（`IngestDefense`，`service/defense.go`）：按（服务器, boot_id）批次号水位去重，水位行 `ON CONFLICT` 更新串行同一进程的并发入账；桶按键排序后写（锁序稳定）；窗口结束超过 72 小时的报告拒收（水位只留 3 天，更旧的无法再去重）。没有原始行表。入账与认证来源（`RecordAuthSources`，一批一条语句）都走 `tx.Manager.DoAsyncCommit`（监控数据，不等落盘）：断电时最后一点数据连同水位一起丢，节点不会重发，可以接受。只有监控类写入能用异步提交，钱、流量记账、配额、订单一律同步。

## 两端一起改（panel ↔ pdnd）
- 规则包线格式、上限、签名域前缀只在 `nodeapi/defrules`（两端共用）；节点严格解码、不认识的整包拒收（旧表照用），所以改格式或加操作要先让节点升级再签发新形状（灰名单就是先例）。签名用 Ed25519，私钥用主密钥封存在 `node_defense_signing_key`（AAD `node_defense_signing_key`），节点第一次收到时钉住公钥、之后只认这把（`pdnd/kernel/defense_rules.go`）：换掉这行密钥会让在役节点拒收新包；主密钥变了则面板解不开私钥、签发直接失败。
- 场景编号与 REALITY 子原因只追加：`panel/internal/pkg/defprofile`（`Scenario*`、`RealityDetail*`）、`DefenseScenarioNames`（`service/defense_overview.go`，守卫 `node/wire/defense_scenarios_test.go`）、pdnd `kernel/defense_signal.go`、`internal/reality` 的 `RejectDetail` 四处一致。

## 保留期与清理
- 保留天数每次现读后台「数据保留」设置（settings 的 `retention` 组）。worker 的 asynq 任务 `retention:security`（`task/task.go`，`@every 1h`）调 `PurgeRetention`（`service/service.go`）清：`guard_events`、`guard_probe_daily` 按 `guard_events_days`（缺省 30），`guard_hourly`、`guard_pull_daily`、`guard_gateway_history` 按 `guard_rollup_days`（400），`guard_login_sources` 90 天，到期的 `guard_rules` 行；网关历史经 SECURITY DEFINER 函数 `purge_guard_gateway_history`（事件时间与导入时间都早于截止才删，00200）。读设置失败这一轮不清；某一步失败接着清别的，最后一起返回错误。前三张分批删（`jobs.PurgeInBatches`），每轮删到批数上限由 jobs 的积压中间件记当天一笔，连续 3 天进告警中心（所以这个任务在 worker 跑，不放回 serve 的 `Run` 循环）。
- 行为命中与判定 7 天没再命中就删（每轮 `RunBehavior` 末尾）。`ReplaceRuleHits` 只写有变化的行（新命中插入、不再命中删除、分数或证据变了或 `last_seen` 旧过 `ruleHitRefresh` 才更新），不整批删了重插：整批重写让这张小表涨到几十 MB。
- 节点防御的表由 node 的 `retention:node` 任务委托 `PurgeDefenseRetention`（`service/defense_retention.go`）：小时汇总按 `defense_hourly_days`（缺省 30，下限 30：来源画像与回放按 30 天窗口读；总览窗口上限跟着它），`node_defense_daily` 按 `guard_rollup_days`，批次号水位 3 天、认证来源 30 天、链式入口来源 7 天；`node_defense_rules` 永久保留（IP 情报页靠它）。
- `guard_cases` 与快照没有定时清理，彻底清除用户时由 `purge_user_data` 删。
- 网关历史（`guard_gateway_history`，00155）只经 `pandora admin gateway-history` 离线导入：只追加，证据用 Sealer 封存（AAD `guard.gateway_history.v1:<source_id>`），导入与撤回共用咨询锁，撤回只按批次经 SECURITY DEFINER 函数 `rollback_guard_gateway_history`。

## 后台展示
- 防御总览的窗口夹在小时统计的保留期以内（`DefenseOverview`：上限 = `defense_hourly_days` × 24），响应带 `max_window_hours`；前端 `screens/defense/overview.ts` 的 `windowOptions` 只给不超过它的几档，已选的被调短了由 `clampWindow` 落到不超过上限的最长一档，并把选中值改成这一档，查询和按钮都用它（`OverviewTab`）：只在显示上夹、查询仍带原档位的话，后端按精确的保留小时数夹（如 45 天），按钮却显示 30 天。
- 防御总览带 `ip_intel_fetch_paused`（开关 `security.ip_intel_fetch` 关着为真，读开关失败按没暂停）：前端把 ASN 表与 Tor / 云名单写成「已暂停更新」而不是过期或失败；灰名单不归这个开关，照常判。
