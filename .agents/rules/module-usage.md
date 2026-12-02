---
globs:
  - "panel/internal/module/usage/**"
---

# 用量模块（usage）：流量与在线的入账、读数、保留期

动钱的改动先逐条对照 `money-checklist.md`（动钱代码自查清单：交替与并发顺序、0 元与没有记录、去重与计费状态、编号重用、替代指标、失败路径记账）。本文件里同类的零散说法照旧有效。

2026-11-12 从 node 拆出。依赖方向是 node → usage → subscription。usage 不 import node。

## 属主与端口
- 表：`node_traffic_reports`、`node_traffic_report_keys`、`node_traffic_hourly`、`node_user_traffic_hourly`、`node_alive_ips`、`node_usage_daily`，表名沿用 `node_` 前缀（`repo/repo.go`）。别的模块不读写这六张表，要数据就调本模块 service 的批量读方法（一条 SQL）。
- 要的外部能力只有两个，都在 `service/service.go`：`TrafficCharger`（subscription 的 `ChargeTraffic`、`SubscriptionIDsByNodeUIDs`）和 `DeviceKeyHasher`（`*crypto.Keys`）。名单成员关系 `Membership` 由 node 的会话层实现，作为参数传进来。
- 调用方：node 经 `node/service/usage_port.go` 的 `Usage` 接口调（入账、节点列表读数、设备计数、看板、保留期与压缩、数据巡检「在役节点长时间零流量」按候选节点读 `NodeTrafficSince`，只读 `node_traffic_hourly`）；report 直接调 `TrafficBySubscription` / `TrafficQuality`；security 经 `app/guard_node.go` 调，并用 `DeviceKey`、`ScannerSource`、`ScannerLinkDays`。改公开方法的签名时，这三处一起看。

## 流量入账（`service/traffic.go`、`service/tally.go`、`repo/traffic.go`）
- `RecordTraffic` 只在 node `IngestTraffic`（`node/service/traffic_ingest.go`）的事务里调。事务、死锁重试、节点倍率（含时段倍率）、节点本周期用量 `AddNodeUsage` 和超限推纪元都由 node 负责，这里不开事务，也不重试。`PrepareTraffic` 在事务外调一次，重试时复用结果。
- 顺序固定：先记去重键并留档（一条语句：去重键 `node_traffic_report_keys` 主键 `(server_id, report_id)` `ON CONFLICT DO NOTHING`，键是新的才写留档表），再经 subscription 扣量，最后用一条语句写两张小时汇总。去重以去重键为准：编号已在去重键里，或键是新的而留档表里已有同号旧行（去重键清得比留档早），都算见过；比摘要时留档行在就用留档的、不在才用键的（`TrafficReportDigest` 的 COALESCE：键可能是这条语句刚插进去的、带着这一次的摘要，拿它比永远相等）。摘要相同回 `Replay`，什么都不写；摘要不同回 `ErrTrafficReportConflict`，整笔回滚（新插的键一起撤掉）。守卫 `node/service` 的 `TestIngestTrafficAfterKeyExpiredPG`。编号不合规或条目超过 5000 条回 `ErrTrafficReportInvalid`。这两种错误由会话层照样回 ack、不入账，否则节点会无限重发。
- 分类在 `tallyTraffic`。下面几种算不合规：节点不在 `rates` 里（不属于这台服务器）、uid ≤ 0、单个方向超过 `maxTrafficEntryBytes`。名单外的条目算 `Unlisted`。这两类都照样留档、计入合计，但不扣费。计费字节按 (节点, uid, 成员) 合并后乘倍率，用 decimal 向零截断，每键只截一次；成员是入口链式的 (组, 编号)（`ChainMember`），编号为 0 时组规整成零值。倍率是节点倍率，编号非 0 时再乘 `factors[节点][成员]`（`ChainFactors`，node 只在上报里有带编号的条目时按 `PreparedTraffic.ChainGroups` 读一次库，组要挂在上报的那个入口名下），查不到按 1（宁少扣不多扣：删组重建后编号重用，旧组的迟到上报不能按新成员的倍率扣，守卫 node 的 `TestChainRebuiltGroupLateReportChargedAtOnePG`）。单键上限按 (节点, uid) 跨成员合计判：拆成几个成员各在上限内、合计超限的，这个用户在这个节点上整个不计费、记一次不合规（`TestTallyTrafficCapAcrossChainMembers`）。同一 (节点, 订阅) 的各成员在 `hourlyRows` 里合成一行（同一语句的 ON CONFLICT 不能改同一行两次）。摘要（`canonicalTraffic`）：整份没有编号非 0 的条目时与加成员之前逐字节一致（升级前后重放仍认作同一份）；有的话开头先写 1 字节域标记 0x01，每条再带组 16 字节与编号 8 字节（输入长度 1 + 64n 与 40m 奇偶不同，两种编码拼不出同一串输入；不带标记时审查构造出过撞车）。留档的 `chain_group` / `chain_code` 只在编号非 0 时写。
  - 已知、不处理（协调线程 12-01 定，不做能力协商）：新 pdnd 的带编号上报在旧面板上已经入账、TrafficAck 丢了，面板升级后节点原样重发，新面板按带成员的摘要算出来与旧面板存的不同，判成 `ErrTrafficReportConflict`：照样回 ack、不再扣（账是对的，审查实测扣量不变），只多一条 ERROR「同一上报编号内容不同，不入账」。面板升级那一阵每台在跑新 pdnd 的服务器至多一次，属正常（RUNBOOK 第 3 章「处理」第 6 条）。字节合计一律用饱和加法。uid ≤ 0 的服务账号流量（链式内部链路）经 `ServiceBytes` 交给 node 另外记。
