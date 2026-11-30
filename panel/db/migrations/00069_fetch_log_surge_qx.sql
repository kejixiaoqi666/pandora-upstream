-- +goose Up
-- subscription_fetch_log.format 的 CHECK 放宽到新增的两种订阅格式 surge、quantumultx（subscription 模块，render.FormatSurge /
-- render.FormatQuantumultX）。不放宽的话，Surge 与 Quantumult X 每次拉取写拉取日志都会撞 CHECK。
--
-- 锁与耗时：DROP CONSTRAINT 与 ADD CONSTRAINT ... NOT VALID 拿 ACCESS EXCLUSIVE 但不扫表；VALIDATE CONSTRAINT 要扫一遍表
--   （表有保留期清理，行数有界）。整个迁移在一个事务里，所以 ACCESS EXCLUSIVE 一直持有到 VALIDATE 结束，这段时间订阅拉取写日志会等锁；
--   lock_timeout 5s 拿不到锁就失败、不排队堵住拉取。
-- 预检：无需（新 CHECK 是旧 CHECK（00039）的超集，旧行一定满足）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscription_fetch_log DROP CONSTRAINT subscription_fetch_log_format_check;
ALTER TABLE subscription_fetch_log ADD CONSTRAINT subscription_fetch_log_format_check
  CHECK (format IS NULL OR format IN ('clash', 'clash-premium', 'stash', 'singbox', 'uri', 'shadowrocket', 'loon', 'surfboard', 'sip008', 'surge', 'quantumultx')) NOT VALID;
ALTER TABLE subscription_fetch_log VALIDATE CONSTRAINT subscription_fetch_log_format_check;

-- +goose Down
-- 还原 00039 的 CHECK。fetch log 是只追加表（触发器挡 UPDATE/DELETE），已写入的 surge / quantumultx 行改不掉也删不掉，
-- 所以旧 CHECK 以 NOT VALID 加回（只约束之后的新行），不 VALIDATE。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscription_fetch_log DROP CONSTRAINT subscription_fetch_log_format_check;
ALTER TABLE subscription_fetch_log ADD CONSTRAINT subscription_fetch_log_format_check
  CHECK (format IS NULL OR format IN ('clash', 'clash-premium', 'stash', 'singbox', 'uri', 'shadowrocket', 'loon', 'surfboard', 'sip008')) NOT VALID;
