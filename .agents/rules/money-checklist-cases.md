---
globs:
  - "panel/internal/module/order/service/node_sales*.go"
  - "panel/internal/module/order/service/node_order*.go"
  - "panel/internal/module/order/service/change*.go"
  - "panel/internal/module/order/repo/legacy*.go"
  - "panel/internal/module/giftcard/service/grant*.go"
  - "panel/internal/module/subscription/service/node_grant*.go"
  - "panel/internal/module/node/service/delete_preview*.go"
  - "panel/internal/module/node/repo/chain*.go"
  - "panel/internal/module/usage/service/tally*.go"
  - "panel/internal/pkg/dbbackup/**"
  - "panel/internal/pkg/jobs/backlog*.go"
  - "pdnd/node/report*.go"
  - "pdnd/kernel/sniff_packet*.go"
---

# 动钱代码自查清单：出过的事

`money-checklist.md` 每一类问题背后的真实反例，按同样的六类排。改到出过事的那几处代码时自动加载；写新的动钱代码、审动钱改动时打开对照。

## 一、交替与并发的顺序

出过的事：

- **删节点退款按购买单倒推付费段**（当时的 `panel/internal/module/order/service/node_sales.go` `grantRefund`）。订单开的授权从第一张购买单的履约时刻往后接，后台送的授权上续的从授权当前到期往前排；后台延长不留记录，排出来的段与真实履约区间对不上。
  - 买一个月 10 元 → 后台把到期延长 3 个月 → 再付 10 元续一个月 → 在续的那段开始前 1 小时预检：应退 10，实退 0（少退）。
  - 后台送一个月 → 用户付 10 元续一个月 → 后台再延长 3 个月 → 付费段结束后 1 天预检：应退 0，实退 10（多退，从延长后的到期往前排，把后送的时间当成了付费段）。
  - 修法方向：履约时记下每张单对应的授权与实际起止，退款按记下的付费段算；后台赠送不移动已履约的付费段。已修：履约时把 `ApplyNodePurchase` 实际加上的那一段记进 `order_node_periods`，退款按记下的段算；存量从订单与授权变更审计回填，恢复不了的那几单按兼容口径估位置（订单开的授权上的第一张从履约时刻起，其余从后面那段记了段的起点或授权到期往回排），只接受多退、逐单不超过实付（一串没记段的单按每天单价从高到低分剩余天数；分母取周期在日历上最短的长度、这串的终点含 0 元的单），见 `module-order-node-refund.md`。
