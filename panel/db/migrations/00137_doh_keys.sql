-- +goose Up
-- subscription：站点级 DoH 密钥（用户 2026-11-11「应该绑定机场而不是和用户扯关系」）。
-- 密钥不属于任何用户 / 订阅 / 套餐，只能查伪装域名表；后台可建多把带标签的密钥（自用、借给别的机场），各自限额、可吊销。
--   key_hash         密钥的 sha256（32 字节），唯一；明文只在创建时显示一次，库里不存
--   key_hint         明文末 4 位，仅供后台辨认
--   limit_per_hour   这把密钥每小时的查询上限（1–1000000）
--   last_used_at     最近使用时间（应用侧最多每 5 分钟写一次）
--
-- 锁与耗时：只新建一张空表，不碰既有表，无长锁。
-- 预检：无（新表）。
-- 失败回滚：整个迁移一个事务，失败即回滚，库停在 00136；重跑 migrate up。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

CREATE TABLE subscription_doh_keys (
  id             uuid PRIMARY KEY,
  label          text        NOT NULL,
  key_hash       bytea       NOT NULL,
  key_hint       text        NOT NULL,
  limit_per_hour integer     NOT NULL DEFAULT 20000,
  status         text        NOT NULL DEFAULT 'active',
  note           text        NOT NULL DEFAULT '',
  created_at     timestamptz NOT NULL DEFAULT now(),
  revoked_at     timestamptz,
  last_used_at   timestamptz,
  CONSTRAINT subscription_doh_keys_label_len CHECK (char_length(label) BETWEEN 1 AND 40),
  CONSTRAINT subscription_doh_keys_hash_len CHECK (octet_length(key_hash) = 32),
  CONSTRAINT subscription_doh_keys_hint_len CHECK (char_length(key_hint) = 4),
  CONSTRAINT subscription_doh_keys_limit_range CHECK (limit_per_hour BETWEEN 1 AND 1000000),
  CONSTRAINT subscription_doh_keys_status CHECK (status IN ('active', 'revoked')),
  CONSTRAINT subscription_doh_keys_note_len CHECK (char_length(note) <= 200),
  CONSTRAINT subscription_doh_keys_revoked_shape CHECK ((status = 'revoked') = (revoked_at IS NOT NULL)),
  CONSTRAINT subscription_doh_keys_hash_key UNIQUE (key_hash),
  CONSTRAINT subscription_doh_keys_label_key UNIQUE (label)
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

-- 回滚会丢掉所有已发的密钥（借出去的 DoH 链接随即失效）。先回滚代码再回滚迁移。
DROP TABLE subscription_doh_keys;
