-- +goose Up
-- notify：Telegram 分话题加日报、文案加图标（用户 2026-11-29 定）。两件事：
--   1. Telegram 模板统一排版：标题前加一个表意图标；管理员提醒正文逐行加图标标签。
--      只覆盖仍是旧默认值的行（标题与正文都对得上才改），后台改过的模板不动；与 registry*.go 逐字一致
--      （TestSeedTemplatesMatchRegistry 对照）。站内信、邮件不动。
--   2. 新模板 admin.daily_report（每日日报，管理员群组 Telegram）。
-- 话题 id 与日报开关是 settings 的键值（telegram.admin_topic_* / telegram.admin_daily_report），缺行即缺省，不用迁移。
-- 锁与耗时：notification_templates 只有几十行，UPDATE / INSERT 瞬间完成。
-- 预检：无需（条件不命中就什么都不改；模板码是新的）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，库停在 00175，重跑即可。
SET LOCAL lock_timeout = '5s';

-- 发给用户的 Telegram：只改标题
UPDATE notification_templates SET subject = '⏰ 套餐即将到期'
 WHERE channel = 'telegram' AND code = 'subscription.expiring' AND subject = '套餐即将到期';
UPDATE notification_templates SET subject = '⌛ 套餐已到期'
 WHERE channel = 'telegram' AND code = 'subscription.expired' AND subject = '套餐已到期';
UPDATE notification_templates SET subject = '🔔 套餐已过期 {{days}} 天'
 WHERE channel = 'telegram' AND code = 'subscription.recall' AND subject = '套餐已过期 {{days}} 天';
UPDATE notification_templates SET subject = '📊 流量预警'
 WHERE channel = 'telegram' AND code = 'quota.warning' AND subject = '流量预警';
UPDATE notification_templates SET subject = '✅ 支付成功'
 WHERE channel = 'telegram' AND code = 'order.paid' AND subject = '支付成功';
UPDATE notification_templates SET subject = '💬 工单有新回复'
 WHERE channel = 'telegram' AND code = 'ticket.replied' AND subject = '工单有新回复';
UPDATE notification_templates SET subject = '🔗 链接已更换'
 WHERE channel = 'telegram' AND code = 'subscription.link_rotated' AND subject = '链接已更换';
UPDATE notification_templates SET subject = '🧾 有一张待付款订单'
 WHERE channel = 'telegram' AND code = 'order.pending_created' AND subject = '有一张待付款订单';
UPDATE notification_templates SET subject = '💰 付款已转入余额'
 WHERE channel = 'telegram' AND code = 'order.late_applied' AND subject = '付款已转入余额';

-- 管理员群组：标题与正文
UPDATE notification_templates
   SET subject = '💰 收款通知',
       body = '💵 收款 {{amount}}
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
 WHERE channel = 'telegram' AND code = 'admin.order_paid' AND subject = '收款通知'
   AND body = '收款 {{amount}}
订单：{{order_no}}
类型：{{kind}} · {{cycle}}
套餐：{{plan}}
渠道：{{channel}}
渠道单号：{{channel_no}}
支付时间：{{paid_at}}
明细：{{breakdown}}

用户：{{email}}
到期：{{expires_at}}
流量：{{traffic}}
余额：{{balance}}
注册：{{registered_at}}';

UPDATE notification_templates
   SET subject = CASE code WHEN 'admin.ticket_opened' THEN '🎫 新工单 {{ticket_no}}' ELSE '💬 工单 {{ticket_no}} 有新回复' END,
       body = '👤 邮箱：{{email}}
📦 套餐：{{plan}}
📊 流量：{{traffic}}
⏰ 到期：{{expires_at}}
👛 余额：{{balance}}
📅 注册：{{registered_at}}
🌐 来源：{{ip}}

📝 主题：{{subject}}
{{body}}

↩️ 直接回复这条消息即可回复工单。'
 WHERE channel = 'telegram'
   AND ((code = 'admin.ticket_opened' AND subject = '新工单 {{ticket_no}}')
     OR (code = 'admin.ticket_replied' AND subject = '工单 {{ticket_no}} 有新回复'))
   AND body = '邮箱：{{email}}
