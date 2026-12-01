-- +goose Up
-- 链式组选路由组（2026-12-01 用户定）：开关打开时，入口节点上命中该路由组规则的流量走路由组的出站，
-- 没命中的照旧去落地；关掉即回原链式。删路由组时引用置空（开关留着也不生效）。
--
-- 锁与耗时：chain_groups 上 ACCESS EXCLUSIVE（加列只改目录；带常量缺省的 NOT NULL 列 PG11 起不重写表），
--   外键校验扫 chain_groups（每个入口一行，几十行级），route_groups 上 SHARE ROW EXCLUSIVE。
--   lock_timeout 5s 拿不到锁就失败、不排队堵住下发。
-- 预检：无需（新列全空 / 缺省 false）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
-- Down：删两列，已选的路由组与开关丢失（入口回到原链式）。
SET LOCAL lock_timeout = '5s';

ALTER TABLE chain_groups
  ADD COLUMN route_group_id uuid REFERENCES route_groups(id) ON DELETE SET NULL,
  ADD COLUMN route_enabled boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE chain_groups DROP COLUMN route_enabled, DROP COLUMN route_group_id;
