-- +goose Up
-- 分销商专属每天上限（C1a，用户 2026-11-30 定：通过分销申请时能同时带折扣和每天上限）：
--   resellers.daily_limit 为空 = 跟后台统一上限（settings 的 reseller.daily_limit）；填了就按它限这位分销商每天（站点时区）
--   最多新开几份，取值口径与统一上限相同（1–2000，settings 的 ResellerDailyLimitMax）。开通时取生效值。
--
-- 锁与耗时：加可空列只改目录；CHECK 扫一遍 resellers（分销商人数量级，毫秒级）。
-- 预检：无需。
-- 失败回滚：整笔回滚，库保持原样。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE resellers ADD COLUMN daily_limit integer;
ALTER TABLE resellers ADD CONSTRAINT resellers_daily_limit_check CHECK (daily_limit IS NULL OR daily_limit BETWEEN 1 AND 2000);

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE resellers DROP CONSTRAINT resellers_daily_limit_check;
ALTER TABLE resellers DROP COLUMN daily_limit;
