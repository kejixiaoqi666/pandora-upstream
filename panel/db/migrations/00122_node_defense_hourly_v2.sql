-- +goose Up
-- node 模块：节点防御上报的存储改成「水位去重 + 小时汇总承担全部读」（面板 B 批，2026-11-09）。
--   node_defense_watermarks  每个 (服务器, 进程 boot_id) 最后入账的批次号。节点按序发送、队列满丢最旧，批次号单调递增，
--                            只收比水位大的批次：重发与乱序的旧批直接忽略。取代原来逐批登记的 node_defense_batches。
--   node_defense_hourly      键加入 inbound（入站标签）与 detail（场景子原因，如 REALITY 拒绝的具体原因），
--                            列加 distinct_credentials（窗口内不同凭据数，取最大）与 infrastructure（来源落在节点配置的基础设施网段里，
--                            由节点折成一桶上报）。保留一年。
--   node_defense_daily       按天的永久汇总：(天, 服务器, 来源角色) 的事件数与来源数，由定时任务从小时汇总重算（可重复执行）。
--                            来源角色：infrastructure（基础设施）> authenticated（窗口内认证成功过）> stranger（陌生）。
--   node_defense_events / node_defense_batches 退役：原始行只用来数入站数，71 MB 换一个 count(DISTINCT inbound)，改从小时汇总数。
-- 仍不含用户标识、口令或载荷（docs/node-defense/DESIGN.md I9）。
--
-- 锁与耗时：node_defense_hourly 加带常量默认值的列不重写表；换主键要重建索引，表只有小时粒度的汇总（线上 2.3 MB），秒级。
--   两张原始表 DROP 是瞬间的。期间对这几张表的写（防御上报入账）排队等锁，lock_timeout 到了整个迁移失败重来。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
-- Down：原始行（3 天遥测）无法恢复，只重建两张表并用水位回填最后一批的登记，旧版去重照常；小时汇总按旧键折回。
SET LOCAL lock_timeout = '5s';

CREATE TABLE node_defense_watermarks (
  server_id  uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  boot_id    text NOT NULL CHECK (char_length(boot_id) BETWEEN 1 AND 64),
  last_seq   bigint NOT NULL CHECK (last_seq > 0),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (server_id, boot_id)
);
-- 保留期清理按 updated_at 从最早的一端扫（3 天没动的进程早已换代）。
CREATE INDEX node_defense_watermarks_updated_at_idx ON node_defense_watermarks (updated_at);

INSERT INTO node_defense_watermarks (server_id, boot_id, last_seq, updated_at)
SELECT server_id, boot_id, max(batch_seq), max(received_at)
  FROM node_defense_batches
 GROUP BY server_id, boot_id;

ALTER TABLE node_defense_hourly
  ADD COLUMN inbound              text     NOT NULL DEFAULT '' CHECK (char_length(inbound) <= 64),
  ADD COLUMN detail               smallint NOT NULL DEFAULT 0 CHECK (detail BETWEEN 0 AND 63),
  ADD COLUMN distinct_credentials smallint NOT NULL DEFAULT 0 CHECK (distinct_credentials >= 0),
  ADD COLUMN infrastructure       boolean  NOT NULL DEFAULT false;
ALTER TABLE node_defense_hourly
  DROP CONSTRAINT node_defense_hourly_pkey,
  ADD PRIMARY KEY (hour_start, server_id, source, scenario, inbound, detail);

CREATE TABLE node_defense_daily (
  day          date NOT NULL,
  server_id    uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  role         text NOT NULL CHECK (role IN ('infrastructure', 'authenticated', 'stranger')),
  event_count  bigint NOT NULL CHECK (event_count >= 0),
  source_count bigint NOT NULL CHECK (source_count >= 0),
  PRIMARY KEY (day, server_id, role)
);

-- 用现有小时汇总回填（与 repo.RollupDefenseDaily 同口径；之前的小时行没有基础设施标记，回填出来只有认证过与陌生两类）。
INSERT INTO node_defense_daily (day, server_id, role, event_count, source_count)
SELECT day, server_id, role, sum(events)::bigint, count(*)::bigint
  FROM (SELECT (hour_start AT TIME ZONE 'UTC')::date AS day, server_id, source,
               CASE WHEN bool_or(infrastructure) THEN 'infrastructure'
                    WHEN bool_or(authenticated) THEN 'authenticated'
                    ELSE 'stranger' END AS role,
               sum(event_count) AS events
          FROM node_defense_hourly
         GROUP BY 1, 2, 3) s
 GROUP BY day, server_id, role;

DROP TABLE node_defense_events;
DROP TABLE node_defense_batches;

-- +goose Down
DROP TABLE node_defense_daily;

-- 小时汇总折回旧键 (小时, 服务器, 来源, 场景)：先按旧键聚合到临时表，清空后去掉新列再写回。
CREATE TEMP TABLE node_defense_hourly_fold ON COMMIT DROP AS
SELECT hour_start, server_id, source, scenario,
       sum(event_count) AS event_count, max(max_level) AS max_level,
       bool_or(authenticated) AS authenticated, bool_and(observe_only) AS observe_only,
       sum(port_pairs) AS port_pairs, sum(port_same) AS port_same, sum(port_seq) AS port_seq
  FROM node_defense_hourly
 GROUP BY hour_start, server_id, source, scenario;
DELETE FROM node_defense_hourly;
ALTER TABLE node_defense_hourly
  DROP CONSTRAINT node_defense_hourly_pkey,
  DROP COLUMN infrastructure,
  DROP COLUMN distinct_credentials,
  DROP COLUMN detail,
  DROP COLUMN inbound,
  ADD PRIMARY KEY (hour_start, server_id, source, scenario);
INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level, authenticated, observe_only, port_pairs, port_same, port_seq)
SELECT hour_start, server_id, source, scenario, event_count, max_level, authenticated, observe_only, port_pairs, port_same, port_seq
  FROM node_defense_hourly_fold;

-- 重建两张原始表（与 00071 相同）；批次登记用水位回填每个进程最后一批，原始行无法恢复（3 天遥测）。
CREATE TABLE node_defense_batches (
  server_id   uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  boot_id     text NOT NULL CHECK (char_length(boot_id) BETWEEN 1 AND 64),
  batch_seq   bigint NOT NULL CHECK (batch_seq > 0),
  received_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (server_id, boot_id, batch_seq)
);
CREATE INDEX node_defense_batches_received_at_idx ON node_defense_batches (received_at);
INSERT INTO node_defense_batches (server_id, boot_id, batch_seq, received_at)
SELECT server_id, boot_id, last_seq, updated_at FROM node_defense_watermarks;

CREATE TABLE node_defense_events (
  server_id     uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  boot_id       text NOT NULL,
  batch_seq     bigint NOT NULL,
  source        inet NOT NULL,
  scenario      smallint NOT NULL CHECK (scenario BETWEEN 1 AND 63),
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
CREATE INDEX node_defense_events_received_at_idx ON node_defense_events (received_at);
CREATE INDEX node_defense_events_source_idx ON node_defense_events (source, last_at DESC);

DROP TABLE node_defense_watermarks;
