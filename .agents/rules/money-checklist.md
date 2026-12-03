---
globs:
  - "panel/internal/module/order/**"
  - "panel/internal/module/ledger/**"
  - "panel/internal/module/commission/**"
  - "panel/internal/module/promo/**"
  - "panel/internal/module/giftcard/**"
  - "panel/internal/module/payment/**"
  - "panel/internal/module/usage/**"
  - "panel/internal/module/subscription/service/charge*.go"
  - "panel/internal/module/subscription/service/quota_roll*.go"
  - "panel/internal/module/subscription/service/renew*.go"
  - "panel/internal/module/subscription/service/stack*.go"
  - "panel/internal/module/subscription/service/plan_change*.go"
  - "panel/internal/module/subscription/service/extend*.go"
  - "panel/internal/module/subscription/service/bonus*.go"
  - "panel/internal/module/subscription/service/reset*.go"
  - "panel/internal/module/subscription/service/node_grant*.go"
  - "panel/internal/module/subscription/service/grant_traffic*.go"
  - "panel/internal/module/subscription/service/serving*.go"
  - "panel/internal/module/subscription/service/reseller*.go"
  - "panel/internal/module/subscription/repo/charge*.go"
  - "panel/internal/module/subscription/repo/quota*.go"
  - "panel/internal/module/subscription/repo/node_grants*.go"
  - "panel/internal/module/subscription/repo/grant_traffic*.go"
  - "panel/internal/module/subscription/repo/serving*.go"
  - "panel/internal/module/node/service/delete_preview*.go"
  - "panel/internal/module/node/service/nodes_lifecycle*.go"
  - "panel/internal/module/node/service/sale_nodes*.go"
  - "panel/internal/module/node/service/grant_nodes*.go"
  - "panel/internal/module/node/service/servers.go"
  - "panel/internal/module/node/service/traffic_*.go"
  - "panel/internal/module/node/service/usage_port*.go"
  - "panel/internal/module/node/service/chain*.go"
  - "panel/internal/module/node/repo/chain*.go"
  - "panel/internal/module/node/repo/traffic*.go"
  - "panel/internal/pkg/dbbackup/**"
  - "panel/internal/pkg/jobs/backlog*.go"
  - "pdnd/node/report*.go"
---

# 动钱代码自查清单

写或改动钱的代码（订单、账本、佣金、券、礼品卡、支付、订阅计费与配额、节点授权与退款、流量入账与上报、备份里的计费状态）之前，逐条对照下面的问题读自己要改的代码；pre-merge-review 的审查方按这份找致命问题。每一类先列要对照代码回答的问题，再列出过的事（都是审查实测过的），最后是测试必须怎么覆盖。

这份是总则，各模块规则文件里的同类说法（锁序、退款口径、去重）照旧有效，以模块文件里更具体的为准。

## 动手前：规则卡（可选）

规则卡是自己理清口径用的，不是开工前的关卡，不用停下等确认：

- 这次要定的规则一条一句，加 3 到 5 个带数字的例子（起始状态、操作先后、应得结果，如「付 37 元买 30 天（720 小时），履约后整 240 小时删节点：退 24.66（剩 480/720，向零截到分）」）；至少一个交替或并发的先后、一个 0 元或「没有记录」的情形，数值不对称。
- 例子原样变成测试，数字照抄，不从实现里取期望值。卡可以写进提交说明。
- 产品规则真没定的，按根 AGENTS.md「交互」问用户；已定的直接做。

## 口径

- **宁少扣不多扣**（用户 12-01 定）：拿不准一份流量、一笔钱是不是已经扣过时，按没扣算、不再扣；重复扣是缺陷，少扣一份是接受的代价（例：节点端流量报告封好 48 小时还没确认就丢掉，`pdnd/node/report.go` 的 `maxInflightAge`，见运维手册「流量上报留档」）。
- 退款与折抵区分不出来时偏向用户（待拍板第 92 项）。但这不是放宽：多退和少退一样是缺陷，下面第一类的两个例子一个多退、一个少退。
- 两条口径只用在真的区分不出来时；能从记录里查清的，按查清的算。

## 一、交替与并发的顺序

对照代码回答：

