-- +goose Up
-- 独立节点商品（00108 node_product_prices）的价格档同步放宽到六档，保持与套餐一致。
-- catalog 模块：订阅套餐的价格档从四档（月 / 季 / 半年 / 年）扩成六档，加 2 年付、3 年付（与 Xboard 的 two_year_price / three_year_price 对齐）。
-- 只放宽在售价形状的 CHECK；不改已有数据。周期换算（AddInterval）本来就按 interval_count 算年，不用改。
--
-- 锁与耗时：prices 换 CHECK 要整表校验一遍，要它的 ACCESS EXCLUSIVE（瞬间，价格表是千行级）。
-- 预检：SELECT count(*) FROM prices;
-- 失败回滚：一个事务，任一步失败整笔回滚，库停在上一版。
SET LOCAL lock_timeout = '5s';
ALTER TABLE prices DROP CONSTRAINT prices_offer_shape;
ALTER TABLE prices ADD CONSTRAINT prices_offer_shape CHECK (status = 'archived'
  OR (plan_kind = 'subscription'
      AND (billing_interval, interval_count) IN (('month', 1), ('month', 3), ('month', 6), ('year', 1), ('year', 2), ('year', 3)))
  OR (plan_kind = 'one_time' AND billing_interval = 'one_time' AND interval_count = 1));
ALTER TABLE node_product_prices DROP CONSTRAINT node_product_prices_tier;
ALTER TABLE node_product_prices ADD CONSTRAINT node_product_prices_tier
  CHECK ((billing_interval, interval_count) IN (('month', 1), ('month', 3), ('month', 6), ('year', 1), ('year', 2), ('year', 3)));

-- +goose Down
-- 回退到四档：在售的 2 年 / 3 年价先归档（价格表只许 active → archived 且 row_version 加一，与 prices_guard 允许的唯一改动同形），再收紧 CHECK。
SET LOCAL lock_timeout = '5s';
UPDATE prices SET status = 'archived', row_version = row_version + 1
 WHERE status = 'active' AND billing_interval = 'year' AND interval_count IN (2, 3);
ALTER TABLE prices DROP CONSTRAINT prices_offer_shape;
ALTER TABLE prices ADD CONSTRAINT prices_offer_shape CHECK (status = 'archived'
  OR (plan_kind = 'subscription'
      AND (billing_interval, interval_count) IN (('month', 1), ('month', 3), ('month', 6), ('year', 1)))
  OR (plan_kind = 'one_time' AND billing_interval = 'one_time' AND interval_count = 1));
-- 节点商品价格档：先归档在售的 2 / 3 年档（node_product_prices 允许 active → archived），再收紧约束
UPDATE node_product_prices SET status = 'archived', archived_at = now()
 WHERE status = 'active' AND billing_interval = 'year' AND interval_count IN (2, 3);
ALTER TABLE node_product_prices DROP CONSTRAINT node_product_prices_tier;
ALTER TABLE node_product_prices ADD CONSTRAINT node_product_prices_tier
  CHECK ((billing_interval, interval_count) IN (('month', 1), ('month', 3), ('month', 6), ('year', 1)));
