-- +goose Up
-- 删掉工单的指派与内部备注两列（功能已在 7b730912 下线，用户 2026-11-20 确认可删）：
--   tickets.assigned_to（连带外键 tickets_assigned_to_fkey 与部分索引 tickets_assigned_idx）
--   ticket_messages.internal_note（连带 CHECK ticket_messages_internal_only_from_staff）
--
-- 锁与耗时：两张表各一次 ALTER TABLE DROP COLUMN，只改目录、不重写表，拿 ACCESS EXCLUSIVE 极短；
--   与行数无关（线上 tickets 426 行、ticket_messages 2042 行）。DROP COLUMN 不触发 ticket_messages_append_only / tickets_deny_* 这类行或语句触发器。
-- 预检（上线前线上已查）：SELECT count(*) FROM tickets WHERE assigned_to IS NOT NULL;（0）
--       SELECT count(*) FROM ticket_messages WHERE internal_note;（0）
--       没有函数体、视图引用这两列（pg_proc.prosrc、pg_get_viewdef 都查过）。
-- 失败回滚：整个迁移在一个事务里，失败即全部回滚，两列原样；修好后重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

DROP INDEX IF EXISTS tickets_assigned_idx;
ALTER TABLE tickets DROP COLUMN assigned_to;

-- 内部备注先删掉再删列（P3.4 审查后补，2026-11-30；用户定内部备注跟原版去掉）：只删标记、留下行的话，
-- 支持模块读消息已不按内部备注过滤，客服之间的备注会变成用户看得见。删掉比泄露安全。
-- ticket_messages 是只追加表，以属主角色临时 replica 绕开语句级守卫；replica 下外键不级联，挂在这些消息上的附件与
-- 修订一并先删（Telegram 映射挂在工单上，不挂在消息上）。已跑过本迁移的库（预检 0 行）不重跑，不受影响。
SET LOCAL session_replication_role = replica;
DELETE FROM ticket_attachment_blobs WHERE attachment_id IN (
  SELECT a.id FROM ticket_attachments a JOIN ticket_messages m ON m.id = a.message_id WHERE m.internal_note);
DELETE FROM ticket_attachments a USING ticket_messages m WHERE m.id = a.message_id AND m.internal_note;
DELETE FROM ticket_message_revisions r USING ticket_messages m WHERE m.id = r.message_id AND m.internal_note;
DELETE FROM ticket_messages WHERE internal_note;
SET LOCAL session_replication_role = origin;

ALTER TABLE ticket_messages DROP CONSTRAINT ticket_messages_internal_only_from_staff;
ALTER TABLE ticket_messages DROP COLUMN internal_note;

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

-- 只还原结构：指派关系与内部备注标记在 Up 时已随列丢弃（线上本来就是 0 行），退回后全部为空 / false。
ALTER TABLE tickets ADD COLUMN assigned_to uuid REFERENCES users(id) ON DELETE SET NULL;
CREATE INDEX tickets_assigned_idx ON tickets (assigned_to) WHERE assigned_to IS NOT NULL;

ALTER TABLE ticket_messages ADD COLUMN internal_note boolean NOT NULL DEFAULT false;
ALTER TABLE ticket_messages ADD CONSTRAINT ticket_messages_internal_only_from_staff
  CHECK (NOT internal_note OR author_kind IN ('agent', 'system'));
