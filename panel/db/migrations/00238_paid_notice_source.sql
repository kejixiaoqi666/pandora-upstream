-- +goose Up
-- 管理员群组的收款提醒（admin.order_paid）补四项：下单来源、优惠券、邀请人、今日第几单与今日累计（学 GVBoard，12-18）。
-- 只覆盖正文仍是 00176 默认文案的行，后台改过的模板不动（新变量照样能在后台手动加进去）。
--
-- 锁与耗时：notification_templates 只有几十行，UPDATE 瞬间完成。
-- 预检：无需（条件不命中就什么都不改）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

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

-- +goose Down
-- 还原 00176 的默认文案（仍是本迁移写的文案时才还原，后台改过的不动）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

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
