-- +goose Up
-- 数据库瘦身（B1，朋友版合并规划「数据库与备份体积」；保留期按合并待拍板清单第 1–9 项的定案）。
-- 只动遥测与日志类的表：清理函数的下限、几个没人读的索引、高频更新小表的存储参数，外加 subscription_usage_daily 去掉没人用的 id。
-- 跨了 usage、node、subscription、security、notify、audit 几个模块的表，但都是保留期与存储上的维护，不改任何业务结构，
-- 所以放在一个迁移里（逐表改一遍要五六个迁移，回退时也得一起退）。
--
--   清理函数的下限（库里的最后一道闸，运行角色传更晚的截止时间也会被收回到这里）改成后台「数据保留」设置允许的最小值：
--     purge_node_traffic_reports   31 天 → 3 天；有问题的上报（invalid_count / unlisted_count 不为 0）仍至少留 31 天（待拍板第 1 项）
--     purge_node_metrics           31 天 → 7 天
--     thin_node_metrics 第 1 层    原样留 2 天 → 1 天（第 6 项：后台只读最近 24 小时）
--     purge_subscription_fetch_log 31 天 → 7 天
--     purge_audit_events           400 天 → 180 天
--   新函数：
--     purge_audit_session_events   只删登录、登出两种审计（user.login、user.logout），下限 30 天（第 8 项：这两种留 90 天，其余 400 天）
--     purge_guard_gateway_history  导入的网关历史（只追加表），按「事件时间与导入时间都早于截止」删，下限 90 天（第 7 项：400 天）。
--                                  看导入时间是为了不让升级后第一次清理把刚导入的多年历史一次清空。
--   索引（每次更新都要改它们，读取上可有可无）：
--     node_defense_watermarks_updated_at_idx   只有保留期清理用（表每台服务器几行），删
--     node_defense_auth_sources_last_seen_idx  只有保留期清理用；列表读最近 30 天，保留期也是 30 天，本来就是整表；删了以后更新能走同页更新（HOT）
--     admin_alerts_last_idx                    告警列表（notify 的 ListAlerts，按 last_at DESC, id DESC 取一页）会用它，但表只有几千行，
--                                              不用索引也只是排几千行；同一条告警每复发一次都要改它。未处理那条部分索引留着
--   新索引 chain_member_usage_hourly_hour_idx：这张表补上保留期清理，按时间删
--   subscription_usage_daily：删掉 id 列与它的主键（没有外键指向它，读写都按（订阅, 日）），(subscription_id, day) 升为主键。
--   高频更新的小表留出填充余量并单独调自动清理阈值（朋友生产库实测这几张表活行很少、文件被撑大，见规划「更新膨胀」）：
--     fillfactor 只对之后写入的页生效；已有的空洞要按 RUNBOOK「数据保留与整理大表」一章（第 22 章）整理一次才还给磁盘。
--
-- 锁与耗时：subscription_usage_daily 拿 ACCESS EXCLUSIVE 重建主键索引，要扫整张表的堆，耗时看表文件大小而不只是行数
--   （二十万行、没有膨胀时一秒内；更新膨胀严重的表文件可能是活数据的几十倍）；期间订阅用量入账等锁，
--   等不到的批次失败、节点重发，不丢不重。其余是删索引、改存储参数、替换函数，瞬时。lock_timeout 5s 拿不到锁就失败，不排队。
-- 预检：SELECT count(*), pg_size_pretty(pg_relation_size('subscription_usage_daily')) FROM subscription_usage_daily;
--   百万行以上或文件过几百 MB 挑低峰；文件远大于行数该有的大小（膨胀）时，先按 RUNBOOK「数据保留与整理大表」一章整理这张表再升级。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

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
  v_problem timestamptz;
  v_deleted int;