- **礼品卡兑换读套餐不加锁**（`panel/internal/module/giftcard/service/grant.go` `cardPlan` → catalog `PlansByIDs`，一条普通 SELECT）。兑换读到套餐未删除后停住 → `DeletePlan` 软删并提交 → 兑换继续：成功、卡变 `used`、开出已删除的套餐。模板行有 FOR SHARE（`ShareLockTemplate`），套餐行没有。已修：兑换事务里经 catalog 的 `PlanDeleted` 给套餐行加 FOR SHARE、持到发放提交，与删套餐串行。
- **已结束的原绑定被当成「没有绑定」**（当时的 `panel/internal/module/subscription/service/node_grant_purchase.go`：`purchaseBindTarget` 遇到 `StateEnded` 返回 nil，`staleRenewalTarget` 见 nil 直接返回、不改绑）。原订阅已关续费窗口、冻住的流量用完，用户另有一份生效订阅：报价 `renewal_needs_plan=false` 不提示，付款回调成功，授权仍绑在已结束的那份上，名单里没有，付了钱用不上。已修：原来那份的身份与「能不能当改放目标」分开，锁住后照样交给履约当原来那份，原来那份用不上才改放。按第 97 项（Puck 12-01 代定 B）：关窗不算用不上，只看冻住的流量（还要链接算数：有有效凭据（看凭据、不看还绑不绑着有效授权，续费单待付期间授权到期的不能判成用不上，守卫 `TestNodeRenewalGrantExpiredAfterClosePG`）、且没有明确终止过（旧版后台给终止过的订阅换出的有效凭据不算，守卫 `TestBindingUsableRejectsTerminatedWithLegacyCredentialPG`））；关窗时有有效授权的订阅不吊销链接，名单与拉取同用 `grantOnlyCond`。守卫 `TestNodeRenewalWindowClosedPG`、`TestGrantOnlyAfterWindowCloseServesUntilExhaustedPG`、`TestNodePurchaseRebindServesNewSubPG`。
- **订单记的订阅与授权实际放着的不是同一份**：续费前用户自己把授权改放到另一份，履约照旧不动它，但 `ApplyNodePurchase` 只在本次改放时才返回新那份，订单仍记下单时那份。已修：返回授权最终实际放着的那份。守卫 `TestNodeRenewalAfterManualRebindRecordsActualPG`。另：「没放进任何一份」时返回 nil 被 order 当成「不改」，订单仍记被终止的那份（同一类：「没有目标」与「有但不能用」合成一个返回值）；已修：只有为空退款时不改，其余没放进的写空。守卫 `TestNodeOrderTargetTerminatedRecordsNoSubscriptionPG`。
- **零应付单履约重新枚举候选、锁到建单后才开的订阅**：建单已锁授权行，履约再锁新读到的订阅即反序，确定性 40P01。已修：建单的锁集经 ctx 交给同一事务里的履约。守卫 `TestZeroPayNodeOrderNewSubDuringCreatePG`。
- **新购被续费规则改绑**（同一文件，`staleRenewalTarget` 在分辨新购与续费之前替换了 `bindTo`）。新购单选 A → 付款前 A 到期且流量用完 → 用户另有生效的 B → 付款：订单记 A，授权绑到 B，不写改绑审计。已修：只在锁后确认订单选的那份用不上才改放，写审计 `node.grant_rebind_purchase`（原来选的与实际放进的），并把订单的 `subscription_id` 改成实际放进的那份；遗留单（订单上没记）用旧授权原来放的那份当原来那份。守卫 `TestNodeFirstPurchaseRedirectPG`、`TestLegacyNodePurchaseRedirectsPG`。
- **零应付续费的锁序**（`order/service/node_order.go` 建单先锁原订阅与授权，当场履约再经 `lockGrantTarget` 锁新订阅 B；用户手动改绑是先锁 B、再锁授权）。按代码能判出反序、可 40P01，并发实跑 20 轮却未复现；用手动事务先锁 B、等建单停在 B 上再去锁授权，确定地复现出 40P01。另：锁住 B 后只复核了 `StateLive`，等锁期间 B 换成不能放这个节点的套餐也照样改绑过去。已修：建单与履约共用 `lockNodePurchaseSubs`，按 id 顺序锁齐原来那份与能改放过去的各份，最后锁授权；锁后重读候选，按锁住的行重核状态与套餐资格。守卫 `TestZeroPayRenewalRebindLockOrderPG`、`TestNodePurchaseRecheckRebindTargetAfterLockPG`。
- **嗅探包装排队的 UDP 包不计费且没有上界**（`pdnd/kernel/sniff_packet.go`）。先是排队的包返回全长、之后可能被丢（多扣），改成返回 0 后又白给：排队上限在每次排空后清零，客户端发得比上游写得快时会话一直定不下来，实测 300ms 约 7800 个包、9.5MB 不计费；上限按会话算，TUIC 重开会话、SS 换源端口都能反复白拿。已修：真发出去时经 `billUplink` 登记的回调按上游收下的字节补记到调用方会话的上行，排队上限按累计算。守卫 `TestSniffPacketConnBillsExactlyWhatWasSent`、`TestSniffedUDPUplinkIsBilledPerProtocol`。
- 旧的同类：改绑对履约 40 轮 39 轮死锁、零应付建单对终止 20 轮 20 轮死锁，已修，口径在 `module-subscription-node-grants.md`「锁序」。

