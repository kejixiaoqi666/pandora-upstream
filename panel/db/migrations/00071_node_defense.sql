-- +goose Up
-- node 模块：节点防御层的上报入库（docs/node-defense/DESIGN.md 第 4 节，特性 defense_v1）。
--   node_defense_batches  已收批次，(服务器, 进程 boot_id, 批次号) 做幂等：重发的同一批不会重复计数。保留 3 天。
--   node_defense_events   原始汇总行：一批里每个 (来源, 场景, 入站) 一行。保留 3 天。
--   node_defense_hourly   小时汇总：(小时, 服务器, 来源, 场景) 的次数与最高级别，供趋势与画像读。保留 30 天。
--   node_defense_status   每台服务器最近一份报告带来的统计与模式（一行）。
-- 来源地址只存节点上报的来源键（IPv4 地址，IPv6 的 /64 前缀地址），不含用户标识、口令或载荷（DESIGN I9）。
-- 这几张是遥测，不是证据，所以不挂只追加触发器；保留期清理由 Go 分批 DELETE（与 node_alive_ips 同做法），不需要新的 SECURITY DEFINER 函数。
--
-- 锁与耗时：只建新表和索引，不碰已有表；瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE node_defense_batches (
  server_id   uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  boot_id     text NOT NULL CHECK (char_length(boot_id) BETWEEN 1 AND 64),
  batch_seq   bigint NOT NULL CHECK (batch_seq > 0),
  received_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (server_id, boot_id, batch_seq)
);
CREATE INDEX node_defense_batches_received_at_idx ON node_defense_batches (received_at);

CREATE TABLE node_defense_events (
  server_id     uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  boot_id       text NOT NULL,
  batch_seq     bigint NOT NULL,
  source        inet NOT NULL,
  scenario      smallint NOT NULL CHECK (scenario BETWEEN 1 AND 63),
  -- 入站标签：节点端节点 id（uuid 文本）；监听层的失败没有标签，存空串。
  inbound       text NOT NULL DEFAULT '' CHECK (char_length(inbound) <= 64),
  event_count   integer NOT NULL CHECK (event_count > 0),
  first_at      timestamptz NOT NULL,
  last_at       timestamptz NOT NULL,
  level         smallint NOT NULL DEFAULT 0 CHECK (level BETWEEN 0 AND 5),
  authenticated boolean NOT NULL DEFAULT false,
  observe_only  boolean NOT NULL DEFAULT false,
  received_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (server_id, boot_id, batch_seq, source, scenario, inbound),
  FOREIGN KEY (server_id, boot_id, batch_seq) REFERENCES node_defense_batches (server_id, boot_id, batch_seq) ON DELETE CASCADE
);
-- 保留期清理按 received_at 从最早的一端扫；查某来源的历史走 source。
CREATE INDEX node_defense_events_received_at_idx ON node_defense_events (received_at);
CREATE INDEX node_defense_events_source_idx ON node_defense_events (source, last_at DESC);

CREATE TABLE node_defense_hourly (
  hour_start   timestamptz NOT NULL,
  server_id    uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  source       inet NOT NULL,
  scenario     smallint NOT NULL CHECK (scenario BETWEEN 1 AND 63),
  event_count  bigint NOT NULL CHECK (event_count >= 0),
  max_level    smallint NOT NULL DEFAULT 0 CHECK (max_level BETWEEN 0 AND 5),
  -- 该小时里这个来源在节点上认证成功过（任意一批标了认证即为真）。
  authenticated boolean NOT NULL DEFAULT false,
  observe_only boolean NOT NULL DEFAULT false,
  PRIMARY KEY (hour_start, server_id, source, scenario)
);
CREATE INDEX node_defense_hourly_source_idx ON node_defense_hourly (source, hour_start DESC);

CREATE TABLE node_defense_status (
  server_id            uuid PRIMARY KEY REFERENCES servers(id) ON DELETE RESTRICT,
  boot_id              text NOT NULL,
  reported_at          timestamptz NOT NULL,
  mode                 text NOT NULL DEFAULT '',
  tracked_sources      integer NOT NULL DEFAULT 0,
  throttled_handshakes bigint NOT NULL DEFAULT 0,
  refused_fallbacks    bigint NOT NULL DEFAULT 0,
  tarpitted            bigint NOT NULL DEFAULT 0,
  udp_observed         bigint NOT NULL DEFAULT 0,
  would_degrade        bigint NOT NULL DEFAULT 0,
  would_tarpit         bigint NOT NULL DEFAULT 0,
  degraded_events      bigint NOT NULL DEFAULT 0,
  panics               bigint NOT NULL DEFAULT 0,
  tripped              boolean NOT NULL DEFAULT false,
  dropped_buckets      bigint NOT NULL DEFAULT 0
);

-- +goose Down
DROP TABLE node_defense_status;
DROP TABLE node_defense_hourly;
DROP TABLE node_defense_events;
DROP TABLE node_defense_batches;
