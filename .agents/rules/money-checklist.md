---
globs:
  - "panel/internal/module/order/service/**"
  - "panel/internal/module/order/repo/**"
  - "panel/internal/module/order/task/**"
  - "panel/internal/module/ledger/service/**"
  - "panel/internal/module/ledger/repo/**"
  - "panel/internal/module/commission/service/**"
  - "panel/internal/module/commission/repo/**"
  - "panel/internal/module/commission/task/**"
  - "panel/internal/module/promo/service/**"
  - "panel/internal/module/promo/repo/**"
  - "panel/internal/module/giftcard/service/**"
  - "panel/internal/module/giftcard/repo/**"
  - "panel/internal/module/usage/service/**"
  - "panel/internal/module/usage/repo/**"
  - "panel/internal/module/payment/service/**"
  - "panel/internal/module/payment/repo/**"
  - "panel/internal/module/payment/provider/**"
  - "panel/internal/module/payment/task/**"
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
---

# 动钱代码自查清单

写或改动钱的代码（订单、账本、佣金、券、礼品卡、支付、订阅计费与配额、节点授权与退款、流量入账与上报、备份里的计费状态）之前，逐条对照下面的问题读自己要改的代码；reviewing-changes skill 的审查方按这份找致命问题。每一类先列要对照代码回答的问题，再列出过的事（都是审查实测过的），最后是测试必须怎么覆盖。

这份是总则，各模块规则文件里的同类说法（锁序、退款口径、去重）照旧有效，以模块文件里更具体的为准。

## 动手前：规则卡（可选）

规则卡是自己理清口径用的，不是开工前的关卡，不用停下等确认：

- 这次要定的规则一条一句，加 3 到 5 个带数字的例子（起始状态、操作先后、应得结果，如「付 37 元买 30 天（720 小时），履约后整 240 小时删节点：退 24.66（剩 480/720，向零截到分）」）；至少一个交替或并发的先后、一个 0 元或「没有记录」的情形，数值不对称。
- 例子原样变成测试，数字照抄，不从实现里取期望值。卡可以写进提交说明。
- 已定的直接做；没定的按最接近现有口径、最容易改回的定，写进卡里和交付说明（根 AGENTS.md「什么时候问用户」）。

## 口径

- **宁少扣不多扣**：拿不准一份流量、一笔钱是不是已经扣过时，按没扣算、不再扣；重复扣是缺陷，少扣一份是接受的代价（例：节点端流量报告封好 48 小时还没确认就丢掉，`pdnd/node/report.go` 的 `maxInflightAge`，见运维手册「流量上报留档」）。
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

出过的事见 `money-checklist-cases.md` 同名一节（打开它看反例全文）。

测试必须怎么覆盖：

- 每一对会交替改同一份状态的操作，两种先后各一条用例，断言最后退了、扣了、开了多少，而不只是不报错。时间点放在段边界的两侧（段开始前 1 小时、段结束后 1 天）。
- 并发用真提交的环境（各模块的 `newCommitEnv` 一类，不用 `testkit.TxCtx`）：包住被读的真实方法，读返回后停住，让另一个事务提交，再放行，不靠 sleep 碰运气。
- 锁序：两条路径强制交错至少 20 轮，断言 0 次 40P01 且结果正确（照 `TestZeroPayNodeOrderRacesWithoutDeadlockPG`、`node_grants_lock_pg_test.go`）。新加一条重入另一路径的地方，就加一对交错。
- 「没有目标」与「有但已结束 / 已关窗 / 流量用完」分开测；新购与续费各测一遍「目标在下单后、付款前变得不能用」。

## 二、0 元与「没有记录」

对照代码回答：

1. 取「最近一笔」的查询里，金额过滤（`> 0`）在取最近一笔之前还是之后？先过滤会让最近一笔 0 元的被跳过，拿到更早的正价单，或者回退到兜底价。
2. 调用方用「map 里没有这个用户 / 返回 nil」表示没有记录时，0 元的记录进 map 了吗？0 元记录和没有记录走的是不是两条分支？
3. 这笔 0 元是哪一种：真没付钱（全免券、赠送、手工 0 元单）、渠道实收 0 但用余额付了（实付 = 渠道 + 余额）、靠折抵旧单换来的（升级单被 `proration_credit` 抵到 0）？你要的是哪一种？折抵换来的 0 元单要顺着折抵追到被折抵的那一笔，按 max(自己的实付, min(自己的实付 + 被折抵那几笔的实付, 原套餐一期价)) 算（待拍板第 92、95 项）：被折抵单的实付里有已经用掉的、退回旧余额的钱，全额加起来会多抵；付了差价又用了折抵的单同样这么算。
4. 兜底（一期价、估算）是不是只在真的没有记录时才用？用了兜底的，有没有打标记（如 `orders.credit_estimated`），下一次退款、换套餐会不会把估出来的钱当实付退出去？
5. 按比例折出来截成 0 分的（0.01 元 × 剩余比例），后面的代码会不会把「算出 0」当成「没有付费」？（见第五类）

出过的事见 `money-checklist-cases.md` 同名一节（打开它看反例全文）。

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

出过的事见 `money-checklist-cases.md` 同名一节（打开它看反例全文）。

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

出过的事见 `money-checklist-cases.md` 同名一节（打开它看反例全文）。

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

出过的事见 `money-checklist-cases.md` 同名一节（打开它看反例全文）。

测试必须怎么覆盖：

- 用会截成 0 的金额（0.01 元）和让退款正好为 0 的时间点各一例，断言仍判成「有付费」；再放一例退款为正的对照。
- 同一组数据先跑预检、再跑执行，断言两边结论一致。

## 六、失败路径丢掉已经做了的记账

对照代码回答：

1. 一个任务分几步、各自提交（逐表清理、逐条转账、逐个节点），中途一步失败返回错误时，前面已经提交的几步该留下的记账（标记、计数、告警、审计、ack）还记吗？`if err != nil { return err }` 有没有把它跳过？
2. 收尾记账用的 ctx 是不是任务的 ctx？任务被取消、超时后还能记吗？要用独立的短超时 ctx。
3. 反过来：没入账的，有没有被当成已入账 ack 掉？读开关、读配置出错时要返回错误、不 ack，不能当成「关着」把数据丢掉（`LESSONS.md` PR #62 那条）。

出过的事见 `money-checklist-cases.md` 同名一节（打开它看反例全文）。

测试必须怎么覆盖：

- 「前一步成功、后一步失败」的组合各一例，断言前一步的记账在；全部失败的一例，断言没有误记。
- ctx 已取消时收尾记账的一例。

## 所有动钱的回归测试

- 写明改前会红：每条回归用例都在改前的代码上跑过一次（`git stash`，或用 `go test -overlay` 换回旧实现），PR 说明里写「改前这条红，实际值 X，期望 Y」。没在改前跑红过的用例，不算这个缺陷的守卫。
- 用不对称的数值：倍率 0.5 与 4、价格 10、20、1000、500，字节 100 与 400，让「用错了哪一个、少算了哪一段」算出不同的结果；不用 1 倍、相等的价格、对称的两份。
- 期望值从规则手算，写在用例里，不调被测代码算期望。
- 断言落库的结果：订单金额、账本分录、`quota_balances`、授权状态，再跑一次账本巡检（`CheckDrift`）；不只断言返回值。
- 重放类的场景（恢复备份、时钟回拨、编号重用、ACK 丢失）都要在「那件事发生之后」再重放一次，断言不多扣。
