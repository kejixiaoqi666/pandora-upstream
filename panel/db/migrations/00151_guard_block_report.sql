-- +goose Up
-- 拦截报告（2026-11-13，用户「按方案做」，参考别家订阅网关的「管理员 IP 黑名单拦截」通知）：
--   guard_settings.block_report：名单拦下带有效令牌的订阅拉取时，给告警中心与管理员群组发一份报告；缺省关，升级不改变行为。
--   admin_alerts.trace：告警中心「溯源」链接的查询串（account=<用户 id> 或 ip=<地址>），空串 = 没有链接。
--
-- 锁与耗时：两张表都很小（设置一行、告警保留 180 天）；ADD COLUMN ... DEFAULT 常量是元数据改动，不重写表，瞬间完成。
--   lock_timeout 5s 拿不到锁就失败，不排队。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE guard_settings
  ADD COLUMN block_report boolean NOT NULL DEFAULT false;

ALTER TABLE admin_alerts
  ADD COLUMN trace text NOT NULL DEFAULT '' CHECK (char_length(trace) <= 80);

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE admin_alerts DROP COLUMN trace;
ALTER TABLE guard_settings DROP COLUMN block_report;