BEGIN
  IF p_before IS NULL THEN
    RAISE EXCEPTION '截止时间不能为空' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF p_batch_limit IS NULL OR p_batch_limit < 1 OR p_batch_limit > 10000 THEN
    RAISE EXCEPTION '每批删除行数必须在 1 到 10000 之间' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  -- （00192）下限 31 天改成 3 天；有问题的上报（原文留着查问题）不早于 31 天不删
  v_cutoff := least(p_before, now() - interval '3 days');
  v_problem := least(v_cutoff, now() - interval '31 days');

  DELETE FROM public.node_traffic_reports f
   USING (SELECT server_id, report_id
            FROM public.node_traffic_reports
           WHERE received_at < v_cutoff
             AND (received_at < v_problem OR (invalid_count = 0 AND unlisted_count = 0))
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
  -- （00192）下限 31 天改成 7 天
  v_cutoff := least(p_before, now() - interval '7 days');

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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION thin_node_metrics(p_from timestamptz, p_to timestamptz, p_tier int)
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
    -- （00192）原样留的下限 2 天改成 1 天
    v_to := least(p_to, to_timestamp(floor(extract(epoch FROM now() - interval '1 day') / 3600) * 3600));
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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_subscription_fetch_log(p_before timestamptz, p_batch_limit int)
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
  -- （00192）下限 31 天改成 7 天
  v_cutoff := least(p_before, now() - interval '7 days');

  DELETE FROM public.subscription_fetch_log f
   USING (SELECT id
            FROM public.subscription_fetch_log
           WHERE fetched_at < v_cutoff
           ORDER BY fetched_at
           LIMIT p_batch_limit) d
   WHERE f.id = d.id;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_audit_events(p_before timestamptz, p_batch_limit int)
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
  -- （00192）下限 400 天改成 180 天
  v_cutoff := least(p_before, now() - interval '180 days');

  DELETE FROM public.audit_events a
   USING (SELECT id
            FROM public.audit_events
           WHERE occurred_at < v_cutoff
           ORDER BY occurred_at
           LIMIT p_batch_limit) d
   WHERE a.id = d.id;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

-- 登录、登出两种审计单独的保留期（占朋友库审计的八成）。按 audit_events_action_idx（action, occurred_at）取最早的一批。
-- +goose StatementBegin
CREATE FUNCTION purge_audit_session_events(p_before timestamptz, p_batch_limit int)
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
  v_cutoff := least(p_before, now() - interval '30 days');

  DELETE FROM public.audit_events a
   USING (SELECT id
            FROM public.audit_events
           WHERE action IN ('user.login', 'user.logout') AND occurred_at < v_cutoff
           ORDER BY occurred_at
           LIMIT p_batch_limit) d
   WHERE a.id = d.id;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION purge_audit_session_events(timestamptz, int) FROM PUBLIC;

-- 导入的网关历史只追加（证据封存），清理只走这个函数。
-- +goose StatementBegin
CREATE FUNCTION purge_guard_gateway_history(p_before timestamptz, p_batch_limit int)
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
  v_cutoff := least(p_before, now() - interval '90 days');

  DELETE FROM public.guard_gateway_history g
   USING (SELECT source_id
            FROM public.guard_gateway_history
           WHERE at < v_cutoff AND imported_at < v_cutoff
           ORDER BY at
           LIMIT p_batch_limit) d
   WHERE g.source_id = d.source_id;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION purge_guard_gateway_history(timestamptz, int) FROM PUBLIC;

DROP INDEX node_defense_watermarks_updated_at_idx;
DROP INDEX node_defense_auth_sources_last_seen_idx;
DROP INDEX admin_alerts_last_idx;
-- 链式成员小时用量原来没有清理，补上保留期（待拍板第 7 项）；主键按组打头，按时间删要单独的索引
CREATE INDEX chain_member_usage_hourly_hour_idx ON chain_member_usage_hourly (hour);

ALTER TABLE subscription_usage_daily
  DROP CONSTRAINT subscription_usage_daily_pkey,
  DROP CONSTRAINT subscription_usage_daily_sub_day_key,
  DROP COLUMN id,
  ADD CONSTRAINT subscription_usage_daily_pkey PRIMARY KEY (subscription_id, day);

-- 每分钟按订阅累加：更新只改 bytes 与 updated_at（都不在索引里），留 30% 余量让更新在同页完成
ALTER TABLE subscription_usage_daily SET (fillfactor = 70, autovacuum_vacuum_scale_factor = 0.02, autovacuum_analyze_scale_factor = 0.05);
-- 每次心跳、每次上报都改一行的小表：几十到几千行，阈值按行数给死，不按比例
ALTER TABLE server_instances          SET (fillfactor = 50, autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 1000);
ALTER TABLE node_defense_status       SET (fillfactor = 50, autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 1000);
ALTER TABLE access_status             SET (fillfactor = 50, autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 1000);
ALTER TABLE node_defense_watermarks   SET (fillfactor = 50, autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 1000);
ALTER TABLE node_defense_auth_sources SET (fillfactor = 70, autovacuum_vacuum_scale_factor = 0.02);
ALTER TABLE admin_alerts              SET (fillfactor = 70, autovacuum_vacuum_scale_factor = 0.02);
-- 风控规则命中：重算时只写变化的行（security/repo），删改仍有，阈值调低
ALTER TABLE guard_rule_hits           SET (autovacuum_vacuum_scale_factor = 0.02);
-- 在线来源：last_seen_at 在两个索引里，更新走不了同页；只把清理阈值调低，免得死行堆积
ALTER TABLE node_alive_ips            SET (autovacuum_vacuum_scale_factor = 0.02);

-- +goose Down
-- 还原 00185 之后的样子：函数体逐字还原上一版（00142、00017、00003），删两个新函数，补回三个索引与 id 列，清掉存储参数。
-- subscription_usage_daily 补回的 id 是新生成的 uuidv7（原值没有人读，不保留）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE subscription_usage_daily  RESET (fillfactor, autovacuum_vacuum_scale_factor, autovacuum_analyze_scale_factor);
ALTER TABLE server_instances          RESET (fillfactor, autovacuum_vacuum_scale_factor, autovacuum_vacuum_threshold);
ALTER TABLE node_defense_status       RESET (fillfactor, autovacuum_vacuum_scale_factor, autovacuum_vacuum_threshold);
ALTER TABLE access_status             RESET (fillfactor, autovacuum_vacuum_scale_factor, autovacuum_vacuum_threshold);
ALTER TABLE node_defense_watermarks   RESET (fillfactor, autovacuum_vacuum_scale_factor, autovacuum_vacuum_threshold);
ALTER TABLE node_defense_auth_sources RESET (fillfactor, autovacuum_vacuum_scale_factor);
ALTER TABLE admin_alerts              RESET (fillfactor, autovacuum_vacuum_scale_factor);
ALTER TABLE guard_rule_hits           RESET (autovacuum_vacuum_scale_factor);
ALTER TABLE node_alive_ips            RESET (autovacuum_vacuum_scale_factor);

ALTER TABLE subscription_usage_daily
  DROP CONSTRAINT subscription_usage_daily_pkey,
  ADD COLUMN id uuid NOT NULL DEFAULT uuidv7(),
  ADD CONSTRAINT subscription_usage_daily_pkey PRIMARY KEY (id),
  ADD CONSTRAINT subscription_usage_daily_sub_day_key UNIQUE (subscription_id, day);

DROP INDEX chain_member_usage_hourly_hour_idx;
CREATE INDEX admin_alerts_last_idx ON admin_alerts (last_at DESC);
CREATE INDEX node_defense_auth_sources_last_seen_idx ON node_defense_auth_sources (last_seen);
CREATE INDEX node_defense_watermarks_updated_at_idx ON node_defense_watermarks (updated_at);

DROP FUNCTION purge_guard_gateway_history(timestamptz, int);
DROP FUNCTION purge_audit_session_events(timestamptz, int);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_audit_events(p_before timestamptz, p_batch_limit int)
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
  v_cutoff := least(p_before, now() - interval '400 days');

  DELETE FROM public.audit_events a
   USING (SELECT id
            FROM public.audit_events
           WHERE occurred_at < v_cutoff
           ORDER BY occurred_at
           LIMIT p_batch_limit) d
   WHERE a.id = d.id;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_subscription_fetch_log(p_before timestamptz, p_batch_limit int)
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

  DELETE FROM public.subscription_fetch_log f
   USING (SELECT id
            FROM public.subscription_fetch_log
           WHERE fetched_at < v_cutoff
           ORDER BY fetched_at
           LIMIT p_batch_limit) d
   WHERE f.id = d.id;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION thin_node_metrics(p_from timestamptz, p_to timestamptz, p_tier int)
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
