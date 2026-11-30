-- +goose Up
-- node 模块：机器指标与流量留档的分级压缩（保留期不变，越旧留得越稀），外加两处索引与字段瘦身。
-- 压缩由每天的定时任务 node:compact 分批调用下面两个函数；node_user_traffic_hourly 的按日合并是普通 SQL，在 repo 里。
--
--   thin_node_metrics            机器指标降采样。产品只读最近 24 小时的曲线，更旧的点留着是为了事后查问题：
--                                  2 天以内原样；2～7 天按 5 分钟一桶；7 天以上按 1 小时一桶。
--                                每桶留第一个点（锚点），再留与锚点相比变化超出容差的点里变化最大的几个；
--                                与锚点近似的点删掉——「一小时都是 1」就只剩锚点那一个。规则重复执行结果不变（留下的点再算一遍仍然留下）。
--   trim_node_traffic_reports    流量留档 3 天以后把没有问题的上报的条目原文清空（entries = '[]'），
--                                行本身、合计、条数、内容摘要都留着：(server_id, report_id) 去重与质量统计不受影响。
--                                有不合规或名单外条目的上报原文一直留到保留期满。逐用户逐节点逐小时的数在小时汇总里。
--   node_metrics_recorded_at_idx 删掉：主键 (server_id, recorded_at) 在 PG 18 下能跳扫，按时间段取数不需要单独的索引；
--                                purge_node_metrics 改成不排序取一批（清理不在乎顺序）。
--   node_traffic_reports.id      删掉这列和它的主键：没有任何读取用它，(server_id, report_id) 升为主键。清理函数改按主键删。
--
-- 锁与耗时：node_traffic_reports 拿 ACCESS EXCLUSIVE 重建 (server_id, report_id) 的索引，耗时与行数成正比（百万行几秒）；
--   期间流量上报入账等锁，等不到的失败、不回 ack，节点重发，不丢不重。DROP COLUMN 只改元数据。node_metrics 只删一个索引，瞬间。
--   lock_timeout 5s 拿不到锁就失败，不排队。
-- 预检：SELECT count(*) FROM node_traffic_reports; 千万级以上挑低峰。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

DROP INDEX node_metrics_recorded_at_idx;

ALTER TABLE node_traffic_reports
  DROP CONSTRAINT node_traffic_reports_pkey,
  DROP CONSTRAINT node_traffic_reports_server_report_key,
  DROP COLUMN id,
  ADD CONSTRAINT node_traffic_reports_server_report_key PRIMARY KEY (server_id, report_id);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_node_traffic_reports(p_before timestamptz, p_batch_limit int)
RETURNS int
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
AS $$
DECLARE
  v_cutoff  timestamptz;
  v_deleted int;
BEGIN
  IF p_before IS NULL THEN
    RAISE EXCEPTION '截止时间不能为空' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF p_batch_limit IS NULL OR p_batch_limit < 1 OR p_batch_limit > 10000 THEN
    RAISE EXCEPTION '每批删除行数必须在 1 到 10000 之间' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  v_cutoff := least(p_before, now() - interval '31 days');

  DELETE FROM public.node_traffic_reports f
   USING (SELECT server_id, report_id
            FROM public.node_traffic_reports
           WHERE received_at < v_cutoff
           ORDER BY received_at
           LIMIT p_batch_limit) d
   WHERE f.server_id = d.server_id AND f.report_id = d.report_id;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_node_metrics(p_before timestamptz, p_batch_limit int)
RETURNS int
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
AS $$
DECLARE
  v_cutoff  timestamptz;
  v_deleted int;
BEGIN
  IF p_before IS NULL THEN
    RAISE EXCEPTION '截止时间不能为空' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF p_batch_limit IS NULL OR p_batch_limit < 1 OR p_batch_limit > 10000 THEN
    RAISE EXCEPTION '每批删除行数必须在 1 到 10000 之间' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  v_cutoff := least(p_before, now() - interval '31 days');

  -- 不排序：过期的点删哪一批都一样，主键跳扫每台服务器从最早的一端取
  DELETE FROM public.node_metrics f
   USING (SELECT server_id, recorded_at
            FROM public.node_metrics
           WHERE recorded_at < v_cutoff
           LIMIT p_batch_limit) d
   WHERE f.server_id = d.server_id AND f.recorded_at = d.recorded_at;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

