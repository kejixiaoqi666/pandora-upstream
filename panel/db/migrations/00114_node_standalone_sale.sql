-- +goose Up
-- 节点独立售卖与套餐归属（00114）。新建商品必须带套餐；存量商品 plan_id 保持 NULL，继续走旧商品链路，不删除、不迁移。
-- 锁与耗时：只改 nodes / node_products 的目录表结构并建小索引；锁持到提交，阻塞节点写与商品写。
-- 预检：SELECT count(*) FROM node_products WHERE plan_id IS NULL; 这些是存量遗留商品，不由本迁移强行归属。
-- 失败回滚：任一步失败整笔回滚，库保持 00113 状态，排查后重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE nodes ADD COLUMN allow_standalone_sale boolean NOT NULL DEFAULT false;
ALTER TABLE node_products ADD COLUMN plan_id uuid REFERENCES plans(id) ON DELETE RESTRICT;

DROP INDEX node_products_active_node_uidx;
CREATE UNIQUE INDEX node_products_active_plan_node_uidx
  ON node_products (plan_id, node_id) WHERE status = 'active' AND plan_id IS NOT NULL;
CREATE UNIQUE INDEX node_products_active_legacy_node_uidx ON node_products (node_id) WHERE status = 'active' AND plan_id IS NULL;
CREATE INDEX node_products_plan_idx ON node_products (plan_id, status, sort_order, created_at);

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- 有套餐商品时回退会丢失资格限制，明确拒绝。
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM node_products WHERE plan_id IS NOT NULL) THEN
  RAISE EXCEPTION '已有套餐所属商品，不能回退并丢失套餐限制';
 END IF;
END $$;
-- +goose StatementEnd
DROP INDEX node_products_active_legacy_node_uidx;
DROP INDEX node_products_plan_idx;
DROP INDEX node_products_active_plan_node_uidx;
CREATE UNIQUE INDEX node_products_active_node_uidx ON node_products (node_id) WHERE status = 'active';
ALTER TABLE node_products DROP COLUMN plan_id;
ALTER TABLE nodes DROP COLUMN allow_standalone_sale;
