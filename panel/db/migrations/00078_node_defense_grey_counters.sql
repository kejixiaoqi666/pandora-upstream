-- +goose Up
-- node 模块：节点上报灰名单命中计数（docs/node-defense/DESIGN.md §9，特性 DEF-602 / DEF-701）。
-- grey_applied 是灰名单命中后真的抬了来源分数的次数，would_grey 是灰名单策略在 monitor 时「本来会降级」的次数；
-- 都是节点自本次启动以来的累计值，每次上报整行覆盖。
--
-- 锁与耗时：每台服务器一行，加两个带常量缺省值的列，瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE node_defense_status
  ADD COLUMN grey_applied bigint NOT NULL DEFAULT 0,
  ADD COLUMN would_grey   bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE node_defense_status
  DROP COLUMN would_grey,
  DROP COLUMN grey_applied;