1. 这笔钱是从「每次操作当时写下的记录」（订单、事件、账本分录、履约起止）算，还是从「当前状态（到期时间、当前绑定）加订单列表」倒推？倒推的，把会改这份状态的每两种操作（购买、续费、后台延长、后台赠送、改绑、删除）按两种先后各排一遍：A 后 B、B 后 A 时算出的钱还对吗？后台延长、后台赠送有没有留下能区分「付费段」与「赠送段」的记录？
2. 读了一个会被别的路径删掉或改掉的东西（套餐、商品、模板、渠道、授权），并且据此开通、发放或动钱，读的时候加锁了吗（FOR SHARE / FOR KEY SHARE，与删除的 FOR UPDATE 互斥），锁持到提交了吗？只在事务开头不加锁地读一遍、再按读到的值开通，删除就能插在中间提交。
3. 一个判断返回「没有目标」（nil、false、空）时，是不是把「真的没有」和「有、但已经不能用」（已结束、已关窗、流量用完）合成了同一个返回值？下游看到 nil 就跳过的，后一种是不是也被跳过了？
4. 新购和续费（或别的几种单）共用一条履约路径时，只该对其中一种生效的替换或改写，是在分辨出单子种类之前还是之后做的？订单上记下的用户选择，履约时还被尊重吗？
5. 列出每条路径依次锁的行（订单、订阅、授权、商品、科目），任两条路径之间有没有反序？「当场履约」「零应付直接结算」这类在一条路径里重入另一条路径的地方，重入后新锁的行是不是排在已持有的锁之前？
6. 锁住之后的复核，只复核了状态，还是把资格（套餐类型、权限组、节点能不能进这份套餐）也一起复核了？等锁期间被换了套餐的，还按锁前读到的资格放行吗？
7. 按一次调用的同步返回值计费（流量按 `WriteTo` 的返回值记）时，有没有「先返回、之后在别的 goroutine 里才真发出去」的部分？那部分要在真发出去时补记到同一个计数，且只记一次；只返回 0 不补记是白给，返回全长不看后来丢没丢是多扣。

出过的事：

- **删节点退款按购买单倒推付费段**（PR #79 合入时的 `panel/internal/module/order/service/node_sales.go` `grantRefund`）。订单开的授权从第一张购买单的履约时刻往后接，后台送的授权上续的从授权当前到期往前排；后台延长不留记录，排出来的段与真实履约区间对不上。
  - 买一个月 10 元 → 后台把到期延长 3 个月 → 再付 10 元续一个月 → 在续的那段开始前 1 小时预检：应退 10，实退 0（少退）。
  - 后台送一个月 → 用户付 10 元续一个月 → 后台再延长 3 个月 → 付费段结束后 1 天预检：应退 0，实退 10（多退，从延长后的到期往前排，把后送的时间当成了付费段）。
  - 修法方向：履约时记下每张单对应的授权与实际起止，退款按记下的付费段算；后台赠送不移动已履约的付费段。已在 PR #94 修（C2 补审阻塞 1）：履约时把 `ApplyNodePurchase` 实际加上的那一段记进 `order_node_periods`（迁移 00205），退款按记下的段算；存量从订单与授权变更审计回填，恢复不了的那几单按兼容口径估位置（第四轮审查后：订单开的授权上的第一张从履约时刻起，其余从后面那段记了段的起点或授权到期往回排），只接受多退、逐单不超过实付（第五轮审查后一串没记段的单按每天单价从高到低分剩余天数；第六轮双审后分母取周期在日历上最短的长度、这串的终点含 0 元的单），见 `module-order.md`。
