-- +goose Up
-- promo：优惠码软删（C2；用户 11-30 定，待拍板清单第 39 项）。属 promo 模块。
--
-- 从没被订单或核销记录引用过的优惠码物理删除（coupon_plans 随之级联）；引用过的软删：打上 deleted_at / deleted_by 并停用，
-- 从后台默认列表消失，订单里照常显示原代码。只有 promo 的 repo 读写这两列。
--   coupons_deleted_paused：已删除的一定是 paused（不能再用），库里钉住。
-- 锁与耗时（一个事务）：coupons 是小表（百行量级），加可空列只改目录，CHECK 扫一遍全表，毫秒级。
--   deleted_by 的外键要在 users 上拿 SHARE ROW EXCLUSIVE 锁并持到提交：这期间 users 不能写（注册、登录记时间、改资料会等），读不受影响；
--   新列全是空值，外键校验扫一遍这张小表就过，整笔毫秒级。users 上有长事务时拿不到锁，5 秒 lock_timeout 后整笔回滚。
--   预检：无需。
--   失败回滚：任一步失败整笔回滚，库停在上一版，重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE coupons ADD COLUMN deleted_at timestamptz;
ALTER TABLE coupons ADD COLUMN deleted_by uuid REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE coupons ADD CONSTRAINT coupons_deleted_by_needs_at CHECK (deleted_at IS NOT NULL OR deleted_by IS NULL);
ALTER TABLE coupons ADD CONSTRAINT coupons_deleted_paused CHECK (deleted_at IS NULL OR status = 'paused');

-- +goose Down
-- 软删标记随列一起去掉；被软删的优惠码仍是 paused，退回后后台照常列出。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';
ALTER TABLE coupons DROP CONSTRAINT coupons_deleted_paused;
ALTER TABLE coupons DROP CONSTRAINT coupons_deleted_by_needs_at;
ALTER TABLE coupons DROP COLUMN deleted_by;
ALTER TABLE coupons DROP COLUMN deleted_at;
