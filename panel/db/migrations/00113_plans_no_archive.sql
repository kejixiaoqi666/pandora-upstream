-- +goose Up
-- catalog 模块：套餐没有「归档」了（用户 2026-11-05 定：不显示、不卖、不续费都由后台三个开关控制，对齐 Xboard 的 show / sell / renew）。
--   1. 还停在 archived 的套餐改成草稿（线上只剩 6 条没人用的重复行，真正在用的套餐已改回在用并隐藏）；
--   2. 套餐状态的 CHECK 只留 draft / active。
-- 锁与耗时：plans 表是几十行，一个事务内改完；ACCESS EXCLUSIVE 只持到提交。
-- 预检：SELECT count(*) FROM plans WHERE status = 'archived';   -- 有引用（订阅、订单行）的 archived 套餐要先人工处理，迁移不判断
-- 失败回滚：整笔回滚，库停在上一版。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

UPDATE plans SET status = 'draft', allow_new_purchase = false, row_version = row_version + 1, updated_at = now()
 WHERE status = 'archived';

ALTER TABLE plans DROP CONSTRAINT plans_status_check;
ALTER TABLE plans ADD CONSTRAINT plans_status_check CHECK (status IN ('draft', 'active'));

-- +goose Down
-- 只放回约束；已改成草稿的行不还原（它们原本就没人用）。
SET LOCAL lock_timeout = '5s';
ALTER TABLE plans DROP CONSTRAINT plans_status_check;
ALTER TABLE plans ADD CONSTRAINT plans_status_check CHECK (status IN ('draft', 'active', 'archived'));
