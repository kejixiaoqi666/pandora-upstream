-- +goose Up
-- 后台写操作的「原因」改成选填（00123，用户 2026-11-10 后台重做第三批「少问」）：
-- 服务层已不再要求 5 个字，库里三张表仍钉着 5–500 的 CHECK，放宽到「最多 500 字」（允许空串）。
-- 审计照写，原因为空时审计 data 里不带 reason 键。
--
-- 锁与耗时：三张小表各一次 ACCESS EXCLUSIVE（去旧约束、加新约束）；新约束比旧的宽，现有行必然满足，
-- PG 仍会扫表校验，行数都在万级以内，瞬间完成。
-- 预检：无。失败回滚：整笔回滚，库保持 00120 状态，排查后重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE referral_changes DROP CONSTRAINT referral_changes_reason_check;
ALTER TABLE referral_changes ADD CONSTRAINT referral_changes_reason_check CHECK (char_length(reason) <= 500);

ALTER TABLE user_generation_jobs DROP CONSTRAINT user_generation_jobs_reason_check;
ALTER TABLE user_generation_jobs ADD CONSTRAINT user_generation_jobs_reason_check CHECK (char_length(reason) <= 500);

ALTER TABLE purged_identities DROP CONSTRAINT purged_identities_reason_check;
ALTER TABLE purged_identities ADD CONSTRAINT purged_identities_reason_check CHECK (char_length(reason) <= 500);

-- +goose Down
-- 放宽之后写入的空原因（或短于 5 字的）会让旧约束加不回去，所以用 NOT VALID 加回：只管以后的行，存量不校验。
SET LOCAL lock_timeout = '5s';

ALTER TABLE referral_changes DROP CONSTRAINT referral_changes_reason_check;
ALTER TABLE referral_changes ADD CONSTRAINT referral_changes_reason_check CHECK (char_length(reason) BETWEEN 5 AND 500) NOT VALID;

ALTER TABLE user_generation_jobs DROP CONSTRAINT user_generation_jobs_reason_check;
ALTER TABLE user_generation_jobs ADD CONSTRAINT user_generation_jobs_reason_check CHECK (char_length(reason) BETWEEN 5 AND 500) NOT VALID;

ALTER TABLE purged_identities DROP CONSTRAINT purged_identities_reason_check;
ALTER TABLE purged_identities ADD CONSTRAINT purged_identities_reason_check CHECK (char_length(reason) BETWEEN 5 AND 500) NOT VALID;
