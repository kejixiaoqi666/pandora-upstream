-- +goose Up
-- 套餐版本的连接数上限（pdnd 批 2a）：每个用户在一个节点上同时打开的上游连接数（TCP 连接与 UDP 会话合计），
-- 随名单下发给节点（User.conn_limit），节点超限拒绝新连接。空 = 不限。与设备数一样属版本用量，发布后冻结。
--
-- 锁与耗时：加可空列、不带缺省值，只改目录、不重写表；CHECK 只看新列（全空）。版本冻结触发器是行级的，加列不触发。
--   lock_timeout 5s 拿不到锁就失败、不排队堵住套餐保存。
-- 预检：无需（新的可空列）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
-- Down：删列，已填的连接数上限丢失（节点回到不限）。
SET LOCAL lock_timeout = '5s';

ALTER TABLE plan_versions ADD COLUMN max_conns int CHECK (max_conns IS NULL OR max_conns > 0);

-- +goose Down
ALTER TABLE plan_versions DROP COLUMN max_conns;
