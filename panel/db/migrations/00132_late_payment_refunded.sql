-- +goose Up
-- payment：挂账案加第二种收口「渠道已原路退款」（用户 2026-11-10 定）。迟到付款挂账之后，用户可能向支付渠道投诉并已原路退回，
-- 这笔钱不能再转入余额（否则退两次）：状态 refunded，写一笔冲销分录（借 迟到付款挂账 / 贷 渠道现金，手续费加收部分一并冲回），
-- 账本新增交易类型 late_payment_refunded，同一笔收款只记一次（进 ledger_transactions_source_once_key 的清单，与 Go 的 Kind.OnePerSource 一致）。
--
-- 锁与耗时：改 ledger_transactions 的 CHECK 与部分唯一索引要重扫该表并重建索引，期间挡写；账本表是万行量级，毫秒到秒级，
-- 按 lock_timeout 5s 拿锁，失败整笔回滚。late_payment_cases 是少数行的小表，加列、换 CHECK 瞬间完成。
-- 预检：无需。
-- 失败回滚：任一步失败整笔回滚，库保持原样，换低峰重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_kind_check;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_kind_check CHECK (kind IN (
  'balance_topup', 'balance_adjusted', 'balance_hold', 'balance_release', 'order_paid',
  'plan_change_refund', 'late_payment_suspense', 'late_payment_applied', 'gift_card_balance',
  'commission_accrued', 'commission_settled', 'commission_paid', 'commission_to_balance',
  'commission_voided', 'commission_opening', 'late_payment_refunded'));

DROP INDEX ledger_transactions_source_once_key;
CREATE UNIQUE INDEX ledger_transactions_source_once_key ON ledger_transactions (kind, source_type, source_id)
  WHERE source_id IS NOT NULL AND kind IN (
    'balance_topup', 'balance_hold', 'balance_release', 'order_paid', 'late_payment_suspense',
    'plan_change_refund', 'commission_settled', 'commission_paid', 'gift_card_balance',
    'commission_voided', 'commission_opening', 'late_payment_refunded');

ALTER TABLE late_payment_cases ADD COLUMN refund_txn_id uuid;
ALTER TABLE late_payment_cases ADD CONSTRAINT late_payment_cases_refund_txn_key UNIQUE (refund_txn_id);
ALTER TABLE late_payment_cases ADD CONSTRAINT late_payment_cases_refund_txn_fk FOREIGN KEY (refund_txn_id)
  REFERENCES ledger_transactions (id) ON DELETE RESTRICT;

ALTER TABLE late_payment_cases DROP CONSTRAINT late_payment_cases_status_check;
ALTER TABLE late_payment_cases ADD CONSTRAINT late_payment_cases_status_check
  CHECK (status IN ('suspense', 'applied', 'refunded'));

ALTER TABLE late_payment_cases DROP CONSTRAINT late_payment_cases_resolution;
ALTER TABLE late_payment_cases ADD CONSTRAINT late_payment_cases_resolution CHECK (
  (status = 'suspense' AND applied_txn_id IS NULL AND refund_txn_id IS NULL AND resolved_at IS NULL AND resolution_reason IS NULL)
  OR (status = 'applied' AND applied_txn_id IS NOT NULL AND refund_txn_id IS NULL AND resolved_at IS NOT NULL
      AND char_length(btrim(resolution_reason)) >= 5)
  OR (status = 'refunded' AND applied_txn_id IS NULL AND refund_txn_id IS NOT NULL AND resolved_at IS NOT NULL
      AND char_length(btrim(resolution_reason)) >= 5)
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

-- 已有 refunded 案或 late_payment_refunded 交易时退不回去：账本只追加、挂账表不能删行，退回旧 CHECK 会因存量行失败，
-- 要退先人工核对这些案（渠道退款已发生的事实不能抹掉）。
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM late_payment_cases WHERE status = 'refunded')
     OR EXISTS (SELECT 1 FROM ledger_transactions WHERE kind = 'late_payment_refunded') THEN
    RAISE EXCEPTION '已有渠道已原路退款的挂账案或 late_payment_refunded 交易，不能退回本迁移之前的版本：先人工核对再决定怎么退';
  END IF;
END
$$;
-- +goose StatementEnd

ALTER TABLE late_payment_cases DROP CONSTRAINT late_payment_cases_resolution;
ALTER TABLE late_payment_cases ADD CONSTRAINT late_payment_cases_resolution CHECK (
  (status = 'suspense' AND applied_txn_id IS NULL AND resolved_at IS NULL AND resolution_reason IS NULL)
  OR (status = 'applied' AND applied_txn_id IS NOT NULL AND resolved_at IS NOT NULL
      AND char_length(btrim(resolution_reason)) >= 5)
);
ALTER TABLE late_payment_cases DROP CONSTRAINT late_payment_cases_status_check;
ALTER TABLE late_payment_cases ADD CONSTRAINT late_payment_cases_status_check
  CHECK (status IN ('suspense', 'applied'));
ALTER TABLE late_payment_cases DROP CONSTRAINT late_payment_cases_refund_txn_fk;
ALTER TABLE late_payment_cases DROP CONSTRAINT late_payment_cases_refund_txn_key;
ALTER TABLE late_payment_cases DROP COLUMN refund_txn_id;

DROP INDEX ledger_transactions_source_once_key;
CREATE UNIQUE INDEX ledger_transactions_source_once_key ON ledger_transactions (kind, source_type, source_id)
  WHERE source_id IS NOT NULL AND kind IN (
    'balance_topup', 'balance_hold', 'balance_release', 'order_paid', 'late_payment_suspense',
    'plan_change_refund', 'commission_settled', 'commission_paid', 'gift_card_balance',
    'commission_voided', 'commission_opening');

ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_kind_check;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_kind_check CHECK (kind IN (
  'balance_topup', 'balance_adjusted', 'balance_hold', 'balance_release', 'order_paid',
  'plan_change_refund', 'late_payment_suspense', 'late_payment_applied', 'gift_card_balance',
  'commission_accrued', 'commission_settled', 'commission_paid', 'commission_to_balance',
  'commission_voided', 'commission_opening'));
