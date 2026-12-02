-- +goose Up
-- access_daily 瘦身（access 模块）：内容不丢、保留期不变，只换存法。线上实测行均 346 字节、两个大索引合计约 200 MB / 44 万行。
--   minutes    bit(1440)（固定 180 字节，平均只有 7 位是 1）改成 bytea：升序的大端 uint16 分钟序号，每个活跃分钟 2 字节；
--              合并用 access_minutes_union（两份列表取并集）。迁移前的全 0 位图变成空串，含义不变（没有分钟信息）。
--   origin_id  (server_id, inbound) 每行重复 16 + 37 字节，换成小字典表 access_origins 的整数号；到 servers 的外键挪到字典表上。
--   udp        network 只有 tcp / udp 两个取值，改成 boolean。
--   主键       (node_uid, day, origin_id, src, dst, port, udp)：既是幂等合并的键，也是账号时间线的读取路径（node_uid + day 打头），
--              所以不再另建 (node_uid, day, last_at) 索引——last_at 每次合并都变，放进索引会让每次更新都改索引、越用越胀。
--              按 src 单独查的路径不存在（读取一律带 node_uid），src 索引删掉。
--   列顺序     8 字节、4 字节、1 字节、变长依次排，不留对齐空洞。
--
-- 锁与耗时：整张表重写。对 access_daily 拿 ACCESS EXCLUSIVE 直到提交，期间节点访问留证入账与后台「节点访问」页签都等锁；
--   入账等不到会失败、不回 ack，节点 2 分钟后按同一游标重发，不丢数据。耗时与 access_daily 行数成正比（估计每百万行十几秒，未在线上量过）。
--   lock_timeout 5s 拿不到锁就失败，不排队。
-- 预检：SELECT count(*) FROM access_daily; 行数在千万级以上时挑低峰跑。
-- 失败回滚：整个迁移一个事务，失败即全部回滚、旧表原样，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE access_origins (
  id        integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  server_id uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  -- 面板自己的入站标签（节点端节点 id 文本）。
  inbound   text NOT NULL CHECK (char_length(inbound) <= 64),
  UNIQUE (server_id, inbound)
);

-- 两份活跃分钟列表取并集：按 2 字节切开、去重、按字节序（大端即数值序）排好再拼回去。
-- +goose StatementBegin
CREATE FUNCTION access_minutes_union(a bytea, b bytea) RETURNS bytea
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
SET search_path = pg_catalog
AS $$
  SELECT CASE WHEN a = b OR octet_length(b) = 0 THEN a WHEN octet_length(a) = 0 THEN b ELSE (
    SELECT string_agg(m, ''::bytea ORDER BY m) FROM (
      SELECT substring(a FROM i FOR 2) AS m FROM generate_series(1, octet_length(a), 2) AS i
      UNION
      SELECT substring(b FROM i FOR 2) FROM generate_series(1, octet_length(b), 2) AS i
    ) s) END
$$;
-- +goose StatementEnd

-- 迁移内用的转换：把 bit(1440) 里为 1 的位序号依次写成大端 uint16。放在本连接的 pg_temp 里，用完即删。
-- +goose StatementBegin
CREATE FUNCTION pg_temp.access_bits_to_minutes(b bit) RETURNS bytea
LANGUAGE plpgsql IMMUTABLE
AS $$
DECLARE
  out bytea := ''::bytea;
  off integer := 0;
  p   integer;
BEGIN
  LOOP
    p := position(B'1' IN substring(b FROM off + 1));
    EXIT WHEN p = 0;
    off := off + p;
    out := out || int2send((off - 1)::smallint);
  END LOOP;
  RETURN out;
END
$$;
-- +goose StatementEnd

LOCK TABLE access_daily IN ACCESS EXCLUSIVE MODE;

INSERT INTO access_origins (server_id, inbound)
SELECT DISTINCT server_id, inbound FROM access_daily ORDER BY 1, 2;

CREATE TABLE access_daily_slim (
  first_at  timestamptz NOT NULL,
  last_at   timestamptz NOT NULL,
  node_uid  bigint NOT NULL,
  conns     bigint NOT NULL,
  fail      bigint NOT NULL DEFAULT 0,
  day       date NOT NULL,
  origin_id integer NOT NULL,
  port      integer NOT NULL,
  udp       boolean NOT NULL,
  src       inet NOT NULL,
  -- 目标域名（小写）；没有域名时是目标 IP 的文本。
  dst       text NOT NULL,
  -- 当天（UTC）有过这条连接的分钟：升序的大端 uint16 序号（0..1439），每个 2 字节；空串 = 没有分钟信息。
  minutes   bytea NOT NULL DEFAULT ''::bytea
);

INSERT INTO access_daily_slim (first_at, last_at, node_uid, conns, fail, day, origin_id, port, udp, src, dst, minutes)
SELECT d.first_at, d.last_at, d.node_uid, d.conns, d.fail, d.day, o.id, d.port, d.network = 'udp', d.src, d.dst,
       pg_temp.access_bits_to_minutes(d.minutes)
  FROM access_daily d
  JOIN access_origins o ON o.server_id = d.server_id AND o.inbound = d.inbound
 ORDER BY d.day, d.node_uid;

DROP TABLE access_daily;
DROP FUNCTION pg_temp.access_bits_to_minutes(bit);
ALTER TABLE access_daily_slim RENAME TO access_daily;

