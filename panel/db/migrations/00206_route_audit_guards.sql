-- +goose Up
-- 分流规则审计（特性 audit_v1，表在 00178，归 access）收编：追加写守卫与保留期清理函数。
--   audit_reports  只插入（按（服务器, report_id）去重），挂 deny_mutation；保留 35 天，清理走 purge_audit_reports。
--   audit_daily    按日 upsert 累加（要 UPDATE），挂 deny_delete；保留 90 天，清理走 purge_audit_daily。
--   两个函数的下限与 access 的 AuditReportRetentionDays、AuditDailyRetentionDays 同口径（守卫 TestRetentionFloorsMatchCode）。
-- 彻底删除用户（purge_user_data，00201）定义上带 session_replication_role = replica，删 audit_daily 不受 deny_delete 影响。
-- 生产删服务器是软删（只写 deleted_at），两张表指向 servers 的 RESTRICT 外键在生产路径上不触发；留下的行由保留期清理。
--
-- 先清残留：00201 之前彻底删除过的用户（purged_identities 里有记录，00118 起每次彻底删除都在同一事务里写），
--   名下因订单、礼品卡引用而保留的订阅还在，它们的 audit_daily 行能经 node_uid → 订阅 → 账号对回这个人（00201 要堵的口子），
--   要在挂 deny_delete 之前删掉，否则只能等 90 天过期，期间规则审计页还会列出他。没删过人的库什么也不删，重跑结果一样。
--   只删已彻底删除用户的订阅对应的行；找不到订阅的孤儿行不在这里删（对不回人，等保留期清理）。
-- 锁与耗时：清残留删的是这些订阅全部的（日, 审计名, 服务器）汇总行，不是订阅数；没彻底删过人的库删 0 行。
--   要清的订阅占比低时走 audit_daily 的主键（node_uid 打头）与 subscriptions 的 user_id 索引，占比高时 PG 会改成全表扫 audit_daily。
--   实测量级（虚构数据）：audit_daily 180 万行、一半订阅要清约 0.7 秒；5000 个已彻底删除的用户约 360 ms，离下面 30 秒的语句超时很远。
--   DELETE 只锁被删的行；建触发器要两张表的 SHARE ROW EXCLUSIVE，瞬时；建函数只改目录。
-- 预检：可选。想先估量就用同一个子查询数一下要删的行（SELECT count(*) FROM audit_daily WHERE node_uid IN (...)）；
--   升级前的审计表行数照记下来对账，见 RUNBOOK「收编过朋友迁移的库」。超时或别的失败都会让整个迁移事务回滚，什么也没改，可以安全重试。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
-- 部署后照常重跑 panel/deploy/configure-app-role.sql：两个新函数已登记，并按触发器收回运行角色对两张表的 DELETE（audit_reports 另收 UPDATE）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DELETE FROM audit_daily
 WHERE node_uid IN (SELECT s.node_uid
                      FROM subscriptions s
                      JOIN purged_identities p ON p.purged_user_id = s.user_id);

CREATE TRIGGER audit_reports_append_only
  BEFORE UPDATE OR DELETE OR TRUNCATE ON audit_reports
  FOR EACH STATEMENT EXECUTE FUNCTION deny_mutation();

CREATE TRIGGER audit_daily_deny_delete
  BEFORE DELETE ON audit_daily FOR EACH ROW EXECUTE FUNCTION deny_delete();

-- 保留期清理：删收到时间早于 p_before 的上报登记，每次最多 p_batch_limit 行。登记只为去重（节点 2 分钟没回执就重发），
-- 截止时间不晚于 35 天前：调用方传更晚的时间也只删 35 天以前的。
-- SECURITY DEFINER 以迁移角色执行；session_replication_role = replica 只在本函数执行期间让追加写触发器不触发。
-- +goose StatementBegin
CREATE FUNCTION purge_audit_reports(p_before timestamptz, p_batch_limit int)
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
  v_cutoff := least(p_before, now() - interval '35 days');

  DELETE FROM public.audit_reports f
   USING (SELECT server_id, report_id
            FROM public.audit_reports
           WHERE received_at < v_cutoff
           ORDER BY received_at
           LIMIT p_batch_limit) d
   WHERE f.server_id = d.server_id AND f.report_id = d.report_id;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION purge_audit_reports(timestamptz, int) FROM PUBLIC;

-- 保留期清理：删日期（UTC）早于 p_before 所在那天的命中日汇总，每次最多 p_batch_limit 行。
-- 截止时间不晚于 90 天前：调用方传更晚的时间也只删 90 天以前的。
-- +goose StatementBegin
CREATE FUNCTION purge_audit_daily(p_before timestamptz, p_batch_limit int)
RETURNS int
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
AS $$
DECLARE
  v_cutoff  date;
  v_deleted int;
BEGIN
  IF p_before IS NULL THEN
    RAISE EXCEPTION '截止时间不能为空' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF p_batch_limit IS NULL OR p_batch_limit < 1 OR p_batch_limit > 10000 THEN
    RAISE EXCEPTION '每批删除行数必须在 1 到 10000 之间' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  v_cutoff := (least(p_before, now() - interval '90 days') AT TIME ZONE 'UTC')::date;

  DELETE FROM public.audit_daily f
   USING (SELECT node_uid, day, audit_id, server_id
            FROM public.audit_daily
           WHERE day < v_cutoff
           ORDER BY day
           LIMIT p_batch_limit) d
   WHERE f.node_uid = d.node_uid AND f.day = d.day AND f.audit_id = d.audit_id AND f.server_id = d.server_id;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION purge_audit_daily(timestamptz, int) FROM PUBLIC;

-- +goose Down
-- 撤掉守卫与清理函数，表和行原样留着（00178 管表）。Up 清掉的已彻底删除用户的命中回不来（本就该删）。回滚程序前先回滚本迁移，再按旧版 configure-app-role.sql 收敛授权。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DROP FUNCTION purge_audit_daily(timestamptz, int);
DROP FUNCTION purge_audit_reports(timestamptz, int);
DROP TRIGGER audit_daily_deny_delete ON audit_daily;
DROP TRIGGER audit_reports_append_only ON audit_reports;
