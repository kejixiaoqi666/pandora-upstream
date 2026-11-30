-- +goose Up
-- payment 模块（payment_providers 归 payment）：Xboard 自带网关里我们还缺的三个——Coinbase Commerce（coinbase）、
-- MGate（mgate）、支付宝当面付（alipay_f2f）。只放宽 adapter 的 CHECK，不加列：
-- 凭据照旧封存在 credentials_sealed 里（商户号位、密钥位、Webhook 密钥位各放什么见 payment/service/types.go 的 credentials 注释）。
--
-- 锁与耗时（整个迁移一个事务）：payment_providers 只有几行，换 CHECK 瞬间完成；
-- 持有 ACCESS EXCLUSIVE 到提交，期间建意图、回调入账读渠道表会短暂等待，lock_timeout 5 秒兜底。
-- 失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库保持原样，换低峰重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_adapter_check;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_adapter_check
  CHECK (adapter IN ('epay', 'btcpay', 'coinpayments', 'coinbase', 'mgate', 'alipay_f2f', 'offline'));

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

-- 旧 CHECK 不收这三种：有就拒绝回退，先在后台把对应渠道处理掉（停用不够，行还在表里，要删或者保留新结构）。
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM payment_providers WHERE adapter IN ('coinbase', 'mgate', 'alipay_f2f')) THEN
    RAISE EXCEPTION '还有 Coinbase / MGate / 支付宝当面付渠道，旧结构放不下，不能回退 00083';
  END IF;
END $$;
-- +goose StatementEnd

ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_adapter_check;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_adapter_check
  CHECK (adapter IN ('epay', 'btcpay', 'coinpayments', 'offline'));
