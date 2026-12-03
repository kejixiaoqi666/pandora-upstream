-- +goose Up
-- 自家中转 IP 的日记录（access 模块）：访问留证入账时，自家中转来源在 access_daily 里并成占位地址 0.0.0.0（行数不随中转机数量膨胀），
-- 真实地址不再丢，改记在这张小表：每个（日、服务器、中转 IP）一行，只留连接数、失败数、活跃时间范围（首末时间）与活跃分钟（频率），
-- 不带账号、目标、端口。新入账由面板同事务写它；历史行由 access_relay_backfill 逐日回填并合并。
--
-- 锁与耗时：只建新表与函数，不动 access_daily，几乎瞬时。保留期同 access_daily（90 天，由 access 的保留期任务清）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚。
-- Down：删表与函数；会丢这张表里已记的中转 IP 记录（access_daily 里的占位行不受影响），先导出再回滚。
SET LOCAL lock_timeout = '5s';

CREATE TABLE access_relay_daily (
  day       date        NOT NULL,
  server_id uuid        NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  src       inet        NOT NULL,
  conns     bigint      NOT NULL CHECK (conns > 0),
  fail      bigint      NOT NULL DEFAULT 0 CHECK (fail >= 0 AND fail <= conns),
  first_at  timestamptz NOT NULL,
  last_at   timestamptz NOT NULL,
  -- 当天（UTC）哪几分钟有过连接：升序大端 uint16 分钟序号，同 access_daily.minutes
  minutes   bytea       NOT NULL DEFAULT '\x' CHECK ((octet_length(minutes) % 2) = 0 AND octet_length(minutes) <= 2880),
  PRIMARY KEY (day, server_id, src),
  CHECK (last_at >= first_at)
);

-- 逐日回填：把 p_day 这一天里「自家中转」来源的 access_daily 行合并进 access_relay_daily，
-- 并把这些行的来源并成占位地址 0.0.0.0（按账号、入站、目标、端口、协议合并，连接数、失败数、首末时间、分钟照加）。
-- 自家中转的判定同面板入账：当天服务了 >= p_min_users 个不同 node_uid 的来源，或落在 p_own（自家机器网段）里。
-- 幂等：占位行与已并入的来源不会再被选中；同一天重跑不会重复累加（被并的行已删除）。返回并掉的原行数。
-- +goose StatementBegin
CREATE FUNCTION access_relay_backfill(p_day date, p_min_users integer DEFAULT 20, p_own cidr[] DEFAULT '{}')
RETURNS bigint
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  merged bigint;
BEGIN
  CREATE TEMP TABLE relay_rows ON COMMIT DROP AS
    SELECT d.*, o.server_id
      FROM access_daily d JOIN access_origins o ON o.id = d.origin_id
     WHERE d.day = p_day AND d.src <> '0.0.0.0'::inet
       AND d.src IN (SELECT src FROM access_daily
                      WHERE day = p_day AND src <> '0.0.0.0'::inet
                      GROUP BY src
                     HAVING count(DISTINCT node_uid) >= p_min_users OR src <<= ANY (p_own));

  -- 1) 中转 IP 记录：每（日、服务器、IP）一行；分钟取并集
  INSERT INTO access_relay_daily (day, server_id, src, conns, fail, first_at, last_at, minutes)
  SELECT g.day, g.server_id, g.src, g.conns, g.fail, g.first_at, g.last_at, COALESCE(m.minutes, ''::bytea)
    FROM (SELECT day, server_id, src, sum(conns) AS conns, sum(fail) AS fail, min(first_at) AS first_at, max(last_at) AS last_at
            FROM relay_rows GROUP BY day, server_id, src) g
    LEFT JOIN (SELECT server_id, src, string_agg(mm, ''::bytea ORDER BY mm) AS minutes
                 FROM (SELECT DISTINCT r.server_id, r.src, substring(r.minutes FROM i FOR 2) AS mm
                         FROM relay_rows r CROSS JOIN LATERAL generate_series(1, octet_length(r.minutes), 2) AS i) u
                GROUP BY server_id, src) m USING (server_id, src)
  ON CONFLICT (day, server_id, src) DO UPDATE SET
    conns = access_relay_daily.conns + EXCLUDED.conns,
    fail = access_relay_daily.fail + EXCLUDED.fail,
    first_at = LEAST(access_relay_daily.first_at, EXCLUDED.first_at),
    last_at = GREATEST(access_relay_daily.last_at, EXCLUDED.last_at),
    minutes = access_minutes_union(access_relay_daily.minutes, EXCLUDED.minutes);

  -- 2) 来源并成占位地址 0.0.0.0：原行按（账号、入站、目标、端口、协议）聚合，与已有占位行累加
  INSERT INTO access_daily (first_at, last_at, node_uid, conns, fail, day, origin_id, port, udp, src, dst, minutes)
  SELECT g.first_at, g.last_at, g.node_uid, g.conns, g.fail, g.day, g.origin_id, g.port, g.udp, '0.0.0.0'::inet, g.dst, COALESCE(m.minutes, ''::bytea)
    FROM (SELECT node_uid, day, origin_id, port, udp, dst, sum(conns) AS conns, sum(fail) AS fail, min(first_at) AS first_at, max(last_at) AS last_at
            FROM relay_rows GROUP BY node_uid, day, origin_id, port, udp, dst) g
    LEFT JOIN (SELECT node_uid, origin_id, port, udp, dst, string_agg(mm, ''::bytea ORDER BY mm) AS minutes
                 FROM (SELECT DISTINCT r.node_uid, r.origin_id, r.port, r.udp, r.dst, substring(r.minutes FROM i FOR 2) AS mm
                         FROM relay_rows r CROSS JOIN LATERAL generate_series(1, octet_length(r.minutes), 2) AS i) u
                GROUP BY node_uid, origin_id, port, udp, dst) m USING (node_uid, origin_id, port, udp, dst)
  ON CONFLICT (node_uid, day, origin_id, src, dst, port, udp) DO UPDATE SET
    conns = access_daily.conns + EXCLUDED.conns,
    fail = access_daily.fail + EXCLUDED.fail,
    first_at = LEAST(access_daily.first_at, EXCLUDED.first_at),
    last_at = GREATEST(access_daily.last_at, EXCLUDED.last_at),
    minutes = access_minutes_union(access_daily.minutes, EXCLUDED.minutes);

  DELETE FROM access_daily d USING relay_rows r
   WHERE d.node_uid = r.node_uid AND d.day = r.day AND d.origin_id = r.origin_id AND d.src = r.src
     AND d.dst = r.dst AND d.port = r.port AND d.udp = r.udp;
  GET DIAGNOSTICS merged = ROW_COUNT;
  DROP TABLE relay_rows;
  RETURN merged;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION access_relay_backfill(date, integer, cidr[]);
DROP TABLE access_relay_daily;