-- 降采样 [p_from, p_to) 里的指标点，返回删除行数。p_tier 1 = 5 分钟桶（只动 2 天以前的），2 = 1 小时桶（只动 7 天以前的）。
-- p_from 必须是整点（桶与整点对齐，半个桶的锚点会随调用方的切法变），一次最多 1 天；p_to 晚于层级下限时收回到下限的整点。
-- 变化的量度：CPU、内存占比、磁盘占比、1 分钟负载、TCP 连接数各自与锚点的差除以该层的容差，取最大的一项；
-- 没采全（partial）与锚点不同直接算超出。超出容差（> 1）的点按量度从大到小留前几个，其余连同容差内的点一起删。
-- +goose StatementBegin
CREATE FUNCTION thin_node_metrics(p_from timestamptz, p_to timestamptz, p_tier int)
RETURNS int
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
AS $$
DECLARE
  v_bucket   int;      -- 桶宽（秒）
  v_keep     int;      -- 每桶在锚点之外最多再留几个点
  v_cpu      numeric;  -- CPU 容差（万分比）
  v_pct      numeric;  -- 内存、磁盘占比容差（万分比）
  v_load     numeric;  -- 1 分钟负载容差（× 100）
  v_conn_pct numeric;  -- 连接数相对容差
  v_conn_abs numeric;  -- 连接数绝对容差（连接很少时相对值没意义）
  v_to       timestamptz;
  v_deleted  int;
BEGIN
  -- 整点按 epoch 判，不用 date_trunc：会话时区是半小时偏移时两者不一致，而桶是按 epoch 切的
  IF p_from IS NULL OR p_to IS NULL OR extract(epoch FROM p_from)::numeric % 3600 <> 0 THEN
    RAISE EXCEPTION '起止时间不能为空，起点必须是整点' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF p_tier = 1 THEN
    v_bucket := 300;  v_keep := 3; v_cpu := 1000; v_pct := 500;  v_load := 100; v_conn_pct := 0.25; v_conn_abs := 50;
    v_to := least(p_to, to_timestamp(floor(extract(epoch FROM now() - interval '2 days') / 3600) * 3600));
  ELSIF p_tier = 2 THEN
    v_bucket := 3600; v_keep := 6; v_cpu := 2000; v_pct := 1000; v_load := 200; v_conn_pct := 0.5;  v_conn_abs := 100;
    v_to := least(p_to, to_timestamp(floor(extract(epoch FROM now() - interval '7 days') / 3600) * 3600));
  ELSE
    RAISE EXCEPTION '层级只能是 1 或 2' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF v_to <= p_from THEN
    RETURN 0;
  END IF;
  IF v_to - p_from > interval '1 day' THEN
    RAISE EXCEPTION '一次最多处理 1 天' USING ERRCODE = 'invalid_parameter_value';
  END IF;

  WITH pts AS (
    SELECT server_id, recorded_at, floor(extract(epoch FROM recorded_at) / v_bucket) AS b,
           cpu_bp::numeric AS cpu, load1_cp::numeric AS ld, tcp_conns::numeric AS conns, partial,
           CASE WHEN mem_total_bytes > 0 THEN mem_used_bytes * 10000.0 / mem_total_bytes ELSE 0 END AS mem,
           CASE WHEN disk_total_bytes > 0 THEN disk_used_bytes * 10000.0 / disk_total_bytes ELSE 0 END AS disk
      FROM public.node_metrics
     WHERE recorded_at >= p_from AND recorded_at < v_to
  ), anchored AS (
    SELECT server_id, recorded_at, b, cpu, ld, conns, partial, mem, disk,
           row_number()         OVER w AS rn,
           first_value(cpu)     OVER w AS cpu0,
           first_value(ld)      OVER w AS ld0,
           first_value(conns)   OVER w AS conns0,
           first_value(partial) OVER w AS partial0,
           first_value(mem)     OVER w AS mem0,
           first_value(disk)    OVER w AS disk0
      FROM pts
    WINDOW w AS (PARTITION BY server_id, b ORDER BY recorded_at)
  ), scored AS (
    SELECT server_id, recorded_at, b, rn,
           CASE WHEN partial <> partial0 THEN 1e9 ELSE greatest(
             abs(cpu - cpu0) / v_cpu,
             abs(mem - mem0) / v_pct,
             abs(disk - disk0) / v_pct,
             abs(ld - ld0) / v_load,
             abs(conns - conns0) / greatest(v_conn_abs, conns0 * v_conn_pct)) END AS score
      FROM anchored
  ), ranked AS (
    SELECT server_id, recorded_at, rn, score,
           row_number() OVER (PARTITION BY server_id, b ORDER BY score DESC, recorded_at) AS dev_rank
      FROM scored
  )
  DELETE FROM public.node_metrics m
   USING ranked r
   WHERE m.server_id = r.server_id AND m.recorded_at = r.recorded_at
     AND r.rn > 1 AND NOT (r.score > 1 AND r.dev_rank <= v_keep);
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION thin_node_metrics(timestamptz, timestamptz, int) FROM PUBLIC;

