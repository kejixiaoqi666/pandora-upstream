-- +goose Up
-- support 模块：工单分类改成按问题类型的五类（二次升级批 2，用户 11-12 定「五类，必选」）。
-- 11-12 体检：414 张工单里 405 张是「一般」，分类没起作用。门户建单改成必选：
--   connect 连不上 / slow 速度慢 / billing 支付 / traffic 流量 / other 其他。
-- 存量映射：technical（连接与技术）→ connect；billing 不变；general、subscription、account、abuse → other
-- （套餐与链接、账号、举报说不清是哪一类，不硬猜）。工单上已存的优先级与 SLA 截止时间不动。
--
-- 锁与耗时：tickets 拿 ACCESS EXCLUSIVE（重建 CHECK 要扫全表）与行锁（UPDATE），几百行级，瞬间完成；
--   期间建单、回复等锁。lock_timeout 5s 拿不到锁就失败，不排队。
-- 预检：SELECT category, count(*) FROM tickets GROUP BY 1;
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE tickets DROP CONSTRAINT tickets_category_check;

UPDATE tickets SET category = CASE category
    WHEN 'technical' THEN 'connect'
    WHEN 'billing' THEN 'billing'
    ELSE 'other'
  END
 WHERE category NOT IN ('connect', 'slow', 'billing', 'traffic', 'other');

ALTER TABLE tickets ADD CONSTRAINT tickets_category_check
  CHECK (category IN ('connect', 'slow', 'billing', 'traffic', 'other'));

-- +goose Down
-- 退回六类：connect、slow → technical；traffic → subscription；other → general。
-- 不可完全还原：原来的 subscription、account、abuse 在 Up 里都并进了 other，回退后都成 general。
SET LOCAL lock_timeout = '5s';

ALTER TABLE tickets DROP CONSTRAINT tickets_category_check;

UPDATE tickets SET category = CASE category
    WHEN 'connect' THEN 'technical'
    WHEN 'slow' THEN 'technical'
    WHEN 'traffic' THEN 'subscription'
    WHEN 'other' THEN 'general'
    ELSE category
  END
 WHERE category IN ('connect', 'slow', 'traffic', 'other');

ALTER TABLE tickets ADD CONSTRAINT tickets_category_check
  CHECK (category IN ('general', 'billing', 'subscription', 'technical', 'account', 'abuse'));
