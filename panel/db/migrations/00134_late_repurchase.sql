-- +goose Up
-- payment：关单 1 分钟内到的迟到款自动按原单重买（用户 2026-11-10 定「新开一张、自动付」）。
-- 迟到款照旧挂账并转入余额，同一事务里由系统按原单原样新开一张、全额用余额付掉；成了就把新单记在挂账案上，
-- 「已转入余额」通知只发没重买的案（用户只收到正常的开通通知）。
-- 约束：只有已转入余额的 released_order 案能带新单；一张新单只对应一个案。
--
-- 锁与耗时：late_payment_cases 是少数行的小表，加可空列、外键、唯一约束与 CHECK 瞬间完成；按 lock_timeout 5s 拿锁，失败整笔回滚。
-- 预检：无需（新列全空，CHECK 对存量行恒真）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE late_payment_cases ADD COLUMN repurchase_order_id uuid;
ALTER TABLE late_payment_cases ADD CONSTRAINT late_payment_cases_repurchase_order_fk FOREIGN KEY (repurchase_order_id)
  REFERENCES orders (id) ON DELETE RESTRICT;
ALTER TABLE late_payment_cases ADD CONSTRAINT late_payment_cases_repurchase_order_key UNIQUE (repurchase_order_id);
ALTER TABLE late_payment_cases ADD CONSTRAINT late_payment_cases_repurchase_shape CHECK (
  repurchase_order_id IS NULL OR (status = 'applied' AND case_kind = 'released_order')
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

-- 退回后已重买的案会重新出现在「已转入余额」通知的扫描范围里，但通知游标早已越过它们，不会补发。
ALTER TABLE late_payment_cases DROP CONSTRAINT late_payment_cases_repurchase_shape;
ALTER TABLE late_payment_cases DROP CONSTRAINT late_payment_cases_repurchase_order_key;
ALTER TABLE late_payment_cases DROP CONSTRAINT late_payment_cases_repurchase_order_fk;
ALTER TABLE late_payment_cases DROP COLUMN repurchase_order_id;
