-- +goose Up
-- giftcard：礼品卡模板软删（C2；用户 11-30 定，待拍板清单第 39 项）。属 giftcard 模块。
--
-- 从没生成过卡密、批次、兑换的模板物理删除（盲盒奖品表 gift_card_prizes 随之级联）；用过的软删：打上 deleted_at / deleted_by
-- 并归档（与原有的「归档」同一状态：不能再生成卡密，没用的卡密也不能再兑换），从后台默认列表消失，兑换记录照常显示原名。
-- 只有 giftcard 的 repo 读写这两列。gift_card_templates_deleted_archived：已删除的一定是 archived，库里钉住。
-- 锁与耗时（一个事务）：模板表是小表，加可空列只改目录，CHECK 扫一遍全表，毫秒级。表上的禁 TRUNCATE 触发器不受影响。
--   deleted_by 的外键要在 users 上拿 SHARE ROW EXCLUSIVE 锁并持到提交：这期间 users 不能写（注册、登录记时间、改资料会等），读不受影响；
--   新列全是空值，外键校验扫一遍这张小表就过，整笔毫秒级。users 上有长事务时拿不到锁，5 秒 lock_timeout 后整笔回滚。
--   预检：无需。
--   失败回滚：任一步失败整笔回滚，库停在上一版，重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE gift_card_templates ADD COLUMN deleted_at timestamptz;
ALTER TABLE gift_card_templates ADD COLUMN deleted_by uuid REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE gift_card_templates ADD CONSTRAINT gift_card_templates_deleted_by_needs_at CHECK (deleted_at IS NOT NULL OR deleted_by IS NULL);
ALTER TABLE gift_card_templates ADD CONSTRAINT gift_card_templates_deleted_archived CHECK (deleted_at IS NULL OR status = 'archived');

-- +goose Down
-- 软删标记随列一起去掉；被软删的模板仍是 archived，退回后后台照常列出。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';
ALTER TABLE gift_card_templates DROP CONSTRAINT gift_card_templates_deleted_archived;
ALTER TABLE gift_card_templates DROP CONSTRAINT gift_card_templates_deleted_by_needs_at;
ALTER TABLE gift_card_templates DROP COLUMN deleted_by;
ALTER TABLE gift_card_templates DROP COLUMN deleted_at;
