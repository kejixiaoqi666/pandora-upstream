---
globs:
  - "panel/internal/module/payment/service/record*.go"
  - "panel/internal/module/payment/service/callback.go"
  - "panel/internal/module/payment/service/webhook.go"
  - "panel/internal/module/payment/service/query*.go"
  - "panel/internal/module/payment/service/archived*.go"
  - "panel/internal/module/payment/service/late*.go"
  - "panel/internal/module/payment/service/refund_*.go"
  - "panel/internal/module/payment/service/settle_pg_test.go"
  - "panel/internal/module/payment/service/history.go"
  - "panel/internal/module/payment/service/integrity*.go"
  - "panel/internal/module/payment/repo/payments.go"
  - "panel/internal/module/payment/repo/late.go"
  - "panel/internal/module/payment/repo/integrity.go"
---

# 支付与渠道模块：入账、退款通知与读接口

`module-payment.md` 的子领域（全模块共用的安全与查单约定、索引在那份）。

- 回调与查单入账主链：
  - 回调 `HandleWebhook` 与查单 `Query` 均统一收拢至 `recordPayment` / `recordPaymentTx`。
  - 发票绑定：意图有 `provider_ref`（BTCPay、CoinPayments 建单时存的发票号）时，这次的渠道单号必须等于它（同店别的发票、孤儿发票、几套系统共用账户撞单号）；易支付不存 provider_ref，不受影响。
    - 不一致：记 Error 日志，`recordPayment` 在入账事务回滚后另开事务落一条证据事件（`payment_events`，`provider_event_id` = `ref_mismatch:` + 原事件号（截到 180 字节）、`processing_status = ignored`、`raw_payload` 只放 `reject` / `event_id` / `out_trade_no` / `channel_ref`），再回 `ErrProviderRefMismatch` 整笔拒收。原事件行随入账事务回滚、不占去重键，渠道重投时每次都重新核对；证据按原事件号去重（`InsertEvent` 撞键不插），同一事件只留一条。这两点由 `record_ref_pg_test.go` 的真提交用例（`newCommitEnv`）钉住，改这里别换回 `newEnv`。
    - **CoinPayments 例外：不一致不拒收**（用户 11-30 定接受现状）。官方文档没写明建单响应 `invoices[].id` 与回调 `invoice.id`（及按 id 查发票的 `id`）是同一个号，拒收可能让全部付款卡住，所以 CoinPayments 不一致只记 Error 日志、照常入账、不落证据（`record.go` 的 `AdapterCoinPayments` 分支，守卫 `TestWebhookProviderRefMismatchCoinPaymentsLogsOnly`）。代价是上面这道核对防的几种情况对 CoinPayments 不设防。以后要收紧，先在 CoinPayments 沙箱付成几笔，查 `payments` 连 `payment_intents`、`payment_providers`（`adapter = 'coinpayments'`）里 `provider_ref` 非空且不等于 `provider_payment_id` 的行：0 行说明两个号相同，删掉这条分支、把用例改成与 BTCPay 一样拒收并落证据；有不同的行就改成建单时存回查用的那个号。
  - 防重与幂等：按 `(ProviderID, PaymentRef)` 加咨询锁（`LockPaymentKey`），已入账记录比对金额，一致标记 `AlreadyHandled`，不一致回 409。
  - 结算保存点：调用 `Settler.SettlePayment` 前开启保存点 `payment_settle`。结算报错回滚至保存点；若返回 `NotPayableError` 则转入挂账（`CaseReleasedOrder`, `CaseExcessCapture`, `CaseIneligibleSubscription`, `CaseArchivedPlan`），并在同一事务落 `late_payment_cases` 与 `late_payment_suspense` 账目（`quarantine`）。
  - `archived_plan`（用户 10-16 定）：订单行商品已停售，指独立节点商品下架与套餐已删除（软删）（order 的 `productArchivedFor`）；代号与文案沿用旧名。线上收款走 `afterSettleArchived`（`service/archived.go`）：调 `Settler.CloseArchivedOrder`，在 order 释放券之后、释放余额冻结之前回调里记挂账，紧接着 `applyLateCase`（与后台 `ApplyLatePayment` 共用：`late_payment_applied` 分录、案转 `applied`、`resolution_reason` 固定为 `archivedApplyReason`、审计 `late_payment.applied`；转入时用 `systemActorCtx` 清掉登录主体与请求元数据，审计与账本 actor 固定为系统）。不记订单收入；surcharge 照记手续费收入、不退，挂账与转入余额都只有 实收 − surcharge（用户 10-16 定「手续费不退」，用例 `TestWebhookArchivedPlanFeeAndSurcharge` 钉住两笔分录）。不新增账本种类，不发站内信（挂账本来就不发）。线下收款（`RecordOffline`）回 `ErrArchivedPlanOffline`（409「套餐已归档，不能开通」），不挂账。同一笔收款重放按 (渠道, 流水号) 去重，不会二次入余额；订单关掉后别的收款再到按 `released_order` 挂账等后台处理。
  - 订单结清后自动作废该订单名下其他在途意图（`CloseOrderIntents`）。
