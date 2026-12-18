-- +goose Up
-- notify：钱收到了却超过 5 分钟还留在「待处理到账」时提醒管理员群组（学 GVBoard「付款超 5 分钟未开通」，12-18）。三件事：
--   1. 扫描游标表放开一个游标名 late_held；
--   2. late_payment_cases 加一个部分索引，供扫描按 (received_at, id) 翻仍在挂账的案；
--   3. 加模板种子 admin.late_held（管理员群组 Telegram），与 registry_late.go 逐字一致（TestSeedTemplatesMatchRegistry 对照）。
-- 锁与耗时：两张表都很小（挂账案是少数），建索引与改 CHECK 瞬间完成；插 1 行模板。
-- 预检：无（游标名与模板码都是新的）。
-- 失败回滚：整笔回滚，库停在 00238，重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

ALTER TABLE notify_scan_cursors DROP CONSTRAINT notify_scan_cursors_name_check;
ALTER TABLE notify_scan_cursors ADD CONSTRAINT notify_scan_cursors_name_check
  CHECK (name IN ('order_paid', 'late_applied', 'late_held'));

CREATE INDEX late_payment_cases_held_notify_idx ON late_payment_cases (received_at, id)
  WHERE status = 'suspense';

INSERT INTO notification_templates (code, channel, subject, body) VALUES
('admin.late_held', 'telegram', '⚠️ 到账待处理，请检查',
'🧾 订单号：{{order_no}}
💵 金额：{{amount}}
👤 用户：{{email}}
❓ 原因：{{kind}}
ℹ️ 钱已收到，但超过 5 分钟没有自动开通或转入余额，请到「订单 › 待处理到账」处理。');

-- +goose Down
-- 删掉这个模板码的投递记录与模板（去重键留着无害），删 late_held 游标行后把 CHECK 改回 00129 的样子，再删索引。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

DELETE FROM notification_deliveries WHERE template_code = 'admin.late_held';
DELETE FROM notification_templates WHERE code = 'admin.late_held';
DELETE FROM notify_scan_cursors WHERE name = 'late_held';
ALTER TABLE notify_scan_cursors DROP CONSTRAINT notify_scan_cursors_name_check;
ALTER TABLE notify_scan_cursors ADD CONSTRAINT notify_scan_cursors_name_check CHECK (name IN ('order_paid', 'late_applied'));
DROP INDEX IF EXISTS late_payment_cases_held_notify_idx;
