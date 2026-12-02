-- +goose Up
-- 访问日志「被拦截」分段（2026-11-13，用户「先做 1 和 2」）：按账号筛访问日志时，先把账号名下的令牌哈希取出来，
-- 再按 token_hash 找防御中心的拦截记录；原来 guard_events 只有按时间、范围、来源 IP 的索引，按令牌找要扫整张表（保留 30 天）。
--
-- 锁与耗时：普通 CREATE INDEX 持 SHARE 锁，期间挡事件落库（防御中心每 10 秒批量写一次，拿不到锁只是这一批晚写）。
--   2026-11-13 线上预检 SELECT count(*) FROM guard_events = 107 行、128 kB，瞬间完成，不用 CONCURRENTLY。
--   lock_timeout 5s 拿不到锁就失败，不排队。
-- 预检：SELECT count(*) FROM guard_events。到百万行级时改成 NO TRANSACTION 迁移用 CONCURRENTLY。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE INDEX guard_events_token_idx ON guard_events (token_hash, at DESC) WHERE token_hash <> '';

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX guard_events_token_idx;
