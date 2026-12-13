-- +goose Up
-- 分销礼品卡（功能来源 PR #228，xiaobai 12-13 定，决策见「分销礼品卡 决策调研」的「决定」）：
--   分销商按分销价批量开卡，一卡一份待激活的分销订阅（subscriptions.gift_card = true）。卡密只存 HMAC 与封存的明文；
--   首次显示、复制或导出完整卡密时记 revealed_at，之后不能自助退款；没取出过的可以退（voided_at）。
--   客户在公共兑换页免注册兑换：设管理密码（Argon2id，holder_secret），当场拿链接，封存的卡密清掉（原卡密失效）；
--   之后凭管理编号（holder_id_hash）与密码查询、换链接。分销商只看兑换状态与时间。
--   resellers 加品牌简介与介绍，兑换后的导入页显示。
--   发布开关 release.reseller.gift_cards 种成关：只管开新卡。不认识礼品卡的旧程序把礼品卡订阅当普通分销订阅
--   （能看链接、换链、销毁），开关关着时新版不写礼品卡订阅，只换程序回滚不留缺口（RUNBOOK 第 10 章）。
-- 属主：reseller_gift_card_batches、reseller_gift_cards 归 reseller；subscriptions.gift_card 归 subscription。
--
-- 锁与耗时：两张新表只加外键；subscriptions、resellers 各加一列带常量缺省值，PG 11+ 只改目录不重写表，
-- 同一语句里的 CHECK 要按缺省值把已有行校验一遍，耗时与行数成正比（subscriptions 万行级，百毫秒内），期间持 ACCESS EXCLUSIVE，
-- lock_timeout 5 秒拿不到就失败。
-- 预检：SELECT count(*) FROM subscriptions; SELECT count(*) FROM resellers。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscriptions
  ADD COLUMN gift_card boolean NOT NULL DEFAULT false,
  ADD CONSTRAINT subscriptions_gift_card_reseller CHECK (NOT gift_card OR reseller);

ALTER TABLE resellers
  ADD COLUMN tagline text NOT NULL DEFAULT '' CHECK (char_length(tagline) <= 60),
  ADD COLUMN intro   text NOT NULL DEFAULT '' CHECK (char_length(intro) <= 500);

CREATE TABLE reseller_gift_card_batches (
  id          uuid          PRIMARY KEY DEFAULT uuidv7(),
  reseller_id uuid          NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
  plan_id     uuid          NOT NULL REFERENCES plans (id) ON DELETE RESTRICT,
  price_id    uuid          NOT NULL REFERENCES prices (id) ON DELETE RESTRICT,
  count       integer       NOT NULL CHECK (count BETWEEN 1 AND 200),
  unit_price  numeric(20,2) NOT NULL CHECK (unit_price >= 0),
  total       numeric(20,2) NOT NULL CHECK (total >= 0),
  created_at  timestamptz   NOT NULL DEFAULT now()
);
CREATE INDEX reseller_gift_card_batches_owner_idx ON reseller_gift_card_batches (reseller_id, created_at DESC);

CREATE TABLE reseller_gift_cards (
  id              uuid          PRIMARY KEY DEFAULT uuidv7(),
  reseller_id     uuid          NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
  batch_id        uuid          NOT NULL REFERENCES reseller_gift_card_batches (id) ON DELETE RESTRICT,
  subscription_id uuid          NOT NULL UNIQUE REFERENCES subscriptions (id) ON DELETE RESTRICT,
  code_hash       bytea         NOT NULL UNIQUE,
  -- 封存的完整卡密：兑换或退款后清空，库里不再留可还原的明文
  code_sealed     bytea,
  code_tail       text          NOT NULL CHECK (char_length(code_tail) = 4),
  unit_price      numeric(20,2) NOT NULL CHECK (unit_price >= 0),
  revealed_at     timestamptz,
  redeemed_at     timestamptz,
  voided_at       timestamptz,
  -- 客户的管理编号（HMAC 用来查、封存的原文在网络重试时原样还给客户）与管理密码（Argon2id PHC），兑换时写
  holder_id_hash   bytea        UNIQUE,
  holder_id_sealed bytea,
  holder_secret    text,
  created_at      timestamptz   NOT NULL DEFAULT now(),
  -- 只有没取出、没兑换的才能作废；兑换前必有取出；兑换与管理凭证同生；兑换或作废后不留明文
  CONSTRAINT reseller_gift_cards_shape CHECK (
    (voided_at IS NULL OR (revealed_at IS NULL AND redeemed_at IS NULL))
    AND (redeemed_at IS NULL OR revealed_at IS NOT NULL)
    AND ((redeemed_at IS NULL) = (holder_id_hash IS NULL))
    AND ((redeemed_at IS NULL) = (holder_secret IS NULL))
    AND ((redeemed_at IS NULL) = (holder_id_sealed IS NULL))
    AND ((redeemed_at IS NULL AND voided_at IS NULL) = (code_sealed IS NOT NULL)))
);
CREATE INDEX reseller_gift_cards_owner_idx ON reseller_gift_cards (reseller_id, created_at DESC);
CREATE INDEX reseller_gift_cards_batch_idx ON reseller_gift_cards (batch_id);

INSERT INTO feature_switches (code, enabled, reason) VALUES
  ('release.reseller.gift_cards', false, '上线验收后打开');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

-- 已经开过礼品卡时退不回去：删掉卡表会丢掉客户的管理凭证，subscriptions.gift_card 一删，
-- 这些订阅在旧程序里就成了分销商能看链接、换链、销毁的普通分销订阅。先人工处理这些卡再决定怎么退。
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM reseller_gift_cards) OR EXISTS (SELECT 1 FROM subscriptions WHERE gift_card) THEN
    RAISE EXCEPTION '已经开过分销礼品卡，不能退回 00230：退了客户的管理凭证会丢，礼品卡订阅会交回分销商';
  END IF;
END
$$;
-- +goose StatementEnd

DELETE FROM feature_switches WHERE code = 'release.reseller.gift_cards';
DROP TABLE reseller_gift_cards;
DROP TABLE reseller_gift_card_batches;
ALTER TABLE resellers DROP COLUMN intro, DROP COLUMN tagline;
ALTER TABLE subscriptions DROP CONSTRAINT subscriptions_gift_card_reseller, DROP COLUMN gift_card;
