-- +goose Up
-- 工单图片存 WebP（00216）：图片在浏览器里压好（Squoosh 编码器出 WebP）并出缩略图，面板只按块核对、剥掉附加块，
-- 不再解码重编码，所以 mime 多一种 image/webp。属主 support。
--
-- 锁与耗时：换 mime 的 CHECK 要 ACCESS EXCLUSIVE 并扫一遍附件表（短期数据，千级以内，瞬间完成）。
-- 预检：SELECT count(*) FROM ticket_attachments;（预期千级以内）。
-- 失败回滚：整笔回滚，库保持 00215 的状态，拿不到锁（5 秒）就排查长事务后重跑。
-- 部署后照常重跑 configure-app-role.sql（没有新表、新函数，授权不变）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE ticket_attachments DROP CONSTRAINT ticket_attachments_mime_check;
ALTER TABLE ticket_attachments ADD CONSTRAINT ticket_attachments_mime_check
  CHECK (mime IN ('image/jpeg', 'image/png', 'image/webp'));

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';
-- WebP 的图在 00136 的形状里放不下，直接删掉；字节随外键级联删。
-- 不可逆的部分：这些图片本来就是短期数据（关单即删），丢了只影响还开着的工单里的 WebP 图。
DELETE FROM ticket_attachments WHERE mime = 'image/webp';
ALTER TABLE ticket_attachments DROP CONSTRAINT ticket_attachments_mime_check;
ALTER TABLE ticket_attachments ADD CONSTRAINT ticket_attachments_mime_check
  CHECK (mime IN ('image/jpeg', 'image/png'));
