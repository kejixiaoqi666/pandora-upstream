-- +goose Up
-- 分销挂靠账号的口令（用户 12-04 定）：口令改为随机生成，分销商要能在分销中心看到、复制、导出给发卡网，
-- 所以口令明文用封存密钥加密存一份（AES-256-GCM，附加数据 = 账号 id），只有分销中心按「这份订阅是你的」解开。
-- 客户自己改密、找回密码、后台改密或注销时，写口令的那几处 SQL 同时删掉这一行：之后分销中心显示「客户已改密」，
-- 不再握有客户的新口令。账号被清除时随 users 行级联删除。
--
-- 锁与耗时：新建空表，毫秒级。失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

CREATE TABLE reseller_account_passwords (
  user_id      uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  password_enc bytea NOT NULL CHECK (octet_length(password_enc) BETWEEN 1 AND 1024),
  updated_at   timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

DROP TABLE reseller_account_passwords;
