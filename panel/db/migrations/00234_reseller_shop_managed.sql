-- +goose Up
-- 分销模块：用户定新开卡兑换后归店铺，旧卡仍归持有人。重试只存绑定原链接的摘要。
-- 锁与耗时：ACCESS EXCLUSIVE 阻塞卡表读写，校验扫描一次，不回填。
-- 预检：SELECT count(*) FROM reseller_gift_cards; 百万行级先拆分校验。
-- 失败回滚：事务自动撤销，避开长事务重跑；已有新卡只退程序，不退库。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE reseller_gift_cards
  ADD COLUMN shop_managed boolean NOT NULL DEFAULT false,
  ADD COLUMN retry_hash bytea,
  DROP CONSTRAINT reseller_gift_cards_shape,
  ADD CONSTRAINT reseller_gift_cards_shape CHECK (
    (voided_at IS NULL OR ((pay_on_redeem OR revealed_at IS NULL) AND redeemed_at IS NULL))
    AND (redeemed_at IS NULL OR revealed_at IS NOT NULL)
    AND (NOT shop_managed OR pay_on_redeem)
    AND ((shop_managed AND redeemed_at IS NOT NULL) = (retry_hash IS NOT NULL))
    AND (retry_hash IS NULL OR octet_length(retry_hash) = 32)
    AND ((shop_managed OR redeemed_at IS NULL) = (holder_id_hash IS NULL))
    AND ((shop_managed OR redeemed_at IS NULL) = (holder_secret IS NULL))
    AND ((shop_managed OR redeemed_at IS NULL) = (holder_id_sealed IS NULL))
    AND ((redeemed_at IS NULL AND voided_at IS NULL) = (code_sealed IS NOT NULL))) NOT VALID;
ALTER TABLE reseller_gift_cards VALIDATE CONSTRAINT reseller_gift_cards_shape;

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';
LOCK TABLE reseller_gift_cards IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT FROM reseller_gift_cards WHERE shop_managed) THEN
    RAISE EXCEPTION '已有店铺管理的礼品卡，不能退回持有人管理';
  END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE reseller_gift_cards
  DROP CONSTRAINT reseller_gift_cards_shape,
  DROP COLUMN retry_hash,
  DROP COLUMN shop_managed,
  ADD CONSTRAINT reseller_gift_cards_shape CHECK (
    (voided_at IS NULL OR ((pay_on_redeem OR revealed_at IS NULL) AND redeemed_at IS NULL))
    AND (redeemed_at IS NULL OR revealed_at IS NOT NULL)
    AND ((redeemed_at IS NULL) = (holder_id_hash IS NULL))
    AND ((redeemed_at IS NULL) = (holder_secret IS NULL))
    AND ((redeemed_at IS NULL) = (holder_id_sealed IS NULL))
    AND ((redeemed_at IS NULL AND voided_at IS NULL) = (code_sealed IS NOT NULL)));
