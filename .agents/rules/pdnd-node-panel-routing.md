---
globs:
  - "pdnd/node/rule_sets*.go"
  - "pdnd/node/audit_*.go"
  - "pdnd/panel/session_rule_sets_test.go"
  - "pdnd/panel/session_audit_test.go"
---

# 节点端与面板 · 分流规则集与审计

通道总述与分层在 `pdnd-node-panel.md`。

## 分流规则集（node/rule_sets.go、route/ruleset.go，能力 `rule_sets_v1`）

- 面板把路由条件 geoip（国家网段）、geosite（域名分类）展开成规则集，按内容摘要经 `SessionResponse.rule_sets` 单独下发，排在引用它的 ServerConfig 之前；节点不带 geoip / geosite 库。内容是 JSON 对象，只认 `domain`、`domain_suffix`、`domain_keyword`、`ip_cidr` 四个字符串数组，未知键、空值、坏网段整份拒收；一份上限 `route.MaxRuleSetBytes`（3 MiB，面板 `maxRuleSetBytes` 同值，单帧 4 MiB 留余量）。`rule_set` 匹配器命中引用的任一规则集即可，规则集内是「域名命中任一域名类条目，或 IP 落在任一网段」，与同一条规则的其他条件仍是与。
- 存储按摘要一份、编译一次，节点之间共用；落盘 `<cache_dir>/rulesets/<摘要>.json`（原字节，0600 / 0700），冷启动的缓存配置靠它装上。Hello 的 `rule_set_sha256` 报盘上有的（没落盘时报内存里的），面板只补发缺的。落盘失败（`errRuleSetNotPersisted`）照样留在内存里用，只记 Warn；盘上没有那份时每次收到都补写（Hello 不报它，下一条流面板会重发）。摘要拼进落盘路径（还会删坏文件），`ruleSetStore.get` 自己核 64 位小写 hex，不只靠 `parseRuleSets`。
- 收不下（摘要对不上、超过上限、内容坏）只记 Warn、不存；引用了本机没有的、或盘上那份核对不过（删掉）的，配置报 `rule_set_missing`，旧配置照常服务。面板收到这个原因就把引用到的规则集当成节点没有、重发；规则集一到，因它失败的节点立即重装（`onRuleSets` 把重试点提到现在），不等退避。
- 清理（只留在服务与待重试的配置引用的）只在流断开、冷启动与吊销时做：面板在一条流里认为节点已有的，节点不能在同一条流里删掉，否则面板不会再发。
- 守卫：`node/rule_sets_test.go`（真 NativeCore、真 socks 入站：命中域名分类与国家网段被拦、只换规则集热换；摘要不符与超上限报缺、重发后立即重装；冷启动从盘上装、盘上坏的报缺；断流清理；`TestRuleSetStoreGuards`：`../` 摘要不碰别处的文件、落盘失败照用、恢复后补写）、`route/ruleset_test.go`。

## 分流规则审计（kernel/audit_hits.go、node/audit_report.go、route/audit.go，能力 `audit_v1`）

- 规则带 `audit` 编号时，内核在建上游处（与访问留证同一个点）用选出站的同一次匹配同时拿出站与首条命中规则的编号（`routedDataPlane.DialTCP` / `ListenUDP` 各一处经 `Runtime.route`，不另过一遍规则表：用不到按需解析时走 `Engine.MatchAudit`，域名目标遇到 IP 类条件时走 `Engine.Route`，同一次匹配还交回分流的解析 `outbound.Routed`，照样带到拨号，见 pdnd-kernel-route「分流规则匹配」），再经 `Runtime.dialTag` / `listenTag` 拨号（出站是组时照样按成员试，守卫 TCP `TestAuditedRuleToGroupDialsMember`、UDP `TestRuleToGroupListensViaMemberUDP`），给（入站, 账号, 编号）计一次；排在前面的规则先命中了就不算。带 IP 类条件的审计规则对域名目标按同一次按需解析判命中，只比域名字符串就永远计不到（守卫 `TestAuditedIPRuleCountsDomainTarget`；带 zone 的 IPv6 目标（`::1%lo`）同 Match 先去 zone，守卫 `route.TestMatchAuditZonedIPv6`；带审计的 IP 段规则命中时拨号只连 `Use`，守卫 `TestTCPDialUsesRoutedAddrs` 带审计的两格）。规则表里没有审计规则时 `MatchAudit` 就是 `Match`，计数直接返回，没有额外开销（基准 `kernel/audit_dial_bench_test.go` 的 `BenchmarkRoutedDialAudit`）。只记编号和次数，不记目标与来源；计数只在内存，全部入站合计至多 65536 个组合，超了新组合不计、丢掉的次数在下次取走时记一条 Warn；进程重启丢掉没取走的。守卫：TCP 与 UDP 各一条经真内核的上报用例（`TestAuditHitsReportedThroughRealKernel`、`TestAuditHitsCountUDPThroughRealKernel`）。
- 上报节拍取走计数，按（节点, 账号, 编号）并进待报（至多 65536 条，超了丢新的并计数）。一次只有一份在途（至多 5000 条，多的等这份确认再封）：收到 `AuditAck` 才丢，2 分钟没回执或换了新流原样重发（同一 report_id、同样内容）；封好超过 30 天（`auditMaxInflightAge`，墙钟与单调钟各量一遍，同流量报告的 `expired`）还没确认就丢掉、记 Warn、不再重发：面板的去重行 `purge_audit_reports` 留 35 天，过了再发就是同一份命中记第二次（守卫 `TestAuditInflightNotResentPastPanelDedupe`，写死 35 天）。面板 Welcome 没声明 `audit_v1`（旧面板）时取出即丢，免得越积越多；断线期间照常累加。
- 守卫：`node/audit_report_test.go`（真 Runtime：命中计数、上报、ack 后清、超时与新流重发、旧面板丢弃、条数上限分份）、`kernel/audit_hits_test.go`、`route/audit_test.go`（首条命中口径、无审计规则不过表）、`panel/session_audit_test.go`。
