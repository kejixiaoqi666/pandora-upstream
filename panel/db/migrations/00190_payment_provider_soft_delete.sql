-- +goose Up
-- payment：收款渠道软删（C2；用户 11-30 定，待拍板清单第 39 项）。属 payment 模块。
--
-- 从没有过支付意图、收款、回调事件的渠道物理删除；用过的软删：打上 deleted_at / deleted_by 并停收新单，
-- 从后台默认列表与用户端付款方式里消失，订单里照常显示原名。「启用」原样保留：在途的支付、迟到款、退款回调照常按这把密钥核对入账，
-- 不因删除丢钱（停用会让回调被拒）。只有 payment 的 repo 读写这两列。
--   payment_providers_deleted_closed：已删除的一定不收新单，库里钉住。
-- 锁与耗时（一个事务）：渠道表是十行量级的小表，加可空列只改目录，CHECK 扫一遍全表，毫秒级。
--   deleted_by 的外键要在 users 上拿 SHARE ROW EXCLUSIVE 锁并持到提交：这期间 users 不能写（注册、登录记时间、改资料会等），读不受影响；
--   新列全是空值，外键校验扫一遍这张小表就过，整笔毫秒级。users 上有长事务时拿不到锁，5 秒 lock_timeout 后整笔回滚。
--   预检：无需。
--   失败回滚：任一步失败整笔回滚，库停在上一版，重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE payment_providers ADD COLUMN deleted_at timestamptz;
ALTER TABLE payment_providers ADD COLUMN deleted_by uuid REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_deleted_by_needs_at CHECK (deleted_at IS NOT NULL OR deleted_by IS NULL);
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_deleted_closed CHECK (deleted_at IS NULL OR NOT accepting_new);

-- +goose Down
-- 软删标记随列一起去掉；被软删的渠道仍不收新单，退回后后台照常列出。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';
ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_deleted_closed;
ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_deleted_by_needs_at;
ALTER TABLE payment_providers DROP COLUMN deleted_by;
ALTER TABLE payment_providers DROP COLUMN deleted_at;
