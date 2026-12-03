-- +goose Up
-- 流量上报的去重键单独成表，随每天的核心备份走（B1f 阻塞 1，usage 模块）。
--
-- 节点按 (server_id, report_id) 重发没收到确认的上报，面板靠已留档的那一份去重；去重记录原来就是留档表
-- node_traffic_reports，而它在每天的核心备份里只备结构（dbbackup.TelemetryTables），扣掉的配额却在核心里。
-- 入账成功、确认丢了的节点在「只用核心备份恢复」之后 48 小时内重发同一份，留档表是空的，就会再扣一次（PG18 上
-- pg_dump / pg_restore 实测 300 → 600 字节）。
--
-- 新表 node_traffic_report_keys 只放去重要的键与内容摘要，进核心备份；留档表照旧只备结构、照旧按后台设置清。
-- 不把留档表整张归进核心：它前 3 天带着条目原文（每份上报每条约 60 字节，有问题的上报留 31 天），
-- 每分钟一份、每份 100 条时一台服务器每天让核心备份多约 6.8 MB（pg_dump -Fc），用户越多越大；
-- 去重键每台服务器约 0.29 MB，与用户数无关。
-- 去重键只留 3 天（节点端最多重发 48 小时内封好的上报），由 purge_node_traffic_report_keys 清，下限写死 3 天。
--
-- 锁与耗时：建新表、新函数，不锁已有表；回填按 received_at 索引读 node_traffic_reports 最近 3 天的行（只拿 ACCESS SHARE，
--   不挡入账），行数 = 服务器数 × 每天上报份数 × 3（100 台、每分钟一份约 43 万行，几秒）。
-- 预检：SELECT count(*) FROM node_traffic_reports WHERE received_at >= now() - interval '3 days';
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。升级期间停服，回填与入账不会交错。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

CREATE TABLE node_traffic_report_keys (
  server_id       uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  -- 节点给的幂等键（proto TrafficReport.report_id），与留档表同一口径
  report_id       text NOT NULL CHECK (report_id ~ '^[A-Za-z0-9._:-]{1,64}$'),
  received_at     timestamptz NOT NULL DEFAULT now(),
  -- 条目的内容摘要（SHA-256，与条目顺序无关）：同一编号再来一份时，相同是重放、不同是冲突，两种都不扣
  content_sha256  bytea NOT NULL CHECK (octet_length(content_sha256) = 32),
  PRIMARY KEY (server_id, report_id)
);
CREATE INDEX node_traffic_report_keys_received_at_idx ON node_traffic_report_keys (received_at);

CREATE TRIGGER node_traffic_report_keys_append_only
  BEFORE UPDATE OR DELETE OR TRUNCATE ON node_traffic_report_keys
  FOR EACH STATEMENT EXECUTE FUNCTION deny_mutation();

-- 已入账、节点还可能重发的那几份（3 天内）补上去重键
INSERT INTO node_traffic_report_keys (server_id, report_id, received_at, content_sha256)
SELECT server_id, report_id, received_at, content_sha256
  FROM node_traffic_reports
 WHERE received_at >= now() - interval '3 days';

-- +goose StatementBegin
CREATE FUNCTION purge_node_traffic_report_keys(p_before timestamptz, p_batch_limit int)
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
  -- 3 天内的不删：节点端重发 48 小时内封好的上报（pdnd maxInflightAge），去重键要比它留得久
  v_cutoff := least(p_before, now() - interval '3 days');

  DELETE FROM public.node_traffic_report_keys f
   USING (SELECT server_id, report_id
            FROM public.node_traffic_report_keys
           WHERE received_at < v_cutoff
           ORDER BY received_at
           LIMIT p_batch_limit) d
   WHERE f.server_id = d.server_id AND f.report_id = d.report_id;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION purge_node_traffic_report_keys(timestamptz, int) FROM PUBLIC;

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

-- 退回后去重只靠留档表。正常库里留档在 Up 之后照常写入，3 天内的键都有对应留档，删掉键表不丢去重；
-- 只用核心备份恢复过的库，留档表是空的（只备结构）而键还在，这时删掉键表，节点 48 小时内重发的同一份
-- 会被旧版本当成第一次再扣一遍。所以有「3 天内、却没有对应留档」的键就拒绝回退（处理见 RUNBOOK「数据保留与整理大表」一章）。
-- +goose StatementBegin
DO $$
DECLARE
  v_orphans bigint;
  v_newest  timestamptz;
BEGIN
  SELECT count(*), max(k.received_at) INTO v_orphans, v_newest
    FROM node_traffic_report_keys k
   WHERE k.received_at >= now() - interval '3 days'
     AND NOT EXISTS (SELECT 1 FROM node_traffic_reports a
                      WHERE a.server_id = k.server_id AND a.report_id = k.report_id);
  IF v_orphans > 0 THEN
    -- 最早能退的时间写进正文：pandora migrate down 只打印正文和 SQLSTATE，不打印 HINT。向上取整到分钟，按 UTC 写明
    RAISE EXCEPTION '拒绝回退 00204：node_traffic_report_keys 有 % 条 3 天内的去重键没有对应留档（只恢复过核心备份），退回后节点重发会重复扣量；最早 % 之后能退（最新一条满 3 天），处理见 RUNBOOK「数据保留与整理大表」一章',
      v_orphans,
      to_char(date_trunc('minute', (v_newest + interval '3 days') AT TIME ZONE 'UTC') + interval '1 minute', 'YYYY-MM-DD HH24:MI') || ' UTC'
      USING ERRCODE = 'object_in_use';
  END IF;
END $$;
-- +goose StatementEnd

DROP FUNCTION purge_node_traffic_report_keys(timestamptz, int);
DROP TABLE node_traffic_report_keys;
