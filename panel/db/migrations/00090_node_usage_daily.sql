-- +goose Up
-- node：在线设备的每日历史。node_alive_ips 只留每个 (节点, 订阅, 设备键) 最近一次在线时间，没有历史，
-- 回答不了「这个账号上周每天用了几个设备」「这个来源 IP 以前被哪些账号在节点上用过」。
-- 这张表每天每个 (节点, 订阅, 设备键) 一行，记当天首次与最近一次在线和被刷新的次数；
-- 设备键和 node_alive_ips 一样只存 HMAC-SHA256 摘要（InfoHMACNodeDevice），不留明文地址。
-- 一天按北京时间算，和 guard_pull_daily 同口径。保留 90 天，由节点保留期任务清理。
--
-- 锁与耗时：只建新表和索引，不碰已有表，瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE node_usage_daily (
  day             date NOT NULL,
  node_id         uuid NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
  subscription_id uuid NOT NULL REFERENCES subscriptions(id) ON DELETE RESTRICT,
  ip_hash         bytea NOT NULL CHECK (octet_length(ip_hash) = 32),
  first_seen_at   timestamptz NOT NULL,
  last_seen_at    timestamptz NOT NULL CHECK (last_seen_at >= first_seen_at),
  hits            integer NOT NULL DEFAULT 1 CHECK (hits > 0),
  PRIMARY KEY (day, node_id, subscription_id, ip_hash)
);
-- 账号画像按订阅查近 N 天；来源反查按设备键摘要查
CREATE INDEX node_usage_daily_sub_idx ON node_usage_daily (subscription_id, day);
CREATE INDEX node_usage_daily_hash_idx ON node_usage_daily (ip_hash, day);

-- +goose Down
DROP TABLE node_usage_daily;
