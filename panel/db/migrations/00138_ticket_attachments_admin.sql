-- +goose Up
-- 客服回复带图（00138）：后台客服在工单回复里也能发图片。属主 support。
--
-- 设计（DEV-LEDGER「工单图片附件」后台一节）：
--   - ticket_attachments 加 admin_id（上传的客服，users.id）；user_id 放开可空，两者恰好一个非空。
--   - 客服的图只在已有工单里上传（没有建单前暂存），所以 admin_id 非空时 ticket_id 必须非空。
--   - 有图的客服回复可以没有文字：正文检查再放开「客服、空串」；系统消息仍至少 1 个字。是否带图由 service 校验。
--   - purge_user_data、对账任务按 user_id 或 ticket_id 删，user_id 为空的行比较结果不为真，不用改：
--     客服的图跟着工单走（关单、对账、清除用户时按 ticket_id 一起删）。
--
-- 锁与耗时：ticket_attachments 加列（可空、无默认值，只改目录）、去 NOT NULL、加两条 CHECK 要 ACCESS EXCLUSIVE，
--   CHECK 扫一遍附件表（短期数据，千级以内）；ticket_messages 换正文检查要 ACCESS EXCLUSIVE 并扫一遍全表（万级，秒内）。
-- 预检：SELECT count(*) FROM ticket_attachments; SELECT count(*) FROM ticket_messages;（预期千级、万级以内）。
-- 失败回滚：整笔回滚，库保持 00137 的状态，拿不到锁（5 秒）就排查长事务后重跑。
-- 部署后照常重跑 configure-app-role.sql（没有新表、新函数，授权不变）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

-- 上传的客服；为空 = 用户上传
ALTER TABLE ticket_attachments ADD COLUMN admin_id uuid REFERENCES users (id) ON DELETE RESTRICT;
ALTER TABLE ticket_attachments ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE ticket_attachments ADD CONSTRAINT ticket_attachments_one_owner CHECK (num_nonnulls(user_id, admin_id) = 1);
ALTER TABLE ticket_attachments ADD CONSTRAINT ticket_attachments_admin_needs_ticket CHECK (admin_id IS NULL OR ticket_id IS NOT NULL);

-- 有图的用户或客服回复可以不写字；系统消息仍至少 1 个字
ALTER TABLE ticket_messages DROP CONSTRAINT ticket_messages_body_check;
ALTER TABLE ticket_messages ADD CONSTRAINT ticket_messages_body_check
  CHECK (char_length(body) BETWEEN 1 AND 5000 OR (author_kind IN ('user', 'agent') AND body = ''));

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';
-- 客服上传的图在 00136 的形状里放不下（user_id 非空），直接删掉；字节随外键级联删。
-- 不可逆的部分：这些图片本来就是短期数据（关单即删），丢了只影响还开着的工单里客服发过的图。
DELETE FROM ticket_attachments WHERE admin_id IS NOT NULL;
ALTER TABLE ticket_attachments DROP CONSTRAINT ticket_attachments_admin_needs_ticket;
ALTER TABLE ticket_attachments DROP CONSTRAINT ticket_attachments_one_owner;
ALTER TABLE ticket_attachments ALTER COLUMN user_id SET NOT NULL;
ALTER TABLE ticket_attachments DROP COLUMN admin_id;

-- 还原 00136 的正文检查。Up 之后可能已有客服的空正文消息（只追加，不能删），所以 NOT VALID：只管以后写入的行。
ALTER TABLE ticket_messages DROP CONSTRAINT ticket_messages_body_check;
ALTER TABLE ticket_messages ADD CONSTRAINT ticket_messages_body_check
  CHECK (char_length(body) BETWEEN 1 AND 5000 OR (author_kind = 'user' AND body = '')) NOT VALID;
