-- +goose Up
-- 分销商专属折扣（2026-11-13，用户「默认的是八折，我可以给他们手动改到 7 这样」）：
--   resellers.discount_bp 为空 = 跟后台统一折扣（settings 的 reseller.discount_bp）；填了就按它给这位分销商定价，
--   万分比、口径与统一折扣相同（0–9000，最多打一折）。开通与续费时取生效值，订单审计里记的是生效值。
--
-- 锁与耗时：加可空列只改目录；CHECK 扫一遍 resellers（分销商人数量级，毫秒级）。
-- 预检：无需。
-- 失败回滚：整笔回滚，库保持原样。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE resellers ADD COLUMN discount_bp integer;
ALTER TABLE resellers ADD CONSTRAINT resellers_discount_bp_check CHECK (discount_bp IS NULL OR discount_bp BETWEEN 0 AND 9000);

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE resellers DROP CONSTRAINT resellers_discount_bp_check;
ALTER TABLE resellers DROP COLUMN discount_bp;
