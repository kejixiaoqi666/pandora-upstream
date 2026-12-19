---
globs:
  - "panel/internal/module/order/service/create*.go"
  - "panel/internal/module/order/service/checkout*.go"
  - "panel/internal/module/order/service/limits*.go"
  - "panel/internal/module/order/service/landings*.go"
  - "panel/internal/module/order/service/placement*.go"
  - "panel/internal/module/order/service/quote*.go"
  - "panel/internal/module/order/service/source*.go"
  - "panel/internal/module/order/handler/source*.go"
  - "panel/internal/module/order/service/stack*.go"
  - "panel/internal/module/order/service/change*.go"
  - "panel/internal/module/order/service/reset_order*.go"
  - "panel/internal/module/order/service/manual*.go"
  - "panel/internal/module/order/service/cancel*.go"
  - "panel/internal/module/order/service/reserve*.go"
  - "panel/internal/module/order/service/late_repurchase*.go"
  - "panel/internal/module/order/service/boost_order*.go"
  - "panel/internal/module/order/repo/limits*.go"
  - "panel/internal/module/order/repo/reset*.go"
  - "panel/internal/module/order/repo/reservations*.go"
  - "panel/internal/module/order/handler/public.go"
  - "panel/internal/module/order/handler/manual.go"
  - "panel/internal/module/order/handler/reset.go"
---

# 订单模块：建单、购买限制与落点

锁序总则在 `module-order.md`，换套餐的剩余价值与付费基数在 `module-order-change-basis.md`。

- 购买限制（settings 的 `purchase` 组，`PurchaseLimits` 端口，`UsePurchaseLimits` 注入，每次现查；`service/limits.go`、`repo/limits.go`）：只管用户端建单（`draft.Manual == nil`），后台人工开单与礼品卡兑换不受限。两项都为 0（缺省）时只多读一次设置、不拿锁不计数；任一开着时 `place` 开头（`now` 之后、锁券之前）拿本人的建单咨询锁 `order:purchases:<用户 id>`（`LockUserPurchases`，只有 place 拿它，与结算、取消不交叉；放在锁券之后会与同券的新购 + 续费并发互等）。
  - 每人同时未支付订单上限：本单算好应付、插单之前（计数不含本单，所以 `>=`），仍要付钱（`bal.Payable` 为正）才查；全额余额、0 元的单不查。数 `pending_payment` 且 `expires_at > now` 的单（`PendingCounts.All`）：过了付款期限的单用户已付不了，不该再占他的下单名额，`>=` 上限回 409「你还有 N 笔订单没付款…」。
  - 每人份数上限（`purchase.max_subscriptions`）：建单只在 `KindNew` 查（与应付金额无关，0 元、全额余额的新购照样查；续费、叠加、换套餐、流量重置不查）。计数只在 `subscriptionCap` 一处（`service/limits.go`）= 手里的份（subscription 的 `HeldCountsByUser`：生效的加过期但还能续费的，即续费窗口没关、`StateAt` 不为 `StateEnded`；用户 10-20 定「能续回的也算一份」，否则先新开、再续回旧的就能绕过）+ 本人全部待付新购单（`PendingCounts.New`，**不看** `expires_at`：过了期限、超时任务还没扫到的单，渠道迟到回调照样会结算出一份，偏严算进去，扫掉后自然放开；与未支付上限口径不同就是为这个）。`>=` 上限回 409 `subscription_limit_reached`（`errTooManySubscriptions`：「每人最多 N 份套餐（过期不到 30 天、还能续费的也算），你已经有 M 份[（含 K 张没付款的新买订单）]。可以给已有的一份续费或换套餐[，或先付掉、取消没付款的订单]」；独立码，不用普通 `conflict`）。先数订单再数订阅：并发结算把待付新购单改成已付并开出订阅，READ COMMITTED 下这样最多多算一份（偏严），反过来会少算一份钻过上限。
  - 读路径提前判：落点 `Landings` 与报价 `action=new`（`quoteNewLines`，排在同款与待付新购单两项检查之后）经 `subscriptionCapRefusal` 调同一个 `subscriptionCap`，不拿建单咨询锁；落点里新开那项照样列出、带 `DisabledReason`（JSON `disabled_reason`，可选时缺席），报价回同一个 409。没装配购买限制或上限为 0 时只读一次设置、不查表。建单仍在 `purchaseGate` 持锁后再判兜底。
  - 用例：`service/limits_pg_test.go`、`limits_more_pg_test.go`、`limits_held_pg_test.go`、`limits_read_pg_test.go`（落点与报价的读路径）（`TestPurchaseLimit*`；并发 `TestPurchaseLimitUnpaidConcurrent`、`TestPurchaseLimitSubscriptionsConcurrent`）。

