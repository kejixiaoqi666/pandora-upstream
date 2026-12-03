-- +goose Up
-- 换套餐单记下「抵扣是估算的」：迁入订阅没有本站付费单，换套餐时按原套餐在售价估算剩余价值（00170 起封顶在新价，
-- 多出的折成天数）。这张单履约后成了新一期的付费单，算下一次折算的付费基数时原来按 subtotal − discount − waived 计，
-- 把估出来的抵扣当成了用户付的钱：再换便宜套餐或用礼品卡换掉时差价退进余额，等于把估算洗成真余额（P3.3 审查 B1）。
-- 有了这一列，order 的 basisOf 对这种单只计 subtotal − discount − waived − proration_credit（不低于 0），即用户实付的部分。
--
-- 回填：按订阅事件认，与 order 换套餐时判断「迁入、本周期付费基数不为正」同口径（subscription 的 ImportedSubscriptions
-- 与 PeriodOrderIDsBySubscriptions）。周期起点事件 = 开通、换套餐、payload.restart 为真的续期或延期；事件按 id
-- （uuidv7，同一订阅由行锁串行写入）排。一张 upgrade 单（proration_credit_amount > 0）回填为真，当且仅当：
--   在它的 plan_changed 事件之前（还没履约、没有这条事件的单：到现在为止）最近的周期起点事件是带 import 的开通，
--   且从那条起点到这一刻之间没有挂着实付单的事件（实付 = subtotal − discount − waived > 0；全免券、全额减免的单实付为 0，
--   与运行时「付费基数不为正就估算」一致，照样认）。
-- 这样封顶与否（extend_days 只有封顶的单才有）、目标是一次性套餐（不折天数）的估算单都认得出；本站买的订阅换套餐、
-- 迁入后换过或续回过的订阅（周期已按本站订单重起）、迁入后本周期付过钱续费的订阅，抵扣是实付，不认。
-- 为了这个判定，本迁移做一次性的跨模块读：只读 subscription 的 subscription_events，不写它（先例 00181）；
-- 中间事件挂的订单金额读本模块的 orders。运行时代码不照这个做，order 仍经 subscription 的 service 读事件。已经被退进余额的钱不在这里修，
-- 按 PR #60 说明里的只读检查 SQL 查出来后交 data-repair。
--
-- 锁与耗时：加带常量缺省值的非空列，PG 18 只改目录、不重写表，几乎瞬时。CHECK 直接校验（不用 NOT VALID）：
-- 加约束时持 orders 的 ACCESS EXCLUSIVE 锁并顺序扫一遍 orders 校验（新列全是 false，必然通过；十万行量级在一秒内），
-- 期间挡 orders 的读写。回填的 UPDATE 先按 kind、proration_credit_amount 过滤 orders（同样一次顺序扫），
-- 每张候选单按 subscription_events_order_idx 找它的 plan_changed 事件、按订阅主键范围找起点与中间事件（候选单只是
-- 换套餐单，量级百到千），只锁被改的行（迁入订阅的估算换套餐单，个位到百位）。
-- 预检：SELECT count(*) FROM orders WHERE kind = 'upgrade' AND proration_credit_amount > 0; 看候选有多少行；
-- 低峰执行，lock_timeout 5s 拿不到锁就失败，不排队挡别人。
-- 失败回滚：整个迁移一个事务，失败（含拿锁超时）即全部回滚，重跑即可。
-- Down：删约束和列，回填与之后写入的标记都会丢，basisOf 回到按 subtotal − discount − waived 计基数。
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders ADD COLUMN credit_estimated boolean NOT NULL DEFAULT false;
ALTER TABLE orders ADD CONSTRAINT orders_credit_estimated_shape
  CHECK (NOT credit_estimated OR kind = 'upgrade');

-- 回填开始（order 的 PG 用例按这两行注释截出这条 UPDATE 来跑，改动时保留）
WITH cand AS (
  SELECT o.id, o.subscription_id,
         (SELECT pc.id FROM subscription_events pc
           WHERE pc.order_id = o.id AND pc.event_type = 'plan_changed'
           ORDER BY pc.id LIMIT 1) AS cut
    FROM orders o
   WHERE o.kind = 'upgrade' AND o.proration_credit_amount > 0 AND o.subscription_id IS NOT NULL
), start AS (
  SELECT c.id, c.subscription_id, c.cut, st.id AS start_id, st.imported
    FROM cand c
    CROSS JOIN LATERAL (
      SELECT e.id, (e.event_type = 'activated' AND e.payload->>'import' IS NOT NULL) AS imported
        FROM subscription_events e
       WHERE e.subscription_id = c.subscription_id
         AND (c.cut IS NULL OR e.id < c.cut)
         AND (e.event_type IN ('activated', 'plan_changed')
              OR (e.event_type IN ('renewed', 'extended') AND e.payload->>'restart' = 'true'))
       ORDER BY e.id DESC LIMIT 1
    ) st
)
UPDATE orders o SET credit_estimated = true
  FROM start s
 WHERE o.id = s.id AND s.imported
   AND NOT EXISTS (
     SELECT 1 FROM subscription_events m
       JOIN orders mo ON mo.id = m.order_id
      WHERE m.subscription_id = s.subscription_id
        AND m.id > s.start_id AND (s.cut IS NULL OR m.id < s.cut)
        AND mo.subtotal_amount - mo.discount_amount - mo.waived_amount > 0);
-- 回填结束

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE orders DROP CONSTRAINT orders_credit_estimated_shape;
ALTER TABLE orders DROP COLUMN credit_estimated;