-- 清空 [p_from, p_to) 里没有问题的上报的条目原文，每次最多 p_batch_limit 行，返回改了几行。
-- 只动 3 天以前的：调用方传更晚的 p_to 也收回到 3 天前。调用方按天给时间段，免得每次都从最早的一端扫过已清空的行。
-- +goose StatementBegin
CREATE FUNCTION trim_node_traffic_reports(p_from timestamptz, p_to timestamptz, p_batch_limit int)
RETURNS int
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
AS $$
DECLARE
  v_to      timestamptz;
  v_trimmed int;
BEGIN
  IF p_from IS NULL OR p_to IS NULL THEN
    RAISE EXCEPTION '起止时间不能为空' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF p_batch_limit IS NULL OR p_batch_limit < 1 OR p_batch_limit > 10000 THEN
    RAISE EXCEPTION '每批行数必须在 1 到 10000 之间' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  v_to := least(p_to, now() - interval '3 days');

  UPDATE public.node_traffic_reports f
     SET entries = '[]'::jsonb
    FROM (SELECT server_id, report_id
            FROM public.node_traffic_reports
           WHERE received_at >= p_from AND received_at < v_to
             AND invalid_count = 0 AND unlisted_count = 0
             AND entries <> '[]'::jsonb
           LIMIT p_batch_limit) d
   WHERE f.server_id = d.server_id AND f.report_id = d.report_id;
  GET DIAGNOSTICS v_trimmed = ROW_COUNT;
  RETURN v_trimmed;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION trim_node_traffic_reports(timestamptz, timestamptz, int) FROM PUBLIC;

COMMENT ON COLUMN node_traffic_reports.entries IS
  '条目原文；entry_count > 0 而这里是 [] 表示已过 3 天、这份上报没有问题条目，原文已清空（trim_node_traffic_reports）';

-- +goose Down
-- 删掉的指标点与清空的条目原文回不来（压缩本身不可逆）；这里还原结构、索引和两个清理函数的原样。
-- node_traffic_reports 加回 id 列要整表重写（ACCESS EXCLUSIVE，耗时与行数成正比）。
SET LOCAL lock_timeout = '5s';

COMMENT ON COLUMN node_traffic_reports.entries IS NULL;
DROP FUNCTION trim_node_traffic_reports(timestamptz, timestamptz, int);
DROP FUNCTION thin_node_metrics(timestamptz, timestamptz, int);

ALTER TABLE node_traffic_reports
  DROP CONSTRAINT node_traffic_reports_server_report_key,
  ADD COLUMN id uuid NOT NULL DEFAULT uuidv7(),
  ADD CONSTRAINT node_traffic_reports_pkey PRIMARY KEY (id),
  ADD CONSTRAINT node_traffic_reports_server_report_key UNIQUE (server_id, report_id);

CREATE INDEX node_metrics_recorded_at_idx ON node_metrics (recorded_at);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_node_traffic_reports(p_before timestamptz, p_batch_limit int)
RETURNS int
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
AS $$
DECLARE
  v_cutoff  timestamptz;
  v_deleted int;
BEGIN
  IF p_before IS NULL THEN
    RAISE EXCEPTION '截止时间不能为空' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF p_batch_limit IS NULL OR p_batch_limit < 1 OR p_batch_limit > 10000 THEN
    RAISE EXCEPTION '每批删除行数必须在 1 到 10000 之间' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  v_cutoff := least(p_before, now() - interval '31 days');

  DELETE FROM public.node_traffic_reports f
   USING (SELECT id
            FROM public.node_traffic_reports
           WHERE received_at < v_cutoff
           ORDER BY received_at
           LIMIT p_batch_limit) d
   WHERE f.id = d.id;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_node_metrics(p_before timestamptz, p_batch_limit int)
RETURNS int
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
AS $$
DECLARE
  v_cutoff  timestamptz;
  v_deleted int;
BEGIN
  IF p_before IS NULL THEN
    RAISE EXCEPTION '截止时间不能为空' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF p_batch_limit IS NULL OR p_batch_limit < 1 OR p_batch_limit > 10000 THEN
    RAISE EXCEPTION '每批删除行数必须在 1 到 10000 之间' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  v_cutoff := least(p_before, now() - interval '31 days');

  DELETE FROM public.node_metrics f
   USING (SELECT server_id, recorded_at
            FROM public.node_metrics
           WHERE recorded_at < v_cutoff
           ORDER BY recorded_at
           LIMIT p_batch_limit) d
   WHERE f.server_id = d.server_id AND f.recorded_at = d.recorded_at;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd
