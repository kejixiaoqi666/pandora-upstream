-- +goose Up
-- 分销订单与销毁退款（2026-11-13 批 9）：
--   orders.channel：retail（门户、后台、礼品卡等原有来源）/ reseller（分销中心开通与续费）。分销单按「零售价 × 统一折扣」
--     定价、不收券、余额全额付清；每日新开上限按它计数（部分索引只覆盖分销单）。
--   账本新增交易类型 reseller_refund：分销商销毁订阅时按剩余价值退回余额（借 平台收入 / 贷 用户余额），
--     来源是订阅、同一份只退一次（进 ledger_transactions_source_once_key 的清单，与 Go 的 Kind.OnePerSource 一致）。
--
-- 锁与耗时：orders 加带常量默认值的 NOT NULL 列只改目录；CHECK 扫一遍订单表（十万行量级，秒级内）；部分索引在空集合上建。
--   改 ledger_transactions 的 CHECK 与部分唯一索引要重扫该表并重建索引，期间挡写（万行量级，毫秒到秒级，同 00132）。
-- 预检：无需。
-- 失败回滚：任一步失败整笔回滚，库保持原样，换低峰重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE orders ADD COLUMN channel text NOT NULL DEFAULT 'retail';
ALTER TABLE orders ADD CONSTRAINT orders_channel_check CHECK (channel IN ('retail', 'reseller'));
-- 分销单不收券、不抵扣，只有新购与续费
ALTER TABLE orders ADD CONSTRAINT orders_reseller_shape CHECK (
  channel = 'retail'
  OR (kind IN ('new', 'renewal') AND coupon_id IS NULL AND discount_amount = 0 AND proration_credit_amount = 0));
CREATE INDEX orders_reseller_user_created_idx ON orders (user_id, created_at) WHERE channel = 'reseller';

ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_kind_check;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_kind_check CHECK (kind IN (
  'balance_topup', 'balance_adjusted', 'balance_hold', 'balance_release', 'order_paid',
  'plan_change_refund', 'late_payment_suspense', 'late_payment_applied', 'gift_card_balance',
  'commission_accrued', 'commission_settled', 'commission_paid', 'commission_to_balance',
  'commission_voided', 'commission_opening', 'late_payment_refunded', 'reseller_refund'));

DROP INDEX ledger_transactions_source_once_key;
CREATE UNIQUE INDEX ledger_transactions_source_once_key ON ledger_transactions (kind, source_type, source_id)
  WHERE source_id IS NOT NULL AND kind IN (
    'balance_topup', 'balance_hold', 'balance_release', 'order_paid', 'late_payment_suspense',
    'plan_change_refund', 'commission_settled', 'commission_paid', 'gift_card_balance',
    'commission_voided', 'commission_opening', 'late_payment_refunded', 'reseller_refund');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';
-- 不可逆的部分：已记的 reseller_refund 交易是账本证据（只追加，不能删），旧 CHECK 以 NOT VALID 加回，唯一索引照旧清单重建。
-- orders.channel 删掉后分销单看起来就是普通的余额全额付款单，金额与订阅都不变。
DROP INDEX ledger_transactions_source_once_key;
CREATE UNIQUE INDEX ledger_transactions_source_once_key ON ledger_transactions (kind, source_type, source_id)
  WHERE source_id IS NOT NULL AND kind IN (
    'balance_topup', 'balance_hold', 'balance_release', 'order_paid', 'late_payment_suspense',
    'plan_change_refund', 'commission_settled', 'commission_paid', 'gift_card_balance',
    'commission_voided', 'commission_opening', 'late_payment_refunded');
ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_kind_check;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_kind_check CHECK (kind IN (
  'balance_topup', 'balance_adjusted', 'balance_hold', 'balance_release', 'order_paid',
  'plan_change_refund', 'late_payment_suspense', 'late_payment_applied', 'gift_card_balance',
  'commission_accrued', 'commission_settled', 'commission_paid', 'commission_to_balance',
  'commission_voided', 'commission_opening', 'late_payment_refunded')) NOT VALID;

DROP INDEX orders_reseller_user_created_idx;
ALTER TABLE orders DROP CONSTRAINT orders_reseller_shape;
ALTER TABLE orders DROP CONSTRAINT orders_channel_check;
ALTER TABLE orders DROP COLUMN channel;
