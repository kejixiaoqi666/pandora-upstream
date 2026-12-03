-- +goose Up
-- 支付渠道显示顺序（payment 模块）：收银台与后台列表按 sort_order 升序、同值按 code。缺省 100，数小的靠前。
--
-- 锁与耗时：渠道表个位数行；ADD COLUMN 带常量缺省值不重写表，短暂 ACCESS EXCLUSIVE，lock_timeout 5s 拿不到就失败。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE payment_providers ADD COLUMN sort_order integer NOT NULL DEFAULT 100;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_sort_order_check CHECK (sort_order BETWEEN 0 AND 9999);

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_sort_order_check;
ALTER TABLE payment_providers DROP COLUMN sort_order;
