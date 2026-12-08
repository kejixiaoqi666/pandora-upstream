-- +goose Up
-- notify：订阅不活跃暂停的两个通知模板种子（用户 2026-12-08 定）：预告 subscription.inactive_warning、
-- 已暂停 subscription.inactive_paused，各站内信 / 邮件 / Telegram 三个渠道；与 registry_inactivity.go 逐字一致
-- （TestSeedTemplatesMatchRegistry 对照）。
-- 锁与耗时：插 6 行模板，瞬间完成。
-- 预检：无（新模板码）。
-- 失败回滚：整笔回滚，库停在 00221，重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

INSERT INTO notification_templates (code, channel, subject, body) VALUES
('subscription.inactive_warning', 'inapp', '订阅即将暂停',
'你的「{{plan}}」近期几乎没有使用，{{days}} 天后订阅链接将暂停更新。正常使用节点即可避免；暂停后也可在「我的套餐」一键恢复。'),
('subscription.inactive_warning', 'email', '【{{site}}】你的订阅即将暂停',
'你好，

你的「{{plan}}」近期几乎没有使用，{{days}} 天后订阅链接将暂停更新。
正常使用节点即可避免；暂停后也可登录到「我的套餐」一键恢复，到期日不受影响。

{{subs_url}}

{{site}}'),
('subscription.inactive_warning', 'telegram', '⏸ 订阅即将暂停',
'你的「{{plan}}」近期几乎没有使用，{{days}} 天后订阅链接将暂停更新。暂停后可在「我的套餐」一键恢复：{{subs_url}}'),
('subscription.inactive_paused', 'inapp', '订阅已暂停',
'你的「{{plan}}」因长时间几乎没有使用，订阅链接已暂停更新，到期日不变。到「我的套餐」点「恢复」即可继续使用。'),
('subscription.inactive_paused', 'email', '【{{site}}】你的订阅已暂停',
'你好，

你的「{{plan}}」因长时间几乎没有使用，订阅链接已暂停更新，到期日不变。
登录后到「我的套餐」点「恢复」，再在 App 里更新订阅即可继续使用。

{{subs_url}}

{{site}}'),
('subscription.inactive_paused', 'telegram', '⏸ 订阅已暂停',
'你的「{{plan}}」因长时间几乎没有使用，订阅链接已暂停更新。到「我的套餐」点「恢复」即可继续使用：{{subs_url}}');

-- +goose Down
-- 删掉这两个模板码的投递记录与模板（站内信写入时已渲染好，用户的历史消息保留；去重键留着无害）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

DELETE FROM notification_deliveries WHERE template_code IN ('subscription.inactive_warning', 'subscription.inactive_paused');
DELETE FROM notification_templates WHERE code IN ('subscription.inactive_warning', 'subscription.inactive_paused');
