-- +goose Up
-- 运维请求标记（2026-11-10，用户定「我们 agent 的操作和用户的操作得分开」）：
--   带对了运维令牌（X-Pandora-Ops，令牌只在 secrets.env）的请求在中间件里打上标记，
--   订阅拉取日志与审计照常记，但多一列 ops = true；溯源、风控、团伙、境外注册、门户「近 24 小时来源数」等统计不算这些行，
--   后台日志页能看到并显示「运维」标签。历史行不回头改标（缺省 false）。
--
-- 锁与耗时：两张表都是 ADD COLUMN ... NOT NULL DEFAULT false（常量缺省，PG 11+ 只改目录、不重写表），
--   要 ACCESS EXCLUSIVE 锁但瞬间完成；拉取日志每秒有写入，lock_timeout 5 秒拿不到锁就失败，不排队堵住写。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE subscription_fetch_log ADD COLUMN ops boolean NOT NULL DEFAULT false;
ALTER TABLE audit_events ADD COLUMN ops boolean NOT NULL DEFAULT false;

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- 回滚丢掉「哪些行是运维」的标记，行本身都留着（之后的统计会把它们当成用户的）
ALTER TABLE audit_events DROP COLUMN ops;
ALTER TABLE subscription_fetch_log DROP COLUMN ops;
