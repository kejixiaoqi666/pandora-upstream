-- +goose Up
-- 退款通知先于付款成功到达（用户 12-08 定，PR #196 第 2 批审查之后）：后到的成功回调照常记收款，但不开通、不返佣，
-- 订单关成取消，钱进挂账案（新种类 refund_before_success）。渠道此前报的退款金额不小于实收时，系统当场把挂账收口为
-- 原路退款；部分退款或金额不明的留在挂账、进告警中心等后台处理。属 payment 模块。
--
-- payment_events.amount：验签通过的回调里渠道报的金额（元，不含渠道手续费），用来在成功回调后到时判断此前的退款
-- 是不是全额。早于这一版的事件为空，按「金额不明」处理。
--
-- 锁与耗时：payment_events 加一列可空、无默认值的列只改目录，不重写表；CHECK 用 NOT VALID 加，不扫旧行（旧行这一列
-- 全为空，恒满足），只约束之后写入的行。late_payment_cases 换 CHECK 要扫全表，这张表只在迟到付款时有行，很小。
-- 退款事件的部分索引：每次成功回调都按（渠道, 流水号）查此前的退款事件，没有索引就要扫这个渠道的全部事件。
-- 建索引（非 CONCURRENTLY）拿 SHARE 锁、扫一遍 payment_events，期间回调写入排队，耗时与表行数成正比（十万行级在秒内）；
-- 退款事件很少，索引本身很小。
-- 预检：SELECT count(*) FROM late_payment_cases; SELECT count(*) FROM payment_events;（到百万行级改成 NO TRANSACTION 加 CONCURRENTLY）
-- 失败回滚：整个迁移一个事务，任一步失败（含 lock_timeout）全部回滚，库保持原样，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

ALTER TABLE payment_events ADD COLUMN amount numeric(20,2);
ALTER TABLE payment_events ADD CONSTRAINT payment_events_amount_nonneg CHECK (amount IS NULL OR amount >= 0) NOT VALID;

CREATE INDEX payment_events_refund_ref_idx ON payment_events (provider_id, provider_payment_id)
  WHERE event_type = 'payment.refunded';

ALTER TABLE late_payment_cases DROP CONSTRAINT late_payment_cases_case_kind_check;
ALTER TABLE late_payment_cases ADD CONSTRAINT late_payment_cases_case_kind_check
  CHECK (case_kind IN ('released_order', 'excess_capture', 'ineligible_subscription', 'archived_plan', 'refund_before_success'));

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

-- 已有 refund_before_success 案时退不回去：表挂了 deny_delete 不能删行，改成别的种类又会丢掉「退款先到」这条事实。
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM late_payment_cases WHERE case_kind = 'refund_before_success') THEN
    RAISE EXCEPTION '已有 refund_before_success 挂账案（退款通知先于付款成功到达），不能退回 00219：先人工核对这些案再决定怎么退';
  END IF;
END
$$;
-- +goose StatementEnd

ALTER TABLE late_payment_cases DROP CONSTRAINT late_payment_cases_case_kind_check;
ALTER TABLE late_payment_cases ADD CONSTRAINT late_payment_cases_case_kind_check
  CHECK (case_kind IN ('released_order', 'excess_capture', 'ineligible_subscription', 'archived_plan'));

DROP INDEX payment_events_refund_ref_idx;
ALTER TABLE payment_events DROP COLUMN amount;
