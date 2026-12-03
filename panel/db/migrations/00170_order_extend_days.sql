-- +goose Up
-- 换套餐单多记一个「多出来的抵扣折成的延长天数」：迁入订阅按估算折算剩余价值，估出的抵扣超过新价时不退余额，
-- 多出的部分折成天数、履约时直接加在新周期的期末上（用户 2026-11-23 定）。其余订单恒为 0。
--
-- 锁与耗时：加带常量缺省值的非空列，PG 18 只改目录、不重写表，几乎瞬时；约束加 NOT VALID（只管新写入的行，不扫旧行；旧行都是缺省 0，一定满足）。
-- 预检：无需（不读旧行）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚。
-- Down：删列，已建但未履约的换套餐单的延长天数会丢（履约后天数已经在订阅期末里，不受影响）。
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders ADD COLUMN extend_days integer NOT NULL DEFAULT 0;
ALTER TABLE orders ADD CONSTRAINT orders_extend_days_shape
  CHECK (extend_days >= 0 AND (extend_days = 0 OR kind = 'upgrade')) NOT VALID;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE orders DROP CONSTRAINT orders_extend_days_shape;
ALTER TABLE orders DROP COLUMN extend_days;
