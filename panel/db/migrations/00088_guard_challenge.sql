-- +goose Up
-- guard：异常来源先过人机验证。设置里加网站入口的「挑战」开关（site_challenge，缺省关）；事件与小时汇总的结果多一种 challenged（这次请求被要求先过人机验证）。
--
-- 锁与耗时：两张小表，改约束与加列；表里只有运行日志，行数小。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE guard_settings ADD COLUMN site_challenge boolean NOT NULL DEFAULT false;

ALTER TABLE guard_events DROP CONSTRAINT guard_events_verdict_check;
ALTER TABLE guard_events ADD CONSTRAINT guard_events_verdict_check
  CHECK (verdict IN ('would_block', 'blocked', 'observe', 'would_honeypot', 'honeypot', 'challenged'));

ALTER TABLE guard_hourly DROP CONSTRAINT guard_hourly_verdict_check;
ALTER TABLE guard_hourly ADD CONSTRAINT guard_hourly_verdict_check
  CHECK (verdict IN ('pass', 'would_block', 'blocked', 'observe', 'would_honeypot', 'honeypot', 'challenged'));

-- +goose Down
DELETE FROM guard_events WHERE verdict = 'challenged';
DELETE FROM guard_hourly WHERE verdict = 'challenged';
ALTER TABLE guard_hourly DROP CONSTRAINT guard_hourly_verdict_check;
ALTER TABLE guard_hourly ADD CONSTRAINT guard_hourly_verdict_check
  CHECK (verdict IN ('pass', 'would_block', 'blocked', 'observe', 'would_honeypot', 'honeypot'));
ALTER TABLE guard_events DROP CONSTRAINT guard_events_verdict_check;
ALTER TABLE guard_events ADD CONSTRAINT guard_events_verdict_check
  CHECK (verdict IN ('would_block', 'blocked', 'observe', 'would_honeypot', 'honeypot'));
ALTER TABLE guard_settings DROP COLUMN site_challenge;
