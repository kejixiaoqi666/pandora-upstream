-- +goose Up
-- subscription_fetch_log.result 的 CHECK 增加 revoked（subscription 模块，V-80）：凭据已吊销、过了宽限期后，旧链接仍被拉取。
-- 以前这类拉取记成匿名 not_found（不带凭据），查不出是谁的旧链接、从哪来；现在带上凭据与订阅落一条 revoked
-- （对外照旧回伪装 404；每个凭据、每个来源每小时最多一行，由 Go 侧采样，见 fetchlog.go 的 recordRevoked）。
-- 行形状约束 subscription_fetch_log_cred_shape 不用改：revoked 不是 not_found，所以必须带凭据与订阅，正好是我们要的。
--
-- 锁与耗时：DROP CONSTRAINT 与 ADD CONSTRAINT ... NOT VALID 拿 ACCESS EXCLUSIVE 但不扫表；VALIDATE CONSTRAINT 要扫一遍表
--   （表有 31 天保留期，行数有界）。整个迁移在一个事务里，ACCESS EXCLUSIVE 持有到 VALIDATE 结束，这段时间订阅拉取写日志会等锁；
--   lock_timeout 5s 拿不到锁就失败、不排队堵住拉取。
-- 预检：无需（新 CHECK 是旧 CHECK（00017）的超集，旧行一定满足）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscription_fetch_log DROP CONSTRAINT subscription_fetch_log_result_check;
ALTER TABLE subscription_fetch_log ADD CONSTRAINT subscription_fetch_log_result_check
  CHECK (result IN ('ok', 'expired', 'rate_limited', 'error', 'not_found', 'revoked')) NOT VALID;
ALTER TABLE subscription_fetch_log VALIDATE CONSTRAINT subscription_fetch_log_result_check;

-- +goose Down
-- 还原 00017 的 CHECK。fetch log 是只追加表（触发器挡 UPDATE/DELETE），已写入的 revoked 行改不掉也删不掉，
-- 所以旧 CHECK 以 NOT VALID 加回（只约束之后的新行），不 VALIDATE。回滚后新的 revoked 拉取不会再写（代码也要回到旧版）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscription_fetch_log DROP CONSTRAINT subscription_fetch_log_result_check;
ALTER TABLE subscription_fetch_log ADD CONSTRAINT subscription_fetch_log_result_check
  CHECK (result IN ('ok', 'expired', 'rate_limited', 'error', 'not_found')) NOT VALID;
