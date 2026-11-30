-- +goose Up
-- order 模块：迁入的旧系统（Xboard）历史订单，只读留档（V-79）。
-- 不是 orders：旧订单没有对应的价格档、预留、支付记录和账本交易，硬塞进 orders 要么违反它的约束，要么让数据巡检报警，
-- 还会把迁移前的收入灌进收入曲线、把余额重复扣一遍。所以单独一张表，不进账本、不进巡检，用户端「迁移前的订单」、
-- 后台来源筛选与仪表盘销售拆分读它。金额一律人民币，单位元；时间用旧系统的原始时间。
-- 重复导入：(source, source_order_id) 与 (source, trade_no) 各自唯一，重跑跳过。
--
-- 锁与耗时：只建新表和索引，不碰已有表；瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE legacy_orders (
  id              uuid PRIMARY KEY DEFAULT uuidv7(),
  source          text NOT NULL CHECK (source IN ('xboard')),
  source_order_id bigint NOT NULL CHECK (source_order_id > 0),
  trade_no        text NOT NULL CHECK (char_length(trade_no) BETWEEN 1 AND 64),
  -- 账务留档：注销、彻底删除都保留（与 orders 同口径）；只有删掉 users 行时级联（P3.4 改注释，2026-11-30）
  user_id         uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  -- new 新购、renewal 续费、upgrade 升级、reset_traffic 重置流量
  kind            text NOT NULL CHECK (kind IN ('new', 'renewal', 'upgrade', 'reset_traffic')),
  -- completed 已完成、cancelled 已取消、offset 已抵扣（被后来的升级单折抵）
  status          text NOT NULL CHECK (status IN ('completed', 'cancelled', 'offset')),
  plan_name       text CHECK (plan_name IS NULL OR char_length(plan_name) BETWEEN 1 AND 200),
  period          text NOT NULL CHECK (period IN ('monthly', 'quarterly', 'half_yearly', 'yearly', 'two_yearly', 'three_yearly', 'onetime', 'reset_traffic')),
  total_amount    numeric(20,2) NOT NULL CHECK (total_amount >= 0),
  discount_amount numeric(20,2) NOT NULL DEFAULT 0 CHECK (discount_amount >= 0),
  handling_amount numeric(20,2) NOT NULL DEFAULT 0 CHECK (handling_amount >= 0),
  balance_amount  numeric(20,2) NOT NULL DEFAULT 0 CHECK (balance_amount >= 0),
  payment_name    text CHECK (payment_name IS NULL OR char_length(payment_name) BETWEEN 1 AND 100),
  -- 这一单给邀请人带来的佣金，和邀请人（对不上账号时为空）
  commission_amount numeric(20,2) NOT NULL DEFAULT 0 CHECK (commission_amount >= 0),
  referrer_user_id  uuid REFERENCES users(id) ON DELETE SET NULL,
  created_at      timestamptz NOT NULL,
  paid_at         timestamptz,
  imported_at     timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT legacy_orders_source_order_key UNIQUE (source, source_order_id),
  CONSTRAINT legacy_orders_source_trade_no_key UNIQUE (source, trade_no),
  -- 完成与抵扣的订单一定付过款
  CONSTRAINT legacy_orders_paid_shape CHECK (status = 'cancelled' OR paid_at IS NOT NULL)
);
CREATE INDEX legacy_orders_user_idx ON legacy_orders (user_id, created_at DESC, id DESC);
CREATE INDEX legacy_orders_paid_idx ON legacy_orders (paid_at) WHERE paid_at IS NOT NULL;

-- +goose Down
-- 不可逆的部分（P3.4 补注释）：迁入的旧系统历史订单只存在这张表里，DROP 后就没有了（原始数据要从旧系统重新导出、重新导入）。
-- 没有别的表引用它，所以不设数据守卫；要回退先导出（COPY legacy_orders TO ...）。
DROP TABLE legacy_orders;
