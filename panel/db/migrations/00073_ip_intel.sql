-- +goose Up
-- node 模块：IP 情报数据集（docs/node-defense/DESIGN.md 第 4 节，特性 DEF-301）。
--   ip_intel_datasets  从外部拉下来的 ASN 前缀数据（iptoasn 的 ip2asn-combined，gzip 原文）：每个来源最多保留两份，
--                      一份生效（active）、一份上一版（回滚用）；进程按 sha256 判断是否要重新加载。
--   ip_intel_status    每个来源最近一次拉取的结果：成功时间、失败原因、连续失败次数，后台页据此告警。
-- 数据整份放库里而不是放磁盘：多进程（web、worker）共用同一份，重启不依赖外网，回滚就是切回上一版。
-- 数据是公开的路由信息，不含任何用户数据。
--
-- 锁与耗时：只建新表和索引，不碰已有表；瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE ip_intel_datasets (
  id              uuid PRIMARY KEY,
  source          text NOT NULL CHECK (char_length(source) BETWEEN 1 AND 32),
  fetched_at      timestamptz NOT NULL,
  -- 条件请求用：下次带 If-None-Match / If-Modified-Since，源没变就不下载。
  source_etag     text NOT NULL DEFAULT '' CHECK (char_length(source_etag) <= 256),
  source_modified text NOT NULL DEFAULT '' CHECK (char_length(source_modified) <= 64),
  sha256          text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  size_bytes      integer NOT NULL CHECK (size_bytes > 0),
  rows4           integer NOT NULL CHECK (rows4 >= 0),
  rows6           integer NOT NULL CHECK (rows6 >= 0),
  asns            integer NOT NULL CHECK (asns >= 0),
  addrs4          bigint NOT NULL CHECK (addrs4 >= 0),
  data            bytea NOT NULL,
  active          boolean NOT NULL DEFAULT false,
  created_at      timestamptz NOT NULL DEFAULT now()
);
-- 每个来源同时只有一份生效。
CREATE UNIQUE INDEX ip_intel_datasets_active_idx ON ip_intel_datasets (source) WHERE active;
CREATE INDEX ip_intel_datasets_source_idx ON ip_intel_datasets (source, fetched_at DESC);

CREATE TABLE ip_intel_status (
  source               text PRIMARY KEY CHECK (char_length(source) BETWEEN 1 AND 32),
  last_attempt_at      timestamptz,
  last_success_at      timestamptz,
  last_error           text NOT NULL DEFAULT '' CHECK (char_length(last_error) <= 1000),
  last_error_at        timestamptz,
  consecutive_failures integer NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0)
);

-- +goose Down
DROP TABLE ip_intel_status;
DROP TABLE ip_intel_datasets;
