-- +goose Up
-- ledger：账本新增交易类型 node_grant_refund（C2；用户 11-30 定：删节点时没到期的、用订单买的独立节点授权按剩余天数退到余额）。属 ledger 模块。
--
-- 分录：借 平台收入 / 贷 用户余额，来源是授权（source_type = 'node_grant'、source_id = 授权 id），同一条授权只退一次
-- （进 ledger_transactions_source_once_key 的清单，与 Go 的 Kind.OnePerSource 一致）。由 order 在删节点的同一事务里记。
-- 清单在 00192（C1a 的 node_purchase_refund）之上加这一种；Down 退回 00192 的清单。
-- 锁与耗时：换 ledger_transactions 的 CHECK 要重扫该表、重建部分唯一索引，期间挡写（万行量级，毫秒到秒级，同 00149）。
--   预检：SELECT count(*) FROM ledger_transactions;   -- 百万行以上时换低峰执行
--   失败回滚：任一步失败整笔回滚，库保持原样，换低峰重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_kind_check;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_kind_check CHECK (kind IN (
  'balance_topup', 'balance_adjusted', 'balance_hold', 'balance_release', 'order_paid',
  'plan_change_refund', 'late_payment_suspense', 'late_payment_applied', 'gift_card_balance',
  'commission_accrued', 'commission_settled', 'commission_paid', 'commission_to_balance',
  'commission_voided', 'commission_opening', 'late_payment_refunded', 'reseller_refund',
  'node_purchase_refund', 'node_grant_refund'));

DROP INDEX ledger_transactions_source_once_key;
CREATE UNIQUE INDEX ledger_transactions_source_once_key ON ledger_transactions (kind, source_type, source_id)
  WHERE source_id IS NOT NULL AND kind IN (
    'balance_topup', 'balance_hold', 'balance_release', 'order_paid', 'late_payment_suspense',
    'plan_change_refund', 'commission_settled', 'commission_paid', 'gift_card_balance',
    'commission_voided', 'commission_opening', 'late_payment_refunded', 'reseller_refund',
    'node_purchase_refund', 'node_grant_refund');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';
-- 不可逆的部分：已记的 node_grant_refund 交易是账本证据（只追加，不能删），旧 CHECK 以 NOT VALID 加回，唯一索引照 00192 的清单重建。
-- 库里已有 node_grant_refund 分录时，一路退到 00192 以下再 Up 会在 00192 失败（它加回的 CHECK 要校验旧行，清单里没有这一种），
-- 与 00149、00192 同属「账本分录不可逆」。
DROP INDEX ledger_transactions_source_once_key;
CREATE UNIQUE INDEX ledger_transactions_source_once_key ON ledger_transactions (kind, source_type, source_id)
  WHERE source_id IS NOT NULL AND kind IN (
    'balance_topup', 'balance_hold', 'balance_release', 'order_paid', 'late_payment_suspense',
    'plan_change_refund', 'commission_settled', 'commission_paid', 'gift_card_balance',
    'commission_voided', 'commission_opening', 'late_payment_refunded', 'reseller_refund', 'node_purchase_refund');
ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_kind_check;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_kind_check CHECK (kind IN (
  'balance_topup', 'balance_adjusted', 'balance_hold', 'balance_release', 'order_paid',
  'plan_change_refund', 'late_payment_suspense', 'late_payment_applied', 'gift_card_balance',
  'commission_accrued', 'commission_settled', 'commission_paid', 'commission_to_balance',
  'commission_voided', 'commission_opening', 'late_payment_refunded', 'reseller_refund', 'node_purchase_refund')) NOT VALID;
