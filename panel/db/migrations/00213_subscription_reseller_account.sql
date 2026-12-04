-- +goose Up
-- 分销订阅的挂靠账号：分销中心给每份分销订阅建一个普通用户账号（邮箱 = 分销商邮箱本地部分-六位编号@同域名，
-- 邀请人 = 分销商），这里记它是哪个账号。订阅仍记在分销商名下（user_id 不变）：扣款、续费、退款、销毁、
-- 分销中心的操作权限都照旧；挂靠账号只用来按账号区分客户（风控、排查是谁）。
-- 空 = 还没建（老订阅由分销中心「补建账号」或后台命令补上）。账号被清除时置空，订阅不受影响。
--
-- 锁与耗时：ADD COLUMN 不带缺省值只改目录；部分索引在空列上建，subscriptions 当前行数下是秒级以内。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscriptions
  ADD COLUMN account_user_id uuid REFERENCES users(id) ON DELETE SET NULL;

-- 一个挂靠账号只挂一份分销订阅
CREATE UNIQUE INDEX subscriptions_account_user_key ON subscriptions (account_user_id)
  WHERE account_user_id IS NOT NULL;

ALTER TABLE subscriptions
  ADD CONSTRAINT subscriptions_account_only_reseller CHECK (account_user_id IS NULL OR reseller);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscriptions DROP CONSTRAINT subscriptions_account_only_reseller;
DROP INDEX subscriptions_account_user_key;
ALTER TABLE subscriptions DROP COLUMN account_user_id;