- **礼品卡兑换读套餐不加锁**（`panel/internal/module/giftcard/service/grant.go` `cardPlan` → catalog `PlansByIDs`，一条普通 SELECT）。兑换读到套餐未删除后停住 → `DeletePlan` 软删并提交 → 兑换继续：成功、卡变 `used`、开出已删除的套餐。模板行有 FOR SHARE（`ShareLockTemplate`），套餐行没有。已在 PR #94 修（C2 补审应改 1）：兑换事务里经 catalog 的 `PlanDeleted` 给套餐行加 FOR SHARE、持到发放提交，与删套餐串行。
- **已结束的原绑定被当成「没有绑定」**（PR #87 的 `panel/internal/module/subscription/service/node_grant_purchase.go`：`purchaseBindTarget` 遇到 `StateEnded` 返回 nil，`staleRenewalTarget` 见 nil 直接返回、不改绑）。原订阅已关续费窗口、冻住的流量用完，用户另有一份生效订阅：报价 `renewal_needs_plan=false` 不提示，付款回调成功，授权仍绑在已结束的那份上，名单里没有，付了钱用不上。已在 PR #87 修，提交 `fc380733`：原来那份的身份与「能不能当改放目标」分开，锁住后照样交给履约当原来那份，原来那份用不上才改放。C3 第三轮按第 97 项（Puck 12-01 代定 B）改口径：关窗不算用不上，只看冻住的流量（还要链接算数：有有效凭据、且没有明确终止过；C3 第四轮把「还绑着有效授权」改成看凭据，续费单待付期间授权到期的原来被判用不上，守卫 `TestNodeRenewalGrantExpiredAfterClosePG`；第五轮补上「终止过的不算」，旧版后台给终止过的订阅换出的有效凭据曾让它被判能用，守卫 `TestBindingUsableRejectsTerminatedWithLegacyCredentialPG`）；关窗时有有效授权的订阅不吊销链接，名单与拉取同用 `grantOnlyCond`。守卫 `TestNodeRenewalWindowClosedPG`、`TestGrantOnlyAfterWindowCloseServesUntilExhaustedPG`、`TestNodePurchaseRebindServesNewSubPG`。
- **订单记的订阅与授权实际放着的不是同一份**（PR #87 第三轮）：续费前用户自己把授权改放到另一份，履约照旧不动它，但 `ApplyNodePurchase` 只在本次改放时才返回新那份，订单仍记下单时那份。已修：返回授权最终实际放着的那份。守卫 `TestNodeRenewalAfterManualRebindRecordsActualPG`。第四轮又发现「没放进任何一份」时返回 nil 被 order 当成「不改」，订单仍记被终止的那份（同一类：「没有目标」与「有但不能用」合成一个返回值）；已修：只有为空退款时不改，其余没放进的写空。守卫 `TestNodeOrderTargetTerminatedRecordsNoSubscriptionPG`。
- **零应付单履约重新枚举候选、锁到建单后才开的订阅**（PR #87 第三轮）：建单已锁授权行，履约再锁新读到的订阅即反序，确定性 40P01。已修：建单的锁集经 ctx 交给同一事务里的履约。守卫 `TestZeroPayNodeOrderNewSubDuringCreatePG`。
- **新购被续费规则改绑**（同一文件，`staleRenewalTarget` 在分辨新购与续费之前替换了 `bindTo`）。新购单选 A → 付款前 A 到期且流量用完 → 用户另有生效的 B → 付款：订单记 A，授权绑到 B，不写改绑审计。已在 PR #87 修，提交 `fc380733`：只在锁后确认订单选的那份用不上才改放，写审计 `node.grant_rebind_purchase`（原来选的与实际放进的），并把订单的 `subscription_id` 改成实际放进的那份；遗留单（订单上没记）用旧授权原来放的那份当原来那份。守卫 `TestNodeFirstPurchaseRedirectPG`、`TestLegacyNodePurchaseRedirectsPG`。
- **零应付续费的锁序**（PR #87 的 `order/service/node_order.go` 建单先锁原订阅与授权，当场履约再经 `lockGrantTarget` 锁新订阅 B；用户手动改绑是先锁 B、再锁授权）。一路审查按代码判出反序、可 40P01，另一路实跑 20 轮未复现；用手动事务先锁 B、等建单停在 B 上再去锁授权，确定地复现出 40P01。另：锁住 B 后只复核了 `StateLive`，等锁期间 B 换成不能放这个节点的套餐也照样改绑过去。已在 PR #87 修，提交 `fc380733`：建单与履约共用 `lockNodePurchaseSubs`，按 id 顺序锁齐原来那份与能改放过去的各份，最后锁授权；锁后重读候选，按锁住的行重核状态与套餐资格。守卫 `TestZeroPayRenewalRebindLockOrderPG`、`TestNodePurchaseRecheckRebindTargetAfterLockPG`。
- **嗅探包装排队的 UDP 包不计费且没有上界**（PR #117 复审，`pdnd/kernel/sniff_packet.go`）。先是排队的包返回全长、之后可能被丢（多扣），改成返回 0 后又白给：排队上限在每次排空后清零，客户端发得比上游写得快时会话一直定不下来，Opus 实测 300ms 约 7800 个包、9.5MB 不计费；上限按会话算，TUIC 重开会话、SS 换源端口都能反复白拿。已修：真发出去时经 `billUplink` 登记的回调按上游收下的字节补记到调用方会话的上行，排队上限按累计算。守卫 `TestSniffPacketConnBillsExactlyWhatWasSent`、`TestSniffedUDPUplinkIsBilledPerProtocol`。
- 旧的同类：P3.5 改绑对履约 40 轮 39 轮死锁、零应付建单对终止 20 轮 20 轮死锁，已修，口径在 `module-subscription.md`「锁序」。

