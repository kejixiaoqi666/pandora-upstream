---
globs:
  - "panel/internal/module/access/**"
---

# 访问留证模块（access）

## 开关
- 总开关是降级开关 `security.access_evidence`（`service/switch.go`）：新装种为关（迁移 00209）。`Enabled` 返回 `(bool, error)`，没接开关读取端按关。
- 读开关出错不猜：`IngestAccess` 返回错误（会话不回 ack，节点稍后重发）；`EvaluateHealth`、`CurrentIssues` 返回错误；只有 node 建流协商（`AccessEnabled`）按「声明 access_v1」处理并记 Warn，因为每一份上报进来时还会再判一次。
- 开关关着：`IngestAccess` 收到就丢、照样回 ack（日志 Debug）；健康告警与系统状态都不评（节点本就不报，「很久没上报」不是故障）；已入库的行照常按保留期清理、照常能查。
- 开关切换生效靠 node 重连：settings 的 `SetSwitch` 在值真的变了时提交后通知 `SwitchChangeListener`（app 的 `accessSwitchListener`），node 的 `RenegotiateAccess` 让声明结果对不上的会话错开重连。重连只断控制流，节点内核照常服务用户。开关只管面板收不收、存不存；节点本机记不记由节点的 `access.json` 定。

## 属主与入口
- 属主表：`access_windows`（窗口登记，只为去重）、`access_daily`（热表，逐行日汇总）、`access_packed_daily`（旧日打包块）、`access_relay_daily`（自家中转 IP 日汇总）、`access_gaps`（缺口说明）、`access_site_daily`（网站汇总，00256，不带账号）、`access_origins`（（服务器, 入站）字典）、`access_status`（每台服务器最近一份的记录器计数）。行按订阅的 `node_uid` 记，不存用户 id。
- 分流规则审计的三张表也归 access（迁移 00178，生产库已应用，特性 `audit_v1`）：`audit_names`（审计名登记，编号稳定，名字不分大小写唯一）、`audit_reports`（按（服务器, report_id）去重，设计保留 35 天）、`audit_daily`（按 UTC 日、（账号 `node_uid`, 审计编号, 服务器）汇总的命中次数，设计保留 90 天）。规则上的引用列 `node_routes.audit_id` 归 node。备份归类：`audit_reports`、`audit_daily` 是遥测，进 `dbbackup.TelemetryTables`；`audit_names` 是人工维护的配置、有外键指向它，进核心（`coreTables`）。彻底清除用户时 `purge_user_data` 按他订阅的 `node_uid` 删 `audit_daily`（00203，删掉的与保留的订阅都清；`audit_reports` 不带账号，不用清）。
- 分流规则审计的入口（`service/audit.go`、`repo/audit.go`）：
  - 名字：`CleanAuditName`（去首尾空白，≤ `MaxAuditNameLen` 32 个字符、合法 UTF-8、不含控制字符，空串 = 不审计；库里 CHECK 同口径）；`EnsureAuditNames` 由 node 保存路由时在同一事务里调，不分大小写登记，已有的沿用原编号与原写法（`INSERT … ON CONFLICT (lower(name)) DO NOTHING` 再读回）；`AuditNamesByID` 给路由回显。node 只经这几个方法用，不直接读写 `audit_names`。
  - 入账 `IngestAudit`（node 会话收到 `AuditReport` 时调）：节点按不可信处理，`report_id` 空或超 64 字、条数超 `MaxAuditHits`（10000）整份回 `ErrAuditInvalid`（不入账、照样回 ack）；单条账号或编号不是正数、次数为 0 或超 2^40 跳过计数；同（账号, 编号）先合并，按（账号, 编号）排好序再写（几台服务器同时入账不按不同顺序锁行）。一个事务里先登记（服务器, report_id），已登记就整份跳过（节点重发），新的才 upsert 累加进面板收到那天（UTC）的 `audit_daily`；登记表里没有的编号由入库语句滤掉。
  - 读：`AuditRules`（防御中心「规则审计」，repo 的 `AuditSummary` 一条语句：先按（审计编号, 订阅号）分组一次，总命中、涉及订阅数、前 `AuditTopN`（10）份都用窗口函数从这份分组上算，不用 count(DISTINCT)；app 的 `guardAudit` 逐份换成订阅（称呼、主人），不按账号合并，页面列「命中最多的订阅」）与 `AuditDaysForUIDs`（identity 用户详情）都只收 1–90 天（`MaxAuditDays`），越界 422。
  - 追加写守卫（00208，守卫 `db/migrations/route_audit_guards_test.go`）：`audit_reports` 挂 `deny_mutation`，`audit_daily` 挂 `deny_delete`（upsert 要 UPDATE）。清理只经 SECURITY DEFINER 函数 `purge_audit_reports`（下限 35 天）与 `purge_audit_daily`（下限 90 天），在 `configure-app-role.sql` 登记，下限与 `AuditReportRetentionDays`、`AuditDailyRetentionDays` 同口径（`TestRetentionFloorsMatchCode`）。
  - 两张表指向 `servers` 的外键是 RESTRICT：生产删服务器是软删，不触发；测试里硬删服务器之前先用 `testkit.Truncate` 清这两张表。
  - 守卫：`service/audit_pg_test.go`（入账去重、合并、跳过、编号过滤、追加写、保留期清理的下限、读的天数边界）。
