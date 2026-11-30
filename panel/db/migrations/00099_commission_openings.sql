-- +goose Up
-- commission 模块：迁入账号的「期初可提现佣金」（V-79，用户 2026-11-05 定：旧站邀请佣金与余额分开，佣金仍可提现）。
-- 旧站的佣金余额没有对应的面板订单，没法造出合法的 commission_entries（条目必须挂订单与计提流水）。
-- 所以另起一张只追加的表记「期初佣金」：每人每个来源最多一行（id 即账本交易的来源 id），可用佣金口径相应加上它的合计；
-- 账本里新增交易类型 commission_opening：借 用户余额 / 贷 可提现佣金（迁入时这笔钱先被并进了余额，这里把它搬回佣金科目）。
-- 同来源只记一笔，进 ledger_transactions_source_once_key 的清单（与 Go 的 Kind.OnePerSource 一致）。
--
-- 锁与耗时：改 ledger_transactions 的 CHECK 与部分唯一索引要重扫该表并重建索引，期间挡写；账本表是万行量级，毫秒到秒级，
-- 按 lock_timeout 5s 拿锁，失败整笔回滚。新表只建表、挂触发器。
-- 预检：无需。
-- 失败回滚：任一步失败整笔回滚，库保持原样，换低峰重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_kind_check;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_kind_check CHECK (kind IN (
  'balance_topup', 'balance_adjusted', 'balance_hold', 'balance_release', 'order_paid',
  'plan_change_refund', 'late_payment_suspense', 'late_payment_applied', 'gift_card_balance',
  'commission_accrued', 'commission_settled', 'commission_paid', 'commission_to_balance',
  'commission_voided', 'commission_opening'));

DROP INDEX ledger_transactions_source_once_key;
CREATE UNIQUE INDEX ledger_transactions_source_once_key ON ledger_transactions (kind, source_type, source_id)
  WHERE source_id IS NOT NULL AND kind IN (
    'balance_topup', 'balance_hold', 'balance_release', 'order_paid', 'late_payment_suspense',
    'plan_change_refund', 'commission_settled', 'commission_paid', 'gift_card_balance',
    'commission_voided', 'commission_opening');

CREATE TABLE commission_openings (
  -- 与账本 commission_opening 交易的来源 id 相同（source_type = 'commission_opening'）
  id            uuid PRIMARY KEY,
  user_id       uuid NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  amount        numeric(20,2) NOT NULL CHECK (amount > 0),
  -- 目前只有旧系统一个来源；以后加来源要同时改 Go 的常量
  source        text NOT NULL CHECK (source IN ('xboard')),
  ledger_txn_id uuid NOT NULL REFERENCES ledger_transactions(id) ON DELETE RESTRICT,
  created_at    timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT commission_openings_ledger_txn_key UNIQUE (ledger_txn_id),
  -- 同一人同一来源只迁一次（重跑、并发的第二次撞这里）
  CONSTRAINT commission_openings_user_source_key UNIQUE (user_id, source)
);

CREATE TRIGGER commission_openings_append_only
  BEFORE UPDATE OR DELETE OR TRUNCATE ON commission_openings
  FOR EACH STATEMENT EXECUTE FUNCTION deny_mutation();

-- +goose Down
-- 已经记过 commission_opening 交易的库不可逆回滚：账本只追加，重建旧 CHECK 会因存量行失败，需先人工处理（冲回并确认）。
SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS commission_openings;

DROP INDEX ledger_transactions_source_once_key;
CREATE UNIQUE INDEX ledger_transactions_source_once_key ON ledger_transactions (kind, source_type, source_id)
  WHERE source_id IS NOT NULL AND kind IN (
    'balance_topup', 'balance_hold', 'balance_release', 'order_paid', 'late_payment_suspense',
    'plan_change_refund', 'commission_settled', 'commission_paid', 'gift_card_balance',
    'commission_voided');

ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_kind_check;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_kind_check CHECK (kind IN (
  'balance_topup', 'balance_adjusted', 'balance_hold', 'balance_release', 'order_paid',
  'plan_change_refund', 'late_payment_suspense', 'late_payment_applied', 'gift_card_balance',
  'commission_accrued', 'commission_settled', 'commission_paid', 'commission_to_balance',
  'commission_voided'));