- 加锁顺序：扣量按 (uid, 节点, 成员) 排序（`charges`，每笔带 `NodeID`：落在带限额独立节点授权上的记授权、不扣套餐，00183，由 `ChargeTraffic` 按 (uid, 节点) 分流后再按 uid 合并）；两张小时汇总分别按 `node_id`、(`node_id`, `subscription_id`) 排序插入（`hourlyRows` 和 SQL 里的 `ORDER BY`）；在线行按 (节点, 订阅, 哈希) 排序。同一服务器的两份上报并发时靠这些顺序避免死锁，排序不能去掉。
- 去重键单独成表是为了备份（B1f）：留档表在每天的核心备份里只备结构（`dbbackup.TelemetryTables`），扣掉的配额却在核心里；去重键要是只在留档表里，只用核心备份恢复后节点重发确认丢失的上报就会再扣一次。所以 `node_traffic_report_keys`（键、收到时间、摘要）归核心备份，留档表仍只备结构。去重键只留 `ReportKeyDays`（3 天），每台服务器每天约 0.29 MB（pg_dump -Fc，每分钟一份上报）；整张留档表进核心要多约 6.8 MB（每份 100 条时），且随用户数涨。守卫 `node/service` 的 `TestIngestTrafficReplayAfterCoreRestorePG`（按 `TelemetryTables` 清空后重放不再扣）。迁移 00204 的 Down 遇到「3 天内、却没有对应留档」的键（只恢复过核心备份；或节点超 3 天重发、留档又设成最短 3 天时的误拦）就拒绝回退，否则退回旧版后重发会再扣；最早能退的时间（UTC）写在错误正文里，因为 `pandora migrate down` 不打印 HINT。等不了时按 RUNBOOK 第 22 章「补空留档」给这些键补空留档后再退（SQL 与用例里的 `fillEmptyArchive` 逐字相同，用例核对）。守卫 `db/migrations` 的 `TestTrafficReportKeysDownGuard`（60 小时前、47 小时前的键都必须拦，窗口缩到 2 天就红；会话时区设成 Asia/Shanghai 时正文仍按 UTC 写）。脚本回退被守卫拒绝后「install 当前版本起服务、之后 install 旧版本回退」由 `panel/deploy/upgrade_mock_test.sh` 第 24、25 场景守着。冲突整笔回滚、不留新键由真提交的 `TestIngestTrafficAfterKeyExpiredPG` 守着。
- `node_traffic_reports`、`node_traffic_report_keys` 都挂了 `deny_mutation`，应用层不能 UPDATE / DELETE。清理和压缩只能经 SECURITY DEFINER 函数 `purge_node_traffic_reports`、`trim_node_traffic_reports`（迁移 00142）、`purge_node_traffic_report_keys`（00204）。