测试必须怎么覆盖：

- 每一对会交替改同一份状态的操作，两种先后各一条用例，断言最后退了、扣了、开了多少，而不只是不报错。时间点放在段边界的两侧（段开始前 1 小时、段结束后 1 天）。
- 并发用真提交的环境（各模块的 `newCommitEnv` 一类，不用 `testkit.TxCtx`）：包住被读的真实方法，读返回后停住，让另一个事务提交，再放行（C2 补审的做法），不靠 sleep 碰运气。
- 锁序：两条路径强制交错至少 20 轮，断言 0 次 40P01 且结果正确（照 `TestZeroPayNodeOrderRacesWithoutDeadlockPG`、`node_grants_lock_pg_test.go`）。新加一条重入另一路径的地方，就加一对交错。
- 「没有目标」与「有但已结束 / 已关窗 / 流量用完」分开测；新购与续费各测一遍「目标在下单后、付款前变得不能用」。

## 二、0 元与「没有记录」

对照代码回答：

1. 取「最近一笔」的查询里，金额过滤（`> 0`）在取最近一笔之前还是之后？先过滤会让最近一笔 0 元的被跳过，拿到更早的正价单，或者回退到兜底价。
2. 调用方用「map 里没有这个用户 / 返回 nil」表示没有记录时，0 元的记录进 map 了吗？0 元记录和没有记录走的是不是两条分支？
3. 这笔 0 元是哪一种：真没付钱（全免券、赠送、手工 0 元单）、渠道实收 0 但用余额付了（实付 = 渠道 + 余额）、靠折抵旧单换来的（升级单被 `proration_credit` 抵到 0）？你要的是哪一种？折抵换来的 0 元单要顺着折抵追到被折抵的那一笔，按 max(自己的实付, min(自己的实付 + 被折抵那几笔的实付, 原套餐一期价)) 算（待拍板第 92、95 项）：被折抵单的实付里有已经用掉的、退回旧余额的钱，全额加起来会多抵；付了差价又用了折抵的单同样这么算。
4. 兜底（一期价、估算）是不是只在真的没有记录时才用？用了兜底的，有没有打标记（如 `orders.credit_estimated`），下一次退款、换套餐会不会把估出来的钱当实付退出去？
5. 按比例折出来截成 0 分的（0.01 元 × 剩余比例），后面的代码会不会把「算出 0」当成「没有付费」？（见第五类）

出过的事：

