-- +goose Up
-- 节点防御规则：管理员手工建的 L5（长期封禁）可以设为永久（xiaobai 12-19 定，外部 PR #254 重做）。属 security 模块。
--   permanent = true 的规则在面板上不到期：expires_at 记 9999-12-31（保持 NOT NULL，现有「expires_at > now」的查询照常命中），
--   ttl_seconds 记 L5 上限 30 天。节点端不变：规则包里每条仍最长 30 天（defrules.MaxTTL），面板每 6 小时重签时续满；
--   面板停了，节点上的永久规则最多 30 天后自行放行。只有 L5 能永久（CHECK）。
--
-- 锁与耗时：加列带常量缺省值，PG 11+ 只改目录不重写表；CHECK 与回填各扫一遍全表（规则历史永久保留，行数随时间涨），
--   期间持有 ACCESS EXCLUSIVE（规则读写会排队等），按每秒百万行级的顺序扫描估计在一秒内；statement_timeout 兜底，超时整个迁移回滚。
-- 预检：SELECT count(*) FROM node_defense_rules;（量过百万行先在库副本上量 Up 耗时）
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
-- 回填：Down 只删列、保留 9999 年的到期值（旧程序照样把它当一条很远才到期的 L5 生效），所以再 Up 时按这个到期值把标记补回来，
--   往返不丢永久标记。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE node_defense_rules
  ADD COLUMN permanent boolean NOT NULL DEFAULT false,
  ADD CONSTRAINT node_defense_rules_permanent_l5 CHECK (NOT permanent OR level = 5);

UPDATE node_defense_rules SET permanent = true WHERE level = 5 AND expires_at >= '9999-12-31T00:00:00Z';

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE node_defense_rules DROP CONSTRAINT node_defense_rules_permanent_l5, DROP COLUMN permanent;
