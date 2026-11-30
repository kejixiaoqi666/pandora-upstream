-- +goose Up
-- subscription_fetch_log.format 的 CHECK 放宽一个取值 'doh'（subscription 模块，service.FetchViaDoH）：
-- 私有 DoH 与订阅拉取共用认证与失败留痕，DoH 的认证失败行写 format='doh'，和拉取的失败行（format 为空）区分开。
--
-- 锁与耗时：DROP CONSTRAINT 与 ADD CONSTRAINT ... NOT VALID 拿 ACCESS EXCLUSIVE 但不扫表；VALIDATE CONSTRAINT 扫一遍表
--   （表有 31 天保留期清理，行数有界）。整个迁移一个事务，锁持有到 VALIDATE 结束，期间拉取写日志会等锁；
--   lock_timeout 5s 拿不到锁就失败、不排队堵住拉取。
-- 预检：无需（新 CHECK 是 00069 的超集，旧行一定满足）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscription_fetch_log DROP CONSTRAINT subscription_fetch_log_format_check;
ALTER TABLE subscription_fetch_log ADD CONSTRAINT subscription_fetch_log_format_check
  CHECK (format IS NULL OR format IN ('clash', 'clash-premium', 'stash', 'singbox', 'uri', 'shadowrocket', 'loon', 'surfboard', 'sip008', 'surge', 'quantumultx', 'doh')) NOT VALID;
ALTER TABLE subscription_fetch_log VALIDATE CONSTRAINT subscription_fetch_log_format_check;

-- +goose Down
-- 还原 00069 的 CHECK。拉取日志是只追加表（触发器挡 UPDATE/DELETE），已写入的 'doh' 行改不掉也删不掉，
-- 所以旧 CHECK 以 NOT VALID 加回（只约束之后的新行），不 VALIDATE。回滚程序前先回滚本迁移，否则旧程序不受影响（它不写 'doh'）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscription_fetch_log DROP CONSTRAINT subscription_fetch_log_format_check;
ALTER TABLE subscription_fetch_log ADD CONSTRAINT subscription_fetch_log_format_check
  CHECK (format IS NULL OR format IN ('clash', 'clash-premium', 'stash', 'singbox', 'uri', 'shadowrocket', 'loon', 'surfboard', 'sip008', 'surge', 'quantumultx')) NOT VALID;