## 二、0 元与「没有记录」

出过的事：

- **迁入订阅换套餐，最近一笔旧单 0 元被当成没有记录**（当时的 `panel/internal/module/order/repo/legacy.go` `LegacyLastPaidByUser`：`WHERE … AND (total_amount > 0 OR balance_amount > 0)` 之后才 `DISTINCT ON (user_id) … ORDER BY paid_at DESC`；调用方 `service/change_estimate.go` 的 `estimateImported` 只在 map 里没有这个用户时回退一期价）。原套餐月价 20、新套餐 1000、最近一笔续费 0 元：只有这一笔时抵扣 19.99（回退一期价），应为 0；更早还有一笔 500 元新购时抵扣 499.86（取到更早的正价单），应为 0。错的金额落在了订单上，不只是报价。另：用例只断言金额、没断言 `credit_estimated`，标记错了测不出来。已修：换套餐取最近一笔不按金额过滤，0 元记录与没有记录分两支（只有后者回退一期价），仪表盘仍只取正额；0 元的不估、不标 `credit_estimated`，用例断言订单标记与报价 `estimated` 都为假（`TestPlanChangeImportedLatestLegacyZeroPaid`）。
- **靠折抵换来的 0 元升级单被当成「付了 0」**：一张已折抵的新购 100 元、最近一笔是 total 与 balance 都为 0 的升级单，原套餐月价 20、还剩 20/30 天、换 1000 元：当成付了 0 抵 0；以 100 为实付抵 66.66（多抵，见下面「追到的折抵单全额当实付」）；按第 95 项应以一期价 20 为实付抵 13.33。已修（待拍板第 92 项）：最近一笔是 0 元升级单时按时间认领折抵单（同一用户的已完成与已折抵单从早到晚走一遍，每张升级单收走它之前、上一张认领过的升级单之后的折抵单，链式往下传），实付怎么算见下一条；前面没有折抵单的（赠送、手工 0 元）仍按 0（`TestPlanChangeImportedUpgradeFollowsOffset`、`TestPlanChangeImportedOffsetFundedUpgradeTwentyOfThirty`）。另：付过钱的升级单曾只算自己那部分（自己付 10、折抵了 100：抵到 10 为止，应按 110；链式里中间那张付过 20：应传 120、只传了 20），已改成升级单一律按自己的实付加认领的折抵单实付算（协调线程 12-01 定）。
- **追到的折抵单全额当实付，多抵**（对照 Xboard `OrderService::getSurplusValue` / `open`）：旧系统换套餐把全部已完成的单记成已折抵，只抵进「合计 × 剩余比例」、多出的退回旧余额。年付 100 用一个月降到月价 5（0 元升级单）、换 1000 元：抵 96.66，应约 4.83；36 张月续费 20 后补 10 元升到月价 30、换月价 100：追出 730、抵满 100，应按 30 抵 29。另一条：同一秒里有几张升级单时，最后那张把这一秒之前、已被同秒前一张升级单认领的折抵单也收走（t0 新购 100 → 同一秒升级 A 收 100、升级 B 付 20 被折抵 → 升级 C：应 20，实 120）。已修：实付 = max(自己的实付, min(自己的实付 + 认领合计, 原套餐一期价))（待拍板第 95 项）；同一秒的认领顺序见下一条（`TestPlanChangeImportedUpgradeSurplusCappedAtOnePeriod`、`TestPlanChangeImportedUpgradeSameSecond`）。
- **上限取错档、不减优惠；同一秒新出的折抵单偏向用户**（对照 Xboard `buyByPeriod`）：上限按订阅价格快照那一档、不减升级单的优惠，全免券升级（月价 20、优惠 20）按 20 抵 19.33，应 0；年付升级而快照月付（月价 10、年价 100、剩 330/360）只抵 9.16，应 91.66。同一秒新出的折抵单交给要算的那张或这一秒最后一张升级单：同一秒升级 #1、折抵续费 #2（110），之后的 #3 得 0，应 110；同一秒折抵续费 #1（60）、升级 A、目标 #3，目标得 60，应 0。已修：按 (created_at, 旧订单号) 严格逐行认领（20 万轮随机排列与参照实现逐个相等）；上限改成原套餐在升级单那一档的在售价减它的优惠，那一档不在售的取法见下一条（`TestPlanChangeImportedUpgradeSameSecond`、`TestPlanChangeImportedUpgradeCapFollowsUpgradeTier`）。
- **升级单那一档不在售时上限取错，多抵或少截**：先后出过四种错，都已修。① 退回快照那档，快照那档更贵时多抵（季付升级没有季档、快照年付（年价 200）、月价 20：按 200 抵 193.33，应按 20 抵 19.33）。② 退回在售最便宜的整档价，只剩更长更贵的档时仍多抵（E1：月付升级、月档下架、只剩年档 200，抵 193.33）；改成按月折算（在售各档月价取最低 × 升级单那一档的月数；第 95 项补定）后 E1 抵 16.10，季付只剩年档按 50。③ 只按月折算时，长档原价比按月折算便宜、整档下架只剩短档会多抵（年档原价 200 下架、只剩月档 20、年付升级：抵 232.00，应 193.33），现行取 min(按月折算, 同一档最近一次的价)；上限先截到分、按比例时又截一次（E1 抵 16.10，应 16.11），现行上限留成分数、只截一次（`prorationBasis.ValueDiv`）。④ 同一档最近一次的价只挑正价，最近一次下架是 0 元时拿到更早的 180（月档在售 20、年档先 180 后改 0 下架、自己付 2、认领 300、剩 21/30：抵 126.00，应按自己付的 2 抵 1.40），现行 0 元也算；同一时刻按 id 定先后；分销销毁原数退回按 Value ÷ ValueDiv；另有「自己付的比按月折算的上限多」一例守住 value 的比较。故意改坏（退回不减优惠、漏一档、换错档、去掉不低于 0、改回取最便宜整档、年档按 1 个月、四舍五入、按整档价比月价、折出来的不减优惠、不取下架原价、上限截分、折算前先截分、下架价取最贵的、不看档、不比较直接用下架价、比较不乘月数、优惠不乘月数）都红（`TestPlanChangeImportedUpgradeCapFollowsUpgradeTier`、`TestLegacyPaidCapPeriodTier`）。④ 又是第二类「0 元当成没有记录」：取「最近一次」时不按金额过滤。