套餐：{{plan}}
流量：{{traffic}}
到期：{{expires_at}}
余额：{{balance}}
注册：{{registered_at}}
来源：{{ip}}

主题：{{subject}}
{{body}}

直接回复这条消息即可回复工单。';

UPDATE notification_templates
   SET subject = '🚨 数据巡检告警',
       body = '❗ 数据巡检发现异常
🔍 检查：{{check}}（{{code}}）
📉 违例：{{count}} 条

📖 处理办法见运维手册「数据巡检告警」一章，修完下一轮巡检回到 0。'
 WHERE channel = 'telegram' AND code = 'admin.integrity_alert' AND subject = '数据巡检告警'
   AND body = '数据巡检发现异常
检查：{{check}}（{{code}}）
违例：{{count}} 条

处理办法见运维手册「数据巡检告警」一章，修完下一轮巡检回到 0。';

UPDATE notification_templates
   SET subject = '🛡️ 节点防御告警',
       body = '⚠️ 节点防御告警：{{title}}
🖥️ 节点：{{server}}
{{detail}}

💡 建议：{{advice}}
📖 处理办法见运维手册「节点防御告警」一章。'
 WHERE channel = 'telegram' AND code = 'admin.defense_alert' AND subject = '节点防御告警'
   AND body = '节点防御告警：{{title}}
节点：{{server}}
{{detail}}

建议：{{advice}}
处理办法见运维手册「节点防御告警」一章。';

UPDATE notification_templates
   SET subject = '💰 迟到付款已转入余额',
       body = '🧾 订单号：{{order_no}}
💵 金额：{{amount}}
👤 用户：{{email}}
ℹ️ 订单已取消或超时后才收到付款，已自动转入用户余额。'
 WHERE channel = 'telegram' AND code = 'admin.late_applied' AND subject = '迟到付款已转入余额'
   AND body = '订单号：{{order_no}}
金额：{{amount}}
用户：{{email}}
订单已取消或超时后才收到付款，已自动转入用户余额。';

