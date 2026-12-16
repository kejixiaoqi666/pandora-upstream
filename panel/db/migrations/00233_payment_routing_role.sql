-- +goose Up
-- 用户定：payment 渠道分主收、普通、备用；暂停收单不释放主收位置。
-- 锁与耗时：payment_providers 持 ACCESS EXCLUSIVE 到提交，检查与建索引线性扫描渠道小表，预计毫秒级。
-- 预检：SELECT count(*) FROM payment_providers; 若达百万行，拆分校验和并发建索引。
-- 失败回滚：任一步超时或失败整笔回滚，低峰重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

ALTER TABLE payment_providers ADD COLUMN routing_role text NOT NULL DEFAULT 'normal'
    CHECK (routing_role IN ('primary', 'normal', 'backup'));
CREATE UNIQUE INDEX payment_providers_one_primary ON payment_providers (routing_role)
    WHERE routing_role = 'primary' AND deleted_at IS NULL;

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

LOCK TABLE payment_providers IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM payment_providers WHERE deleted_at IS NULL AND routing_role <> 'normal') THEN
        RAISE EXCEPTION '请先将主收和备用渠道改回普通';
    END IF;
END
$$;
-- +goose StatementEnd
DROP INDEX payment_providers_one_primary;
ALTER TABLE payment_providers DROP COLUMN routing_role;
