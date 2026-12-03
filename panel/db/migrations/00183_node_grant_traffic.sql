-- +goose Up
-- 独立节点单独计流量（用户 2026-12-02 定「给独立节点套餐单独做流量计费吧有套餐就能买，100G的」「按照购买日清零」「都按100G起算」）：
--   1. node_products.traffic_bytes：这个商品每月给多少流量（字节）；NULL = 不限。后台可填，新建默认 100G（service 给默认值）。
--   2. node_grants 加流量三列：traffic_limit 每月限额（NULL = 不限，管理员手工授权与老数据默认不限）、traffic_used 本期已用、
--      traffic_anchor 计流量的锚点（购买时刻，每月按锚点 + n 个月清零）、traffic_period_end 本期结束（周期任务到点清零并推到下一期）。
--      独立节点的流量记在授权上，不再扣所绑套餐的配额；用完只停这个节点。
--   3. 数据：在售商品都设 100G；已购（来源 order）的有效授权按 100G、锚点取原购买时刻（created_at），本期已用从上线起记 0；
--      traffic_period_end 先填上线时刻，周期任务第一轮按锚点算出真正的下一个清零日（周期计算只在 Go 里做）。
--
-- 锁与耗时：两张表各 ACCESS EXCLUSIVE（加可空列与带常量缺省值的列只改目录），回填只涉及几十行。lock_timeout 5s 拿不到锁就失败。
-- 预检：无需。
-- 失败回滚：单个事务，失败即全部回滚，重跑即可。
-- Down：删列；各授权的已用流量与限额丢失（恢复为流量记在套餐上），商品的流量设置丢失。
SET LOCAL lock_timeout = '5s';

ALTER TABLE node_products
  ADD COLUMN traffic_bytes bigint CHECK (traffic_bytes > 0);

ALTER TABLE node_grants
  ADD COLUMN traffic_limit      bigint CHECK (traffic_limit > 0),
  ADD COLUMN traffic_used       bigint NOT NULL DEFAULT 0 CHECK (traffic_used >= 0),
  ADD COLUMN traffic_anchor     timestamptz,
  ADD COLUMN traffic_period_end timestamptz,
  ADD CONSTRAINT node_grants_traffic_shape CHECK (
    (traffic_limit IS NULL) = (traffic_anchor IS NULL) AND (traffic_anchor IS NULL) = (traffic_period_end IS NULL));

CREATE INDEX node_grants_traffic_due_idx ON node_grants (traffic_period_end)
  WHERE status = 'active' AND traffic_period_end IS NOT NULL;

UPDATE node_products SET traffic_bytes = 107374182400, updated_at = now() WHERE status = 'active';

UPDATE node_grants g
   SET traffic_limit = 107374182400, traffic_used = 0, traffic_anchor = g.created_at, traffic_period_end = now(), updated_at = now()
 WHERE g.status = 'active' AND g.source = 'order';

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX node_grants_traffic_due_idx;
ALTER TABLE node_grants
  DROP CONSTRAINT node_grants_traffic_shape,
  DROP COLUMN traffic_limit,
  DROP COLUMN traffic_used,
  DROP COLUMN traffic_anchor,
  DROP COLUMN traffic_period_end;
ALTER TABLE node_products DROP COLUMN traffic_bytes;
