-- +goose Up
-- catalog：订阅套餐可以选「流量按月重置」（plans.traffic_reset，属 catalog 模块）。
--   cycle  跟着计费周期（缺省，存量全是它）：季付套餐每季一份流量、年付套餐每年一份。
--   month  每个自然月一份流量，起算日是订阅开通日（年付、季付、半年付套餐都能「按月给流量」）。
--          版本的流量配额定义随之写成 period = 'month'（catalog 的 trafficQuotas），订阅侧的月配额行本来就会滚（quota_roll.go）。
-- 建好后不改（与 kind 同理）：已开通订阅的配额行周期要和版本里的定义对得上，滚动时才能按新版本刷新上限；
--   中途换方式会让老订阅的 cycle 行找不到版本里的定义。要换方式就新建一个套餐，旧的归档。
-- 一次性套餐流量是 total、没有重置，只能是 cycle（CHECK 兜底）。
--
-- 锁与耗时：ALTER TABLE plans 拿 ACCESS EXCLUSIVE，plans 只有几十行，ADD COLUMN 带常量缺省值不重写表，瞬间完成。
-- 预检：无需（新列有缺省值，存量行都记 cycle，满足所有 CHECK）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE plans
  ADD COLUMN traffic_reset text NOT NULL DEFAULT 'cycle' CHECK (traffic_reset IN ('cycle', 'month')),
  ADD CONSTRAINT plans_traffic_reset_kind CHECK (kind = 'subscription' OR traffic_reset = 'cycle');

-- +goose StatementBegin
CREATE FUNCTION catalog_guard_traffic_reset() RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public, pg_temp
AS $$
BEGIN
  RAISE EXCEPTION '套餐 % 的流量重置方式建好后不可修改，请新建套餐', OLD.id USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER plans_traffic_reset_guard
  BEFORE UPDATE OF traffic_reset ON plans
  FOR EACH ROW WHEN (OLD.traffic_reset IS DISTINCT FROM NEW.traffic_reset)
  EXECUTE FUNCTION catalog_guard_traffic_reset();

-- +goose Down
-- 删列即还原结构。已按月重置的套餐留下的版本配额定义（period = month）与订阅配额行是通用的月配额，仍能滚动，不需要改。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

DROP TRIGGER plans_traffic_reset_guard ON plans;
DROP FUNCTION catalog_guard_traffic_reset();
ALTER TABLE plans
  DROP CONSTRAINT plans_traffic_reset_kind,
  DROP COLUMN traffic_reset;