- **迁入订阅换套餐，最近一笔旧单 0 元被当成没有记录**（PR #73 的 `panel/internal/module/order/repo/legacy.go` `LegacyLastPaidByUser`：`WHERE … AND (total_amount > 0 OR balance_amount > 0)` 之后才 `DISTINCT ON (user_id) … ORDER BY paid_at DESC`；调用方 `service/change_estimate.go` 的 `estimateImported` 只在 map 里没有这个用户时回退一期价）。原套餐月价 20、新套餐 1000、最近一笔续费 0 元：只有这一笔时抵扣 19.99（回退一期价），应为 0；更早还有一笔 500 元新购时抵扣 499.86（取到更早的正价单），应为 0。错的金额落在了订单上，不只是报价。补审又指出新用例只断言金额、没断言 `credit_estimated`，标记错了测不出来。已在 PR #89 修，提交 `b64102bb`、`292e3621`：换套餐取最近一笔不按金额过滤，0 元记录与没有记录分两支（只有后者回退一期价），仪表盘仍只取正额；0 元的不估、不标 `credit_estimated`，用例断言订单标记与报价 `estimated` 都为假（`TestPlanChangeImportedLatestLegacyZeroPaid`）。
- **靠折抵换来的 0 元升级单被当成「付了 0」**（PR #89 第一版，Opus 审查应改 1）：一张已折抵的新购 100 元、最近一笔是 total 与 balance 都为 0 的升级单，原套餐月价 20、还剩 20/30 天、换 1000 元：dev 上抵 13.33（回退一期价），第一版抵 0；第二版以 100 为实付抵 66.66（多抵，见下面「追到的折抵单全额当实付」），按第 95 项应以一期价 20 为实付抵 13.33。已在 PR #89 修，提交 `1edce9e0`（待拍板第 92 项）：最近一笔是 0 元升级单时按时间认领折抵单（同一用户的已完成与已折抵单从早到晚走一遍，每张升级单收走它之前、上一张认领过的升级单之后的折抵单，链式往下传），按被认领旧单的实付合计算，同一时刻拿不准时交给要算的那张（这一版的「以合计封顶」后来被下一条推翻）；前面没有折抵单的（赠送、手工 0 元）仍按 0（`TestPlanChangeImportedUpgradeFollowsOffset`、`TestPlanChangeImportedOffsetFundedUpgradeTwentyOfThirty`）。同一批里又修了付过钱的升级单只算自己那部分（自己付 10、折抵了 100：抵到 10 为止，应按 110；链式里中间那张付过 20：应传 120、只传了 20），改成升级单一律按自己的实付加认领的折抵单实付算（协调线程 12-01 定），提交 `3cadfcf9`。
- **追到的折抵单全额当实付，多抵**（PR #89 第三版，补审阻塞 1，Opus 对照 Xboard `OrderService::getSurplusValue` / `open` 实测）：旧系统换套餐把全部已完成的单记成已折抵，只抵进「合计 × 剩余比例」、多出的退回旧余额。年付 100 用一个月降到月价 5（0 元升级单）、换 1000 元：抵 96.66，应约 4.83；36 张月续费 20 后补 10 元升到月价 30、换月价 100：追出 730、抵满 100，应按 30 抵 29。另一条（补审阻塞 2，GPT 推演、写成用例实测红）：同一秒里有几张升级单时，最后那张把这一秒之前、已被同秒前一张升级单认领的折抵单也收走（t0 新购 100 → 同一秒升级 A 收 100、升级 B 付 20 被折抵 → 升级 C：应 20，实 120）。已在 PR #89 修，提交 `88bef295`：实付 = max(自己的实付, min(自己的实付 + 认领合计, 原套餐一期价))（待拍板第 95 项）；同一秒的升级单按订单号逐张处理之前的池子，只有这一秒新出的折抵单偏向正在算的那张（`TestPlanChangeImportedUpgradeSurplusCappedAtOnePeriod`、`TestPlanChangeImportedUpgradeSameSecond`）。
- **上限取错档、不减优惠；同一秒新出的折抵单偏向用户**（PR #89 第四版，第三轮补审应改 1、2，Opus 对照 Xboard `buyByPeriod` 与随机对照参照实现）：上限按订阅价格快照那一档、不减升级单的优惠，全免券升级（月价 20、优惠 20）按 20 抵 19.33，应 0；年付升级而快照月付（月价 10、年价 100、剩 330/360）只抵 9.16，应 91.66。同一秒新出的折抵单交给要算的那张或这一秒最后一张升级单：同一秒升级 #1、折抵续费 #2（110），之后的 #3 得 0，应 110；同一秒折抵续费 #1（60）、升级 A、目标 #3，目标得 60，应 0。已在 PR #89 修：提交 `20aba7eb` 按 (created_at, 旧订单号) 严格逐行认领（20 万轮随机排列与参照实现逐个相等）；提交 `4ee8e446` 上限改成原套餐在升级单那一档的在售价减它的优惠，那一档不在售退回 `onePeriodPrice`（`TestPlanChangeImportedUpgradeSameSecond`、`TestPlanChangeImportedUpgradeCapFollowsUpgradeTier`）。
- **升级单那一档不在售时退回快照那档，快照那档更贵时多抵**（PR #89 第五版，第四轮补审应改，Opus 实测）：季付升级没有季档、快照年付（年价 200）、月价 20：按 200 抵 193.33，应按最便宜的在售整档价 20 抵 19.33。已在 PR #89 修，提交 `0b021791`：退回在售各档里最便宜的整档价，不看快照那档（`TestPlanChangeImportedUpgradeCapFollowsUpgradeTier`）。同批补了守住退回时减优惠的两例（提交 `d398672f`）与六种 period 换档的表格用例（提交 `d31a09e8`，`TestLegacyPaidCapPeriodTier`），故意改坏（退回不减优惠、漏一档、换错档、去掉不低于 0）都红。最便宜的整档价在只剩更长更贵的档时仍多抵（第四轮补审 E1：月付升级、月档下架、只剩年档 200，抵 193.33），提交 `6cfbc91a` 改成按月折算（在售各档月价取最低 × 升级单那一档的月数，向下截到分；第 95 项补定）：E1 抵 16.10，季付只剩年档按 50；故意改回取最便宜整档、年档按 1 个月、四舍五入、按整档价比月价、折出来的不减优惠都红。第五轮补审又查出两处，提交 `1baa7dc2`、`877fd4b5` 修：长档原价比按月折算便宜、整档下架只剩短档时按月折算多抵（年档原价 200 下架、只剩月档 20、年付升级：抵 232.00，应 193.33），改成 min(按月折算, 同一档最近一次的价)；上限先截到分、按比例时又截一次（E1 抵 16.10，应 16.11），改成上限留成分数、只截一次（`prorationBasis.ValueDiv`）。故意改坏（不取下架原价、上限截分、折算前先截分、下架价取最贵的、不看档、不比较直接用下架价、比较不乘月数、优惠不乘月数、改回最便宜整档）都红。第六轮补审阻塞（GPT PG18 实跑）：同一档最近一次的价只挑正价，最近一次下架是 0 元时拿到更早的 180（月档在售 20、年档先 180 后改 0 下架、自己付 2、认领 300、剩 21/30：抵 126.00，应按自己付的 2 抵 1.40），提交 `428010c4` 修成 0 元也算；同批 `969d5261` 同一时刻按 id 定先后，`c9d22b1b` 分销销毁原数退回改按 Value ÷ ValueDiv，`555550a6` 补「自己付的比按月折算的上限多」守住 value 的比较。这又是第二类「0 元当成没有记录」：取「最近一次」时不按金额过滤。

