-- +goose Up
-- 订阅导入限时（防泄露）：后台开了 subscription.import_guard 后，第三方客户端只能在「导入窗口」内拉到订阅；
-- 用户在用户端点「添加到 App / 复制链接」才开一次窗口。窗口只关导入，不换链接、不动 proxy_uuid（节点照常能用）。
-- 属 subscription 模块。
--
-- subscription_credentials.import_open_until：这条凭据的导入窗口关到什么时候；空表示没开（开关关着时不看这一列）。
-- 「导入一次后失效」模式下，窗口内第一次成功拉取会把它清空。
--
-- subscription_fetch_log.result 的 CHECK 增加 import_closed：导入窗口关着时第三方客户端来拉（对外照旧伪装 404，
-- 带凭据与订阅落一条，后台能看到「导入已关」，按（凭据, 来源）每小时采样，同 revoked）。
--
-- 锁与耗时：加一列可空、无默认值的列只改目录，不重写表。换 CHECK 只 DROP 再 ADD NOT VALID，**不 VALIDATE**：
--   两步都只改目录、不扫表，ACCESS EXCLUSIVE 只在改目录的一瞬间持有，耗时与拉取日志行数无关（保留期设到 90 天也一样）。
--   NOT VALID 的约束照样约束之后写入与更新的每一行；不校验的只是已有行，而新 CHECK 是旧 CHECK 的超集，已有行一定满足，
--   所以不 VALIDATE 不丢任何保证。以后真要标成已校验，单独一个 NO TRANSACTION 迁移跑 VALIDATE
--   （只拿 SHARE UPDATE EXCLUSIVE，不挡写入），不要和 DROP 放在同一事务里（DROP 的排他锁会一直持有到扫完）。
-- 预检：无需（不扫表，耗时与行数无关；旧行满足新 CHECK 见上）。
-- 失败回滚：整个迁移一个事务，失败全部回滚，重跑即可。旧版程序不读这一列，回滚到旧版不用先退迁移。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE subscription_credentials ADD COLUMN import_open_until timestamptz;

ALTER TABLE subscription_fetch_log DROP CONSTRAINT subscription_fetch_log_result_check;
ALTER TABLE subscription_fetch_log ADD CONSTRAINT subscription_fetch_log_result_check
  CHECK (result IN ('ok', 'expired', 'rate_limited', 'error', 'not_found', 'revoked', 'import_closed')) NOT VALID;

-- +goose Down
-- 还原 00100 的 CHECK。拉取日志只追加（触发器挡 UPDATE/DELETE），已写入的 import_closed 行改不掉，
-- 所以旧 CHECK 以 NOT VALID 加回（只约束之后的新行），不 VALIDATE。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE subscription_fetch_log DROP CONSTRAINT subscription_fetch_log_result_check;
ALTER TABLE subscription_fetch_log ADD CONSTRAINT subscription_fetch_log_result_check
  CHECK (result IN ('ok', 'expired', 'rate_limited', 'error', 'not_found', 'revoked')) NOT VALID;

ALTER TABLE subscription_credentials DROP COLUMN IF EXISTS import_open_until;
