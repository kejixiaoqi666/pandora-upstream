---
globs:
  - "panel/internal/module/order/service/settle*.go"
  - "panel/internal/module/order/service/archived*.go"
  - "panel/internal/module/order/service/fulfil*.go"
  - "panel/internal/module/order/service/payops*.go"
  - "panel/internal/module/payment/service/archived*.go"
  - "panel/internal/module/payment/service/late*.go"
---

# 订单模块：结算与挂账

锁序总则在 `module-order.md`。

- 结算与挂账边界：
  - 结算由 order 实现 `paymentsvc.Settler`（`SettlePayment`）：金额不符回普通错误整笔回滚；订单不可付时（已取消/超时回 `CaseReleasedOrder`，已付回 `CaseExcessCapture`，订阅已停用、换套餐周期已变、续费或叠加单的订单行套餐与订阅现在的套餐不同、或流量重置单的订阅已不在生效中、套餐版本与订单行不同、没有限额流量配额、或作依据的流量配额行（`resetBasis`）这一期已结束还没滚（`periodEnded`）或 `period_start` 晚于建单时刻（`resetPayable`，见 `module-order-checkout.md`「流量重置单」）回 `CaseIneligibleSubscription`；订单行节点商品已下架回 `CaseArchivedPlan`，见下一条）返回 `paymentsvc.NotPayable` 转入挂账。
  - 商品停售后才到账（用户 10-16 定「推到余额里面」）：套餐没有归档（不显示、不卖、不续费由三个开关管），走这条的是独立节点商品下架与套餐已删除（软删，`deleted_at`）；代号 `archived_plan`、`ErrPlanRetired` 等沿用旧名。下架不取消待付单，所以 `SettlePayment` 在锁单、核对金额之后、锁订阅之前，对买商品的单（`planOrder`：新购、续费、叠加、换套餐、节点购买）读订单行商品此刻是否已停售（`productArchivedFor`：节点商品经 catalog `NodeProductArchived`；套餐经 catalog `PlanDeleted`，FOR SHARE 读 plans 行，与删套餐互斥），已停售回 `NotPayable(CaseArchivedPlan)`。payment 回滚保存点（订单行锁随之释放）后调 `CloseArchivedOrder(orderID, settle)`（`service/archived.go`）：重新锁单 → 释放预留与券 → 回调 payment 的 settle（挂账分录、挂账案、意图标成功、同事务转入余额）→ 释放余额冻结 → 作废其余在途意图 → 订单 `cancelled`，`cancel_reason = plan_archived`（`ReasonPlanArchived`，`releaseOrderWith` 的 `beforeHold` 钩子插在券与冻结之间）。不记订单收入（不记 `order_paid`）；加收的 surcharge 照记手续费收入、不退，转入余额的只有 实收 − surcharge（用户 10-16 定「手续费不退」）。
    - 实际锁序：订单行 → 预留 → 券 → settle：平台科目（挂账分录）→ 付款意图（标成功）→ 平台挂账与用户余额（转入）→ 余额冻结行 → 用户冻结与余额（释放冻结）→ 其余在途意图 → 订单状态。账本每笔交易内按科目 id 升序锁；科目 id 是 uuidv7，晚建的渠道现金科目可能排在用户科目之后，与别的路径交叉时有小概率 40P01，PG 回滚整笔、渠道重推即可，不另做补偿。
    - 订单已不是待付（与取消、超时并发）时只调 settle，`orderStatus` 传当前状态记进挂账案，不再动预留、券与冻结。转入余额的审计与账本 actor 固定为系统（payment `systemActorCtx`）。
    - 不开通、不计佣（不走 `postSettlement` / `OnOrderPaid`）、不发 `order.paid`；发 `order.cancelled`（reason `plan_archived`）。线下标记已支付遇到归档套餐由 payment 回 409「套餐已归档，不能开通」。
    - 下架或删除后不让再发起付款：`Pay` 锁单后对上述几种单查订单行商品（同 `productArchivedFor`），已停售回 `ErrPlanRetired`（409 `order_lapsed`，「套餐已停售，不能再付款，可以取消这张订单」，`fields.reason = plan_archived`；用 `order_lapsed` 而不是普通 `conflict`，用户端对普通 409 会刷新订单、仍待付就报「被新的发起取代」盖掉原文）。已建好的在途意图照旧能付，付了走上面的结算路径。用户端订单详情带 `surcharge_kept`（归档转余额时扣下不退的手续费，经 payment `OrderHistory` 成功意图合计），据此写「付的钱已转入钱包余额」或「应付金额已转入钱包余额（支付手续费不退）」。（拒付这一步现在没有 PG 用例，见 `payops.go`。）
  - 充值单结算记 `KindBalanceTopup`；其他订单走 `PostOrderPaid` 扣减余额冻结。
  - 用户手续费（surcharge，00042）：payment 交来的 `SettleInput.Amount` 已扣掉 surcharge、等于订单应付，订单核对与佣金基数都不含它；`SettleInput.Surcharge` 由 `postSettlement` 原样传给账本（`OrderPaid.Surcharge`、充值同理），在同一笔交易里单独贷记 `platform_revenue / payment_surcharge`（`ledgersvc.RefSurcharge`），不新增交易类型。订单总额与应付不变。用例在 `settle_surcharge_pg_test.go`（充值单余额只加应付、新购单佣金钩子拿到的金额不含手续费、只付应付被拒）。
