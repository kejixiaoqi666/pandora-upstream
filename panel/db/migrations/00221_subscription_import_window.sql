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
-- 锁与耗时：加一列可空、无默认值的列只改目录，不重写表。换 CHECK 同 00100：DROP/ADD NOT VALID 不扫表，VALIDATE 扫一遍
--   拉取日志（31 天保留期，行数有界），ACCESS EXCLUSIVE 持有到 VALIDATE 结束，期间拉取写日志会等锁；lock_timeout 兜底。
-- 预检：无需（新 CHECK 是旧 CHECK 的超集，旧行一定满足）。
-- 失败回滚：整个迁移一个事务，失败全部回滚，重跑即可。旧版程序不读这一列，回滚到旧版不用先退迁移。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscription_credentials ADD COLUMN import_open_until timestamptz;

ALTER TABLE subscription_fetch_log DROP CONSTRAINT subscription_fetch_log_result_check;
ALTER TABLE subscription_fetch_log ADD CONSTRAINT subscription_fetch_log_result_check
  CHECK (result IN ('ok', 'expired', 'rate_limited', 'error', 'not_found', 'revoked', 'import_closed')) NOT VALID;
ALTER TABLE subscription_fetch_log VALIDATE CONSTRAINT subscription_fetch_log_result_check;

-- +goose Down
-- 还原 00100 的 CHECK。拉取日志只追加（触发器挡 UPDATE/DELETE），已写入的 import_closed 行改不掉，
-- 所以旧 CHECK 以 NOT VALID 加回（只约束之后的新行），不 VALIDATE。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscription_fetch_log DROP CONSTRAINT subscription_fetch_log_result_check;
ALTER TABLE subscription_fetch_log ADD CONSTRAINT subscription_fetch_log_result_check
  CHECK (result IN ('ok', 'expired', 'rate_limited', 'error', 'not_found', 'revoked')) NOT VALID;

ALTER TABLE subscription_credentials DROP COLUMN IF EXISTS import_open_until;