- 渠道退款通知（`late_refund.go` 的 `closeLateOnRefundEvent`）：这笔收款有还在挂账的案、且退款不小于实收时自动收口为原路退款（`refundLateCase`，系统角色）。其余情况不自动动钱（11-30 定：不自动从余额扣回），事件按 ignored 收尾，但记 Warn、写审计 `payment.refund_unhandled`（资源是那笔收款，找不到时为空）、经 `Alerter` 端口进后台告警中心（notify 的 `RaisePaymentAlert`，来源 `payment`、级别警告；去重键 `payment_refund:<渠道事件 id>`）：找不到收款（没带流水号或退款先于付款成功到达）、收款没有挂账案（正常结清的单被退款）、案已 applied（迟到款已转入余额又被退）、部分退款。案已 refunded 的重复通知只记 Info。日志、审计、告警只写渠道代号、收款与订单 id、挂账案状态与金额，不写密钥、报文与邮箱。用例 `TestRefundCallbackUnhandledAlerts`、`TestRefundCallbackClosesLateCase`。
- 退款通知先于付款成功到达（`service/refund_first.go`，用户 12-08 定，迁移 00220）：退款通知按 `LockPaymentKey` 与同流水号的成功通知串行（两边都在插完事件后拿锁）。成功通知后到、同流水号已有验签的 `payment.refunded` 事件时：照常插收款行，但不调 `SettlePayment`（不开通、不返佣、不记订单收入），经 Settler 的 `CloseRefundedOrder` 关单（`cancel_reason = payment_refunded`，锁序同 `CloseArchivedOrder`），在回调里按 `refund_before_success` 记挂账；此前任一条退款事件报的金额（`payment_events.amount`，00220 起记）不小于实收时当场 `refundLateCase` 收口为原路退款，部分退款或金额不明（旧事件没记金额）留在挂账、经 `Alerter` 进告警中心（去重键 `payment_refund_first:<事件 id>`）。都写审计 `payment.succeeded_after_refund`。多条退款事件取最大一笔、不相加（相加可能把重发算成两倍）。成功每次都按（渠道, 流水号）查退款事件，走部分索引 `payment_events_refund_ref_idx`。用例 `refund_before_success_pg_test.go`。

- 给 order 的读接口（`service/history.go`）：`OrderHistory` 是一张单的支付尝试与收款（意图带用户选的 `Method`，收款的 `Method` 渠道没回时取意图的）；`OrderSummaries` 一批订单一条 SQL（`repo.OrderSummaries`），给 HasIntent、渠道（有收款取最近一笔收款的，否则最近一次意图的）与 `Method`（只取最近一笔收款的方式，线下收款是 `offline`，没有收款为 nil）、`ProviderPaymentID`（最近一笔收款的渠道单号；渠道名、方式、单号只在真有收款时填）。后台订单列表的「渠道」列与管理员收款提醒（order 的 `PaidForNotify`）都靠它，不许改成逐单查或在 order 里连 payments、payment_providers。
- 数据巡检（report:integrity，见 `module-report-audit.md`「数据巡检」）：`service/integrity.go` 的 `SettledPaymentsSince` 给 `paid_at` 不早于窗口起点、没进挂账（`late_payment_cases.payment_id` 反连接）的收款与订单，report 再经 order 的 `UnsettledAmong` 核状态，算「收款了订单却没付」。前提是收款行与 Settler 结算同事务、订单不收就同事务开挂账案；改这条路径时同步该检查与运维手册第 16 章。
