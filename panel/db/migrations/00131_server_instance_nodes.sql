-- +goose Up
-- 每台机器（实例）各自上报的节点运行状态与配置应用情况（多机实例状态，2026-11-10 用户「做」）。属 node 模块。
--
-- 一个服务器下有多台机器同时接入时，nodes 上的运行状态与配置回执是「最后一台写的为准」，一台坏了会被另一台盖掉。
-- 这张表按（机器，节点）各记一份，只在心跳 / 配置回执带了机器号时写，且只在值真的变了时写（与 nodes 同口径）；
-- nodes 上合并的那份照旧写、照旧给节点列表与订阅用，不改口径。后台「机器」列表读它，按每台机器汇总。
-- 节点绑定 / 改绑 / 解绑服务器时，与 nodes 上的运行状态一起清掉这个节点的行（上一台报的不算数）。
-- 锁与耗时：只新建表与索引，不碰已有表的数据；外键要 server_instances、nodes 的 SHARE ROW EXCLUSIVE 锁，瞬间完成，
--   lock_timeout 5 秒内拿不到就整笔放弃。预检：无（新表）。失败回滚：整笔回滚，库停在上一版。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

CREATE TABLE server_instance_nodes (
  instance_id           uuid NOT NULL REFERENCES server_instances(id) ON DELETE CASCADE,
  node_id               uuid NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  runtime_status        text CHECK (runtime_status IN ('running', 'degraded', 'down')),
  runtime_reason        text CHECK (char_length(runtime_reason) <= 200),
  runtime_state_at      timestamptz,
  applied_config_sha256 text CHECK (applied_config_sha256 ~ '^[0-9a-f]{64}$'),
  applied_config_at     timestamptz,
  apply_failed_sha256   text CHECK (apply_failed_sha256 ~ '^[0-9a-f]{64}$'),
  apply_failed_reason   text CHECK (char_length(apply_failed_reason) <= 64),
  apply_failed_at       timestamptz,
  PRIMARY KEY (instance_id, node_id),
  CONSTRAINT server_instance_nodes_runtime_shape CHECK ((runtime_status IS NULL) = (runtime_state_at IS NULL)),
  CONSTRAINT server_instance_nodes_applied_shape CHECK ((applied_config_sha256 IS NULL) = (applied_config_at IS NULL)),
  CONSTRAINT server_instance_nodes_failed_shape CHECK (
    (apply_failed_sha256 IS NULL) = (apply_failed_at IS NULL)
    AND (apply_failed_sha256 IS NULL) = (apply_failed_reason IS NULL))
);
-- 清某个节点的行（绑定变化）与外键级联删节点时用
CREATE INDEX server_instance_nodes_node_idx ON server_instance_nodes (node_id);

-- +goose Down
DROP TABLE server_instance_nodes;