测试必须怎么覆盖：

- 「最近一笔 0 元」「完全没有记录」「最近 0 元、更早有正价单」三种分开写：第一种和第三种都按 0 算（第三种不能取到更早那笔），只有第二种回退兜底价。
- 余额全额付、渠道加余额混付、折抵换来的 0 元单各一例。
- 断言落库的值（订单的抵扣、应付、账本分录）和标记，不只断言接口返回。

## 三、去重记录与计费状态同生共死

对照代码回答：

1. 防重复扣的记录（流量上报的 `node_traffic_reports (server_id, report_id)`、支付回调的渠道事件号、账本的「同一来源只记一次」）和它保护的计费状态（`quota_balances.consumed`、余额、订单状态）是否在同一份备份里、同一个保留期下？只用核心备份恢复后，再收到同一份重发，还认得出来吗？
2. 发送方会重发多久（节点 `maxInflightAge`）、接收方的去重记录留多久（保留期下限），哪个先到期？必须是「重发时限 < 去重保留期」。
3. 发送方的时限按什么钟算？只用墙钟时，回拨能让一份已经过了很久的报告被当成刚封好；只用单调钟时，VM 挂起期间不走。两个都要看，任一到期就丢。
4. 删去重记录的截止时刻按谁的钟算（库的 `now()` 还是进程时钟）？面板时钟前跳时会不会提前删？
5. 改备份分类（`dbbackup.TelemetryTables`）、改保留期、改重发时限的任何一个，另外两个是否同步看过？

出过的事：

- **去重表只备结构，恢复后重发再扣一次**（PR #76 的 `panel/internal/pkg/dbbackup/tables.go` 把 `node_traffic_reports` 列进只备结构的遥测表，`quota_balances` 在核心备份）。真跑 `pg_dump` 按正式名单排除 → `pg_restore`：去重表 0 行、已扣 300 字节；经真实的 node → usage → subscription 重放同一个 report_id，变成 600。源库上重放仍是 300。
- **节点墙钟回拨，过了去重期的报告被重发**（PR #76 的 `pdnd/node/report.go` `flushTraffic` 用 `now.Round(0).Sub(sealedAt.Round(0)) >= maxInflightAge`，去掉了单调读数；面板 `purge_node_traffic_reports` 去重下限 3 天，迁移 00200）。节点实际过了 80 小时、墙钟回拨 40 小时 → 当成 40 小时、重连后照发；面板已删掉 80 小时前的去重行 → 扣量 300 → 600。
- 去重表只备结构那条：已在 PR #91 修，提交 d910a500。去重键另建瘦表 `node_traffic_report_keys`（键、收到时间、摘要）归核心备份，入账先写它、键是新的才留档，按它判重放；留档表照旧只备结构；迁移回填 3 天内的已有上报。
- 二轮审查（PR #91）又查出三处，都已修：去重键清掉、留档还在的第 4 天重发，摘要先取了刚插进去的键自己的（永远相等），不同内容也判重放，改成留档优先；迁移 00204 的 Down 在只恢复过核心备份的库上会丢掉 3 天内的键、退回旧版后重发再扣，改成拒绝回退；`retention:node` 一张表出错就返回，后面的去重键不清，改成接着清、`errors.Join` 返回。三轮审查又补：回退被拒后的运维路径（错误正文写明最早能退的时间、RUNBOOK 第 22 章分已停服与未停服、补空留档、`upgrade.sh` 不再建议恢复升级前的备份），冲突回滚用真提交的事务验。
- 墙钟回拨那条：已在 PR #91 修，提交 f0176495。节点端封好时同时记墙钟与单调钟，任一个满 48 小时就丢（`sealedReport.expired`）。

