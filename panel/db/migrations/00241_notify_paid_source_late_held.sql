-- +goose Up
-- notify：管理员群组提醒两处（xiaobai 12-19 定收下外部 PR #279 这项功能，重做）。属 notify 模块。三件事：
--   1. 收款提醒 admin.order_paid 的默认正文加四项：下单来源、优惠券、邀请人（打码）、今日第几单与今日累计。
--      只改正文仍是 00176 默认文案的行；后台改过的不动（新变量照样能在后台手动加进去）。
--   2. 扫描游标表放开一个游标名 late_held（到账待处理提醒，notify 的 scan_late_held.go）。
--   3. 加模板种子 admin.late_held：钱到账满 5 分钟还留在「待处理到账」时发到管理员群组。
--   1 与 3 的正文与 registry.go、registry_late.go 逐字一致（TestSeedTemplatesMatchRegistry 对照）。
-- 扫描按 (received_at, id) 翻 status = 'suspense' 的挂账案，走 00012 已有的 late_payment_cases_status_idx (status, received_at DESC)，
-- 不另建索引（12-19 只读查生产 late_payment_cases 不到 10 行）。
-- 锁与耗时：notification_templates 几十行、notify_scan_cursors 几行，改 CHECK、UPDATE 与插 1 行瞬间完成。
-- 预检：无（条件不命中就不改正文；游标名与模板码都是新的）。
-- 失败回滚：整笔回滚，库停在上一个迁移，重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

UPDATE notification_templates
   SET body = '💵 收款 {{amount}}
🧾 订单：{{order_no}}
🏷️ 类型：{{kind}} · {{cycle}}
📦 套餐：{{plan}}
🧭 来源：{{source}}
💳 渠道：{{channel}}
🔖 渠道单号：{{channel_no}}
🕒 支付时间：{{paid_at}}
📋 明细：{{breakdown}}
🎟️ 优惠券：{{coupon}}

👤 用户：{{email}}
🤝 邀请人：{{inviter}}
⏰ 到期：{{expires_at}}
📊 流量：{{traffic}}
👛 余额：{{balance}}
📅 注册：{{registered_at}}

📈 今日：{{today_revenue}}'
 WHERE channel = 'telegram' AND code = 'admin.order_paid'
   AND body = '💵 收款 {{amount}}
🧾 订单：{{order_no}}
🏷️ 类型：{{kind}} · {{cycle}}
📦 套餐：{{plan}}
💳 渠道：{{channel}}
🔖 渠道单号：{{channel_no}}
🕒 支付时间：{{paid_at}}
📋 明细：{{breakdown}}

👤 用户：{{email}}
⏰ 到期：{{expires_at}}
📊 流量：{{traffic}}
👛 余额：{{balance}}
📅 注册：{{registered_at}}';

ALTER TABLE notify_scan_cursors DROP CONSTRAINT notify_scan_cursors_name_check;
ALTER TABLE notify_scan_cursors ADD CONSTRAINT notify_scan_cursors_name_check
  CHECK (name IN ('order_paid', 'late_applied', 'late_held'));

INSERT INTO notification_templates (code, channel, subject, body) VALUES
('admin.late_held', 'telegram', '⚠️ 到账待处理',
'💵 金额：{{amount}}
🧾 订单：{{order_no}}
👤 用户：{{email}}
❓ 原因：{{kind}}
ℹ️ 钱已收到，但到账 5 分钟后还没有开通或转入余额，请到后台「订单 › 待处理到账」处理。');

-- +goose Down
-- 删 admin.late_held 的投递记录与模板（去重键留着无害）、late_held 游标行，CHECK 改回 00129 的样子；
-- 收款提醒正文仍是本迁移写的默认文案时还原成 00176 的（后台改过的不动；手动改成与新默认逐字相同的也会被还原，分不出来）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

DELETE FROM notification_deliveries WHERE template_code = 'admin.late_held';
DELETE FROM notification_templates WHERE code = 'admin.late_held';
DELETE FROM notify_scan_cursors WHERE name = 'late_held';
ALTER TABLE notify_scan_cursors DROP CONSTRAINT notify_scan_cursors_name_check;
ALTER TABLE notify_scan_cursors ADD CONSTRAINT notify_scan_cursors_name_check CHECK (name IN ('order_paid', 'late_applied'));

UPDATE notification_templates
   SET body = '💵 收款 {{amount}}
🧾 订单：{{order_no}}
🏷️ 类型：{{kind}} · {{cycle}}
📦 套餐：{{plan}}
💳 渠道：{{channel}}
🔖 渠道单号：{{channel_no}}
🕒 支付时间：{{paid_at}}
📋 明细：{{breakdown}}

👤 用户：{{email}}
⏰ 到期：{{expires_at}}
📊 流量：{{traffic}}
👛 余额：{{balance}}
📅 注册：{{registered_at}}'
 WHERE channel = 'telegram' AND code = 'admin.order_paid'
   AND body = '💵 收款 {{amount}}
🧾 订单：{{order_no}}
🏷️ 类型：{{kind}} · {{cycle}}
📦 套餐：{{plan}}
🧭 来源：{{source}}
💳 渠道：{{channel}}
🔖 渠道单号：{{channel_no}}
🕒 支付时间：{{paid_at}}
📋 明细：{{breakdown}}
🎟️ 优惠券：{{coupon}}

👤 用户：{{email}}
🤝 邀请人：{{inviter}}
⏰ 到期：{{expires_at}}
📊 流量：{{traffic}}
👛 余额：{{balance}}
📅 注册：{{registered_at}}

📈 今日：{{today_revenue}}';