## 三、去重记录与计费状态同生共死

出过的事：

- **去重表只备结构，恢复后重发再扣一次**（当时的 `panel/internal/pkg/dbbackup/tables.go` 把 `node_traffic_reports` 列进只备结构的遥测表，`quota_balances` 在核心备份）。真跑 `pg_dump` 按正式名单排除 → `pg_restore`：去重表 0 行、已扣 300 字节；经真实的 node → usage → subscription 重放同一个 report_id，变成 600。源库上重放仍是 300。
- **节点墙钟回拨，过了去重期的报告被重发**（当时的 `pdnd/node/report.go` `flushTraffic` 用 `now.Round(0).Sub(sealedAt.Round(0)) >= maxInflightAge`，去掉了单调读数；面板 `purge_node_traffic_reports` 去重下限 3 天）。节点实际过了 80 小时、墙钟回拨 40 小时 → 当成 40 小时、重连后照发；面板已删掉 80 小时前的去重行 → 扣量 300 → 600。
- 去重表只备结构那条已修：去重键另建瘦表 `node_traffic_report_keys`（键、收到时间、摘要）归核心备份，入账先写它、键是新的才留档，按它判重放；留档表照旧只备结构；迁移回填 3 天内的已有上报。
- 同一处又出过三处，都已修：去重键清掉、留档还在的第 4 天重发，摘要先取了刚插进去的键自己的（永远相等），不同内容也判重放，改成留档优先；迁移 00204 的 Down 在只恢复过核心备份的库上会丢掉 3 天内的键、退回旧版后重发再扣，改成拒绝回退；`retention:node` 一张表出错就返回，后面的去重键不清，改成接着清、`errors.Join` 返回。又补了：回退被拒后的运维路径（错误正文写明最早能退的时间、RUNBOOK 第 22 章分已停服与未停服、补空留档、`upgrade.sh` 不再建议恢复升级前的备份），冲突回滚用真提交的事务验。
- 墙钟回拨那条已修：节点端封好时同时记墙钟与单调钟，任一个满 48 小时就丢（`sealedReport.expired`）。

