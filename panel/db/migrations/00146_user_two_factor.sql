-- +goose Up
-- 两步验证（2026-11-13 批 7，用户定「2FA 和正常登录都支持」：账号自选开关，开了的登录多要一次动态码）：
--   user_totp：每个账号至多一把 TOTP 密钥（RFC 6238，30 秒、6 位）。密钥只存封存密文（AAD 带用户 id），
--     enabled_at 为空是「扫了码还没输对第一个码」的待开启状态，重新开始会覆盖；last_step 是最近一次用过的时间片，
--     同一时间片的码不能用第二次（防重放）。
--   user_totp_recovery：开启时给的 10 个一次性恢复码，只存 HMAC；用过记 used_at，不删（审计用了第几个没意义，留着判重）。
--   属主 identity；关闭、后台替用户关闭、注销、彻底删除时整组删掉。
--
-- 锁与耗时：新建两张空表，只加对 users 的外键，瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE user_totp (
  user_id    uuid        PRIMARY KEY REFERENCES users (id),
  secret_enc bytea       NOT NULL CHECK (octet_length(secret_enc) BETWEEN 1 AND 256),
  created_at timestamptz NOT NULL DEFAULT now(),
  enabled_at timestamptz,
  last_step  bigint      NOT NULL DEFAULT 0 CHECK (last_step >= 0)
);

CREATE TABLE user_totp_recovery (
  user_id   uuid        NOT NULL REFERENCES users (id),
  code_hash bytea       NOT NULL CHECK (octet_length(code_hash) = 32),
  used_at   timestamptz,
  PRIMARY KEY (user_id, code_hash)
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- 回滚后所有账号回到只用口令登录（开过 2FA 的人要重新开）；没有别处引用这两张表
DROP TABLE user_totp_recovery;
DROP TABLE user_totp;