INSERT INTO notification_templates (code, channel, subject, body) VALUES
('admin.daily_report', 'telegram', '📊 日报 · {{date}}',
'💰 收入：{{revenue}}
　🛒 订单：{{revenue_orders}}
　👛 充值：{{revenue_topup}}

🆕 新购：{{new_orders}}
🔁 续费：{{renew_orders}}
👤 新注册：{{signups}}
🎫 新工单：{{tickets_new}}
⏳ 待处理工单：{{tickets_open}}
🖥️ 节点在线：{{nodes}}');

-- +goose Down
-- 删日报模板与它的投递；其余模板只把仍是本迁移新默认值的行改回旧默认值（后台改过的不动）。
SET LOCAL lock_timeout = '5s';

DELETE FROM notification_deliveries WHERE template_code = 'admin.daily_report';
DELETE FROM notification_templates WHERE code = 'admin.daily_report';

UPDATE notification_templates SET subject = '套餐即将到期'
 WHERE channel = 'telegram' AND code = 'subscription.expiring' AND subject = '⏰ 套餐即将到期';
UPDATE notification_templates SET subject = '套餐已到期'
 WHERE channel = 'telegram' AND code = 'subscription.expired' AND subject = '⌛ 套餐已到期';
UPDATE notification_templates SET subject = '套餐已过期 {{days}} 天'
 WHERE channel = 'telegram' AND code = 'subscription.recall' AND subject = '🔔 套餐已过期 {{days}} 天';
UPDATE notification_templates SET subject = '流量预警'
 WHERE channel = 'telegram' AND code = 'quota.warning' AND subject = '📊 流量预警';
UPDATE notification_templates SET subject = '支付成功'
 WHERE channel = 'telegram' AND code = 'order.paid' AND subject = '✅ 支付成功';
UPDATE notification_templates SET subject = '工单有新回复'
 WHERE channel = 'telegram' AND code = 'ticket.replied' AND subject = '💬 工单有新回复';
UPDATE notification_templates SET subject = '链接已更换'
 WHERE channel = 'telegram' AND code = 'subscription.link_rotated' AND subject = '🔗 链接已更换';
UPDATE notification_templates SET subject = '有一张待付款订单'
 WHERE channel = 'telegram' AND code = 'order.pending_created' AND subject = '🧾 有一张待付款订单';
UPDATE notification_templates SET subject = '付款已转入余额'
 WHERE channel = 'telegram' AND code = 'order.late_applied' AND subject = '💰 付款已转入余额';

UPDATE notification_templates
   SET subject = '收款通知',
       body = '收款 {{amount}}
订单：{{order_no}}
类型：{{kind}} · {{cycle}}
套餐：{{plan}}
渠道：{{channel}}
渠道单号：{{channel_no}}
支付时间：{{paid_at}}
明细：{{breakdown}}

用户：{{email}}
到期：{{expires_at}}
流量：{{traffic}}
余额：{{balance}}
注册：{{registered_at}}'
 WHERE channel = 'telegram' AND code = 'admin.order_paid' AND subject = '💰 收款通知'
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

UPDATE notification_templates
   SET subject = CASE code WHEN 'admin.ticket_opened' THEN '新工单 {{ticket_no}}' ELSE '工单 {{ticket_no}} 有新回复' END,
       body = '邮箱：{{email}}
套餐：{{plan}}
流量：{{traffic}}
到期：{{expires_at}}
余额：{{balance}}
注册：{{registered_at}}
来源：{{ip}}

主题：{{subject}}
{{body}}

直接回复这条消息即可回复工单。'
 WHERE channel = 'telegram'
   AND ((code = 'admin.ticket_opened' AND subject = '🎫 新工单 {{ticket_no}}')
     OR (code = 'admin.ticket_replied' AND subject = '💬 工单 {{ticket_no}} 有新回复'))
   AND body = '👤 邮箱：{{email}}
📦 套餐：{{plan}}
📊 流量：{{traffic}}
⏰ 到期：{{expires_at}}
👛 余额：{{balance}}
📅 注册：{{registered_at}}
🌐 来源：{{ip}}

📝 主题：{{subject}}
{{body}}

↩️ 直接回复这条消息即可回复工单。';

UPDATE notification_templates
   SET subject = '数据巡检告警',
       body = '数据巡检发现异常
检查：{{check}}（{{code}}）
违例：{{count}} 条

处理办法见运维手册「数据巡检告警」一章，修完下一轮巡检回到 0。'
 WHERE channel = 'telegram' AND code = 'admin.integrity_alert' AND subject = '🚨 数据巡检告警'
   AND body = '❗ 数据巡检发现异常
🔍 检查：{{check}}（{{code}}）
📉 违例：{{count}} 条

📖 处理办法见运维手册「数据巡检告警」一章，修完下一轮巡检回到 0。';

UPDATE notification_templates
   SET subject = '节点防御告警',
       body = '节点防御告警：{{title}}
节点：{{server}}
{{detail}}

建议：{{advice}}
处理办法见运维手册「节点防御告警」一章。'
 WHERE channel = 'telegram' AND code = 'admin.defense_alert' AND subject = '🛡️ 节点防御告警'
   AND body = '⚠️ 节点防御告警：{{title}}
🖥️ 节点：{{server}}
{{detail}}

💡 建议：{{advice}}
📖 处理办法见运维手册「节点防御告警」一章。';

UPDATE notification_templates
   SET subject = '迟到付款已转入余额',
       body = '订单号：{{order_no}}
金额：{{amount}}
用户：{{email}}
订单已取消或超时后才收到付款，已自动转入用户余额。'
 WHERE channel = 'telegram' AND code = 'admin.late_applied' AND subject = '💰 迟到付款已转入余额'
   AND body = '🧾 订单号：{{order_no}}
💵 金额：{{amount}}
👤 用户：{{email}}
ℹ️ 订单已取消或超时后才收到付款，已自动转入用户余额。';
