-- +goose Up
-- 节点防御规则：L5（长期封禁）可以设为永久（管理员手工建）。
--   permanent = true 的规则在面板上不到期：expires_at 记为 9999-12-31（保持 NOT NULL，现有「expires_at > now」的查询照常命中），
--   ttl_seconds 记为 L5 上限 30 天（节点包里每条规则仍按最长 30 天下发，面板每 6 小时重签会把剩余时间续满）。
--   节点端不变（I6 在节点侧仍成立）：面板停了，节点上的永久规则最多 30 天后自行放行。只有 L5 能永久，L4 仍最长 24 小时。
-- 属主：node_defense_rules 归 security。
--
-- 锁与耗时：加一列带常量缺省值（PG 11+ 只改目录不重写表）；同一语句的 CHECK 按缺省值校验已有行，表是千行级，毫秒内。
-- 预检：SELECT count(*) FROM node_defense_rules。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
-- 回退旧程序：旧程序不认识 permanent，会把永久规则当成 9999 年到期的普通 L5（仍生效，界面显示远期到期时间）；
--   要回到旧语义就先撤销永久规则再执行 Down。
SET LOCAL lock_timeout = '5s';

ALTER TABLE node_defense_rules
  ADD COLUMN permanent boolean NOT NULL DEFAULT false,
  ADD CONSTRAINT node_defense_rules_permanent_l5 CHECK (NOT permanent OR level = 5);

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE node_defense_rules DROP CONSTRAINT node_defense_rules_permanent_l5, DROP COLUMN permanent;
