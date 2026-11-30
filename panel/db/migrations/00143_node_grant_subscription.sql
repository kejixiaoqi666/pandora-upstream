-- +goose Up
-- node 模块：独立节点授权绑定到用户的某一份订阅（用户 2026-11-11 定）。
-- 原来授权按用户：用户名下每一份可服务的订阅都拿到这个节点、都进节点名单，流量记到哪一份取决于客户端用哪份链接。
-- 现在一条授权只绑一份订阅：只有这一份的线路里有这个节点、只有这一份进节点名单，流量自然只记在这一份上。
-- 绑的那份不可服务（到期、停用、流量用完）时节点暂停，等用户改绑；系统不自动换绑。
-- subscription_id 可空：后台授权给还没有订阅的用户时为空，此时不服务，等绑定。
-- 复合外键 (subscription_id, user_id) → subscriptions(id, user_id) 钉住「只能绑自己的订阅」。
--
-- 回填：每条授权绑到该用户「当前」那份（生效中优先 → 订阅套餐优先 → 到期晚 → 创建晚），
-- 与 subscription 模块 currentIndex 同口径，另把订阅套餐排在一次性前面（独立节点只卖给订阅套餐用户）。
--
-- 锁与耗时：node_grants 是小表（线上几十行），ALTER 拿 ACCESS EXCLUSIVE 一瞬；回填按授权逐行子查询，走 subscriptions 的 user_id 索引。
-- 预检：SELECT count(*) FROM node_grants;
-- 失败回滚：整个迁移一个事务，失败即全部回滚，库停在 140。
SET LOCAL lock_timeout = '5s';

ALTER TABLE node_grants ADD COLUMN subscription_id uuid;

UPDATE node_grants g SET subscription_id = (
  SELECT s.id
    FROM subscriptions s
    JOIN plans p ON p.id = s.plan_id
   WHERE s.user_id = g.user_id
   ORDER BY (s.status = 'active' AND s.current_period_end > now()) DESC,
            (p.kind = 'subscription') DESC,
            s.current_period_end DESC,
            s.created_at DESC
   LIMIT 1
);

ALTER TABLE node_grants
  ADD CONSTRAINT node_grants_subscription_fk FOREIGN KEY (subscription_id, user_id)
  REFERENCES subscriptions (id, user_id);
CREATE INDEX node_grants_subscription_idx ON node_grants (subscription_id) WHERE status = 'active';

-- +goose Down
DROP INDEX node_grants_subscription_idx;
ALTER TABLE node_grants DROP CONSTRAINT node_grants_subscription_fk;
ALTER TABLE node_grants DROP COLUMN subscription_id;
