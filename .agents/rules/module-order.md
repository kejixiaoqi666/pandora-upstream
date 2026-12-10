---
globs:
  - "panel/internal/module/order/**"
  - "panel/internal/module/ledger/**"
  - "panel/internal/module/commission/**"
  - "panel/internal/module/promo/**"
---

# 订单、账本、佣金与优惠券模块

动钱的改动先逐条对照 `money-checklist.md`（动钱代码自查清单）。

这份只放四个模块共用的总则：锁序、给用户端看的原话、订单模型与金额约束。细则按子领域放在下面几份，改到对应代码时自动加载；要用到某一节而它没加载时，直接打开那份。

| 文件 | 管什么（原来这份里的哪几条） |
|---|---|
| `module-order-checkout.md` | 购买限制；换套餐与购买落点（同款再买、流量重置单、后台开单落点、人工开单） |
| `module-order-change-basis.md` | 换套餐剩余价值、付费基数（`proration.go`、`change_basis.go`） |
| `module-order-settle.md` | 结算与挂账边界（商品停售后才到账、充值单、用户手续费） |
| `module-order-node-shop.md` | 独立节点的资格、建独立节点购买单、单买节点续费与履约为空退款 |
| `module-order-node-refund.md` | 删节点时的节点授权退款（付费段、兼容口径的估法、预检合计） |
| `module-order-reseller.md` | 分销销毁、销毁前的预估 |
| `module-order-reads.md` | 后台订单读视图、管理员收款提醒的读口、用户端售卖入口的发布开关 |
| `module-order-ledger.md` | 账本：后台余额流水、科目加锁与专用 kind |
| `module-order-commission.md` | 佣金：后台提现列表、可用佣金口径、多级分销、单独设置、提现开关、注销作废、收款账号 |
| `module-order-promo.md` | 优惠券：重置单不收券、删券 |
| `module-order-integrity.md` | 数据巡检的只读检查（ledger、order、commission） |

- 锁序（防死锁 40P01）：
  - 结算主链：订单行（`OrderByID` 锁行）→ 订阅（`subs.Lock`，续费/换套餐/叠加/流量重置）→ 预留确认（`captureReservation` 锁券）→ 记账（`postSettlement`，经 `lockAccounts` 稳定顺序锁科目）→ 订单状态（`markPaid`）→ `PaidHook` → 履约（`fulfil`）。
  - 建单主链：新购锁套餐行（`catalog.Offer`）；续费/叠加/流量重置锁订阅；换套餐建单先锁订阅（`subs.Lock`）；带券时先 `promo.Lock` 把券行锁成 FOR UPDATE，再插订单，再 `promo.Reserve`（同一行，重入）与 `ledger.HoldForOrder`。先锁券是防死锁：插订单时 coupon_id 外键检查给券行加 KEY SHARE，若之后才升级成 FOR UPDATE，同券并发建单会互等（40P01）；新购的套餐行只是共享锁，挡不住同套餐并发。取消/超时释放先锁订单行。用户端各建单事务与后台开单（`requireUser`）的第一步是 `rejectDeleted`（identity `IsDeleted`，给用户行加共享锁），已注销 409「账号已注销」。后台调账 `AdjustBalance` 对已注销账号只拒加钱，扣减照常（原因选填、照写审计），用于线下退款后冲平留在账号上的余额（注销前的余额、注销时释放的冻结、注销后转入的迟到付款）。
  - 注销账号：identity 在注销事务里锁用户行后先调 commission 的 `LockForDeletion`（拿 `LockUser` 咨询锁），再调 `CancelUserPending`（`service/cancel.go`），按 id 升序锁该用户全部待付单逐张 `releaseOrder`（原因 `ReasonAccountDeleted`，作废在途支付意图），之后到的回调按 `CaseReleasedOrder` 挂账；停完订阅后调 commission 的 `VoidForDeletedUser`（见 `module-order-commission.md`「注销作废」）。咨询锁要在释放冻结之前拿：释放会锁他的余额科目，转余额是拿着咨询锁与可提现佣金再等余额，反过来就互等。
  - 发起支付（`Pay`）：事务里锁订单行、核对可付，调 `payments.BeginIntent` 占住意图后提交；`payments.CompleteIntent` 在事务外调（渠道可能联网，不占库连接和订单锁）。`/orders/:id/pay` 按账号每分钟 10 次（`PayPerMinute`，键 `order_pay`）。
  - 余额全额支付走 `CaptureFromBalance`：用户余额、冻结、收入三科目按 ID 升序一次锁完，冻结直出 captured，不要分步锁。
  - 科目怎么加锁：`ledger` 的 `lockAccounts` 先按 `(Type, UserID, Ref)` 排好去重（`sortedRefs`，只决定建科目 `EnsureAccounts` 的顺序），真正加行锁的是 `repo.LockAccounts` 一条 `ORDER BY id FOR UPDATE`，即按科目 id 升序逐行拿；一笔分录的科目在一条语句里锁完，但语句中途可能拿着 id 小的科目去等 id 大的。
  - 通则（防 40P01）：一个事务里每多记一笔分录，就多一批「拿着前一批科目再去等新科目」的锁。凡是要在同一事务里先锁某人的佣金科目（待结、可提现）、再锁他的余额科目的，一律拆成两个事务：前一个事务提交后，后一个先拿 `LockUser`，再用一笔分录同时锁可提现与余额（手动转余额、自动转余额都这样）；不在解冻、计提这类拿着佣金科目的事务里顺手碰余额。以后加类似路径照这条查：不拿着用户的佣金科目去等余额，也不拿着余额去等平台收入以外的科目。四方环（转余额拿着可提现等余额 → 余额付款拿着余额等平台收入 → 别人的订单结算拿着平台收入等待结 → 解冻拿着待结等可提现）要求科目 id 满足「待结 < 可提现 < 余额 < 平台收入」，不可达：`ledger_accounts.id` 是 uuidv7、按创建先后递增，而某人的待结科目只在他第一次拿到计提时建，那时平台收入早已建好（或在同一条 `EnsureAccounts` 里按类型排序先插），所以平台收入的 id 总小于待结。自动转余额的加锁范围与手动转余额同形（只多一行条目锁），不要为它改结算。
  - 佣金各路径的锁序：计提 `OnOrderPaid`（在订单结算事务里，已持平台收入）→「首单」时 `LockReferee` → 各级受益人的待结佣金；解冻 `settleOne`：条目行（SKIP LOCKED）→ 推荐人的待结、可提现佣金（一笔分录）；自动转余额 `autoTransferOne`：`LockUser` → 条目行（SKIP LOCKED）→ 可提现佣金与余额（一笔分录）；手动转余额、提现申请：`LockUser` 打头；打款 `MarkWithdrawalPaid`：提现行 → 可提现佣金与打款渠道（一笔分录）；注销作废 `VoidForDeletedUser`（`service/deleted.go`）：`LockUser`（注销开头已由 `LockForDeletion` 拿过，重入）→ 在途提现行（按 id 升序）→ 冻结中条目行（一条语句按 id 升序）→ 逐笔分录锁 待结或可提现佣金 + 平台收入 main；拿科目前不持有佣金科目，与以上各路径都不互等。
