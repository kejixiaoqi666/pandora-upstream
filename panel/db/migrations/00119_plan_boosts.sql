-- +goose Up
-- 流量加油包（00119）：订阅套餐自带若干档「流量大小 + 价格」，用户买了以后立即加到本期可用流量上，本期结束作废
-- （复用 quota_balances.bonus_value，周期滚动时清零）。
--   1. plan_boosts：每个套餐的档位，(plan_id, traffic_bytes) 唯一。档位整体替换式写入，订单行自己快照流量与金额，所以不被订单引用。
--   2. orders.kind 加 boost；boost 必须指向一份订阅；同一份同时只许一张未完结的加油包单；不收券、不打折（同流量重置单）。
--   3. order_items.boost_bytes：加油包单快照买下的流量字节数，其余订单行为空。
-- 锁与耗时：新表；orders 换三个 CHECK 要全表校验一遍存量行，订单表是百万行以内量级，持锁时间以秒计，lock_timeout 5s，
-- 失败（有人长事务占着 orders）直接报错回滚，错开写入高峰重试。加一个可空列与新索引同理。
-- 预检：无。失败回滚：整笔回滚，库保持 00118 状态。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

CREATE TABLE plan_boosts (
  id            uuid PRIMARY KEY DEFAULT uuidv7(),
  plan_id       uuid NOT NULL REFERENCES plans(id),
  traffic_bytes bigint NOT NULL CHECK (traffic_bytes > 0),
  price         numeric(20,2) NOT NULL CHECK (price > 0),
  sort          int NOT NULL DEFAULT 0,
  created_at    timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT plan_boosts_plan_bytes_key UNIQUE (plan_id, traffic_bytes)
);

ALTER TABLE orders DROP CONSTRAINT orders_kind_check;
ALTER TABLE orders ADD CONSTRAINT orders_kind_check
  CHECK (kind IN ('new', 'renewal', 'topup', 'upgrade', 'traffic_reset', 'stack', 'node', 'boost'));

ALTER TABLE orders DROP CONSTRAINT orders_target_subscription;
ALTER TABLE orders ADD CONSTRAINT orders_target_subscription
  CHECK (kind NOT IN ('renewal', 'upgrade', 'traffic_reset', 'stack', 'boost') OR subscription_id IS NOT NULL);

CREATE UNIQUE INDEX orders_one_open_boost ON orders (subscription_id)
  WHERE kind = 'boost' AND status IN ('pending_payment', 'paid');

ALTER TABLE orders ADD CONSTRAINT orders_boost_no_discount
  CHECK (kind <> 'boost' OR (discount_amount = 0 AND coupon_id IS NULL));

ALTER TABLE order_items ADD COLUMN boost_bytes bigint CHECK (boost_bytes IS NULL OR boost_bytes > 0);

-- +goose Down
-- 为什么有数据就拒绝回退（P3.4 补注释）：上一版的 orders_kind_check 不认 kind = boost，order_items 也没有 boost_bytes 列；
-- 订单不许删、种类不能改，加油包订单放不回旧结构，所以有这类订单就不可逆，DO 块明确拒绝。
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM orders WHERE kind = 'boost') THEN
    RAISE EXCEPTION '库里有流量加油包订单（kind = boost），上一版结构放不下（订单不许删），不能回退';
  END IF;
END $$;
-- +goose StatementEnd
SET LOCAL lock_timeout = '5s';
ALTER TABLE order_items DROP COLUMN boost_bytes;
ALTER TABLE orders DROP CONSTRAINT orders_boost_no_discount;
DROP INDEX orders_one_open_boost;
ALTER TABLE orders DROP CONSTRAINT orders_target_subscription;
ALTER TABLE orders ADD CONSTRAINT orders_target_subscription
  CHECK (kind NOT IN ('renewal', 'upgrade', 'traffic_reset', 'stack') OR subscription_id IS NOT NULL);
ALTER TABLE orders DROP CONSTRAINT orders_kind_check;
ALTER TABLE orders ADD CONSTRAINT orders_kind_check
  CHECK (kind IN ('new', 'renewal', 'topup', 'upgrade', 'traffic_reset', 'stack', 'node'));
DROP TABLE plan_boosts;
