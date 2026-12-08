-- +goose Up
-- 订阅不活跃暂停（subscription 模块）：一段时间内节点流量低于门槛的订阅，订阅链接暂停拉取（到期照走、名单不动）。
--   paused_at / paused_by：暂停时刻与来源（system 不活跃巡检、reseller 分销商手动、admin 后台手动），同空同非空。
--   inactivity_exempt：豁免巡检（只能后台改，如测试订阅）；管理员订阅另在 Go 里天然豁免。
--   inactivity_from：判定窗口起点（恢复、续费时写 now）；空 = created_at。
--   inactivity_warned_at：本轮已发过「即将暂停」预告，避免重复；恢复、续费时清空。
-- subscription_fetch_log.result 的 CHECK 增加 paused（暂停中的链接被拉取，回提示节点）。
--
-- 锁与耗时：subscriptions 加可空列与带常量默认值的 NOT NULL 列只改目录、不重写表；CHECK 以 NOT VALID 加，新列全空必然满足，
--   紧接 VALIDATE 只扫一遍。subscription_fetch_log 照 00221 换 CHECK：在 00221 的取值上加 paused，只 DROP 再 ADD NOT VALID、
--   不 VALIDATE（不扫这张最热的日志表；新 CHECK 是旧的超集，已有行一定满足，之后的写入照样受约束）。
--   lock_timeout 5s 拿不到锁就失败、不排队堵住拉取与续费。
-- 预检：无需。失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscriptions
  ADD COLUMN paused_at timestamptz,
  ADD COLUMN paused_by text,
  ADD COLUMN inactivity_exempt boolean NOT NULL DEFAULT false,
  ADD COLUMN inactivity_from timestamptz,
  ADD COLUMN inactivity_warned_at timestamptz;
ALTER TABLE subscriptions ADD CONSTRAINT subscriptions_paused_by_check
  CHECK (paused_by IN ('system', 'reseller', 'admin')) NOT VALID;
ALTER TABLE subscriptions ADD CONSTRAINT subscriptions_paused_shape
  CHECK ((paused_at IS NULL) = (paused_by IS NULL)) NOT VALID;
ALTER TABLE subscriptions VALIDATE CONSTRAINT subscriptions_paused_by_check;
ALTER TABLE subscriptions VALIDATE CONSTRAINT subscriptions_paused_shape;
-- 后台「已暂停」筛选只看少数行
CREATE INDEX subscriptions_paused_idx ON subscriptions (paused_at) WHERE paused_at IS NOT NULL;

ALTER TABLE subscription_fetch_log DROP CONSTRAINT subscription_fetch_log_result_check;
ALTER TABLE subscription_fetch_log ADD CONSTRAINT subscription_fetch_log_result_check
  CHECK (result IN ('ok', 'expired', 'rate_limited', 'error', 'not_found', 'revoked', 'import_closed', 'paused')) NOT VALID;

-- +goose Down
-- 不可逆部分：已写入的 paused 拉取日志行（只追加表，改不掉也删不掉），00221 的 CHECK 以 NOT VALID 加回只约束新行。
-- 订阅上的暂停状态随列一起丢弃：回滚后所有暂停中的订阅立即恢复可拉取。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscription_fetch_log DROP CONSTRAINT subscription_fetch_log_result_check;
ALTER TABLE subscription_fetch_log ADD CONSTRAINT subscription_fetch_log_result_check
  CHECK (result IN ('ok', 'expired', 'rate_limited', 'error', 'not_found', 'revoked', 'import_closed')) NOT VALID;

DROP INDEX IF EXISTS subscriptions_paused_idx;
ALTER TABLE subscriptions
  DROP CONSTRAINT IF EXISTS subscriptions_paused_shape,
  DROP CONSTRAINT IF EXISTS subscriptions_paused_by_check,
  DROP COLUMN IF EXISTS inactivity_warned_at,
  DROP COLUMN IF EXISTS inactivity_from,
  DROP COLUMN IF EXISTS inactivity_exempt,
  DROP COLUMN IF EXISTS paused_by,
  DROP COLUMN IF EXISTS paused_at;
