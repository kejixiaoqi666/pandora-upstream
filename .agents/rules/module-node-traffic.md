---
globs:
  - "panel/internal/module/node/service/traffic_ingest*.go"
  - "panel/internal/module/node/service/chain*.go"
  - "panel/internal/module/node/service/route_exit*.go"
  - "panel/internal/module/node/service/usage_port*.go"
  - "panel/internal/module/node/repo/traffic*.go"
  - "panel/internal/module/node/repo/chain*.go"
  - "panel/internal/module/node/handler/chain.go"
  - "panel/internal/module/node/model/chain.go"
---

# 节点模块：流量上报与链式组

## 流量上报
- 入口 `IngestTraffic`（`service/traffic_ingest.go`）只管编排：`report_id` 必填，开事务后经 `usage_port.go` 调 usage 的 `RecordTraffic` 入账（留档去重、按名单分类、调 subscription 扣量、写小时汇总都在 usage，见 `module-usage.md`），同一事务里再累加节点自己的周期用量（`repo.AddNodeUsage`）；读倍率（`repo.ServerNodeRateRules`）时就按 id 给本份上报的节点行加 `FOR NO KEY UPDATE`，作为锁序第一步：扣量随后要锁独立节点授权行（00183，见 `module-subscription-grant-traffic.md`「独立节点单独计流量」），删节点是「节点行 → 收回授权」，入账到最后才锁节点行就与它反序；遇 `40P01`/`40001` 整笔重试最多 `trafficRetryAttempts`（3）次，重试在 node。同 id 不同摘要是 `usagesvc.ErrTrafficReportConflict`，仍 ack，防死循环。
- 入口链式成员线路的计费（用户 2026-12-01 定）：节点按成员分开报（`chain_group` + `chain_code`），入账前经 `repo.ChainMemberFactors` 按组 ID 读成员倍率（只在上报里有带编号的条目时读），只认挂在上报那个入口名下的组，按 入口倍率 × 成员倍率 扣，与订阅里显示的倍率一致（`node_source.go`）。成员停用后，已经走过它的流量照它的倍率计（实际用了就照实算），所以读倍率不看组与成员的启停；成员删除后查不到，按 1 计，即只按入口倍率（宁少扣不多扣）。老节点不报编号，也只按入口倍率。守卫 `TestChainMemberRateChargedPG`。
  - 成员编号只在组内单调（`chain_groups.next_code`），删组重建后从 1 重来：倍率按 (组, 编号) 查，不按 (入口, 编号)，旧组断线几小时后才到的上报查不到新组的成员、按 1 计（按入口查会把 100 字节记成 400，守卫 `TestChainRebuiltGroupLateReportChargedAtOnePG`）。不加迁移：组 ID 本来就随配置文档 chain 段下发，节点派生别名凭据时已经在用。
  - 节点端为此按 (uid, 组, 编号) 分开计数（`pdnd-node-panel-orchestration.md`「流量不丢」）：mieru 的计数器每个用户最多 1 + 成员数个，成员多的入口内存线性涨，可接受。
- 链式组的路由组（迁移 00180、00181、00182 生产库已应用、文件冻结；`service/chain_route.go`、`chain_route_rules.go`、`route_exit_health.go`、`route_exit_probe.go`）归 node，与 `chain_groups`、`chain_members`、`route_groups` 同一属主：
  - 选在落地上（用户 2026-12-01 定「给什么地区就用什么解锁出口，不在地区的默认不开路由」）：`chain_members.route_group_id`（删路由组时外键置空，`DeleteRouteGroup` 在删之前经 `markChainRouteUsers` 推配置纪元），组上只留总开关 `chain_groups.route_enabled`（从关到开要至少一个落地选了路由组，否则 422 `route_enabled`）。成员 PATCH 选的路由组要存在（`checkRouteGroupExists` 先锁再查，422 `route_group_id`）。`ChainEntries` 只在开关开着时带出 `route_group_id`。
  - 注入（用户定「只换命中的」）：`applyChainRouteGroups`（`service/chain_config.go`）按成员编号首次出现的顺序逐个注入路由组：出站改名接在出站末尾（第一个注入成功的前缀 `cr-`，之后 `cr2-`、`cr3-`，`chainRoutePrefix`；出站组成员同步改名），每条启用规则复制一份、matcher 加 `chain_code` = 选了这个组且没关掉这条规则的成员编号，排在链式兜底规则前面：命中走路由组出站，没命中照旧去落地。没选路由组的入口文档逐字节不变。某个路由组出错、引用了入口上没有的出站、或过不了能力门，只跳过它（选它的落地照旧原链式），原因写进组的 `route_note`（`serverConfigsBuild` 的第三个返回值，后台 GET 组时按入口所在服务器现算一遍），不跳过整个入口。
  - 注入里的 geoip / geosite 由 `chainRouteSections` 先改写成 `rule_set`（`rewriteRuleSetMatcher`），规则集的能力门在取数据之前判（`serverConfigsBuild` 给每台服务器包一层解析器，不支持 `rule_sets_v1` 直接回 `errRuleSetsUnsupported`），其余能力门用 `docFeatureProblem`。之后入口自己的 geoip / geosite 由 `withRuleSets` 改写时并进已有的 `rule_sets` 与内容，不覆盖（`TestWithRuleSetsKeepsInjected`）。数据还没备好时这个路由组先不注入（原因写「算好后自动生效」），不暂缓整个入口。
  - 组内规则可勾选（00182，用户定）：`chain_members.route_rules_off`（text[]，repo 读写成逗号串）存这个落地关掉的规则键。规则键只有 `RouteRuleKey`（出站名 + 规范化 matcher 的 sha256 前 16 位，路由组整体重存不变；改了条件或出站算新规则、默认开），路由组 GET 每条规则带只读 `key`；成员 PATCH 的键须属所选组当前启用规则（`normalizeRulesOff`，否则 422「规则已变化，请刷新后重新勾选」），换路由组清空。全部落地都关掉的规则不注入，一条不剩的路由组整个不注入。
  - 解锁出口兜底（用户定「按出口切」）：任务 `node:route_exit_probe`（worker 每分钟）经 shadowsocks 出口取 `generate_204`，拨号只连公网（`safehttp.CheckDialAddr`，出口地址是后台填的），同时至多 `routeExitProbeParallel`（16）个；连续 3 次失败判故障、2 次成功恢复，状态整份存 Redis 哈希 `node:route_exit_health`（读不到当全部正常、照旧注入），翻转时推配置纪元。注入跳过故障出口与指向它的规则（命中的流量照旧去落地），出站组剔除故障成员、成员全故障的组按故障处理。非 shadowsocks 出口不探测。后台组上 `route_exits` 列各出口状态（同名取最坏）。依赖 `sing-shadowsocks2` 与 pdnd 同版本。
  - 节点批量修改可加入 / 移出路由组（`route_groups_add`、`route_groups_remove`，同一个组不能既加又移），在批量事务里逐个走 `SetNodeRouteGroups`。
  - 守卫：`TestChainRouteGroupPG`（开关与 422、按落地注入、两个路由组各管自己的落地、出站组能力门只跳过一个路由组、规则集不支持的原因、关规则、删路由组回原链式）、`chain_route_test.go`、`route_exit_health_test.go`、`TestRouteExitFallbackPG`、`TestBatchEditNodeRouteGroupsPG`。
