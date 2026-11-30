-- +goose Up
-- 管理员群组的工单提醒（admin.ticket_opened / admin.ticket_replied）重排成一块：
-- 邮箱用完整地址，流量写「已用 / 剩余」，加注册时间与工单来源 IP（含归属地）；工单号只留在标题里。
-- 只覆盖正文仍是 00044 默认文案的行，后台改过的模板不动。
--
-- 锁与耗时：notification_templates 只有几十行，UPDATE 瞬间完成。
-- 预检：无需（条件不命中就什么都不改）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

UPDATE notification_templates
   SET body = '邮箱：{{email}}
套餐：{{plan}}
流量：{{traffic}}
到期：{{expires_at}}
余额：{{balance}}
注册：{{registered_at}}
来源：{{ip}}

主题：{{subject}}
{{body}}

直接回复这条消息即可回复工单。'
 WHERE channel = 'telegram' AND code IN ('admin.ticket_opened', 'admin.ticket_replied')
   AND body = '用户：{{email}}
套餐：{{plan}}
剩余流量：{{traffic}}
到期：{{expires_at}}
余额：{{balance}}

主题：{{subject}}
{{body}}

直接回复这条消息即可回复工单。';

-- +goose Down
-- 还原 00044 的默认文案（仍是本迁移写的文案时才还原，后台改过的不动）。
SET LOCAL lock_timeout = '5s';

UPDATE notification_templates
   SET body = '用户：{{email}}
套餐：{{plan}}
剩余流量：{{traffic}}
到期：{{expires_at}}
余额：{{balance}}

主题：{{subject}}
{{body}}

直接回复这条消息即可回复工单。'
 WHERE channel = 'telegram' AND code IN ('admin.ticket_opened', 'admin.ticket_replied')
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
