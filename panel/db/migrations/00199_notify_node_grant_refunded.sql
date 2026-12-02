-- +goose Up
-- notify：加一个站内信模板 node.grant_refunded（C2；用户 11-30 定，待拍板清单第 33 项）：管理员删节点时，
-- 没到期的独立节点授权按剩余天数退到余额，给被退款的用户发一条站内通知，写明节点名与退款金额。只有站内信一个渠道。
-- 与 registry_node_refund.go 逐字一致（TestSeedTemplatesMatchRegistry 对照）。
-- 锁与耗时：插 1 行模板，瞬间完成。
-- 预检：无（新模板码）。
-- 失败回滚：整笔回滚，库停在上一版，重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

INSERT INTO notification_templates (code, channel, subject, body) VALUES
('node.grant_refunded', 'inapp', '单买的线路已下线，费用已退回',
'你单独购买的线路「{{node}}」已被管理员下线，没用完的 {{amount}} 已按剩余天数退回你的余额，可以在「钱包」里查看。');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';
DELETE FROM notification_templates WHERE code = 'node.grant_refunded';
