-- +goose Up
-- notify 模块：节点防御告警的管理员群组模板（docs/node-defense/DESIGN.md，特性 DEF-702）。
-- 节点拒收规则包、断路器触发、防御层熄火、来源事件激增时，node 的评估任务经 notify 往管理员群组排一条提醒；
-- 去重键 defense:<类别>:<服务器>:<启动 id>:<累计数>，同一次事件只发一次，节点重启后是新的一次。
-- 模板与 notify service registry.go 的 TemplateAdminDefenseAlert 默认内容逐字一致（PG 测试对照）。
-- 没有后台开关：配了管理员群组就发（与数据巡检告警同口径）。
--
-- 锁与耗时：只插一行模板，瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

INSERT INTO notification_templates (code, channel, subject, body) VALUES
('admin.defense_alert', 'telegram', '节点防御告警',
'节点防御告警：{{title}}
节点：{{server}}
{{detail}}

建议：{{advice}}
处理办法见运维手册「节点防御告警」一章。');

-- +goose Down
SET LOCAL lock_timeout = '5s';

DELETE FROM notification_deliveries WHERE template_code = 'admin.defense_alert';
DELETE FROM notification_templates WHERE code = 'admin.defense_alert';
