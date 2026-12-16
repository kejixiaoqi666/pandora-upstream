-- +goose Up
-- 分销礼品卡按兑换日计价（xiaobai 定）。旧卡已预付，旧程序写入也沿用预付。
-- 锁与耗时：两张表 ACCESS EXCLUSIVE，常量缺省不重写，校验扫描卡表。
-- 预检：SELECT count(*) FROM reseller_gift_cards;
-- 失败回滚：事务整体撤回，低峰重试。已有按兑换扣款的批次不能退库。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';
ALTER TABLE reseller_gift_card_batches ADD COLUMN pay_on_redeem boolean NOT NULL DEFAULT false;
ALTER TABLE reseller_gift_cards
  ADD COLUMN pay_on_redeem boolean NOT NULL DEFAULT false,
  ALTER COLUMN subscription_id DROP NOT NULL,
  ADD CONSTRAINT reseller_gift_cards_settlement CHECK (
    (subscription_id IS NULL) = (pay_on_redeem AND redeemed_at IS NULL)
    AND (subscription_id IS NOT NULL OR unit_price = 0)),
  DROP CONSTRAINT reseller_gift_cards_shape,
  ADD CONSTRAINT reseller_gift_cards_shape CHECK (
    (voided_at IS NULL OR ((pay_on_redeem OR revealed_at IS NULL) AND redeemed_at IS NULL))
    AND (redeemed_at IS NULL OR revealed_at IS NOT NULL)
    AND ((redeemed_at IS NULL) = (holder_id_hash IS NULL))
    AND ((redeemed_at IS NULL) = (holder_secret IS NULL))
    AND ((redeemed_at IS NULL) = (holder_id_sealed IS NULL))
    AND ((redeemed_at IS NULL AND voided_at IS NULL) = (code_sealed IS NOT NULL)));

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';
LOCK TABLE reseller_gift_card_batches, reseller_gift_cards IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT FROM reseller_gift_card_batches WHERE pay_on_redeem)
     OR EXISTS (SELECT FROM reseller_gift_cards WHERE pay_on_redeem) THEN
    RAISE EXCEPTION '已有按兑换扣款的礼品卡，不能退回预付结构';
  END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE reseller_gift_cards
  DROP CONSTRAINT reseller_gift_cards_settlement,
  DROP CONSTRAINT reseller_gift_cards_shape,
  ALTER COLUMN subscription_id SET NOT NULL,
  DROP COLUMN pay_on_redeem,
  ADD CONSTRAINT reseller_gift_cards_shape CHECK (
    (voided_at IS NULL OR (revealed_at IS NULL AND redeemed_at IS NULL))
    AND (redeemed_at IS NULL OR revealed_at IS NOT NULL)
    AND ((redeemed_at IS NULL) = (holder_id_hash IS NULL))
    AND ((redeemed_at IS NULL) = (holder_secret IS NULL))
    AND ((redeemed_at IS NULL) = (holder_id_sealed IS NULL))
    AND ((redeemed_at IS NULL AND voided_at IS NULL) = (code_sealed IS NOT NULL)));
ALTER TABLE reseller_gift_card_batches DROP COLUMN pay_on_redeem;
