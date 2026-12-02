-- +goose Up

-- 按对端网段的 TCP 重传小时汇总（pdnd 心跳的 HostMetrics.peer_loss）：机器整体重传率会被个别线路拉高，
-- 按网段聚合后才能分清是机器问题还是个别用户线路。只存网段（IPv4 /16、IPv6 /32），不存完整地址与用户身份；
-- prefix 为空串表示未进前 10 的其余网段合计。保留 48 小时，由 CompactHistory 清。
--
-- 锁与耗时：只建一张新表与一个索引，建在空表上，毫秒级；无需预检。
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库保持原样，换低峰重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

CREATE TABLE server_peer_loss_hourly (
  server_id     uuid        NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
  hour          timestamptz NOT NULL,
  prefix        text        NOT NULL CHECK (char_length(prefix) <= 64),
  conns_max     integer     NOT NULL DEFAULT 0 CHECK (conns_max >= 0),
  segs_out      bigint      NOT NULL DEFAULT 0 CHECK (segs_out >= 0),
  segs_retrans  bigint      NOT NULL DEFAULT 0 CHECK (segs_retrans >= 0),
  bytes_sent    bigint      NOT NULL DEFAULT 0 CHECK (bytes_sent >= 0),
  bytes_retrans bigint      NOT NULL DEFAULT 0 CHECK (bytes_retrans >= 0),
  PRIMARY KEY (server_id, hour, prefix)
);

CREATE INDEX server_peer_loss_hour_idx ON server_peer_loss_hourly (hour);

-- +goose Down

DROP TABLE server_peer_loss_hourly;
