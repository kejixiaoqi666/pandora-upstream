-- +goose Up
-- 账本新增交易类型 node_purchase_refund（C1a，用户 2026-11-30 定，待拍板第 65 项）：单买节点付款成功、履约时买家已持有
--   这个节点长期有效的授权（下单后被后台改成长期有效），这单什么也没开通，订单金额自动退回余额（借 平台收入 / 贷 用户余额）。
--   来源是订单、同一单只退一次：进 ledger_transactions_source_once_key 的清单，与 Go 的 Kind.OnePerSource 一致。
--
-- 锁与耗时：改 ledger_transactions 的 CHECK 与部分唯一索引要重扫该表并重建索引，期间挡住记账（与 00149 同形；
--   行数与账本交易数成正比，万到十万行量级，秒级内）。
-- 预检：SELECT count(*) FROM ledger_transactions;   -- 估耗时
-- 失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库保持原样，换低峰重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_kind_check;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_kind_check CHECK (kind IN (
  'balance_topup', 'balance_adjusted', 'balance_hold', 'balance_release', 'order_paid',
  'plan_change_refund', 'late_payment_suspense', 'late_payment_applied', 'gift_card_balance',
  'commission_accrued', 'commission_settled', 'commission_paid', 'commission_to_balance',
  'commission_voided', 'commission_opening', 'late_payment_refunded', 'reseller_refund', 'node_purchase_refund'));

DROP INDEX ledger_transactions_source_once_key;
CREATE UNIQUE INDEX ledger_transactions_source_once_key ON ledger_transactions (kind, source_type, source_id)
  WHERE source_id IS NOT NULL AND kind IN (
    'balance_topup', 'balance_hold', 'balance_release', 'order_paid', 'late_payment_suspense',
    'plan_change_refund', 'commission_settled', 'commission_paid', 'gift_card_balance',
    'commission_voided', 'commission_opening', 'late_payment_refunded', 'reseller_refund', 'node_purchase_refund');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';
-- 不可逆的部分：已记的 node_purchase_refund 交易是账本证据（只追加，不能删），旧 CHECK 以 NOT VALID 加回（同 00149 的 Down），
-- 唯一索引照 00149 的清单重建。
DROP INDEX ledger_transactions_source_once_key;
CREATE UNIQUE INDEX ledger_transactions_source_once_key ON ledger_transactions (kind, source_type, source_id)
  WHERE source_id IS NOT NULL AND kind IN (
    'balance_topup', 'balance_hold', 'balance_release', 'order_paid', 'late_payment_suspense',
    'plan_change_refund', 'commission_settled', 'commission_paid', 'gift_card_balance',
    'commission_voided', 'commission_opening', 'late_payment_refunded', 'reseller_refund');
ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_kind_check;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_kind_check CHECK (kind IN (
  'balance_topup', 'balance_adjusted', 'balance_hold', 'balance_release', 'order_paid',
  'plan_change_refund', 'late_payment_suspense', 'late_payment_applied', 'gift_card_balance',
  'commission_accrued', 'commission_settled', 'commission_paid', 'commission_to_balance',
  'commission_voided', 'commission_opening', 'late_payment_refunded', 'reseller_refund')) NOT VALID;
