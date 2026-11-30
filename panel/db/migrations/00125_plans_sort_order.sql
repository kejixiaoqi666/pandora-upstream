-- +goose Up
-- 套餐的手动排序号（用户 2026-11-10 定「帮我给套餐做好排序id」）。属 catalog 模块。
--
-- 后台套餐列表按它升序，门户目录与换套餐目标在「推荐在前」之后也按它排；管理员在后台调整顺序时整表重写为 10、20、30…。
-- 回填：按现在的 created_at, id 顺序给 10、20、30…（11-10 为了立刻生效，各套餐的 created_at 已按整理好的顺序改过，所以回填后顺序不变）。
-- 锁与耗时：plans 是几十行的小表。ADD COLUMN ... NOT NULL DEFAULT 常量只改目录、不重写表；回填 UPDATE 与 CHECK 校验各扫一遍。
--   需要 plans 的 ACCESS EXCLUSIVE 锁，门户目录与下单读会短暂排队，lock_timeout 5 秒内拿不到就整笔放弃。
--   预检：SELECT count(*) FROM plans;（小表，无需 NOT VALID）。
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库停在上一版，换个时间重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

ALTER TABLE plans ADD COLUMN sort_order integer NOT NULL DEFAULT 0;

UPDATE plans p SET sort_order = r.n * 10
FROM (SELECT id, row_number() OVER (ORDER BY created_at, id) AS n FROM plans) r
WHERE p.id = r.id;

ALTER TABLE plans ADD CONSTRAINT plans_sort_order_range CHECK (sort_order BETWEEN 0 AND 1000000);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

-- 排序号是展示顺序，不是账务数据；退回上一版后列表回到 created_at 顺序，不需要数据守卫。
ALTER TABLE plans DROP CONSTRAINT IF EXISTS plans_sort_order_range;
ALTER TABLE plans DROP COLUMN IF EXISTS sort_order;
