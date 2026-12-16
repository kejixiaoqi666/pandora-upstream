-- +goose Up
-- 分销商自定义兑换域名（reseller）。新表无回填，外键短锁 resellers；无需预检，超时整笔回滚。
SET LOCAL lock_timeout = '3s';
SET LOCAL statement_timeout = '15s';

CREATE TABLE reseller_shop_domains (
    owner uuid PRIMARY KEY REFERENCES resellers(user_id) ON DELETE CASCADE,
    host text NOT NULL CHECK (length(host) <= 240 AND host ~ '^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$'),
    challenge uuid NOT NULL DEFAULT gen_random_uuid(),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','issuing','active','failed')),
    checked_at timestamptz NOT NULL DEFAULT now(),
    valid_until timestamptz,
    CHECK ((status = 'active') = (valid_until IS NOT NULL))
);
-- 准备不占别人的域名；只有通过 DNS 归属验证才能独占。
CREATE UNIQUE INDEX reseller_shop_claim ON reseller_shop_domains(host) WHERE status IN ('issuing','active');

-- +goose Down
SET LOCAL lock_timeout = '3s';
SET LOCAL statement_timeout = '15s';
-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT FROM reseller_shop_domains) THEN
        RAISE EXCEPTION '请先解绑分销兑换域名再回退';
    END IF;
END $$;
-- +goose StatementEnd
DROP TABLE reseller_shop_domains;
