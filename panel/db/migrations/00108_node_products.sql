-- +goose Up
-- node 模块 + order 模块：独立节点商品与购买（V-84 二期）。用户在门户买一个节点，付款后节点加进他自己的订阅线路
-- （落到 00107 的 node_grants，来源 order）；不能赠送，不自动退款。
--   1. node_products：一个商品 = 一个节点（同一个节点同时只有一个在售商品）；可单独关新购、关续费；下架（archived）后不能再买，已购的授权不受影响。
--   2. node_product_prices：价格档只许 月 / 季 / 半年 / 年 四档，只追加：改价 = 归档旧档、新建一档，订单行指向下单时那一档。
--   3. orders.kind 增加 'node'（节点购买；不挂订阅、不用优惠券）。
--   4. order_items 增加 node_product_id、node_price_id；套餐订单行与节点订单行二选一（CHECK），plan_id 放开为可空。
--
-- 锁与耗时（一个事务，锁持到提交）：orders、order_items 换 CHECK 要整表校验一遍，要它们的 ACCESS EXCLUSIVE，挡住下单与结算；
--   订单表按万级估算，校验瞬间完成。新表是空表。
-- 预检：SELECT count(*) FROM orders; SELECT count(*) FROM order_items WHERE plan_id IS NULL;   -- 后者应为 0
-- 失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库停在上一版，排查后重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

CREATE TABLE node_products (
  id                 uuid PRIMARY KEY DEFAULT uuidv7(),
  node_id            uuid NOT NULL REFERENCES nodes(id),
  name               text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 120),
  description        text NOT NULL DEFAULT '' CHECK (char_length(description) <= 1000),
  status             text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'archived')),
  allow_new_purchase boolean NOT NULL DEFAULT true,
  allow_renewal      boolean NOT NULL DEFAULT true,
  sort_order         int NOT NULL DEFAULT 0,
  row_version        bigint NOT NULL DEFAULT 1,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX node_products_active_node_uidx ON node_products (node_id) WHERE status = 'active';
CREATE INDEX node_products_node_idx ON node_products (node_id);

CREATE TABLE node_product_prices (
  id               uuid PRIMARY KEY DEFAULT uuidv7(),
  product_id       uuid NOT NULL REFERENCES node_products(id),
  billing_interval text NOT NULL,
  interval_count   int NOT NULL,
  unit_amount      numeric(20,2) NOT NULL CHECK (unit_amount > 0),
  status           text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'archived')),
  created_at       timestamptz NOT NULL DEFAULT now(),
  archived_at      timestamptz,
  CONSTRAINT node_product_prices_tier CHECK ((billing_interval, interval_count) IN (('month', 1), ('month', 3), ('month', 6), ('year', 1))),
  CONSTRAINT node_product_prices_archived_shape CHECK ((status = 'archived') = (archived_at IS NOT NULL))
);
CREATE UNIQUE INDEX node_product_prices_active_uidx ON node_product_prices (product_id, billing_interval, interval_count) WHERE status = 'active';
CREATE INDEX node_product_prices_product_idx ON node_product_prices (product_id);

ALTER TABLE orders DROP CONSTRAINT orders_kind_check;
ALTER TABLE orders ADD CONSTRAINT orders_kind_check
  CHECK (kind IN ('new', 'renewal', 'topup', 'upgrade', 'traffic_reset', 'stack', 'node'));

ALTER TABLE order_items
  ADD COLUMN node_product_id uuid REFERENCES node_products(id),
  ADD COLUMN node_price_id   uuid REFERENCES node_product_prices(id);
ALTER TABLE order_items DROP CONSTRAINT order_items_target;
ALTER TABLE order_items ALTER COLUMN plan_id DROP NOT NULL;
-- 订单行只插不改（语句级 deny_mutation），换 CHECK 只校验存量。
-- 套餐行：同 00052（买套餐指向价格档与周期；流量重置没有价格档与周期）。节点行：指向节点商品与价格档，带周期快照，没有套餐。
ALTER TABLE order_items ADD CONSTRAINT order_items_target CHECK (
  (node_product_id IS NULL AND node_price_id IS NULL
    AND plan_id IS NOT NULL AND plan_version_id IS NOT NULL AND snapshot_plan_version IS NOT NULL
    AND ((price_id IS NOT NULL AND snapshot_interval IS NOT NULL AND snapshot_interval_count IS NOT NULL)
      OR (price_id IS NULL AND snapshot_interval IS NULL AND snapshot_interval_count IS NULL)))
  OR
  (node_product_id IS NOT NULL AND node_price_id IS NOT NULL
    AND plan_id IS NULL AND plan_version_id IS NULL AND price_id IS NULL AND snapshot_plan_version IS NULL
    AND snapshot_interval IS NOT NULL AND snapshot_interval_count IS NOT NULL)
);
CREATE INDEX order_items_node_product_idx ON order_items (node_product_id) WHERE node_product_id IS NOT NULL;

-- +goose Down
-- 为什么有数据就拒绝回退（P3.4 补注释）：上一版的 orders_kind_check 不认 kind = node，order_items_target 也要求 plan_id 非空；
-- 订单与订单行不许删（只追加 / 禁删），既删不掉也改不成别的种类，所以有节点购买单就不可逆，DO 块明确拒绝。
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM orders WHERE kind = 'node') THEN
    RAISE EXCEPTION '库里有节点购买单（kind = node），上一版结构放不下（订单不许删），不能回退';
  END IF;
END $$;
-- +goose StatementEnd
DROP INDEX order_items_node_product_idx;
ALTER TABLE order_items DROP CONSTRAINT order_items_target;
ALTER TABLE order_items ADD CONSTRAINT order_items_target CHECK (
  plan_id IS NOT NULL AND plan_version_id IS NOT NULL AND snapshot_plan_version IS NOT NULL
  AND ((price_id IS NOT NULL AND snapshot_interval IS NOT NULL AND snapshot_interval_count IS NOT NULL)
    OR (price_id IS NULL AND snapshot_interval IS NULL AND snapshot_interval_count IS NULL))
);
ALTER TABLE order_items ALTER COLUMN plan_id SET NOT NULL;
ALTER TABLE order_items DROP COLUMN node_product_id, DROP COLUMN node_price_id;
ALTER TABLE orders DROP CONSTRAINT orders_kind_check;
ALTER TABLE orders ADD CONSTRAINT orders_kind_check
  CHECK (kind IN ('new', 'renewal', 'topup', 'upgrade', 'traffic_reset', 'stack'));
DROP TABLE node_product_prices;
DROP TABLE node_products;