测试必须怎么覆盖：

- 恢复备份之后重放：按正式的排除名单真跑 `pg_dump` / `pg_restore`，恢复后重发同一编号，断言扣量不变。
- 时钟回拨之后重放：注入时钟，墙钟回拨、墙钟前跳、单调钟走而墙钟不走各一例，断言超时的那份被丢掉、不重发。
- 去重行被真实的保留期清理函数删掉之后重放，断言要么发送方已不再发，要么不会多扣。
- 改分类时同步 `panel/db/migrations/backup_tables_test.go`。

## 四、编号重用：旧数据按新规则算

对照代码回答：

1. 计费时按什么键找倍率、价格、归属？键里的编号会不会在删了重建后重新从 1 分配（组内序号、自增 code、复用的槽位）？迟到的旧数据（断线补报、重发、队列积压、ACK 丢了重发）到达时，这个编号还指向当初那个东西吗？要带一个删了不会复用的身份（库 id）。
2. 对不上、认不出时退到哪一边？要退到不多扣的那一边（倍率 1、入口倍率），不是套用新规则，也不是报错丢数据。
3. 摘要或哈希把几种格式的输入拼在一起时，有没有域分隔（版本字节、长度前缀）？两种格式能不能拼出同一串字节，让后到的一份被当成重放丢掉？
4. 上限（每份报告每人 30 GB 之类）是按拆开后的键分别判，还是按业务主体（节点 × 用户、用户 × 周期）合计判？把一份拆到几个键里、每个都不超，能不能绕过？
5. 进程内缓冲的键与发到线上的值是不是同一个规整后的值？键用原值、发出时夹过，确认时就删不掉、会被合并改写。

出过的事（PR #87，C3 第一轮审查，都已在 PR #87 上修，提交 `fa27da6c`）：

- **链式组删了重建，成员编号从 1 重来**（`panel/internal/module/node/repo/chain.go`：新组 `next_code` 从 1 起，`ChainMemberFactors` 按（入口节点, 编号）查倍率）。旧组成员 1 倍率 0.50 → 删组 → 同一入口新建组、成员 1 倍率 4.00 → 旧组 100 字节迟到：扣 400，应为 100（被删成员按 1）。修法：流量条目带 `chain_group`（库 id），按组认，对不上按 1。守卫 `TestChainRebuiltGroupLateReportChargedAtOnePG`。
- **摘要编码没有域分隔**（`panel/internal/module/usage/service/tally.go`：普通条目 40 字节、带编号条目 48 字节，没有格式标识）。5 条带编号与 6 条普通条目拼出同一个摘要，同一个 report_id 下后到的那份被当成重放。修法：带成员时先写 1 字节标记，每条 64 字节，1 + 64n 与 40n 一奇一偶。
- **上限按拆开的键分别判**（同一文件）：30 GB 上限按（节点, uid, 编号）判，同一用户拆到编号 0 与 77 各 30 GB，两份都过、扣 60 GB；不拆时整份判无效。修法：先按（节点, uid）跨成员合计判上限。
- **缓冲键与线上值不一致**（`pdnd/node/report.go`）：待发缓冲的键用原始编号、发出时夹成 0，编号 −1 或 2^33 时已发出未确认的那份从 5 被并成 12。修法：键与线上值都用 `chainWire()`。

测试必须怎么覆盖：

