-- +goose Up
-- 防御中心第 2 批（用户 2026-11-10「确定但是开关不开，不然会误杀很多人」，对照 SubSieve 的每日额度与自动封禁）：
--   guard_settings：sub_daily_pull_limit（同一订阅令牌每天最多拉几次，0 = 不限）、auto_ban（自动临时封禁总开关）、
--     auto_ban_hits（同一来源 10 分钟内被拦 / 本应拦多少次才封）、auto_ban_minutes（封多久）。缺省全关，升级不改变行为。
--   guard_rules：expires_at（到期时间，空 = 永久；到期的不进判定快照，每小时清掉）、source（manual 后台手加 / auto 自动封禁）。
--
-- 锁与耗时：两张表都很小（设置一行、名单至多几千行）；ADD COLUMN ... DEFAULT 常量是元数据改动，不重写表，瞬间完成。
--   lock_timeout 5s 拿不到锁就失败，不排队。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE guard_settings
  ADD COLUMN sub_daily_pull_limit integer NOT NULL DEFAULT 0 CHECK (sub_daily_pull_limit BETWEEN 0 AND 100000),
  ADD COLUMN auto_ban boolean NOT NULL DEFAULT false,
  ADD COLUMN auto_ban_hits integer NOT NULL DEFAULT 30 CHECK (auto_ban_hits BETWEEN 5 AND 10000),
  ADD COLUMN auto_ban_minutes integer NOT NULL DEFAULT 60 CHECK (auto_ban_minutes BETWEEN 5 AND 43200);

ALTER TABLE guard_rules
  ADD COLUMN expires_at timestamptz,
  ADD COLUMN source text NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'auto')),
  ADD CONSTRAINT guard_rules_expires_after_created CHECK (expires_at IS NULL OR expires_at > created_at),
  -- 自动封禁只会是 IP 拦截且一定带到期时间
  ADD CONSTRAINT guard_rules_auto_shape CHECK (source = 'manual' OR (kind = 'ip' AND action = 'deny' AND expires_at IS NOT NULL));

CREATE INDEX guard_rules_expires_idx ON guard_rules (expires_at) WHERE expires_at IS NOT NULL;

-- +goose Down
SET LOCAL lock_timeout = '5s';

-- 旧结构表达不了「到期」：带到期时间的名单（自动封禁与手加的临时名单）回退后会变成永久的，所以先删掉
DELETE FROM guard_rules WHERE expires_at IS NOT NULL;
DROP INDEX guard_rules_expires_idx;
ALTER TABLE guard_rules
  DROP CONSTRAINT guard_rules_auto_shape,
  DROP CONSTRAINT guard_rules_expires_after_created,
  DROP COLUMN source,
  DROP COLUMN expires_at;

ALTER TABLE guard_settings
  DROP COLUMN auto_ban_minutes,
  DROP COLUMN auto_ban_hits,
  DROP COLUMN auto_ban,
  DROP COLUMN sub_daily_pull_limit;
