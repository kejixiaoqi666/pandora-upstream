-- +goose Up
-- subscription：后台在一份订阅上设的长期覆盖（用户 2026-11-10「后台用户订阅随意调整」第 2 步）。空 = 跟随套餐版本。
--   traffic_limit_override      每期流量上限（字节，0–10 TiB）：只给订阅套餐的流量主行（cycle，或按月重置套餐的 month 行），
--                               配额滚进新周期、过期救回、同形状换套餐重建配额时按它写上限，而不是套餐版本的定义
--   traffic_unlimited_override  为真 = 流量覆盖成不限；与上面的字节数互斥
--   throttle_kbps_override      限速（kbps，0 = 不限速，最大 10000000）：节点名单按它下发，而不是版本的 throttle_kbps
-- 续费不清除（用户默认决定），管理员手动清除；用户换成不同类型 / 流量重置方式的套餐时流量覆盖失去意义，由服务清空。
--
-- 锁与耗时：整个迁移一个事务，ALTER TABLE subscriptions 拿 ACCESS EXCLUSIVE 一直持到提交（挡住这张表的读写）。
-- 加可空列与带常量缺省的 NOT NULL 列（PG 11 起只改目录）不重写表；三条 CHECK 各要一遍顺序扫描验证存量行，
-- 耗时与 subscriptions 行数成正比（新列全空，只读不写；十万行量级在百毫秒内）。到百万行级再拆成 NO TRANSACTION + NOT VALID / VALIDATE。
-- 预检：上线前 SELECT count(*) FROM subscriptions，百万行以下照此执行；新列全空或 false，CHECK 对存量行恒真，不需要清数据。
-- 失败回滚：lock_timeout 5s 拿不到锁或任何一句失败，整个迁移事务回滚，库停在 00134、表结构不变；等业务低峰重跑 migrate up。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscriptions
  ADD COLUMN traffic_limit_override bigint,
  ADD COLUMN traffic_unlimited_override boolean NOT NULL DEFAULT false,
  ADD COLUMN throttle_kbps_override int,
  ADD CONSTRAINT subscriptions_traffic_override_range CHECK (
    traffic_limit_override IS NULL OR traffic_limit_override BETWEEN 0 AND 10995116277760
  ),
  ADD CONSTRAINT subscriptions_traffic_override_shape CHECK (
    NOT (traffic_unlimited_override AND traffic_limit_override IS NOT NULL)
  ),
  ADD CONSTRAINT subscriptions_throttle_override_range CHECK (
    throttle_kbps_override IS NULL OR throttle_kbps_override BETWEEN 0 AND 10000000
  );

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

-- 回滚会丢掉已设的覆盖：之后的周期滚动与节点名单回到跟随套餐版本（本期配额行已写进去的上限不变）。
-- 先回滚代码再回滚迁移（旧代码不读这些列，列在不在都能跑；新代码要这些列）。
ALTER TABLE subscriptions
  DROP CONSTRAINT subscriptions_throttle_override_range,
  DROP CONSTRAINT subscriptions_traffic_override_shape,
  DROP CONSTRAINT subscriptions_traffic_override_range,
  DROP COLUMN throttle_kbps_override,
  DROP COLUMN traffic_unlimited_override,
  DROP COLUMN traffic_limit_override;
