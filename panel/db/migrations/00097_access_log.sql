-- +goose Up
-- access 模块：节点访问留证的上报入库（docs/pdnd-access-log.md，特性 access_v1）。
--   access_windows  已收窗口，(服务器, 窗口起止) 做幂等：节点至少一次重发的窗口只入账一次。保留 35 天（节点本地留 30 天）。
--   access_daily    日汇总：(服务器, 节点用户号, UTC 日, 来源 IP, 入站, 目标, 端口, 网络) 的连接数与失败数，面板侧去重合并后的结果。保留 90 天。
--   access_gaps     记录不完整的窗口说明（队列满、写盘失败、目录满、暂存溢出），后台据此提示「这段时间记录不完整」。保留 90 天。
--   access_status   每台服务器最近一份报告带来的记录器健康数（一行）。
-- 节点只上报事实，不合并目标、不省略；判断与报告都在面板。node_uid 是名单里的订阅整数号（与流量上报同一个 uid），换成账号走订阅模块。
--
-- 锁与耗时：只建新表和索引，不碰已有表；瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE access_windows (
  server_id   uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  window_start timestamptz NOT NULL,
  window_end   timestamptz NOT NULL,
  buckets     integer NOT NULL CHECK (buckets >= 0),
  received_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (server_id, window_start, window_end),
  CHECK (window_end > window_start)
);
CREATE INDEX access_windows_received_at_idx ON access_windows (received_at);

CREATE TABLE access_daily (
  server_id uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  node_uid  bigint NOT NULL CHECK (node_uid > 0),
  day       date NOT NULL,
  src       inet NOT NULL,
  -- 面板自己的入站标签（节点端节点 id 文本）。
  inbound   text NOT NULL CHECK (char_length(inbound) <= 64),
  -- 目标域名（小写）；没有域名时是目标 IP 的文本。
  dst       text NOT NULL CHECK (char_length(dst) BETWEEN 1 AND 255),
  port      integer NOT NULL CHECK (port BETWEEN 0 AND 65535),
  network   text NOT NULL CHECK (network IN ('tcp', 'udp')),
  conns     bigint NOT NULL CHECK (conns > 0),
  fail      bigint NOT NULL DEFAULT 0 CHECK (fail >= 0 AND fail <= conns),
  first_at  timestamptz NOT NULL,
  last_at   timestamptz NOT NULL,
  PRIMARY KEY (server_id, node_uid, day, src, inbound, dst, port, network),
  CHECK (last_at >= first_at)
);
-- 账号时间线：按用户号和日期从新往旧读；查某来源 IP 干过什么：按 src。保留期清理按 day 从最早的一端扫。
CREATE INDEX access_daily_uid_idx ON access_daily (node_uid, day DESC, last_at DESC);
CREATE INDEX access_daily_src_idx ON access_daily (src, day DESC);
CREATE INDEX access_daily_day_idx ON access_daily (day);

CREATE TABLE access_gaps (
  server_id    uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  window_start timestamptz NOT NULL,
  window_end   timestamptz NOT NULL,
  reason       text NOT NULL CHECK (char_length(reason) BETWEEN 1 AND 32),
  lost         bigint NOT NULL CHECK (lost >= 0),
  PRIMARY KEY (server_id, window_start, window_end, reason),
  FOREIGN KEY (server_id, window_start, window_end) REFERENCES access_windows (server_id, window_start, window_end) ON DELETE CASCADE
);
CREATE INDEX access_gaps_end_idx ON access_gaps (window_end);

CREATE TABLE access_status (
  server_id        uuid PRIMARY KEY REFERENCES servers(id) ON DELETE RESTRICT,
  reported_at      timestamptz NOT NULL,
  queued           bigint NOT NULL DEFAULT 0 CHECK (queued >= 0),
  lost_queue_full  bigint NOT NULL DEFAULT 0 CHECK (lost_queue_full >= 0),
  lost_disk        bigint NOT NULL DEFAULT 0 CHECK (lost_disk >= 0),
  windows_written  bigint NOT NULL DEFAULT 0 CHECK (windows_written >= 0),
  write_errors     bigint NOT NULL DEFAULT 0 CHECK (write_errors >= 0),
  pending_buckets  bigint NOT NULL DEFAULT 0 CHECK (pending_buckets >= 0)
);

-- +goose Down
DROP TABLE access_status;
DROP TABLE access_gaps;
DROP TABLE access_daily;
DROP TABLE access_windows;