ALTER TABLE access_daily
  ADD CONSTRAINT access_daily_pkey PRIMARY KEY (node_uid, day, origin_id, src, dst, port, udp),
  ADD CONSTRAINT access_daily_origin_id_fkey FOREIGN KEY (origin_id) REFERENCES access_origins(id) ON DELETE RESTRICT,
  ADD CONSTRAINT access_daily_node_uid_check CHECK (node_uid > 0),
  ADD CONSTRAINT access_daily_dst_check CHECK (char_length(dst) BETWEEN 1 AND 255),
  ADD CONSTRAINT access_daily_port_check CHECK (port BETWEEN 0 AND 65535),
  ADD CONSTRAINT access_daily_conns_check CHECK (conns > 0),
  ADD CONSTRAINT access_daily_fail_check CHECK (fail >= 0 AND fail <= conns),
  ADD CONSTRAINT access_daily_check CHECK (last_at >= first_at),
  ADD CONSTRAINT access_daily_minutes_check CHECK (octet_length(minutes) % 2 = 0 AND octet_length(minutes) <= 2880);
-- 保留期清理按 day 从最早的一端扫；同一天的行很多，B-tree 去重后很小。
CREATE INDEX access_daily_day_idx ON access_daily (day);

-- +goose Down
-- 还原成 00097 + 00103 的结构，内容不丢：分钟列表写回 bit(1440)，字典号换回 (server_id, inbound)。同样整表重写、同样的锁。
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
CREATE FUNCTION pg_temp.access_minutes_to_bits(m bytea) RETURNS bit
LANGUAGE plpgsql IMMUTABLE
AS $$
DECLARE
  b bit(1440) := repeat('0', 1440)::bit(1440);
BEGIN
  FOR i IN 0 .. octet_length(m) / 2 - 1 LOOP
    b := set_bit(b, get_byte(m, 2 * i) * 256 + get_byte(m, 2 * i + 1), 1);
  END LOOP;
  RETURN b;
END
$$;
-- +goose StatementEnd

LOCK TABLE access_daily IN ACCESS EXCLUSIVE MODE;

CREATE TABLE access_daily_wide (
  server_id uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  node_uid  bigint NOT NULL CHECK (node_uid > 0),
  day       date NOT NULL,
  src       inet NOT NULL,
  inbound   text NOT NULL CHECK (char_length(inbound) <= 64),
  dst       text NOT NULL CHECK (char_length(dst) BETWEEN 1 AND 255),
  port      integer NOT NULL CHECK (port BETWEEN 0 AND 65535),
  network   text NOT NULL CHECK (network IN ('tcp', 'udp')),
  conns     bigint NOT NULL CHECK (conns > 0),
  fail      bigint NOT NULL DEFAULT 0 CHECK (fail >= 0 AND fail <= conns),
  first_at  timestamptz NOT NULL,
  last_at   timestamptz NOT NULL,
  minutes   bit(1440) NOT NULL DEFAULT repeat('0', 1440)::bit(1440),
  CHECK (last_at >= first_at)
);

INSERT INTO access_daily_wide (server_id, node_uid, day, src, inbound, dst, port, network, conns, fail, first_at, last_at, minutes)
SELECT o.server_id, d.node_uid, d.day, d.src, o.inbound, d.dst, d.port, CASE WHEN d.udp THEN 'udp' ELSE 'tcp' END,
       d.conns, d.fail, d.first_at, d.last_at, pg_temp.access_minutes_to_bits(d.minutes)::bit(1440)
  FROM access_daily d
  JOIN access_origins o ON o.id = d.origin_id;

DROP TABLE access_daily;
DROP TABLE access_origins;
DROP FUNCTION access_minutes_union(bytea, bytea);
DROP FUNCTION pg_temp.access_minutes_to_bits(bytea);
ALTER TABLE access_daily_wide RENAME TO access_daily;
ALTER TABLE access_daily RENAME CONSTRAINT access_daily_wide_server_id_fkey TO access_daily_server_id_fkey;
ALTER TABLE access_daily RENAME CONSTRAINT access_daily_wide_node_uid_check TO access_daily_node_uid_check;
ALTER TABLE access_daily RENAME CONSTRAINT access_daily_wide_inbound_check TO access_daily_inbound_check;
ALTER TABLE access_daily RENAME CONSTRAINT access_daily_wide_dst_check TO access_daily_dst_check;
ALTER TABLE access_daily RENAME CONSTRAINT access_daily_wide_port_check TO access_daily_port_check;
ALTER TABLE access_daily RENAME CONSTRAINT access_daily_wide_network_check TO access_daily_network_check;
ALTER TABLE access_daily RENAME CONSTRAINT access_daily_wide_conns_check TO access_daily_conns_check;
ALTER TABLE access_daily RENAME CONSTRAINT access_daily_wide_check TO access_daily_check;
ALTER TABLE access_daily RENAME CONSTRAINT access_daily_wide_check1 TO access_daily_check1;
ALTER TABLE access_daily ADD PRIMARY KEY (server_id, node_uid, day, src, inbound, dst, port, network);
CREATE INDEX access_daily_uid_idx ON access_daily (node_uid, day DESC, last_at DESC);
CREATE INDEX access_daily_src_idx ON access_daily (src, day DESC);
CREATE INDEX access_daily_day_idx ON access_daily (day);
