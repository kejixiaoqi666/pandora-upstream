-- +goose Up
-- 每个支付渠道可单独指定「通知域名」（照 Xboard 的支付配置）：渠道异步回调发到这个域名，空 = 沿用全局回调前缀。
-- 用途：有的上游要求回调域名事先在它的后台加白，不同渠道要各配一个域名。
--
-- 锁与耗时：渠道表个位数行；ADD COLUMN 带常量缺省值不重写表，短暂 ACCESS EXCLUSIVE，lock_timeout 5s 拿不到就失败。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE payment_providers ADD COLUMN notify_domain text NOT NULL DEFAULT '';
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_notify_domain_check
  CHECK (notify_domain = '' OR (char_length(notify_domain) <= 200 AND notify_domain ~ '^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?$'));

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_notify_domain_check;
ALTER TABLE payment_providers DROP COLUMN notify_domain;
