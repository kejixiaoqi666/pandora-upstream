-- +goose Up
-- catalog：套餐软删（C2；用户 11-30 定，待拍板清单第 35、36 项）。属 catalog 模块。
--
-- 用过的套餐（被订阅、订单、礼品卡、试用、独立节点、优惠券或定向公告引用）删不掉，改成软删：打上 deleted_at / deleted_by，
-- 从后台默认列表消失（筛「已删除」才看得到），老用户跑到到期、不能续费，也不能新购、换入、叠加；订单、账本照常显示原名。
-- 从没用过的仍由 purge_plan 物理删除（00175）。只有 catalog 的 repo 读写这两列。
--   plans_deleted_closed：已删除的套餐新购、续费、换入三个开关都关、不可见——不靠代码记得关，库里钉住。
-- 已归档的套餐（第 36 项）：00113 把 archived 改成了草稿，那些行认得出来（草稿只有 00113 会让它带着 current_version_id，
-- 见 00113 的头注释），这里转成「已删除」，不让它们变回可编辑的草稿。从没发布过就归档的认不出，它们也没人用过。
-- 锁与耗时（一个事务）：plans 是几十行的小表，加可空列只改目录，CHECK 扫一遍全表，毫秒级；ACCESS EXCLUSIVE 持到提交。
--   deleted_by 的外键要在 users 上拿 SHARE ROW EXCLUSIVE 锁并持到提交：这期间 users 不能写（注册、登录记时间、改资料会等），读不受影响；
--   新列全是空值，外键校验扫一遍这张小表就过，整笔毫秒级。users 上有长事务时拿不到锁，5 秒 lock_timeout 后整笔回滚。
--   预检：SELECT count(*) FROM plans WHERE status = 'draft' AND current_version_id IS NOT NULL;   -- 会被转成已删除的行数
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库停在上一版，换低峰重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE plans ADD COLUMN deleted_at timestamptz;
ALTER TABLE plans ADD COLUMN deleted_by uuid REFERENCES users(id) ON DELETE SET NULL;

UPDATE plans
   SET deleted_at = now(), visibility = 'hidden', recommended = false,
       allow_new_purchase = false, allow_renewal = false, allow_upgrade = false,
       row_version = row_version + 1, updated_at = now()
 WHERE status = 'draft' AND current_version_id IS NOT NULL;

ALTER TABLE plans ADD CONSTRAINT plans_deleted_by_needs_at CHECK (deleted_at IS NOT NULL OR deleted_by IS NULL);
ALTER TABLE plans ADD CONSTRAINT plans_deleted_closed CHECK (
  deleted_at IS NULL OR (NOT allow_new_purchase AND NOT allow_renewal AND NOT allow_upgrade AND visibility = 'hidden'));

-- +goose Down
-- 软删标记随列一起去掉；被软删的套餐仍是「不可见、不卖、不续费」（开关已关），退回后后台照常列出、可以再编辑。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';
ALTER TABLE plans DROP CONSTRAINT plans_deleted_closed;
ALTER TABLE plans DROP CONSTRAINT plans_deleted_by_needs_at;
ALTER TABLE plans DROP COLUMN deleted_by;
ALTER TABLE plans DROP COLUMN deleted_at;