- 给用户端看的原话（409 / 422 原样显示）用用户端叫法「套餐（店里的商品）/ 订阅（买下的那一份）/ 本期 / 链接」，不写「周期、续回、剩余价值、抵扣、降级」（禁用词表以 `panel/frontend/tests/mock-customer-wording.test.ts` 为准，后端原话没有自动守卫，改文案时自己对照；只给后台看的原话不受限）。用户端假后端抄了其中几句（`dev/mock/customer/`），改一处同步另一处。
- 订单模型与金额约束（钱 R1–R6）：
  - 种类八种，以 `service/types.go` 为准（`KindNew`、`KindRenewal`、`KindUpgrade`、`KindStack`、`KindTopup`、`KindTrafficReset`、流量加油包 `KindBoost`、独立节点 `KindNode`；加油包见 `module-order-checkout.md`，独立节点见 `module-order-node-shop.md`，两者的发布开关见 `module-order-reads.md`）；`KindStack` 是一次性套餐再买同一个叠加到原订阅（履约调 `subs.Stack`：总流量加上、天数顺延、版本切到下单时的当前版本）；状态五种（`StatusPending`、`StatusPaid`、`StatusFulfilled`、`StatusCancelled`、`StatusExpired`）。`KindUpgrade` 覆盖升级与降级。
  - 库里恒等式 `total = greatest(subtotal − discount − proration_credit, 0) − waived`；`OrderTotal` 只算前半段，`waived` 由调用方另减。`proration_credit` 仅 upgrade 单非零。
  - 券只按套餐限定（`promosvc.Target{UserID, PlanID, Subtotal}`）；新购、续费、叠加、换套餐给套餐 id；充值与流量重置不用券。
  - 续费只许订阅套餐（catalog `UseRenewal` 拒一次性与关了续费的）；续费单的订单行记套餐当前版本，提前续费由配额滚动在新周期开始时切过去，过期恢复当场切。
  - 余额抵扣 `PlanBalance`；换套餐零头免除 `WaiveSmallDue`（仅 upgrade 单，上限 99 分，单独记 `waived_amount`，不并入券折扣）。
