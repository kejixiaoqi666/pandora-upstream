-- +goose Up
-- node 模块：节点可以同时属于多个权限组（Xboard 的 server.group_ids 口径）。
--   1. 新表 node_pool_members（节点 × 权限组）：节点删除时跟着删（节点只软删，通常不会触发），权限组被引用时删不掉（RESTRICT）。
--   2. 把 nodes.pool_id 现有的单个归属原样复制进去（不拆分、不改名；组合池的展开是上线后的一次性运维，不在迁移里）。
--   3. 删 nodes.pool_id 与它的索引。
--
-- 锁与耗时（一个事务，锁持到提交）：nodes 改表要 ACCESS EXCLUSIVE，挡住节点读写；节点表按百级估算，复制与删列瞬间完成。
-- 预检：SELECT count(*) FROM nodes WHERE pool_id IS NOT NULL;   -- 迁移后 node_pool_members 行数应与它相等
-- 失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库停在上一版，排查后重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

CREATE TABLE node_pool_members (
  node_id    uuid NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  pool_id    uuid NOT NULL REFERENCES node_pools(id) ON DELETE RESTRICT,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (node_id, pool_id)
);
CREATE INDEX node_pool_members_pool_idx ON node_pool_members (pool_id);

INSERT INTO node_pool_members (node_id, pool_id)
SELECT id, pool_id FROM nodes WHERE pool_id IS NOT NULL;

DROP INDEX nodes_pool_idx;
ALTER TABLE nodes DROP COLUMN pool_id;

-- +goose Down
-- 回到单个归属：一个节点属于多个组时只能留一个，取 id 最小的那个（不可逆地丢掉其余归属）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE nodes ADD COLUMN pool_id uuid REFERENCES node_pools(id) ON DELETE RESTRICT;
UPDATE nodes n SET pool_id = (SELECT min(m.pool_id::text)::uuid FROM node_pool_members m WHERE m.node_id = n.id);
CREATE INDEX nodes_pool_idx ON nodes (pool_id) WHERE deleted_at IS NULL;
DROP TABLE node_pool_members;
