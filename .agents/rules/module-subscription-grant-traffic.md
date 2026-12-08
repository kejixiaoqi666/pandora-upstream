---
globs:
  - "panel/internal/module/subscription/service/grant_traffic*.go"
  - "panel/internal/module/subscription/service/charge*.go"
  - "panel/internal/module/subscription/repo/charge*.go"
  - "panel/internal/module/subscription/repo/grant_traffic*.go"
  - "panel/internal/module/subscription/repo/serving*.go"
---

# 订阅模块：独立节点单独计流量

## 独立节点单独计流量（00183，用户 2026-12-02 定）
用户原话：「给独立节点套餐单独做流量计费吧有套餐就能买，100G的」「按照购买日清零」「都按100G起算」。
- 数据：`node_grants.traffic_limit`（NULL = 不限）、`traffic_used`、`traffic_anchor`（购买时刻）、`traffic_period_end`（本期结束），库里 `node_grants_traffic_shape` 要求三列同空同不空；商品每月流量在 catalog 的 `node_products.traffic_bytes`。节点购买履约（`ApplyNodePurchase`，入参 `NodePurchase.TrafficBytes` 是商品此刻的值）：新建授权按它设限额、以付款时间为锚点；续费 `renewTrafficFields`：商品不限 → 清掉四列（流量回到记在套餐上），原来不限 → 从这次付款锚定新开一期，原来就限 → 只改限额，已用、锚点、本期结束都不动（续费不清已用、不挪清零日）。授权已过期再买是新的一条（旧的收口、留着它的已用），从这次付款重新锚定。后台手工授权与改到期不碰流量列（后台授权不限额）。
- 清零（`service/grant_traffic.go`）：本期结束 = 锚点 + k 个月，`AddDate` 口径，与套餐计费周期（`AddInterval`）、配额按月滚动（`naturalRollStart`）一致：1/31 买的依次在 3/3、3/31、5/1、5/31 … 清零，每次从锚点加 k，不逐期累加。`RollGrantTraffic` 跟授权到期巡检同一个每分钟任务（task 的 `grantExpire`），一轮最多 `grantRollBatch`（500）条，`FOR NO KEY UPDATE SKIP LOCKED`（正被扣量锁着的这一轮跳过）；任务停过几个月只清一次、直接推到下一个边界；清零前用满的提交后通知名单（节点恢复）。守卫 `TestNextGrantTrafficEnd`、`TestGrantTrafficRollMonthEndPG`、`TestGrantTrafficNotifiesPG`。
- 扣量（`service/charge.go` 的 `chargeGrants`）：`TrafficCharge` 带 `NodeID`（usage 的 `tally.charges` 传）。（订阅, 节点）上有带限额、本期还有余量的有效授权时，这部分整笔记在授权上（越过限额的那一批也整笔记，宁少扣不多扣），不扣套餐配额、不进套餐的按日用量；授权刚用满提交后通知名单一次。已用满的授权不锁、不记。授权的尾量（`splitGrantTails`）：（订阅, 节点）上挂着带限额的授权，而它已用满、或到期 / 收回不到 `grantTailWindow`（72 小时：节点端只重发 48 小时内封好的上报，`maxInflightAge`，再留一天余量，等于面板去重键的 3 天）时，这部分只看节点在不在这份订阅的套餐池里：订阅本身按池服务（`repo.PoolServed`，同 `servedCond`）且节点经 `GrantNodes.PlanPoolAdmits`（node 实现，与 `poolRosters` 同一套判断：池相交、`poolAdmits` 放行属主的组、账号 active、管理员进节点所在的每个池；守卫 node 的 `TestPlanPoolAdmitsMatchesRosterPG` 逐例对名单）放行，就扣套餐（经套餐连上的，不白用）；不在就哪儿都不扣，记一条 Info（宁少扣：一律记回套餐会让节点不在池里也扣套餐）。尾量的授权由 `repo.MeteredGrantTails` 不加锁读（只用来分流，锁序不变、不新加行锁）；同一（订阅, 节点）上有没收回、没到期的不限额授权时不算尾量。不限额授权、没有授权的、窗口外的照旧扣套餐。守卫 `TestGrantTrafficChargePG`（尾量 30 不扣，套餐停在 250）、`TestGrantTrafficTailInPlanPoolPG`、`TestGrantTrafficTailAfterGrantEndsPG`（到期 47 小时、收回不扣，到期 96 小时的照扣）、`TestGrantTrafficUnmeteredChargesPlanPG`。锁序：授权行按 id（`LockMeteredGrants`）→ 配额行按 id → 按日用量；调用方 node 的 `IngestTraffic` 在这之前已按 id 锁住本份上报的节点行（`ServerNodeRateRules`），与删节点「节点行 → 收回授权」同序（守卫 order 的 `TestIngestVsDeleteNodeGrantLockOrderPG`：不提前锁节点行时删节点稳定成为 40P01 的牺牲方）。守卫 `TestGrantTrafficChargePG`（不对称数值：授权 1000、套餐 700，各笔 600 / 250 / 450 / 30，套餐最后 250）、`TestGrantTrafficConcurrentPG`（两种到达顺序并发记账同时跑清零，不死锁、一字节不差）。
- 名单与线路（`repo/serving.go`）：订阅本身在服务 = `servedCond`（生效中且套餐流量没耗尽）；不在服务的（过期、关窗，或生效中但套餐流量用完）绑着一条能用的授权就以 grant_only 进名单（`grantOnlyCond`）。授权能不能用是 `grantServesCond`：带限额的只看自己本期没用满，与套餐流量无关；不限额的流量记在套餐上，看套餐流量（过期的按冻住的最后一期）。按节点并入名单的 `ActiveGrantsByNodes` 用同一个条件（同一份上带限额的把订阅带进了 grant_only，不限额的不能跟着放行；管理员不看套餐流量，所以读一次管理员名单）；拉取拼线路的 `ActiveGrantNodeIDs` 不列本期用满的。用完只停这个节点：订阅本身照常服务。守卫 `TestGrantTrafficServesWhenPlanExhaustedPG`（一次性套餐用完、带限额的照常、不限额的跟着停、带限额的也用完后移出名单、套餐到期后清零又回来）。
- 资格（用户 12-02 定，一次性套餐也算）：任何生效中的套餐都能买、都能放（`grantBindable` 不再看套餐类型；order 的 `shopLiveSubs` 同），商品能挂一次性套餐（catalog）；`ErrNodeNeedsTimedPlan` 原话「独立节点要在有生效套餐时购买，请先购买套餐」。改放与续费提示：买的是带限额的，`bindingUsable` 与 `NodeRenewalNotice`（`metered`）不看套餐流量（过期、关窗的那份冻住的流量用完也算能用，不改放、不提示），链接终止过照旧算用不上；不限额的照旧（第 90、91 项的改放与提示只对不限额的商品，order 的改放用例把商品设成不限，带限额的对照 `TestMeteredNodeRenewalIgnoresPlanTrafficPG`）。
- 用户端「我的独立节点」：`MyNodeGrant.Traffic`（`limit_bytes`、`used_bytes`、`reset_at`）；带限额的本期用满显示暂停，没用满且绑着名下的一份（生效中或在 grant_only 里）就在用；不限额的照 `grantServing`，grant_only 里只因带限额授权进来的那份不算（`unmeteredGrantOnly`）。后台授权列表同样带 `traffic`。
- 删节点退款只按剩余天数，与用了多少流量无关（守卫 order 的 `TestNodeSalesRefundIgnoresGrantTrafficPG`）。
- 已知边界：授权到期或收回超过 72 小时才到的上报记在套餐上（同没有授权；节点端 48 小时后不再重发，正常到不了）；窗口内不加锁读授权，读完之后才被收回的那一份落在哪边都不多扣。
