-- +goose Up
-- 支付类型自由填写（payment 模块，V-83 第三批）：易支付渠道的「支付类型」不再只能是 alipay / wxpay。
-- 接 GMPay 这类自建 USDT 网关时，类型是 usdt.binance、usdt.polygon 这样的「币.链」选择器；Xboard 的易支付也是自由填写（alipay、wxpay、qqpay 等）。
-- 放宽三处：渠道表的方式白名单与默认方式、支付意图与收款记录里留的方式串（允许点号）。
--
-- 锁与耗时：表都很小（渠道个位数、意图与收款记录为订单量级）；DROP / ADD CONSTRAINT 会短暂持有 ACCESS EXCLUSIVE 锁并扫全表校验新约束，
--   lock_timeout 5s 拿不到锁就失败，不排队。放宽后的约束对已有行必然成立，校验不会失败。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_methods_check;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_methods_check
  CHECK (jsonb_typeof(methods) = 'array' AND jsonb_array_length(methods) <= 8);
ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_default_method_check;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_default_method_check
  CHECK (default_method ~ '^[a-z0-9_.]{0,32}$');

ALTER TABLE payment_intents DROP CONSTRAINT payment_intents_method_check;
ALTER TABLE payment_intents ADD CONSTRAINT payment_intents_method_check
  CHECK (method ~ '^[a-z0-9_.]{0,32}$');

ALTER TABLE payments DROP CONSTRAINT payments_method_check;
ALTER TABLE payments ADD CONSTRAINT payments_method_check
  CHECK (method ~ '^[a-z0-9_.]{1,32}$');

-- +goose Down
-- 回退到只认 alipay / wxpay：已经存了别的类型的行会让回退失败（先把这些渠道改回或删掉，意图与收款记录里的点号方式串需先处理）。
SET LOCAL lock_timeout = '5s';

ALTER TABLE payments DROP CONSTRAINT payments_method_check;
ALTER TABLE payments ADD CONSTRAINT payments_method_check
  CHECK (method ~ '^[a-z0-9_]{1,32}$');

ALTER TABLE payment_intents DROP CONSTRAINT payment_intents_method_check;
ALTER TABLE payment_intents ADD CONSTRAINT payment_intents_method_check
  CHECK (method ~ '^[a-z0-9_]{0,32}$');

ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_default_method_check;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_default_method_check
  CHECK (default_method IN ('', 'alipay', 'wxpay'));
ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_methods_check;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_methods_check
  CHECK (jsonb_typeof(methods) = 'array' AND methods <@ '["alipay", "wxpay"]'::jsonb);