## 四、编号重用：旧数据按新规则算

出过的事（都已修）：

- **链式组删了重建，成员编号从 1 重来**（`panel/internal/module/node/repo/chain.go`：新组 `next_code` 从 1 起，`ChainMemberFactors` 按（入口节点, 编号）查倍率）。旧组成员 1 倍率 0.50 → 删组 → 同一入口新建组、成员 1 倍率 4.00 → 旧组 100 字节迟到：扣 400，应为 100（被删成员按 1）。修法：流量条目带 `chain_group`（库 id），按组认，对不上按 1。守卫 `TestChainRebuiltGroupLateReportChargedAtOnePG`。
- **摘要编码没有域分隔**（`panel/internal/module/usage/service/tally.go`：普通条目 40 字节、带编号条目 48 字节，没有格式标识）。5 条带编号与 6 条普通条目拼出同一个摘要，同一个 report_id 下后到的那份被当成重放。修法：带成员时先写 1 字节标记，每条 64 字节，1 + 64n 与 40n 一奇一偶。
- **上限按拆开的键分别判**（同一文件）：30 GB 上限按（节点, uid, 编号）判，同一用户拆到编号 0 与 77 各 30 GB，两份都过、扣 60 GB；不拆时整份判无效。修法：先按（节点, uid）跨成员合计判上限。
- **缓冲键与线上值不一致**（`pdnd/node/report.go`）：待发缓冲的键用原始编号、发出时夹成 0，编号 −1 或 2^33 时已发出未确认的那份从 5 被并成 12。修法：键与线上值都用 `chainWire()`。

## 五、用替代指标判断「有没有付费」

出过的事：

- **删服务器预检用「退款人数 > 0」代替「有付费授权」**（当时的 `panel/internal/module/node/service/delete_preview.go` `soldNodes`：`len(impact.ActiveProducts) > 0 || impact.RefundUsers > 0`）。0.01 元的月授权、商品已下架、购买后两天：`money.MulRatio` 逐单向零截分得 0.00 → 退款人数 0 → `Sold=false` → `DeleteServer` 成功，把付费授权收回成 `revoked`，应按第 86 项回 409。已修：单独统计有效的付费授权（`PaidGrants`：付费段还没用完，不看退款是否为正），预检、事务内拦截与收尾重算都用同一个 `sold()`。

## 六、失败路径丢掉已经做了的记账

出过的事：

- **清理任务部分失败时丢掉 capped 标记**（当时的 `panel/internal/pkg/jobs/backlog.go` `BacklogMiddleware`：`if err != nil || !m.capped.Load() { return err }`）。security 的 `PurgeRetention` 逐表提交、错误用 `errors.Join` 合并：一张表删满一批（capped）、另一张表超时，capped 不记。真实 middleware 加 miniredis 连跑三天，积压告警 0 次。已修：有满批标记就照记，最后仍返回原错误；任务 ctx 已取消时用独立的 5 秒 ctx 记。
