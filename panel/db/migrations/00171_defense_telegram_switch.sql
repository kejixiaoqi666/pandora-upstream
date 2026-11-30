-- +goose Up
-- 防御告警发 Telegram 的降级开关（feature_switches）：关掉后防御告警只进后台告警中心、不再发管理员群组。
-- 11-26 一次策略变动让 50 台节点各发一条、群里被刷屏，要有个一键静音的口子。
--
-- 锁与耗时：feature_switches 只有个位数行，INSERT 瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
-- 种成关（P3.4 审查后改，2026-11-30）：节点防御缺省只观察，配了管理员群组也不该一升级就开始推防御告警，管理员在后台打开。
-- 已跑过本迁移的库不重跑，那边保持原来的值。
SET LOCAL lock_timeout = '5s';

INSERT INTO feature_switches (code, enabled, reason) VALUES
  ('notify.defense_telegram', false, '缺省关闭，管理员确认后在后台打开');

-- +goose Down
SET LOCAL lock_timeout = '5s';

DELETE FROM feature_switches WHERE code = 'notify.defense_telegram';
