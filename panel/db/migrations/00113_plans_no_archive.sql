-- +goose Up
-- catalog 模块：套餐没有「归档」了（用户 2026-11-05 定：不显示、不卖、不续费都由后台三个开关控制，对齐 Xboard 的 show / sell / renew）。
--   1. 还停在 archived 的套餐改成草稿（线上只剩 6 条没人用的重复行，真正在用的套餐已改回在用并隐藏）；
--   2. 套餐状态的 CHECK 只留 draft / active。
-- 锁与耗时：plans 表是几十行，一个事务内改完；ACCESS EXCLUSIVE 只持到提交。
-- 预检：SELECT count(*) FROM plans WHERE status = 'archived';   -- 有引用（订阅、订单行）的 archived 套餐要先人工处理，迁移不判断
-- 失败回滚：整笔回滚，库停在上一版。
--
-- 合并说明（2026-11-30，P3.4 补注释，语句没改）：
--   - 已跑过本迁移的库（原站点的生产库）：不受影响，goose 不重跑。
--   - 新库：plans 是空的，UPDATE 不命中，只换约束。
--   - 从主线 00068 升上来、库里还有 archived 套餐的库（仓库主人 11-30 确认没有在跑的这种库）：这些套餐会变成
--     「草稿 + 不接受新购」，有订阅、订单引用的也一样，而且变成了可编辑。产品口径（待拍板清单第 36 项）是转成「已删除」、
--     不变回可编辑的草稿，那要等 C2 的软删除。被本迁移改过的行事后认得出来：草稿套餐只有本迁移会让它带着
--     current_version_id（catalog 只有发布会写 current_version_id，并同时把状态设成 active），
--     即 SELECT id FROM plans WHERE status = 'draft' AND current_version_id IS NOT NULL（从没发布过就归档的认不出，它们也没人用过）。
--     这种库升级前先跑上面的预检，有行就先停，等 C2 的迁移一起处理。
--   - P3.4 审查后改了 UPDATE（2026-11-30）：同时置 allow_renewal = false。归档的原意是「老用户不能续费」，而 catalog 续费时
--     已不再看套餐状态，只看这个开关；不关的话原归档套餐变成可续费。已跑过本迁移的库不重跑，那边被改过的行见上面的识别条件。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

UPDATE plans SET status = 'draft', allow_new_purchase = false, allow_renewal = false, row_version = row_version + 1, updated_at = now()
 WHERE status = 'archived';

ALTER TABLE plans DROP CONSTRAINT plans_status_check;
ALTER TABLE plans ADD CONSTRAINT plans_status_check CHECK (status IN ('draft', 'active'));

-- +goose Down
-- 只放回约束；已改成草稿的行不还原（它们原本就没人用）。
SET LOCAL lock_timeout = '5s';
ALTER TABLE plans DROP CONSTRAINT plans_status_check;
ALTER TABLE plans ADD CONSTRAINT plans_status_check CHECK (status IN ('draft', 'active', 'archived'));
