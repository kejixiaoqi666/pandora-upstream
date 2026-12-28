-- +goose Up
-- 分销商分站（reseller、order、commission）：分销商在主站自助开分站、自己定售价；客户在分站付款走主站的支付渠道，
-- 订单记在分销商名下（orders.channel = 'shop'），付完开出一份分销订阅；利润（分站售价 − 下单时的拿货价）
-- 记成分销商的佣金（commission_entries.source = 'shop'），冻结、解冻、提现、转余额与邀请返利同一套规则。
--   reseller_storefronts、reseller_storefront_prices 归 reseller；orders.shop_cost 归 order；commission_entries.source 归 commission。
--   客户查单的凭据是服务端按订单 id 算的 HMAC（crypto.InfoHMACResellerStorefront），库里不存。
--   发布开关 release.reseller.storefront 种成关：关着时不建分站订单，只换程序回滚到不认识 shop 渠道的旧程序时库里没有它的单。
--
-- 锁与耗时（整个迁移一个事务）：
--   orders 换 channel 的 CHECK、加可空列 shop_cost 与形状约束：改目录要 ACCESS EXCLUSIVE（约束先 NOT VALID 免得边加边扫），
--   整个迁移一个事务，这把锁一直持到提交，所以后面两条 VALIDATE 各扫一遍 orders 的时间也挡着 orders 的读写；
--   耗时与订单行数成正比（十万行级，秒级以内）。
--   commission_entries 加带常量缺省值的列（PG 11+ 只改目录不重写表，同一语句里的 CHECK 按缺省值校验已有行）、换三条 CHECK，
--   ACCESS EXCLUSIVE 下各扫一遍，耗时与佣金条目数成正比（万行级，百毫秒内）。两张新表只加外键。
-- 预检：SELECT count(*) FROM orders; SELECT count(*) FROM commission_entries;（百万行级时先拆成 NO TRANSACTION 的迁移）。
-- 失败回滚：任一步失败整笔回滚，库保持原样；lock_timeout 5 秒拿不到锁就失败，避开业务高峰重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

CREATE TABLE reseller_storefronts (
  owner      uuid        PRIMARY KEY REFERENCES resellers (user_id) ON DELETE CASCADE,
  -- 分站编号：没绑自有域名时在分销专用订阅域名上用 /shop?s=<code> 打开；开通时随机发，不能自选
  code       text        NOT NULL UNIQUE CHECK (code ~ '^[a-z0-9]{8}$'),
  -- 分站名；空串 = 用品牌名
  title      text        NOT NULL DEFAULT '' CHECK (char_length(title) <= 40),
  enabled    boolean     NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- 分站售价：一个价格档一个价；没有的行 = 不上架。价格档被主站下架后行留着、页面不再列。
CREATE TABLE reseller_storefront_prices (
  owner    uuid          NOT NULL REFERENCES reseller_storefronts (owner) ON DELETE CASCADE,
  price_id uuid          NOT NULL REFERENCES prices (id) ON DELETE RESTRICT,
  amount   numeric(20,2) NOT NULL CHECK (amount > 0 AND amount <= 10000),
  PRIMARY KEY (owner, price_id)
);

ALTER TABLE orders DROP CONSTRAINT orders_channel_check;
ALTER TABLE orders ADD CONSTRAINT orders_channel_check CHECK (channel IN ('retail', 'reseller', 'shop')) NOT VALID;
-- 分站单下单时的拿货价（分销商的成本）；利润 = 小计 − 拿货价，不为负。只有分站单有
ALTER TABLE orders ADD COLUMN shop_cost numeric(20,2);
ALTER TABLE orders ADD CONSTRAINT orders_shop_shape CHECK (
  (channel = 'shop') = (shop_cost IS NOT NULL)
  AND (shop_cost IS NULL OR (shop_cost >= 0 AND shop_cost <= subtotal_amount))) NOT VALID;
ALTER TABLE orders VALIDATE CONSTRAINT orders_channel_check;
ALTER TABLE orders VALIDATE CONSTRAINT orders_shop_shape;

-- 分站收益：受益人就是分站单的下单账号（分销商本人），整笔利润一条，rate_bp 记 10000、第一级、份额 100（公式约束照样成立）
ALTER TABLE commission_entries
  ADD COLUMN source text NOT NULL DEFAULT 'referral' CHECK (source IN ('referral', 'shop'));
ALTER TABLE commission_entries DROP CONSTRAINT commission_entries_no_self;
ALTER TABLE commission_entries ADD CONSTRAINT commission_entries_no_self
  CHECK (source = 'shop' OR referrer_user_id <> referee_user_id);
ALTER TABLE commission_entries DROP CONSTRAINT commission_entries_rate_bp_check;
ALTER TABLE commission_entries ADD CONSTRAINT commission_entries_rate_bp_check
  CHECK (rate_bp > 0 AND rate_bp <= 5000 OR source = 'shop');
ALTER TABLE commission_entries ADD CONSTRAINT commission_entries_shop_shape CHECK (
  source = 'referral'
  OR (rate_bp = 10000 AND level = 1 AND share_percent = 100 AND referrer_user_id = referee_user_id));

INSERT INTO feature_switches (code, enabled, reason) VALUES
  ('release.reseller.storefront', false, '回滚目标认识分站订单（orders.channel = shop）后再打开');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT FROM orders WHERE channel = 'shop') OR EXISTS (SELECT FROM commission_entries WHERE source = 'shop') THEN
    RAISE EXCEPTION '已有分站订单或分站收益，不能回退（账本与订单是证据，不能删）';
  END IF;
END $$;
-- +goose StatementEnd
DELETE FROM feature_switches WHERE code = 'release.reseller.storefront';

ALTER TABLE commission_entries DROP CONSTRAINT commission_entries_shop_shape;
ALTER TABLE commission_entries DROP CONSTRAINT commission_entries_rate_bp_check;
ALTER TABLE commission_entries ADD CONSTRAINT commission_entries_rate_bp_check CHECK (rate_bp > 0 AND rate_bp <= 5000);
ALTER TABLE commission_entries DROP CONSTRAINT commission_entries_no_self;
ALTER TABLE commission_entries ADD CONSTRAINT commission_entries_no_self CHECK (referrer_user_id <> referee_user_id);
ALTER TABLE commission_entries DROP COLUMN source;

ALTER TABLE orders DROP CONSTRAINT orders_shop_shape;
ALTER TABLE orders DROP COLUMN shop_cost;
ALTER TABLE orders DROP CONSTRAINT orders_channel_check;
ALTER TABLE orders ADD CONSTRAINT orders_channel_check CHECK (channel IN ('retail', 'reseller'));

DROP TABLE reseller_storefront_prices;
DROP TABLE reseller_storefronts;
