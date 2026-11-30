-- +goose Up
-- notify：迟到付款自动转入余额的通知（用户 2026-11-10 定）。三件事：
--   1. 扫描游标表放开一个游标名 late_applied（CHECK 原来只许 order_paid）；
--   2. late_payment_cases 加一个部分索引，供扫描按 (resolved_at, id) 翻已转入余额的 released_order 案；
--   3. 加模板种子：order.late_applied（站内信 / 邮件 / Telegram）与 admin.late_applied（管理员群组 Telegram），
--      与 registry_late.go 逐字一致（TestSeedTemplatesMatchRegistry 对照）。
-- 锁与耗时：两张表都很小（迟到付款案是少数），建索引与改 CHECK 瞬间完成；插 4 行模板。
-- 预检：无（游标名与模板码都是新的）。
-- 失败回滚：整笔回滚，库停在 00128，重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

ALTER TABLE notify_scan_cursors DROP CONSTRAINT notify_scan_cursors_name_check;
ALTER TABLE notify_scan_cursors ADD CONSTRAINT notify_scan_cursors_name_check
  CHECK (name IN ('order_paid', 'late_applied'));

CREATE INDEX late_payment_cases_applied_notify_idx ON late_payment_cases (resolved_at, id)
  WHERE status = 'applied' AND case_kind = 'released_order';

INSERT INTO notification_templates (code, channel, subject, body) VALUES
('order.late_applied', 'inapp', '付款已转入余额',
'订单 {{order_no}} 已取消或已超时，但你的付款（{{amount}}）之后才到账。这笔钱已自动转入你的账户余额，可在「订单」页用余额重新购买或续费。'),
('order.late_applied', 'email', '【{{site}}】你的付款 {{amount}} 已转入余额',
'你好，

订单 {{order_no}} 已取消或已超时，但你的付款（{{amount}}）之后才到账。
这笔钱已自动转入你的账户余额，登录后可在「订单」页用余额重新购买或续费。

{{site}}'),
('order.late_applied', 'telegram', '付款已转入余额',
'订单 {{order_no}} 已取消或已超时，但你的付款（{{amount}}）之后才到账，已自动转入你的账户余额，可用余额重新购买或续费。'),
('admin.late_applied', 'telegram', '迟到付款已转入余额',
'订单号：{{order_no}}
金额：{{amount}}
用户：{{email}}
订单已取消或超时后才收到付款，已自动转入用户余额。');

-- +goose Down
-- 删掉这两个模板码的投递记录与模板（站内信写入时已渲染好，用户的历史消息保留；去重键留着无害），
-- 删 late_applied 游标行后把 CHECK 改回只许 order_paid，再删索引。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

DELETE FROM notification_deliveries WHERE template_code IN ('order.late_applied', 'admin.late_applied');
DELETE FROM notification_templates WHERE code IN ('order.late_applied', 'admin.late_applied');
DELETE FROM notify_scan_cursors WHERE name = 'late_applied';
ALTER TABLE notify_scan_cursors DROP CONSTRAINT notify_scan_cursors_name_check;
ALTER TABLE notify_scan_cursors ADD CONSTRAINT notify_scan_cursors_name_check CHECK (name IN ('order_paid'));
DROP INDEX IF EXISTS late_payment_cases_applied_notify_idx;
