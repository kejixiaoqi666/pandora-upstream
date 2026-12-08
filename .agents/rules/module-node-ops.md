---
globs:
  - "panel/internal/module/node/service/integrity*.go"
  - "panel/internal/module/node/repo/integrity*.go"
  - "panel/internal/module/node/service/retention*.go"
  - "panel/internal/module/node/repo/retention*.go"
  - "panel/internal/module/node/repo/bootstrap_retention*.go"
  - "panel/internal/module/node/task/**"
---

# 节点模块：数据巡检与保留期

## 数据巡检（`service/integrity.go`、`repo/integrity.go`）
- 给 report 的三项只读检查，都只报警、不改状态：`CheckRetiredRuntime`（退役节点还有运行状态）、`CheckLongOfflineServers`（ready 且有在役节点的服务器超过 `ServerOfflineAlertAfter` 30 分钟没心跳）、`CheckZeroTrafficNodes`（在役节点长时间零流量）。
- 零流量的口径：候选是 `repo.ZeroTrafficCandidates`（`DeliverableNodeCond`、至少在一个 status = 'active' 的权限组里、服务器心跳晚于 now − `ServerOfflineAlertAfter`、`created_at` ≤ now − `ZeroTrafficAlertAfter`（48 小时）），流量经 usage 的 `NodeTrafficSince` 只按候选读小时汇总（不用 `NodeLiveStats`：它连带按 `onlineSince` 扫在线来源表，实测 852ms 对 5ms；小时桶起点 ≥ 窗口起点取整到整点，含窗口起点那个桶，宁可少报）；合计为 0 的算违例，样例是节点 id、新的在前。只看启用的权限组是已知范围（12-01 定）：停用的权限组照样给已有绑定下发，但只在停用组里的节点这一项不查。按创建时刻算，不看上线或改绑的时刻；冷门线路两天没人用也会报，由管理员「确认」。用例 `integrity_pg_test.go` 的 `TestCheckZeroTrafficNodesPG`（建满 48 / 47 小时、心跳 29 / 31 分钟、草稿、只在停用池、窗口外的旧流量与窗口第一个桶的流量）。

## 保留期
- 任务 `retention:node`（`task/task.go`）按 `service/retention.go` 的 `RetentionTables` 逐表分批清（一张表出错接着清后面的，删到批数上限的照样记积压，错误最后 `errors.Join` 一起返回；只有 ctx 取消或到期才停，守卫 `TestRetentionContinuesAfterTableError`），任务名不变但表分属三个模块：流量留档、在线来源、小时汇总、在线设备每日历史交给 usage 按它的保留期删（`module-usage.md`），三张防御上报表交给 security，node 自己只有指标（`metrics_days`，缺省 31 天）、链式成员小时用量（`traffic_rollup_days`，缺省 400 天）与安装令牌（30 天）；天数每次现读后台「数据保留」设置。
- 安装令牌（`bootstrap_tokens`）只删没用过、且过期或作废满 30 天的（`repo/bootstrap_retention.go`，也排除被身份引用的）；用过的跟身份走，永远不删（`server_identities.enroll_token_id` 以 RESTRICT 引用）。
- 库里 `bootstrap_tokens_guard`（迁移 00037）对 DELETE 只放行同一类行，30 天写死在函数体里：改保留期要同时改 `BootstrapTokenRetentionDays` 并另写迁移改函数。
- 截止时刻在库里按 `now()` 算（`make_interval`），不用进程时钟，免得面板时钟快于库时被 guard 拒掉整批。
- 删掉之后再拿这枚令牌来登记，拒绝原因从 `token_expired` 变成 `token_unknown`（行已不在）；面板与节点端都不该依赖这两个原因的区别。