## 在线与设备键（`service/online.go`、`service/profile.go`）
- 设备键 `DeviceKey`：IPv4 按单个地址，IPv6 按 /64，先 Unmap、去掉 zone。它与 pdnd `core.DeviceKey` 必须同一口径，用例表分别在本模块 `service/online_test.go` 和 pdnd `core/device_key_test.go`，改口径时两张表一起改。库里只存 `HMAC(crypto.InfoHMACNodeDevice, 设备键)`，不存明文地址。画像只支持「由 IP 现算摘要去查订阅」，不能做出「由账号反查明文来源」的路径。
- `RecordOnline` 不开事务（在线数据是遥测）。`node_usage_daily` 写失败只记 Warn，不影响在线上报。两张表都按 `aliveRefresh`（2 分钟）节流刷新 `last_seen_at`，这个值必须远小于设备窗口的最小档（5 分钟）。「在线」窗口由 node 的设备策略传入，本模块不读 settings。
- 「一天」按北京时间（固定 +8，`usageLoc`）算，不是站点时区。按日历史、小时汇总按日合并、画像都用这个口径。

## 保留期与压缩（`service/retention.go`）
- 定时任务仍挂在 node：`retention:node` 按 node `service/retention.go` 的 `RetentionTables` 逐表委托到 `PurgeRetention`，`node:compact` 经 node 的 `CompactHistory` 调 `CompactTraffic`。本模块加表时，`RetentionTables` 和 node 的 `PurgeRetention` 分派都要加。
- 保留期每次现读后台「数据保留」设置（settings 的 `retention` 组，`settingssvc.ReadRetention`，B1 起）：留档 `traffic_reports_days`（缺省 7；升级上来、有 7 天前没有问题的上报（有问题的本来就留 31 天，不算）、且这一项没以非缺省值存过的库由 00211 种成 31，保持升级前的 31 天，守卫 `db/migrations/retention_keep_test.go`）、`node_user_traffic_hourly` 整份 `user_traffic_daily_days`（90）、`node_traffic_hourly` `traffic_rollup_days`（400）、在线来源与 `node_usage_daily` `profile_days`（31）。库函数守着下限：`purge_node_traffic_reports` 不删 3 天内的，有问题的上报（`ProblemReportDays`）不删 31 天内的（00200）；`trim_node_traffic_reports` 的 3 天对应 `ReportDetailDays`。设置的下限不能低于库函数的下限（守卫 `db/migrations/retention_floors_test.go`），改一边要另写迁移改另一边。去重键 `node_traffic_report_keys` 不跟设置走，固定留 `ReportKeyDays`（3 天，`purge_node_traffic_report_keys` 写死同一个数）：节点端只重发 48 小时内封好的上报（pdnd `maxInflightAge`），所以这 3 天不能降到 48 小时以下。
- 去重的已知边界，不另修（B1f 二轮审查记下）：清理任务恰好在入账语句和取摘要之间删掉一条过期的键（只有超过 3 天的重发才会撞上）时，取不到摘要，返回通用错误、不回 ack，节点下一拍重发再判；节点被攻破后能伪造任意内容的上报，去重与摘要只防重发，不防伪造。
- 去重期的边界（B1f 记下，不另做报告纪元）：节点端的 48 小时按自己的墙上时间与单调时钟各量一遍、任一个到就丢，面板按自己的墙上时间清 3 天前的去重行，两边靠「48 小时 < 3 天」的余量对上。面板时钟往前跳（一下跳过 3 天，去重行提前清掉）、节点墙钟回拨的同时单调钟又停过（VM 挂起），以及两边时钟任意错乱，都可能让重发的报告落在去重行之外、再扣一次；有限的去重期兜不住这些，靠运维保证两边时钟由 NTP 校准、不手工大步改时间。
- 压缩：没有问题的上报 3 天后清空条目原文；`node_user_traffic_hourly` 超过 `user_traffic_hourly_days`（缺省 8 天）后，按北京日并进零点那一行（UTC 16:00）。每一步都可以重跑。
- 注销账号时，库函数 `purge_user_data`（最新定义在迁移 00203）按订阅整批删掉 `node_user_traffic_hourly`、`node_usage_daily`、`node_alive_ips`。新加带 `subscription_id` 的表时，要在那里一起处理。
