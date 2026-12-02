-- +goose Up
-- 管理员群组的收款提醒（admin.order_paid）改成详细的一块：订单号与类型周期、支付渠道与渠道单号、支付时间、
-- 金额明细（原价 / 优惠 / 余额抵扣 / 渠道实付），再接用户的完整邮箱、到期、流量、余额与注册时间。
-- 只覆盖正文仍是 00044 默认文案的行，后台改过的模板不动。
--
-- 锁与耗时：notification_templates 只有几十行，UPDATE 瞬间完成。
-- 预检：无需（条件不命中就什么都不改）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

UPDATE notification_templates
   SET body = '收款 {{amount}}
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
 WHERE channel = 'telegram' AND code = 'admin.order_paid'
   AND body = '订单号：{{order_no}}
金额：{{amount}}
套餐：{{plan}}
用户：{{email}}';

-- +goose Down
-- 还原 00044 的默认文案（仍是本迁移写的文案时才还原，后台改过的不动）。
SET LOCAL lock_timeout = '5s';

UPDATE notification_templates
   SET body = '订单号：{{order_no}}
金额：{{amount}}
套餐：{{plan}}
用户：{{email}}'
 WHERE channel = 'telegram' AND code = 'admin.order_paid'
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
