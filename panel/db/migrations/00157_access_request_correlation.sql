-- 访问关联链：同一份合法 X-Request-ID 可把旧网关转发记录与 Pandora 订阅拉取日志对上。
-- 锁与耗时：同一事务内 ALTER TABLE 的排他锁持有到提交；部分索引仍需扫描旧表，期间可能阻塞读写。
-- 预检：核三表行数、长事务和低流量窗口；超时则停止，在等规模副本评估拆分索引，不放宽线上超时。
-- 失败回滚：Up 失败整笔撤销；Down 保留事件行，但丢失这三列已采集的编号，需保留时先备份。
-- +goose Up
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

ALTER TABLE subscription_fetch_log
  ADD COLUMN request_id text
    CHECK (request_id IS NULL OR request_id ~ '^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$');
CREATE INDEX subscription_fetch_log_request_idx
  ON subscription_fetch_log (request_id, fetched_at DESC)
  WHERE request_id IS NOT NULL;

ALTER TABLE guard_events
  ADD COLUMN request_id text
    CHECK (request_id IS NULL OR request_id ~ '^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$');
CREATE INDEX guard_events_request_idx
  ON guard_events (request_id, at DESC)
  WHERE request_id IS NOT NULL;

ALTER TABLE guard_gateway_history
  ADD COLUMN request_id text
    CHECK (request_id IS NULL OR request_id ~ '^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$');
CREATE INDEX guard_gateway_history_request_idx
  ON guard_gateway_history (request_id, at DESC)
  WHERE request_id IS NOT NULL;

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP INDEX IF EXISTS guard_gateway_history_request_idx;
ALTER TABLE guard_gateway_history DROP COLUMN IF EXISTS request_id;
DROP INDEX IF EXISTS guard_events_request_idx;
ALTER TABLE guard_events DROP COLUMN IF EXISTS request_id;
DROP INDEX IF EXISTS subscription_fetch_log_request_idx;
ALTER TABLE subscription_fetch_log DROP COLUMN IF EXISTS request_id;
