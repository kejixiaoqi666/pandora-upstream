-- +goose Up
-- 分销礼品卡（用户 12-13 定）：分销商在分销中心批量开卡，每张卡一对一绑一份待激活的分销订阅（开卡即按分销价扣余额，
-- 与批量开同一条路）；客户在公共兑换站凭卡密兑换、查询这张卡、重置订阅链接。卡密只存 HMAC（查找）与封存密文（分销商可再复制），
-- code_tail 是末 4 位明文，列表里给人认卡。属 reseller 模块。
--   resellers.intro / about：分销商的简介（导入页顶部一句）与介绍（导入页底部「关于我们」），只出现在他卖出的订阅的导入页里。
--
-- 锁与耗时：新建表不碰已有数据；resellers 加两列带常量默认值，PG 11+ 只改目录，CHECK 按缺省值校验已有行（分销商几十到几百行，毫秒级），
-- lock_timeout 5 秒拿不到就失败。失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

CREATE TABLE reseller_cards (
  id              uuid        PRIMARY KEY DEFAULT uuidv7(),
  -- 不设外键：彻底清除用户（purge_user_data，replica 模式下外键不跑）会删 resellers 行，而分销订阅有订单钉着不删，卡行随订阅与订单一同保留
  reseller_id     uuid        NOT NULL,
  subscription_id uuid        NOT NULL UNIQUE REFERENCES subscriptions(id),
  batch_id        uuid        NOT NULL,
  code_hash       bytea       NOT NULL UNIQUE,
  code_sealed     bytea       NOT NULL,
  code_tail       text        NOT NULL CHECK (char_length(code_tail) = 4),
  unit_price      numeric(12,2) NOT NULL CHECK (unit_price >= 0),
  redeemed_at     timestamptz,
  created_at      timestamptz NOT NULL DEFAULT now()
);
-- 分销中心按卡列表、开卡记录都按「本人 + 新的在前」取
CREATE INDEX reseller_cards_owner_idx ON reseller_cards (reseller_id, created_at DESC, id DESC);

ALTER TABLE resellers
  ADD COLUMN intro text NOT NULL DEFAULT '' CHECK (char_length(intro) <= 30),
  ADD COLUMN about text NOT NULL DEFAULT '' CHECK (char_length(about) <= 500);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE resellers DROP COLUMN about, DROP COLUMN intro;
DROP TABLE reseller_cards;