- 换套餐与购买落点：
  - 同一订阅同时只许一张未完结的续费、叠加或变更单（库约束 `orders_one_open_subscription_change` 覆盖 renewal、upgrade、stack，建单先拦截回 409 `ErrOpenChange`）。
  - 新购同一个套餐、已有一份没停用的（没选「新开一份」）：一次性回 `ErrSamePlanUseStack`，订阅回 `ErrSamePlanUseRenewal`。用户端落点 `GET /me/checkout/landings?plan_id=`（`Landings`）列出：新开（到了每人份数上限时带 `disabled_reason`，见上面「每人份数上限」）；同款一次性 → 叠加、同款订阅 → 续费；别的套餐（允许换）→ 换掉；挂着未完结续费、叠加或变更单的那份不列。
  - 流量重置单（`service/reset_order.go`）：只在生效中、有限额流量配额、套餐配了重置价（`Plan.ResetPrice`）的订阅上卖；报价 `action=reset` 不卖时回空数组。
    - 次数上限 `Plan.ResetLimit`（nil 不限）：`subs.ResetsUsed`（订阅套餐数本周期、一次性数有效期内的付费重置）达到上限时报价与建单都回 409 `reset_limit_reached`（`ErrResetLimitReached`「本期的流量重置次数已用完」，一次性 `ErrResetLimitReachedOneTime`「有效期内的流量重置次数已用完」）。
    - 跨周期判断的依据行 `resetBasis`：限额流量配额里周期最长的一行（没有周期末最长，其余按 `period_end − period_start`），卖（`loadResetOffer`）与收（`resetPayable`）共用；同时有日限额与周期限额时日行滚动不影响（10-14 定）。履约照旧清全部流量配额行。
    - 配额滚动任务约 10 分钟一次，新一期起点写边界值而不是滚动时刻，所以设边界为 T：依据行这一期已结束还没滚（`periodEnded`：`period_end <= now`）时不卖，报价与建单都回 409 `ErrResetPeriodSwitching`（报价不回空数组，用户端重置入口照原话提示稍后再来）；付款落在这段间隙的进挂账；建单在 T 前、付款在滚动后的，由依据行 `period_start` 晚于建单时刻挡住进挂账。
    - 订单行是第三种形状：套餐与订阅当时的版本，没有价格档与周期，名字「流量重置 · <套餐名>」。同一订阅同时只许一张未完结的重置单（`orders_one_open_traffic_reset`；建单与报价先查回 `order_pending`，撞索引回 `errOpenReset`）。
    - 永远按原价收（用户 10-14 定）：不收券。`place` 对重置单带券码直接回 rejection `promosvc.ErrCouponNotForReset`（不调 Evaluate），报价带券码落 `coupon_error`、`discount` 为 0；库约束 `orders_traffic_reset_no_discount`（重置单 `discount_amount = 0` 且 `coupon_id` 为空）兜底。可用余额：余额全额抵扣时应付为 0，照样走 `settleZeroPay` 当场履约（这条路不是只为折扣存在，保留）。
    - 履约调 `subs.ResetTraffic`（原因 `subsvc.ResetOrder`，备注订单号，`At` 传结算时刻，与 `resetPayable` 判生效用同一个 now；写重置日志、通知节点名单）。佣金照现有口径（非充值、总额 > 0 的收款单计佣），基数即原价。
    - 插件事件：发 `order.created`、应付为 0（余额全额）的单发 `order.paid`，不发 `subscription.provisioned`（重置不改到期；叠加单顺延到期，按续期发 `subscription.provisioned`）。付款后给管理员群组发收款提醒、不给用户发支付成功通知（见 module-notify）。
  - 后台开单落点由人选（`planPlacements` / `candidatesFrom` 最多 50 份，生效中优先、新的优先）：同款订阅套餐是续费、同款一次性是叠加（`PlacementStack`），换掉生效中的永不自动默认。
  - 人工开单（`CreateManualOrder`）：原因必填 5–500 字，审计 `order.manual_created`；结算方式收 `grant`（赠送履约）、`pending`、`offline`（同一事务调 `RecordOffline`），不接受 `balance`。
    - `pending` 开单后在同一事务里调 `PendingNotifier.ManualPendingCreated`（`service/manual_notify.go`，app 适配到 notify 的 `NotifyOrderPending`，模板 `order.pending_created`：订单号、应付、付款期限、订单页链接），返回错误时开单一起回滚；`grant`、`offline` 不通知（用户 10-21 定）。`PendingNotifier` 在 `MissingPorts` 里。

- 下单来源（`service/source.go`，迁移 00240，xiaobai 12-19 收 #279）：`orders.source` / `source_detail` 只作记录，不参与金额、履约、权限与限购。`place` 里由 `resolveSource` 定：人工单 `admin`（明细空）；迟到款按原单重买（`draft.SourceOf`）照抄原单；其余先按 settings 的「客户端识别」规则（`OrderSourceRules`，`UseOrderSourceRules` 注入、进 `MissingPorts`，每次建单现查）不分大小写匹配 UA，命中记 `client`、明细是规则名；认不出取 Origin、再取 Referer 的 http(s) 主机名（小写不带端口）记 `web`；都没有记 `api`。分销单记 `reseller`，明细照上面认出的来。明细截到 64 字（与库 CHECK 一致）。读规则失败只 Warn、按没有规则，不让下单失败。
  - 三个请求头由 handler 的 `requestOrigin`（`handler/source.go`）各截 512 字节后放进 `Checkout.Origin` / `TopupInput.Origin`；都是客户端自己填的，只用来统计，不能拿来做判断。历史单是空串（后台写「—」）。用例 `service/source_test.go`、`source_pg_test.go`。