- 删了重建之后重放：同一批里放旧编号的迟到数据和新编号的新数据，断言各按各的规则扣。
- 摘要：在两种格式长度的公倍数处构造碰撞候选，断言摘要不同；新旧格式各留一例，断言旧格式逐字节不变。
- 上限：同一主体拆到多个键、每个不超而合计超，断言判超。
- 边界编号：0、负数、超出 32 位。

## 五、用替代指标判断「有没有付费」

对照代码回答：

1. 判断「有付费授权 / 付过钱 / 还在卖」时，用的是这个事实本身（`order_id` 非空且授权有效、有已履约的付费单），还是一个平时同真的派生数（退款人数 > 0、退款金额 > 0、余额变动 > 0、订单金额 > 0）？
2. 派生数在什么情况下是 0 而事实为真：金额小、按比例截到 0 分；0 元单；已经全额退过；今天正好到期；剩余天数取整？
3. 预检和真正执行用的是不是同一个条件、同一个函数？

出过的事：

- **删服务器预检用「退款人数 > 0」代替「有付费授权」**（PR #79 的 `panel/internal/module/node/service/delete_preview.go` `soldNodes`：`len(impact.ActiveProducts) > 0 || impact.RefundUsers > 0`）。0.01 元的月授权、商品已下架、购买后两天：`money.MulRatio` 逐单向零截分得 0.00 → 退款人数 0 → `Sold=false` → `DeleteServer` 成功，把付费授权收回成 `revoked`，应按第 86 项回 409。已在 PR #94 修，提交 `bb0a6283`（C2 补审应改 2）：单独统计有效的付费授权（`PaidGrants`：付费段还没用完，不看退款是否为正），预检、事务内拦截与收尾重算都用同一个 `sold()`。

测试必须怎么覆盖：

- 用会截成 0 的金额（0.01 元）和让退款正好为 0 的时间点各一例，断言仍判成「有付费」；再放一例退款为正的对照。
- 同一组数据先跑预检、再跑执行，断言两边结论一致。

## 六、失败路径丢掉已经做了的记账

对照代码回答：

1. 一个任务分几步、各自提交（逐表清理、逐条转账、逐个节点），中途一步失败返回错误时，前面已经提交的几步该留下的记账（标记、计数、告警、审计、ack）还记吗？`if err != nil { return err }` 有没有把它跳过？
2. 收尾记账用的 ctx 是不是任务的 ctx？任务被取消、超时后还能记吗？要用独立的短超时 ctx。
3. 反过来：没入账的，有没有被当成已入账 ack 掉？读开关、读配置出错时要返回错误、不 ack，不能当成「关着」把数据丢掉（`LESSONS.md` PR #62 那条）。

出过的事：

- **清理任务部分失败时丢掉 capped 标记**（PR #76 的 `panel/internal/pkg/jobs/backlog.go` `BacklogMiddleware`：`if err != nil || !m.capped.Load() { return err }`）。security 的 `PurgeRetention` 逐表提交、错误用 `errors.Join` 合并：一张表删满一批（capped）、另一张表超时，capped 不记。真实 middleware 加 miniredis 连跑三天，积压告警 0 次。已在 PR #91 修，提交 bb1d7891：有满批标记就照记，最后仍返回原错误；任务 ctx 已取消时用独立的 5 秒 ctx 记。

测试必须怎么覆盖：

- 「前一步成功、后一步失败」的组合各一例，断言前一步的记账在；全部失败的一例，断言没有误记。
- ctx 已取消时收尾记账的一例。

## 所有动钱的回归测试

- 写明改前会红：每条回归用例都在改前的代码上跑过一次（`git stash`，或用 `go test -overlay` 换回旧实现），PR 说明里写「改前这条红，实际值 X，期望 Y」。没在改前跑红过的用例，不算这个缺陷的守卫。
- 用不对称的数值：倍率 0.5 与 4、价格 10、20、1000、500，字节 100 与 400，让「用错了哪一个、少算了哪一段」算出不同的结果；不用 1 倍、相等的价格、对称的两份。
- 期望值从规则手算，写在用例里，不调被测代码算期望。
- 断言落库的结果：订单金额、账本分录、`quota_balances`、授权状态，再跑一次账本巡检（`CheckDrift`）；不只断言返回值。
- 重放类的场景（恢复备份、时钟回拨、编号重用、ACK 丢失）都要在「那件事发生之后」再重放一次，断言不多扣。