- 没有 HTTP 入口：写只经 node 会话调 `IngestAccess` / `IngestAudit`（`nodeSvc.UseAccess`、`UseAudit`）；读只经 identity 的 `OpsNodeAccess`（`ListDaily`）、`OpsAuditHits`（`AuditDaysForUIDs`）端口，security 的 `AuditRuleSource`（app 的 `guardAudit`）与 report 的系统状态（app 的 `reportAccess` → `CurrentIssues`）、网站排行（`TopSites`、`OldestSiteDay`、`Enabled`）。服务器名经 `ServerNamer`（node），告警经 `AlertSender`（notify），自家地址经 security 的 `OwnAddrs`，都是可选端口。
- 入账幂等（`service/service.go`）：节点按不可信处理，结构不合规整份回 `ErrReportInvalid`（不入账、不必重发）。一份至多 64 个窗口、20000 个桶，窗口 ≤2 小时；结束时间早于 `maxAge`（= 窗口登记保留期 7 天）的窗口无法再去重，只丢这些窗口、其余照收、不晚于面板时钟 10 分钟；每窗缺口原因至多 16 种，多的并进 `other`。`InsertWindow` 按（服务器, 窗口起止）登记，已登记的整窗跳过；新窗口的桶在同一事务里累加进日汇总，按窗口结束前一纳秒所在的 UTC 日归档。字典号连不上就整笔失败让节点重发，不悄悄丢行。
- 自家中转合并（`service/relay.go`）：同一份上报里服务了 ≥20 个账号的来源、加上登记的自家服务器与「自己的机器」网段，来源换成占位 `0.0.0.0` 并进同一行，中转 IP 另记 `access_relay_daily`；登记查询在事务外、带进程内缓存，查询出错按「都不是」处理。

## 网站汇总（`service/sites.go`，仪表盘「流量 › 网站」）
- 任务 `access:sites` 每小时 13、43 分从逐行表重算站点时区的今天与昨天，整天替换 `access_site_daily`：每行是（天, 网站）的访问订阅数与当天有记录的订阅总数，每天只存前 `siteDayMax`（500）个。更早的不重算（可能已打包），所以功能上线前与迟到两天以上的窗口不在排行里。
- 口径：一份订阅一天去过同一网站算一次（人次），跨天相加；全部失败的连接不算；目标归到可注册域名（`siteOf`，只看 ICANN 后缀），IP 直连与内网域名不算。逐行表按 UTC 日归档，靠 `first_at`、`last_at` 切到站点时区的天：一行只跨一个站点零点，两头各算一天是准的。
- 留证没有字节数，网站排行不能给流量；不提供「哪些用户去过这个网站」的反查。
- 守卫：`service/sites_pg_test.go`。

## 打包与保留期
- 旧日打包（`PackOld`，任务 `access:pack` 每天 04:12，`service/pack.go`、`pack_run.go`）：最近 `PackHotDays`（3 天，UTC，含今天）保持逐行，更早的按（账号, 日）每单元一个事务：`TakeDaily` 删出原行 → 与已有块合并 → 编码 → `verifyPack` 逐字段比对 → 写块，任一步失败整单元回滚。块格式带版本字节、无损；分钟列表的合并与库函数 `access_minutes_union`（00141）同口径，改一边要改另一边。迟到的旧窗口先落热表，下一轮并进块。
- 保留期（`service/retention.go`，任务 `retention:access` 每天 03:52，每表每轮最多 200 批 × 5000 行；一张表出错接着清后面的，删到上限的照样记积压，错误最后 `errors.Join` 返回，只有 ctx 取消或到期才停，守卫 `task` 的 `TestRetentionContinuesAfterTableError`）：窗口登记 7 天（`WindowRetentionDays`，待拍板第 5 项已定；登记只为去重，没有页面读它），日汇总、打包块、中转日汇总、缺口、网站汇总按后台「数据保留」的 `access_days`（缺省 90 天）；分流规则审计的 `audit_reports` 35 天、`audit_daily` 90 天，固定不跟设置走，经两个库函数清。`access_origins`、`access_status` 不清。彻底清除用户时由 `purge_user_data` 按他的 `node_uid` 删日汇总与打包块（00202），分流规则审计的 `audit_daily` 同样（00203）。
- 健康告警（`EvaluateHealth`，任务 `access:health` 每 10 分钟）：只看 `access_status`，某台服务器 6 小时没上报或记不全就提醒，超过 7 天没上报当作已下线不再提醒；告警键在同一次事件里稳定，重复评估不重发。
