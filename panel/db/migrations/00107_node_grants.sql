-- +goose Up
-- node 模块：独立节点授权（V-84 一期）。把某个节点单独授权给某个用户，只出现在他的订阅里，没授权的人看不到。
-- 授权不看池与用户组；用户仍须有生效订阅（拉取与名单两条路径都先判订阅，授权只是在套餐线路之外并上这几个节点）。
-- 同一个节点可授权给多个用户（不限人数）；同一（节点, 用户）同时只有一条有效授权（部分唯一索引），收回或到期后可重新授权。
-- status：active 有效；revoked 管理员收回；expired 到期（周期任务把过期的有效授权翻成 expired 并推进名单纪元）。
-- 读取方一律再判 expires_at，到期的授权在周期任务跑之前也不再生效。
--
-- 锁与耗时：只建一张新表与索引，不动已有表。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE node_grants (
  id          uuid PRIMARY KEY DEFAULT uuidv7(),
  node_id     uuid NOT NULL REFERENCES nodes(id),
  user_id     uuid NOT NULL REFERENCES users(id),
  source      text NOT NULL DEFAULT 'admin' CHECK (source IN ('admin', 'order')),
  status      text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'revoked', 'expired')),
  expires_at  timestamptz,
  note        text NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
  order_id    uuid,
  created_by  uuid REFERENCES users(id) ON DELETE SET NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  revoked_at  timestamptz,
  CONSTRAINT node_grants_revoked_shape CHECK ((status = 'revoked') = (revoked_at IS NOT NULL))
);

CREATE UNIQUE INDEX node_grants_active_uidx ON node_grants (node_id, user_id) WHERE status = 'active';
CREATE INDEX node_grants_user_idx ON node_grants (user_id, created_at DESC);
CREATE INDEX node_grants_node_idx ON node_grants (node_id, created_at DESC);
CREATE INDEX node_grants_due_idx ON node_grants (expires_at) WHERE status = 'active' AND expires_at IS NOT NULL;

-- +goose Down
-- 不可逆的部分（P3.4 补注释）：节点授权随表一起删掉，买过单个节点的用户退回后不再能用那些节点。
-- 节点购买单由 00108 的 Down 先挡住（有 kind = node 的订单就拒绝回退），所以真正能走到这里的只有后台手工发的授权。
DROP TABLE node_grants;
